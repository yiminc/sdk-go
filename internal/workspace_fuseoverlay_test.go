package internal

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// skipWithoutFUSE skips the test if FUSE is not available on this system.
func skipWithoutFUSE(t *testing.T) {
	t.Helper()
	switch runtime.GOOS {
	case "linux":
		if _, err := os.Stat("/dev/fuse"); err != nil {
			t.Skip("FUSE not available: /dev/fuse not found")
		}
	case "darwin":
		// macFUSE installs kext or uses the system extension.
		if _, err := exec.LookPath("mount_macfuse"); err != nil {
			// Also check for older OSXFUSE.
			if _, err := exec.LookPath("mount_osxfusefs"); err != nil {
				// Try loading the kext to detect macfuse.
				if _, err := os.Stat("/Library/Filesystems/macfuse.fs"); err != nil {
					t.Skip("macFUSE not available")
				}
			}
		}
	default:
		t.Skipf("FUSE not supported on %s", runtime.GOOS)
	}
}

func TestFuseOverlayFS_CreateAndMountPath(t *testing.T) {
	skipWithoutFUSE(t)
	base := t.TempDir()
	fs := NewFuseOverlayFS(base)
	t.Cleanup(func() { fs.Destroy("ws-1") })

	path, err := fs.Create("ws-1")
	require.NoError(t, err)
	assert.DirExists(t, path)
	assert.Equal(t, path, fs.MountPath("ws-1"))
}

func TestFuseOverlayFS_WriteAndReadThroughMount(t *testing.T) {
	skipWithoutFUSE(t)
	base := t.TempDir()
	fs := NewFuseOverlayFS(base)
	t.Cleanup(func() { fs.Destroy("ws-1") })

	path, err := fs.Create("ws-1")
	require.NoError(t, err)

	// Write through FUSE mount.
	require.NoError(t, os.WriteFile(filepath.Join(path, "hello.txt"), []byte("hello"), 0o644))

	// Read through FUSE mount.
	data, err := os.ReadFile(filepath.Join(path, "hello.txt"))
	require.NoError(t, err)
	assert.Equal(t, "hello", string(data))
}

func TestFuseOverlayFS_SnapshotAndRollback(t *testing.T) {
	skipWithoutFUSE(t)
	base := t.TempDir()
	fs := NewFuseOverlayFS(base)
	t.Cleanup(func() { fs.Destroy("ws-1") })

	path, err := fs.Create("ws-1")
	require.NoError(t, err)

	// Write a file.
	require.NoError(t, os.WriteFile(filepath.Join(path, "hello.txt"), []byte("hello"), 0o644))

	// Snapshot.
	require.NoError(t, fs.Snapshot("ws-1", "snap1"))

	// Modify file through the remounted overlay.
	require.NoError(t, os.WriteFile(filepath.Join(path, "hello.txt"), []byte("modified"), 0o644))

	// Verify modification.
	data, err := os.ReadFile(filepath.Join(path, "hello.txt"))
	require.NoError(t, err)
	assert.Equal(t, "modified", string(data))

	// Rollback.
	require.NoError(t, fs.Rollback("ws-1", "snap1"))

	// Verify original content restored (lower has the merged state).
	data, err = os.ReadFile(filepath.Join(path, "hello.txt"))
	require.NoError(t, err)
	assert.Equal(t, "hello", string(data))
}

func TestFuseOverlayFS_FullDiffAndApply(t *testing.T) {
	skipWithoutFUSE(t)
	base := t.TempDir()
	fs := NewFuseOverlayFS(base)
	t.Cleanup(func() {
		fs.Destroy("ws-1")
		fs.Destroy("ws-2")
	})

	path, err := fs.Create("ws-1")
	require.NoError(t, err)

	// Snapshot empty state as v0.
	require.NoError(t, fs.Snapshot("ws-1", "v0"))

	// Write files.
	require.NoError(t, os.WriteFile(filepath.Join(path, "file1.txt"), []byte("content1"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(path, "subdir"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(path, "subdir", "file2.txt"), []byte("content2"), 0o644))

	// Snapshot v1.
	require.NoError(t, fs.Snapshot("ws-1", "v1"))

	// Generate full diff.
	diffReader, diffSize, err := fs.FullDiff("ws-1", "v1")
	require.NoError(t, err)
	assert.Greater(t, diffSize, int64(0))

	// Apply to fresh workspace.
	_, err = fs.Create("ws-2")
	require.NoError(t, err)
	require.NoError(t, fs.ApplyDiff("ws-2", diffReader))

	// Verify applied state through FUSE mount.
	ws2Path := fs.MountPath("ws-2")
	data, err := os.ReadFile(filepath.Join(ws2Path, "file1.txt"))
	require.NoError(t, err)
	assert.Equal(t, "content1", string(data))

	data, err = os.ReadFile(filepath.Join(ws2Path, "subdir", "file2.txt"))
	require.NoError(t, err)
	assert.Equal(t, "content2", string(data))
}

func TestFuseOverlayFS_IncrementalDiffAndApply(t *testing.T) {
	skipWithoutFUSE(t)
	base := t.TempDir()
	fs := NewFuseOverlayFS(base)
	t.Cleanup(func() {
		fs.Destroy("ws-1")
		fs.Destroy("ws-2")
	})

	path, err := fs.Create("ws-1")
	require.NoError(t, err)

	// Create initial state.
	require.NoError(t, os.WriteFile(filepath.Join(path, "file1.txt"), []byte("original"), 0o644))
	require.NoError(t, fs.Snapshot("ws-1", "v0"))

	// Make changes.
	require.NoError(t, os.WriteFile(filepath.Join(path, "file1.txt"), []byte("changed"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(path, "file2.txt"), []byte("new file"), 0o644))
	require.NoError(t, fs.Snapshot("ws-1", "v1"))

	// Generate incremental diff.
	diffReader, diffSize, err := fs.IncrementalDiff("ws-1", "v0", "v1")
	require.NoError(t, err)
	assert.Greater(t, diffSize, int64(0))

	// Apply diff to a workspace that has the v0 state.
	_, err = fs.Create("ws-2")
	require.NoError(t, err)
	// Write original file1.txt to lower (simulating reconstruction from v0 diff).
	require.NoError(t, os.WriteFile(filepath.Join(fs.lowerDir("ws-2"), "file1.txt"), []byte("original"), 0o644))

	require.NoError(t, fs.ApplyDiff("ws-2", diffReader))

	// Verify applied state.
	ws2Path := fs.MountPath("ws-2")
	data, err := os.ReadFile(filepath.Join(ws2Path, "file1.txt"))
	require.NoError(t, err)
	assert.Equal(t, "changed", string(data))

	data, err = os.ReadFile(filepath.Join(ws2Path, "file2.txt"))
	require.NoError(t, err)
	assert.Equal(t, "new file", string(data))
}

func TestFuseOverlayFS_FileDeletion(t *testing.T) {
	skipWithoutFUSE(t)
	base := t.TempDir()
	fs := NewFuseOverlayFS(base)
	t.Cleanup(func() {
		fs.Destroy("ws-1")
		fs.Destroy("ws-2")
	})

	path, err := fs.Create("ws-1")
	require.NoError(t, err)

	// Create files.
	require.NoError(t, os.WriteFile(filepath.Join(path, "keep.txt"), []byte("keep"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(path, "delete.txt"), []byte("delete"), 0o644))
	require.NoError(t, fs.Snapshot("ws-1", "v0"))

	// Delete one file.
	require.NoError(t, os.Remove(filepath.Join(path, "delete.txt")))
	require.NoError(t, fs.Snapshot("ws-1", "v1"))

	// The snapshot layer should have a whiteout for the deleted file.
	snapDir := fs.snapshotDir("ws-1", "v1")
	_, err = os.Stat(filepath.Join(snapDir, ".wh.delete.txt"))
	assert.NoError(t, err, "whiteout file should exist in snapshot")

	// Generate incremental diff.
	diffReader, _, err := fs.IncrementalDiff("ws-1", "v0", "v1")
	require.NoError(t, err)

	// Apply to workspace with both files.
	_, err = fs.Create("ws-2")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(fs.lowerDir("ws-2"), "keep.txt"), []byte("keep"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(fs.lowerDir("ws-2"), "delete.txt"), []byte("delete"), 0o644))
	require.NoError(t, fs.ApplyDiff("ws-2", diffReader))

	// Verify: keep.txt still exists, delete.txt is gone.
	ws2Path := fs.MountPath("ws-2")
	data, err := os.ReadFile(filepath.Join(ws2Path, "keep.txt"))
	require.NoError(t, err)
	assert.Equal(t, "keep", string(data))

	_, err = os.ReadFile(filepath.Join(ws2Path, "delete.txt"))
	assert.True(t, os.IsNotExist(err), "deleted file should not exist after applying diff")
}

func TestFuseOverlayFS_Subdirectories(t *testing.T) {
	skipWithoutFUSE(t)
	base := t.TempDir()
	fs := NewFuseOverlayFS(base)
	t.Cleanup(func() { fs.Destroy("ws-1") })

	path, err := fs.Create("ws-1")
	require.NoError(t, err)

	// Create nested structure through FUSE.
	require.NoError(t, os.MkdirAll(filepath.Join(path, "src", "pkg"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(path, "src", "main.go"), []byte("package main"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(path, "src", "pkg", "lib.go"), []byte("package pkg"), 0o644))

	// Snapshot.
	require.NoError(t, fs.Snapshot("ws-1", "v0"))

	// Verify files are accessible after snapshot + remount.
	data, err := os.ReadFile(filepath.Join(path, "src", "main.go"))
	require.NoError(t, err)
	assert.Equal(t, "package main", string(data))

	data, err = os.ReadFile(filepath.Join(path, "src", "pkg", "lib.go"))
	require.NoError(t, err)
	assert.Equal(t, "package pkg", string(data))
}

func TestFuseOverlayFS_Destroy(t *testing.T) {
	skipWithoutFUSE(t)
	base := t.TempDir()
	fs := NewFuseOverlayFS(base)

	_, err := fs.Create("ws-1")
	require.NoError(t, err)
	require.NoError(t, fs.Snapshot("ws-1", "snap"))

	require.NoError(t, fs.Destroy("ws-1"))
	assert.NoDirExists(t, fs.MountPath("ws-1"))
	assert.NoDirExists(t, fs.lowerDir("ws-1"))
	assert.NoDirExists(t, fs.upperDir("ws-1"))
}

func TestFuseOverlayFS_LowerVisibleThroughMount(t *testing.T) {
	skipWithoutFUSE(t)
	base := t.TempDir()
	fs := NewFuseOverlayFS(base)
	t.Cleanup(func() { fs.Destroy("ws-1") })

	// Pre-populate lower before mounting.
	lowerDir := filepath.Join(base, "lower", "ws-1")
	require.NoError(t, os.MkdirAll(lowerDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(lowerDir, "from-lower.txt"), []byte("lower content"), 0o644))

	// Create workspace (mounts overlay).
	_, err := fs.Create("ws-1")
	require.NoError(t, err)

	// File from lower should be visible through FUSE mount.
	data, err := os.ReadFile(filepath.Join(fs.MountPath("ws-1"), "from-lower.txt"))
	require.NoError(t, err)
	assert.Equal(t, "lower content", string(data))
}
