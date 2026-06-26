//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd

package pidfile

import (
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// staleFakePID — PID за пределами любого реального pid_max, гарантированно
// не существует. Замечание 17: вынесен в именованную константу вместо
// "магического числа".
const staleFakePID = 999999999

// helperProcessEnv — имя переменной окружения, по которой TestHelperProcess
// понимает, что его запустили как дочерний процесс-помощник.
const helperProcessEnv = "GO_PIDFILE_HELPER_PROCESS"

// writePIDFile helper создаёт файл по пути path с заданным содержимым.
func writePIDFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("writing file %q: %v", path, err)
	}
}

// currentUsername возвращает имя текущего пользователя или "root" как
// запасное значение.
func currentUsername(t *testing.T) string {
	t.Helper()
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "root"
}

// flockFile захватывает эксклюзивную неблокирующую блокировку файла тем
// же syscall-путём, что и продакшен-код, позволяя тестам детерминированно
// воспроизводить ветку EWOULDBLOCK.
func flockFile(t *testing.T, f *os.File) error {
	t.Helper()
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

// TestHelperProcess вызывается как подпроцесс через повторный запуск
// тестового бинарника. При установленной переменной окружения блокируется
// навсегда, пока не будет убит родительским тестом. Замечание 13: это
// избавляет тесты от внешней зависимости от бинарника `sleep`.
func TestHelperProcess(t *testing.T) {
	if os.Getenv(helperProcessEnv) != "1" {
		t.Skip("only runs as helper subprocess")
	}
	select {} // блокируется навсегда; родитель пришлёт SIGKILL
}

// startSleepingChild запускает дочерний процесс (через повторный запуск
// тестового бинарника), который блокируется до убийства. Возвращает PID и
// функцию очистки.
func startSleepingChild(t *testing.T) (int, func()) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), helperProcessEnv+"=1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting child process: %v", err)
	}
	return cmd.Process.Pid, func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
}

// startAndKillChild возвращает PID процесса, гарантированно завершённого к
// моменту возврата функции.
func startAndKillChild(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$")
	cmd.Env = append(os.Environ(), helperProcessEnv+"=1")
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting child process: %v", err)
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	return pid
}

// assertPIDFileContent проверяет, что файл path содержит ожидаемый PID
// (с допуском пробельных символов).
func assertPIDFileContent(t *testing.T, path, wantPID string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading pid file %q: %v", path, err)
	}
	if got := strings.TrimSpace(string(data)); got != wantPID {
		t.Errorf("pid file content = %q, want %q", got, wantPID)
	}
}

// TestCreateOrUpdatePIDFile_TableDriven покрывает ветки валидации
// параметров и работы с содержимым PID-файла в CreateOrUpdatePIDFile, не
// требующие запущенного дочернего процесса.
func TestCreateOrUpdatePIDFile_TableDriven(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	tests := []struct {
		name       string
		opts       Options
		setup      func(t *testing.T, path string)
		wantErrIs  error  // точное сопоставление через errors.Is
		wantErrSub string // подстрока в сообщении об ошибке
	}{
		{
			name:      "empty path returns ErrParams",
			opts:      Options{},
			wantErrIs: ErrParams,
		},
		{
			name: "missing pid file is created",
			setup: func(t *testing.T, path string) {
				// намеренно ничего не делаем — файл не должен существовать
			},
			opts: Options{Path: filepath.Join(dir, "missing.pid")},
		},
		{
			name: "corrupted pid file content yields parse error",
			setup: func(t *testing.T, path string) {
				writePIDFile(t, path, "not-a-number")
			},
			opts:       Options{Path: filepath.Join(dir, "corrupt.pid")},
			wantErrSub: "error reading PID file",
		},
		{
			name: "negative pid in file is rejected",
			setup: func(t *testing.T, path string) {
				writePIDFile(t, path, "-42")
			},
			opts:       Options{Path: filepath.Join(dir, "negative.pid")},
			wantErrSub: "invalid PID value in file",
		},
		{
			name: "unknown user yields lookup error",
			opts: Options{
				Path: filepath.Join(dir, "unknown_user.pid"),
				User: "definitely-not-a-real-user-xyz",
			},
			wantErrSub: "looking up user",
		},
		{
			name: "unknown group yields lookup error",
			opts: Options{
				Path:  filepath.Join(dir, "unknown_group.pid"),
				User:  currentUsername(t),
				Group: "definitely-not-a-real-group-xyz",
			},
			wantErrSub: "looking up group",
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.setup != nil {
				tc.setup(t, tc.opts.Path)
			}

			err := CreateOrUpdatePIDFile(tc.opts)

			switch {
			case tc.wantErrIs != nil:
				// Замечание 14: errors.Is устойчив к обёрткам.
				if !errors.Is(err, tc.wantErrIs) {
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
				assertPIDFileContent(t, tc.opts.Path, strconv.Itoa(os.Getpid()))
			}
		})
	}
}

// TestCreateOrUpdatePIDFile_ValidUserChowns проверяет опциональный путь
// chown с реальным существующим пользователем.
func TestCreateOrUpdatePIDFile_ValidUserChowns(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "chown.pid")

	if err := CreateOrUpdatePIDFile(Options{Path: path, User: currentUsername(t)}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	assertPIDFileContent(t, path, strconv.Itoa(os.Getpid()))
}

// TestCreateOrUpdatePIDFile_ValidUserAndGroup покрывает путь с тремя
// установленными полями Options, когда и user.Lookup, и user.LookupGroup
// успешны.
func TestCreateOrUpdatePIDFile_ValidUserAndGroup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "chown_group.pid")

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

	if err := CreateOrUpdatePIDFile(Options{
		Path:  path,
		User:  currentUsername(t),
		Group: groupName,
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	assertPIDFileContent(t, path, strconv.Itoa(os.Getpid()))
}

// TestCreateOrUpdatePIDFile_NonExistentDir проверяет ветку ошибки открытия
// (opts.Path указывает в несуществующий каталог).
func TestCreateOrUpdatePIDFile_NonExistentDir(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "no_such_dir", "fail.pid")
	err := CreateOrUpdatePIDFile(Options{Path: path})
	if err == nil {
		t.Fatal("expected error for non-existent directory, got nil")
	}
	if !strings.Contains(err.Error(), "error opening PID file") {
		t.Errorf("error = %q, want substring 'error opening PID file'", err.Error())
	}
}

// TestCreateOrUpdatePIDFile_LockHeld проверяет, что уже заблокированный
// PID-файл (LOCK_EX удерживается другим дескриптором в этом же процессе)
// даёт ErrLockFailed через ветку EWOULDBLOCK.
func TestCreateOrUpdatePIDFile_LockHeld(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "locked.pid")

	// Предзаполняем файл гарантированно мёртвым PID, чтобы readPIDFromFile
	// отработал и выполнение дошло до проверки блокировки.
	writePIDFile(t, path, strconv.Itoa(staleFakePID))

	holder, err := os.OpenFile(path, os.O_RDWR, 0644)
	if err != nil {
		t.Fatalf("opening holder: %v", err)
	}
	defer holder.Close()

	if err := flockFile(t, holder); err != nil {
		t.Fatalf("acquiring holder lock: %v", err)
	}

	err = CreateOrUpdatePIDFile(Options{Path: path})
	if !errors.Is(err, ErrLockFailed) {
		t.Errorf("error = %v, want ErrLockFailed", err)
	}
}

// TestCreateOrUpdatePIDFile_ActiveProcess проверяет, что когда PID,
// сохранённый в файле, принадлежит работающему процессу, функция
// возвращает ErrPIDExists. Это регрессионный тест для ранее
// инвертированного условия.
func TestCreateOrUpdatePIDFile_ActiveProcess(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "active.pid")

	pid, cleanup := startSleepingChild(t)
	defer cleanup()

	writePIDFile(t, path, strconv.Itoa(pid))

	err := CreateOrUpdatePIDFile(Options{Path: path})
	if !errors.Is(err, ErrPIDExists) {
		t.Errorf("error = %v, want ErrPIDExists", err)
	}

	// Файл должен остаться нетронутым (всё ещё содержит активный PID).
	assertPIDFileContent(t, path, strconv.Itoa(pid))
}

// TestCreateOrUpdatePIDFile_DeadProcessOverwrites проверяет, что когда PID
// в файле принадлежит уже завершившемуся процессу, файл перезаписывается
// PID текущего процесса.
func TestCreateOrUpdatePIDFile_DeadProcessOverwrites(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "dead.pid")

	deadPID := startAndKillChild(t)
	writePIDFile(t, path, strconv.Itoa(deadPID))

	if err := CreateOrUpdatePIDFile(Options{Path: path}); err != nil {
		t.Fatalf("expected success, got %v", err)
	}
	assertPIDFileContent(t, path, strconv.Itoa(os.Getpid()))
}

// TestCreateOrUpdatePIDFile_TruncatesStaleContent — регрессионный тест на
// корректное усечение: существующий файл с более длинным устаревшим PID не
// должен оставлять "хвостовые" байты после перезаписи более коротким
// текущим PID.
func TestCreateOrUpdatePIDFile_TruncatesStaleContent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "stale.pid")

	writePIDFile(t, path, strconv.Itoa(staleFakePID))

	if err := CreateOrUpdatePIDFile(Options{Path: path}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	currentPID := strconv.Itoa(os.Getpid())
	assertPIDFileContent(t, path, currentPID)

	// Размер должен точно соответствовать (PID + перевод строки).
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading pid file: %v", err)
	}
	if want := len(currentPID) + 1; len(data) != want {
		t.Errorf("pid file size = %d bytes, want %d (trailing stale content not truncated)",
			len(data), want)
	}
}

// TestRemovePIDFile покрывает RemovePIDFile: успешное удаление и
// идемпотентность при отсутствии файла.
func TestRemovePIDFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "removable.pid")

	writePIDFile(t, path, strconv.Itoa(os.Getpid()))

	if err := RemovePIDFile(path); err != nil {
		t.Fatalf("first remove: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file still exists after remove: %v", err)
	}

	// Повторное удаление несуществующего файла не должно давать ошибку.
	if err := RemovePIDFile(path); err != nil {
		t.Errorf("idempotent remove of missing file: %v", err)
	}
}

// TestReadPIDFromFile — табличный тест для внутреннего помощника
// readPIDFromFile.
func TestReadPIDFromFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	validPath := filepath.Join(dir, "valid.pid")
	writePIDFile(t, validPath, "12345\n")

	garbagePath := filepath.Join(dir, "garbage.pid")
	writePIDFile(t, garbagePath, "garbage")

	emptyPath := filepath.Join(dir, "empty.pid")
	writePIDFile(t, emptyPath, "")

	tests := []struct {
		name    string
		path    string
		wantPID int
		wantErr bool
		errSub  string
	}{
		{
			name:    "empty file returns zero and nil",
			path:    emptyPath,
			wantPID: 0,
			wantErr: false,
		},
		{
			name:    "valid pid with newline",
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
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, err := os.Open(tc.path)
			if err != nil {
				t.Fatalf("opening %q: %v", tc.path, err)
			}
			defer f.Close()

			pid, err := readPIDFromFile(f)
			if (err != nil) != tc.wantErr {
				t.Errorf("readPIDFromFile() error = %v, wantErr = %v", err, tc.wantErr)
			}
			if tc.wantErr && tc.errSub != "" && !strings.Contains(err.Error(), tc.errSub) {
				t.Errorf("error = %q, want substring %q", err.Error(), tc.errSub)
			}
			if pid != tc.wantPID {
				t.Errorf("readPIDFromFile() pid = %d, want %d", pid, tc.wantPID)
			}
		})
	}
}

// TestIsProcessActive покрывает помощника isProcessActive.
func TestIsProcessActive(t *testing.T) {
	t.Parallel()
	t.Run("current process is active", func(t *testing.T) {
		t.Parallel()
		active, err := isProcessActive(os.Getpid())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !active {
			t.Error("expected current process to be reported active")
		}
	})

	t.Run("zero pid is invalid", func(t *testing.T) {
		t.Parallel()
		_, err := isProcessActive(0)
		if err == nil {
			t.Error("expected error for pid=0")
		}
	})

	t.Run("negative pid is invalid", func(t *testing.T) {
		t.Parallel()
		_, err := isProcessActive(-1)
		if err == nil {
			t.Error("expected error for pid=-1")
		}
	})

	t.Run("dead process is not active", func(t *testing.T) {
		t.Parallel()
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
