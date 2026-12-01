package terranova

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/hashicorp/go-version"
	"github.com/hashicorp/hc-install/product"
	"github.com/hashicorp/hc-install/releases"
	"github.com/hashicorp/hc-install/src"
)

func cachedTerraform(ctx context.Context, cacheDir string, v *version.Version) (string, error) {
	if v == nil {
		versions := &releases.Versions{Product: product.Terraform}
		var err error
		v, err = latestTerraformVersion(ctx, versions.List)
		if err != nil {
			return "", err
		}
	}
	var err error
	cacheDir, err = resolveCacheDir(cacheDir)
	if err != nil {
		return "", err
	}
	return cacheTerraform(ctx, cacheDir, v, func(ctx context.Context, dir string) (string, error) {
		installer := &releases.ExactVersion{Product: product.Terraform, Version: v, InstallDir: dir}
		// Keep hc-install's archive checksum and signature verification enabled.
		return installer.Install(ctx)
	})
}

func resolveCacheDir(cacheDir string) (string, error) {
	if cacheDir == "" {
		userCache, err := os.UserCacheDir()
		if err != nil {
			return "", fmt.Errorf("find user cache: %w", err)
		}
		cacheDir = filepath.Join(userCache, "terranova", "terraform")
	}
	path, err := filepath.Abs(cacheDir)
	if err != nil {
		return "", fmt.Errorf("resolve cache directory: %w", err)
	}
	return path, nil
}

func configureProviderCache(cacheDir string, env map[string]string) error {
	providerDir := env["TF_PLUGIN_CACHE_DIR"]
	if providerDir == "" {
		providerDir = filepath.Join(cacheDir, "providers")
	}
	// Terraform resolves relative paths from the project's working directory.
	// Resolve here instead so all projects share the same provider cache.
	providerDir, err := filepath.Abs(providerDir)
	if err != nil {
		return fmt.Errorf("resolve provider cache: %w", err)
	}
	if err := os.MkdirAll(providerDir, 0700); err != nil {
		return fmt.Errorf("create provider cache: %w", err)
	}
	env["TF_PLUGIN_CACHE_DIR"] = providerDir
	return nil
}

func latestTerraformVersion(ctx context.Context, list func(context.Context) ([]src.Source, error)) (*version.Version, error) {
	sources, err := list(ctx)
	if err != nil {
		return nil, fmt.Errorf("resolve latest Terraform version: %w", err)
	}
	var latest *version.Version
	for _, source := range sources {
		release, ok := source.(*releases.ExactVersion)
		if !ok || release == nil || release.Version == nil {
			continue
		}
		v := release.Version
		if v.Prerelease() != "" || v.Metadata() != "" {
			continue
		}
		if latest == nil || v.GreaterThan(latest) {
			latest = v
		}
	}
	if latest == nil {
		return nil, errors.New("no stable Terraform release found")
	}
	return latest, nil
}

// cacheTerraform publishes a complete directory atomically, so readers never see
// partially downloaded executables or a binary without its checksum. Concurrent
// misses may download twice; the first complete installation wins.
func cacheTerraform(ctx context.Context, cacheDir string, v *version.Version, install func(context.Context, string) (string, error)) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	platformDir, err := filepath.Abs(filepath.Join(cacheDir, runtime.GOOS+"_"+runtime.GOARCH))
	if err != nil {
		return "", fmt.Errorf("resolve cache directory: %w", err)
	}
	entry := filepath.Join(platformDir, v.String())
	binaryName := "terraform-" + v.String()
	if runtime.GOOS == "windows" {
		binaryName += ".exe"
	}
	binaryPath := filepath.Join(entry, binaryName)
	if _, err := os.Lstat(entry); err == nil {
		return checkedCachedBinary(ctx, binaryPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("inspect Terraform cache: %w", err)
	}
	if err := os.MkdirAll(platformDir, 0700); err != nil {
		return "", fmt.Errorf("create Terraform cache: %w", err)
	}
	stage, err := os.MkdirTemp(platformDir, ".download-"+v.String()+"-*")
	if err != nil {
		return "", fmt.Errorf("create download directory: %w", err)
	}
	defer os.RemoveAll(stage)
	downloaded, err := install(ctx, stage)
	if err != nil {
		return "", err
	}
	stagedBinary := filepath.Join(stage, binaryName)
	if err := os.Rename(downloaded, stagedBinary); err != nil {
		return "", fmt.Errorf("name cached Terraform: %w", err)
	}
	sum, err := binaryChecksum(ctx, stagedBinary)
	if err != nil {
		return "", fmt.Errorf("checksum downloaded Terraform: %w", err)
	}
	if err := os.WriteFile(stagedBinary+".sha256", []byte(sum+"\n"), 0600); err != nil {
		return "", fmt.Errorf("write Terraform checksum: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := os.Rename(stage, entry); err != nil {
		// A different caller may have finished the same version first.
		if _, statErr := os.Lstat(entry); statErr != nil {
			return "", fmt.Errorf("publish cached Terraform: %w", err)
		}
	}
	return checkedCachedBinary(ctx, binaryPath)
}

func checkedCachedBinary(ctx context.Context, binaryPath string) (string, error) {
	data, err := os.ReadFile(binaryPath + ".sha256")
	if err != nil {
		return "", fmt.Errorf("read cached Terraform checksum: %w", err)
	}
	expected := strings.TrimSpace(string(data))
	decoded, err := hex.DecodeString(expected)
	if err != nil || len(decoded) != sha256.Size {
		return "", fmt.Errorf("invalid cached Terraform checksum: %s", binaryPath+".sha256")
	}
	actual, err := binaryChecksum(ctx, binaryPath)
	if err != nil {
		return "", fmt.Errorf("validate cached Terraform: %w", err)
	}
	if actual != strings.ToLower(expected) {
		return "", fmt.Errorf("cached Terraform checksum mismatch: %s", binaryPath)
	}
	return binaryPath, nil
}

func binaryChecksum(ctx context.Context, path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("Terraform binary must be a regular file")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0 {
		return "", errors.New("Terraform binary is not executable")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	hash := sha256.New()
	buf := make([]byte, 128*1024)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, err := f.Read(buf)
		if n > 0 {
			_, _ = hash.Write(buf[:n])
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
