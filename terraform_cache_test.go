package terranova

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/go-version"
	"github.com/hashicorp/hc-install/releases"
	"github.com/hashicorp/hc-install/src"
)

func TestLatestTerraformVersion(t *testing.T) {
	for _, tc := range []struct {
		name     string
		versions []string
		want     string
	}{
		{"stable-semantic-order", []string{"1.9.8", "1.11.0-rc1", "1.10.0", "1.10.1+ent", "1.8.0"}, "1.10.0"},
		{"no-releases", nil, ""},
		{"only-prereleases", []string{"1.11.0-beta1", "1.11.0-rc1"}, ""},
		{"only-enterprise", []string{"1.10.0+ent"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sources []src.Source
			for _, v := range tc.versions {
				sources = append(sources, &releases.ExactVersion{Version: version.Must(version.NewVersion(v))})
			}
			v, err := latestTerraformVersion(context.Background(), func(context.Context) ([]src.Source, error) { return sources, nil })
			if tc.want == "" {
				if err == nil {
					t.Fatalf("expected no stable release, got %v", v)
				}
				return
			}
			if err != nil || v.String() != tc.want {
				t.Fatalf("latest = %v, %v; want %s", v, err, tc.want)
			}
			// The resolved release must reuse its existing versioned cache entry.
			dir := t.TempDir()
			wantPath, err := cacheTerraform(context.Background(), dir, v, fakeInstall(t))
			if err != nil {
				t.Fatal(err)
			}
			gotPath, err := cachedTerraform(context.Background(), dir, v)
			if err != nil || gotPath != wantPath {
				t.Fatalf("resolved version cache = %q, %v", gotPath, err)
			}
		})
	}
	wantErr := errors.New("release service unavailable")
	_, err := latestTerraformVersion(context.Background(), func(context.Context) ([]src.Source, error) { return nil, wantErr })
	if !errors.Is(err, wantErr) {
		t.Fatalf("lookup error = %v", err)
	}
}

func TestOmittedTerraformVersionResolvesLatest(t *testing.T) {
	cfg, _ := fixture(t)
	cfg.TerraformPath = ""
	cfg.TerraformVersion = ""
	cfg.CacheDir = t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := New(ctx, cfg)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "resolve latest Terraform version") {
		t.Fatalf("expected latest discovery, got %v", err)
	}
}

func fakeInstall(t *testing.T) func(context.Context, string) (string, error) {
	t.Helper()
	return func(_ context.Context, dir string) (string, error) {
		path := filepath.Join(dir, "terraform")
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
			return "", err
		}
		return path, nil
	}
}

func TestTerraformCacheReuseAndVersions(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	v := version.Must(version.NewVersion("1.9.8"))
	path, err := cacheTerraform(ctx, dir, v, fakeInstall(t))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(filepath.Base(path), "terraform-1.9.8") {
		t.Fatalf("unversioned binary: %s", path)
	}
	noDownload := func(context.Context, string) (string, error) {
		t.Fatal("cache hit attempted a download")
		return "", nil
	}
	again, err := cacheTerraform(ctx, dir, v, noDownload)
	if err != nil || again != path {
		t.Fatalf("cache hit = %q, %v", again, err)
	}
	other, err := cacheTerraform(ctx, dir, version.Must(version.NewVersion("1.10.0")), fakeInstall(t))
	if err != nil {
		t.Fatal(err)
	}
	if other == path {
		t.Fatal("different versions share a path")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("original version removed: %v", err)
	}
	if err := os.WriteFile(path, []byte("corrupted binary"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := cacheTerraform(ctx, dir, v, noDownload); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("corrupted cache accepted: %v", err)
	}
}

func TestTerraformCacheRejectsIncompleteEntries(t *testing.T) {
	for _, scenario := range []string{"missing-checksum", "invalid-checksum", "missing-binary", "not-executable"} {
		t.Run(scenario, func(t *testing.T) {
			if scenario == "not-executable" && runtime.GOOS == "windows" {
				t.Skip("no executable mode on Windows")
			}
			v := version.Must(version.NewVersion("1.9.8"))
			dir := t.TempDir()
			path, err := cacheTerraform(context.Background(), dir, v, fakeInstall(t))
			if err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "missing-checksum":
				err = os.Remove(path + ".sha256")
			case "invalid-checksum":
				err = os.WriteFile(path+".sha256", []byte("bad"), 0600)
			case "missing-binary":
				err = os.Remove(path)
			case "not-executable":
				err = os.Chmod(path, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := cacheTerraform(context.Background(), dir, v, fakeInstall(t)); err == nil {
				t.Fatal("accepted incomplete cache entry")
			}
		})
	}
}

func TestTerraformCacheFailedInstall(t *testing.T) {
	dir := t.TempDir()
	v := version.Must(version.NewVersion("1.9.8"))
	want := errors.New("download failed")
	_, err := cacheTerraform(context.Background(), dir, v, func(_ context.Context, dir string) (string, error) {
		if err := os.WriteFile(filepath.Join(dir, "terraform"), []byte("partial"), 0700); err != nil {
			return "", err
		}
		return "", want
	})
	if !errors.Is(err, want) {
		t.Fatalf("install error = %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, runtime.GOOS+"_"+runtime.GOARCH))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("failed install left cache entries: %v", entries)
	}
	if _, err := cacheTerraform(context.Background(), dir, v, fakeInstall(t)); err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := cacheTerraform(ctx, dir, v, fakeInstall(t)); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled lookup = %v", err)
	}
}

func TestTerraformCacheConcurrentInstall(t *testing.T) {
	dir := t.TempDir()
	v := version.Must(version.NewVersion("1.9.8"))
	ready := make(chan struct{}, 2)
	start := make(chan struct{})
	install := fakeInstall(t)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			_, err := cacheTerraform(context.Background(), dir, v, func(ctx context.Context, dir string) (string, error) {
				ready <- struct{}{}
				<-start
				return install(ctx, dir)
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	<-ready
	<-ready
	close(start)
	wg.Wait()
	entries, err := os.ReadDir(filepath.Join(dir, runtime.GOOS+"_"+runtime.GOARCH))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected one complete cache entry: %v", entries)
	}
}

func TestProjectCloseRetainsTerraformCache(t *testing.T) {
	cfg, _ := fixture(t)
	cfg.CacheDir = t.TempDir()
	cfg.TerraformVersion = "1.9.8"
	v := version.Must(version.NewVersion(cfg.TerraformVersion))
	// Populate the cache with the test executable; New must reuse and validate it.
	data, err := os.ReadFile(cfg.TerraformPath)
	if err != nil {
		t.Fatal(err)
	}
	path, err := cacheTerraform(context.Background(), cfg.CacheDir, v, func(_ context.Context, dir string) (string, error) {
		path := filepath.Join(dir, "terraform")
		return path, os.WriteFile(path, data, 0700)
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg.TerraformPath = ""
	for range 2 {
		p, err := New(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.Init(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := p.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := checkedCachedBinary(context.Background(), path); err != nil {
			t.Fatalf("Close removed cached binary: %v", err)
		}
		if info, err := os.Stat(filepath.Join(cfg.CacheDir, "providers")); err != nil || !info.IsDir() {
			t.Fatalf("provider cache missing: %v", err)
		}
	}
}

func TestProjectProviderCache(t *testing.T) {
	for _, scenario := range []string{"relative-root", "explicit-env", "inherited-env", "user-cache"} {
		t.Run(scenario, func(t *testing.T) {
			if scenario == "user-cache" && runtime.GOOS != "linux" {
				t.Skip("XDG_CACHE_HOME test uses Linux defaults")
			}
			base := t.TempDir()
			t.Chdir(base)
			cfg, log := fixture(t)
			cfg.CacheDir = ".cache"
			want := filepath.Join(base, ".cache", "providers")
			switch scenario {
			case "explicit-env":
				cfg.Env["TF_PLUGIN_CACHE_DIR"] = "custom-providers"
				want = filepath.Join(base, "custom-providers")
			case "inherited-env":
				t.Setenv("TF_PLUGIN_CACHE_DIR", "inherited-providers")
				want = filepath.Join(base, "inherited-providers")
			case "user-cache":
				t.Setenv("XDG_CACHE_HOME", base)
				cfg.CacheDir = ""
				want = filepath.Join(base, "terranova", "terraform", "providers")
			}
			inherited := os.Getenv("TF_PLUGIN_CACHE_DIR")
			p, err := New(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Init(context.Background()); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(readLog(t, log), "provider-cache="+want+"\n") {
				t.Fatalf("Terraform did not receive provider cache %s", want)
			}
			if os.Getenv("TF_PLUGIN_CACHE_DIR") != inherited {
				t.Fatal("changed process environment")
			}
			if scenario == "explicit-env" && cfg.Env["TF_PLUGIN_CACHE_DIR"] != "custom-providers" {
				t.Fatal("changed caller's Env map")
			}
			if err := p.Close(); err != nil {
				t.Fatal(err)
			}
			if info, err := os.Stat(want); err != nil || !info.IsDir() {
				t.Fatalf("provider cache not retained: %v", err)
			}
		})
	}
}

func TestProviderCacheCreationFailure(t *testing.T) {
	cfg, _ := fixture(t)
	cfg.CacheDir = cfg.TerraformPath // A regular file cannot contain providers/.
	if _, err := New(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "create provider cache") {
		t.Fatalf("cache setup error = %v", err)
	}
}

func TestDefaultTerraformCache(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("XDG_CACHE_HOME test uses Linux default cache resolution")
	}
	userCache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", userCache)
	v := version.Must(version.NewVersion("1.9.8"))
	want, err := cacheTerraform(context.Background(), filepath.Join(userCache, "terranova", "terraform"), v, fakeInstall(t))
	if err != nil {
		t.Fatal(err)
	}
	got, err := cachedTerraform(context.Background(), "", v)
	if err != nil || got != want {
		t.Fatalf("default cache lookup = %q, %v; want %q", got, err, want)
	}
}
