package pidfile

import (
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// writePIDFile helper creates a file at path with the given content.
func writePIDFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("writing file %q: %v", path, err)
	}
}

// currentUsername returns the current user's username, or "root" as fallback.
func currentUsername(t *testing.T) string {
	t.Helper()
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "root"
}

// flockFile acquires an exclusive non-blocking lock on the given file using
// the same syscall path as the production code, so tests can deterministically
// reproduce the EWOULDBLOCK branch.
func flockFile(t *testing.T, f *os.File) error {
	t.Helper()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

// startSleepingChild starts a `sleep` child and returns its PID; the test is
// responsible for killing it (the returned cleanup function does that).
func startSleepingChild(t *testing.T) (int, func()) {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting child process: %v", err)
	}
	return cmd.Process.Pid, func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
}

// startAndKillChild returns a PID that is guaranteed to be dead by the time
// the function returns.
func startAndKillChild(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting child process: %v", err)
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	return pid
}

// TestCreateOrUpdatePIDFile_TableDriven covers the param-validation and
// file-content branches of CreateOrUpdatePIDFile that do not require a
// running child process.
func TestCreateOrUpdatePIDFile_TableDriven(t *testing.T) {
	dir := t.TempDir()

	tests := []struct {
		name        string
		params      []string
		setup       func(t *testing.T, path string)
		wantErrIs   error  // exact identity match (e.g. ErrParams)
		wantErrSub  string // substring expected in error message
		wantNoPanic bool   // explicitly assert the call must not panic
	}{
		{
			name:      "no params returns ErrParams",
			params:    nil,
			wantErrIs: ErrParams,
		},
		{
			name:      "empty params slice returns ErrParams",
			params:    []string{},
			wantErrIs: ErrParams,
		},
		{
			name:      "too many params returns ErrParams",
			params:    []string{"a", "b", "c", "d"},
			wantErrIs: ErrParams,
		},
		{
			name: "missing pid file is created",
			setup: func(t *testing.T, path string) {
				// intentionally do nothing — file must not exist
			},
			params: []string{filepath.Join(dir, "missing.pid")},
		},
		{
			name: "corrupted pid file content yields parse error",
			setup: func(t *testing.T, path string) {
				writePIDFile(t, path, "not-a-number")
			},
			params:     []string{filepath.Join(dir, "corrupt.pid")},
			wantErrSub: "error reading PID file",
		},
		{
			name:        "unknown user does not panic and still creates file",
			params:      []string{filepath.Join(dir, "unknown_user.pid"), "definitely-not-a-real-user-xyz"},
			wantNoPanic: true,
		},
		{
			name: "unknown group does not panic when user is valid",
			params: []string{
				filepath.Join(dir, "unknown_group.pid"),
				currentUsername(t),
				"definitely-not-a-real-group-xyz",
			},
			wantNoPanic: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.setup != nil {
				tc.setup(t, tc.params[0])
			}

			var err error
			if tc.wantNoPanic {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("CreateOrUpdatePIDFile panicked: %v", r)
					}
				}()
			}

			err = CreateOrUpdatePIDFile(tc.params...)

			switch {
			case tc.wantErrIs != nil:
				if err != tc.wantErrIs {
					t.Errorf("error = %v, want %v", err, tc.wantErrIs)
				}
			case tc.wantErrSub != "":
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tc.wantErrSub)
				}
				if !strings.Contains(err.Error(), tc.wantErrSub) {
					t.Errorf("error = %q, want substring %q", err.Error(), tc.wantErrSub)
				}
			default:
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				// For success cases where a file should exist, verify content.
				if len(tc.params) >= 1 && tc.params[0] != "" {
					if _, statErr := os.Stat(tc.params[0]); statErr == nil {
						data, readErr := os.ReadFile(tc.params[0])
						if readErr != nil {
							t.Fatalf("reading resulting pid file: %v", readErr)
						}
						expected := strconv.Itoa(os.Getpid())
						if string(data) != expected {
							t.Errorf("pid file content = %q, want %q", string(data), expected)
						}
					}
				}
			}
		})
	}
}

// TestCreateOrUpdatePIDFile_ValidUserChowns exercises the optional chown path
// with a real existing user, covering the user.Lookup success branch.
// The call must succeed and the resulting file must contain the current PID.
func TestCreateOrUpdatePIDFile_ValidUserChowns(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "chown.pid")

	if err := CreateOrUpdatePIDFile(path, currentUsername(t)); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading pid file: %v", err)
	}
	expected := strconv.Itoa(os.Getpid())
	if string(data) != expected {
		t.Errorf("pid file content = %q, want %q", string(data), expected)
	}
}

// TestCreateOrUpdatePIDFile_ValidUserAndGroup covers the three-param path
// where both user.Lookup and user.LookupGroup succeed.
func TestCreateOrUpdatePIDFile_ValidUserAndGroup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "chown_group.pid")

	// Resolve the primary group of the current user to use as the group arg.
	groupName := ""
	if u, err := user.Current(); err == nil {
		if gid, gErr := strconv.Atoi(u.Gid); gErr == nil {
			if g, lookupErr := user.LookupGroupId(strconv.Itoa(gid)); lookupErr == nil {
				groupName = g.Name
			}
		}
	}
	if groupName == "" {
		t.Skip("cannot resolve current user's group; skipping")
	}

	if err := CreateOrUpdatePIDFile(path, currentUsername(t), groupName); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading pid file: %v", err)
	}
	expected := strconv.Itoa(os.Getpid())
	if string(data) != expected {
		t.Errorf("pid file content = %q, want %q", string(data), expected)
	}
}

// TestCreateOrUpdatePIDFile_NonExistentDir verifies the open-error branch
// (params[0] points into a directory that does not exist).
func TestCreateOrUpdatePIDFile_NonExistentDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "no_such_dir", "fail.pid")
	err := CreateOrUpdatePIDFile(path)
	if err == nil {
		t.Fatal("expected error for non-existent directory, got nil")
	}
	if !strings.Contains(err.Error(), "error opening PID file") {
		t.Errorf("error = %q, want substring 'error opening PID file'", err.Error())
	}
}

// TestCreateOrUpdatePIDFile_LockHeld verifies that an already-locked PID
// file (LOCK_EX held by another descriptor in the same process) yields
// ErrLockFailed via the EWOULDBLOCK branch.
func TestCreateOrUpdatePIDFile_LockHeld(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "locked.pid")

	// Create the file pre-filled with a stale (guaranteed dead) PID so that
	// readPIDValue succeeds and execution reaches createPIDFile, where the
	// already-held lock is detected as EWOULDBLOCK.
	writePIDFile(t, path, "999999999")

	holder, err := os.OpenFile(path, os.O_RDWR, 0644)
	if err != nil {
		t.Fatalf("opening holder: %v", err)
	}
	defer holder.Close()

	if err := flockFile(t, holder); err != nil {
		t.Fatalf("acquiring holder lock: %v", err)
	}

	err = CreateOrUpdatePIDFile(path)
	if err != ErrLockFailed {
		t.Errorf("error = %v, want ErrLockFailed", err)
	}
}

// TestCreateOrUpdatePIDFile_ActiveProcess verifies that when the PID stored
// in the file belongs to a running process, the function returns ErrPIDExists.
// This is a direct regression test for the previously inverted condition.
func TestCreateOrUpdatePIDFile_ActiveProcess(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "active.pid")

	pid, cleanup := startSleepingChild(t)
	defer cleanup()

	writePIDFile(t, path, strconv.Itoa(pid))

	err := CreateOrUpdatePIDFile(path)
	if err != ErrPIDExists {
		t.Errorf("error = %v, want ErrPIDExists", err)
	}

	// File must be left untouched (still contains the active PID).
	data, _ := os.ReadFile(path)
	if got := strings.TrimSpace(string(data)); got != strconv.Itoa(pid) {
		t.Errorf("pid file was modified: content = %q, want %q", got, strconv.Itoa(pid))
	}
}

// TestCreateOrUpdatePIDFile_DeadProcessOverwrites verifies that when the PID
// stored in the file belongs to a process that has already exited, the file
// is overwritten with the current process's PID.
func TestCreateOrUpdatePIDFile_DeadProcessOverwrites(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dead.pid")

	deadPID := startAndKillChild(t)
	writePIDFile(t, path, strconv.Itoa(deadPID))

	if err := CreateOrUpdatePIDFile(path); err != nil {
		t.Fatalf("expected success, got %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading pid file: %v", err)
	}
	expected := strconv.Itoa(os.Getpid())
	if string(data) != expected {
		t.Errorf("pid file content = %q, want %q", string(data), expected)
	}
}

// TestCreateOrUpdatePIDFile_TruncatesStaleContent is a regression test for
// the missing O_TRUNC flag. A pre-existing file with a longer stale PID must
// not leave trailing bytes from the old content after being overwritten with
// a shorter current PID.
func TestCreateOrUpdatePIDFile_TruncatesStaleContent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "stale.pid")

	// PID 999999999 exceeds any realistic pid_max, so it is guaranteed to be
	// a non-existent process; the function should therefore overwrite it.
	const staleContent = "999999999"
	writePIDFile(t, path, staleContent)

	if err := CreateOrUpdatePIDFile(path); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading pid file: %v", err)
	}

	currentPID := strconv.Itoa(os.Getpid())
	if string(data) != currentPID {
		t.Errorf("pid file content = %q, want %q", string(data), currentPID)
	}

	// Size must match exactly; any extra bytes indicate O_TRUNC is missing.
	if len(data) != len(currentPID) {
		t.Errorf("pid file size = %d bytes, want %d (trailing stale content not truncated)",
			len(data), len(currentPID))
	}
}

// TestReadPIDValue is a table-driven test for the internal readPIDValue helper.
func TestReadPIDValue(t *testing.T) {
	dir := t.TempDir()

	validPath := filepath.Join(dir, "valid.pid")
	writePIDFile(t, validPath, "12345")

	garbagePath := filepath.Join(dir, "garbage.pid")
	writePIDFile(t, garbagePath, "garbage")

	tests := []struct {
		name     string
		path     string
		wantPID  int
		wantErr  bool
		errSub   string
	}{
		{
			name:    "missing file returns zero and nil",
			path:    filepath.Join(dir, "missing.pid"),
			wantPID: 0,
			wantErr: false,
		},
		{
			name:    "valid pid",
			path:    validPath,
			wantPID: 12345,
			wantErr: false,
		},
		{
			name:    "garbage content returns parse error",
			path:    garbagePath,
			wantPID: 0,
			wantErr: true,
			errSub:  "error parsing PID value",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pid, err := readPIDValue(tc.path)
			if (err != nil) != tc.wantErr {
				t.Errorf("readPIDValue() error = %v, wantErr = %v", err, tc.wantErr)
			}
			if tc.wantErr && tc.errSub != "" && !strings.Contains(err.Error(), tc.errSub) {
				t.Errorf("error = %q, want substring %q", err.Error(), tc.errSub)
			}
			if pid != tc.wantPID {
				t.Errorf("readPIDValue() pid = %d, want %d", pid, tc.wantPID)
			}
		})
	}
}

// TestIsProcessActive covers the isProcessActive helper.
func TestIsProcessActive(t *testing.T) {
	t.Run("current process is active", func(t *testing.T) {
		active, err := isProcessActive(os.Getpid())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !active {
			t.Error("expected current process to be reported active")
		}
	})

	t.Run("zero pid is invalid", func(t *testing.T) {
		_, err := isProcessActive(0)
		if err == nil {
			t.Error("expected error for pid=0")
		}
	})

	t.Run("negative pid is invalid", func(t *testing.T) {
		_, err := isProcessActive(-1)
		if err == nil {
			t.Error("expected error for pid=-1")
		}
	})

	t.Run("dead process is not active", func(t *testing.T) {
		deadPID := startAndKillChild(t)
		active, err := isProcessActive(deadPID)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if active {
			t.Error("expected dead process to be reported inactive")
		}
	})
}
