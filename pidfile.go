//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd

// Package pidfile управляет PID-файлами длительно работающих процессов
// (демонов).
//
// CreateOrUpdatePIDFile атомарно создаёт или обновляет PID-файл под
// эксклюзивной блокировкой flock, гарантируя, что два процесса не смогут
// одновременно претендовать на один и тот же файл. RemovePIDFile
// предназначен для использования в пути корректного завершения.
package pidfile

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"strconv"
	"strings"
	"syscall"
)

// CreateOrUpdatePIDFile гарантирует, что PID-файл существует по адресу
// opts.Path и содержит PID текущего процесса.
//
// Последовательность "проверить-и-обновить" атомарна относительно
// конкурирующих вызывающих сторон: файл открывается и блокируется
// эксклюзивным flock до любых операций чтения или записи. Если файл уже
// ссылается на активный процесс, возвращается ErrPIDExists, а файл
// остаётся нетронутым. Если процесс, на который ссылается файл, больше не
// запущен, файл перезаписывается.
//
// В случае успеха файл содержит текущий PID с завершающим переводом строки,
// после чего данные сбрасываются на стабильное хранилище через fsync.
func CreateOrUpdatePIDFile(opts Options) error {
	if opts.Path == "" {
		return ErrParams
	}

	mode := opts.Mode
	if mode == 0 {
		mode = DefaultPIDFileMode
	}

	// Замечание 1, 4: open без O_TRUNC, flock берётся ДО любого чтения или
	// усечения, что устраняет TOCTOU-гонку между проверкой активности и
	// перезаписью файла.
	pf, err := os.OpenFile(opts.Path, os.O_RDWR|os.O_CREATE, mode)
	if err != nil {
		return fmt.Errorf("error opening PID file: %w", err)
	}
	defer pf.Close()

	if err := flockExclusive(pf); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return ErrLockFailed
		}
		return fmt.Errorf("error locking PID file: %w", err)
	}
	// Замечание 19: явный unlock для согласованного поведения на BSD.
	defer releaseFlock(pf) //nolint:errcheck

	pid, err := readPIDFromFile(pf)
	if err != nil {
		return fmt.Errorf("error reading PID file: %w", err)
	}
	// Замечание 15: отрицательное значение в файле — это ошибка содержимого.
	if pid < 0 {
		return fmt.Errorf("invalid PID value in file: %d", pid)
	}
	if pid > 0 {
		active, err := isProcessActive(pid)
		if err != nil {
			return fmt.Errorf("error checking process activity: %w", err)
		}
		if active {
			return ErrPIDExists
		}
	}

	// Замечание 1: усечение и запись выполняются уже под блокировкой.
	if err := rewritePID(pf, os.Getpid()); err != nil {
		return err
	}

	// Замечание 9: опциональная смена владельца. Ошибки lookup/parse/chown
	// более не игнорируются — они возвращаются вызывающей стороне, чтобы
	// администратор узнал о неудаче запрошенной смены владельца.
	if opts.User != "" {
		if err := applyChown(pf, opts.User, opts.Group); err != nil {
			return err
		}
	}
	return nil
}

// rewritePID обрезает открытый файл и записывает новый PID с завершающим
// переводом строки, после чего вызывает fsync. Вызывающая сторона должна
// уже удерживать эксклюзивный flock.
func rewritePID(pf *os.File, pid int) error {
	if err := pf.Truncate(0); err != nil {
		return fmt.Errorf("error truncating PID file: %w", err)
	}
	if _, err := pf.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("error seeking PID file: %w", err)
	}
	// Замечание 18: добавляем перевод строки — этого ждут многие утилиты
	// (systemd, init-скрипты, cat).
	if _, err := fmt.Fprintf(pf, "%d\n", pid); err != nil {
		return fmt.Errorf("error writing pid to PID file: %w", err)
	}
	// Замечание 7: fsync гарантирует, что PID попадёт на диск до того, как
	// мы сообщим об успехе.
	if err := pf.Sync(); err != nil {
		return fmt.Errorf("error syncing PID file: %w", err)
	}
	return nil
}

// flockExclusive приобретает неблокирующий эксклюзивный flock на открытом
// файле.
func flockExclusive(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

// releaseFlock явно освобождает ранее захваченный flock. На Linux close(2)
// уже освобождает блокировку; явный unlock обеспечивает согласованное
// поведение на производных BSD.
func releaseFlock(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}

// applyChown преобразует имена пользователя и группы в uid/gid и применяет
// chown. Ошибки lookup и разбора возвращаются вызывающей стороне.
func applyChown(f *os.File, username, groupname string) error {
	u, err := user.Lookup(username)
	if err != nil {
		return fmt.Errorf("error looking up user %q: %w", username, err)
	}
	// Замечание 2: ошибки Atoi больше не игнорируются — иначе неудача
	// разбора привела бы к Chown(0, 0), сделав файл владельцем root.
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return fmt.Errorf("invalid uid %q for user %q: %w", u.Uid, username, err)
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return fmt.Errorf("invalid gid %q for user %q: %w", u.Gid, username, err)
	}
	if groupname != "" {
		g, err := user.LookupGroup(groupname)
		if err != nil {
			return fmt.Errorf("error looking up group %q: %w", groupname, err)
		}
		gid, err = strconv.Atoi(g.Gid)
		if err != nil {
			return fmt.Errorf("invalid gid %q for group %q: %w", g.Gid, groupname, err)
		}
	}
	if err := f.Chown(uid, gid); err != nil {
		return fmt.Errorf("error changing owner of PID file: %w", err)
	}
	return nil
}

// isProcessActive проверяет, запущен ли процесс с указанным PID.
func isProcessActive(pid int) (bool, error) {
	if pid <= 0 {
		return false, errors.New("invalid process ID")
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		// В Unix-системах os.FindProcess всегда завершается успешно.
		return false, nil
	}
	err = process.Signal(syscall.Signal(0))
	if err != nil {
		// Замечание 4: errors.Is устойчив к обёрнутым ошибкам.
		if errors.Is(err, syscall.ESRCH) || errors.Is(err, os.ErrProcessDone) {
			return false, nil
		}
		return false, fmt.Errorf("error signaling process: %w", err)
	}
	return true, nil
}

// readPIDFromFile считывает PID из начала открытого файла, допуская
// окружающие пробельные символы. Возвращает 0 для пустого файла.
func readPIDFromFile(f *os.File) (int, error) {
	data, err := io.ReadAll(f)
	if err != nil {
		return 0, fmt.Errorf("error reading PID file: %w", err)
	}
	// Замечание 18: TrimSpace tolerate trailing newline и ведущие пробелы.
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return 0, nil
	}
	pid, err := strconv.Atoi(trimmed)
	if err != nil {
		return 0, fmt.Errorf("error parsing PID value: %w", err)
	}
	return pid, nil
}
