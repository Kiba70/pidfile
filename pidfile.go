package pidfile

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"strconv"
	"syscall"
)

var (
	ErrPIDExists  = errors.New("PID file already exists with an active process")
	ErrLockFailed = errors.New("failed to acquire a lock on the PID file")
	ErrParams     = errors.New("invalid params")
)

// CreateOrUpdatePIDFile ensures that a PID file exists and contains the current process's PID.
// It attempts to create the PID file if it does not exist, and update it if the process is not active.
// Параметры: PID file, UserName, GroupName
func CreateOrUpdatePIDFile(params ...string) error {
	if len(params) == 0 || len(params) > 3 {
		return ErrParams
	}
	pid, err := readPIDValue(params[0])
	if err != nil {
		return fmt.Errorf("error reading PID file: %w", err)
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
	return createPIDFile(params)
}

// createPIDFile creates or updates the PID file with the current process's PID.
func createPIDFile(params []string) error {
	pf, err := os.OpenFile(params[0], os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return fmt.Errorf("error opening PID file: %w", err)
	}
	defer pf.Close()

	if err := syscall.Flock(int(pf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if err == syscall.EWOULDBLOCK {
			return ErrLockFailed
		}
		return fmt.Errorf("error locking PID file: %w", err)
	}

	pid := os.Getpid()
	if _, err := pf.Write([]byte(strconv.Itoa(pid))); err != nil {
		return fmt.Errorf("error writing pid to PID file: %w", err)
	}

	if len(params) == 1 {
		return nil
	}

	// Не проверяем ошибки т.к. невозможность сменить пользователя и группу не является ошибкой создания PID файла
	// В данной точке корректный PID файл создан успешно
	// выполняется опциональная часть по смене пользователя/группы (актуально только для root)
	uidS, err := user.Lookup(params[1])
	if err != nil {
		return nil
	}
	uid, _ := strconv.Atoi(uidS.Uid)
	gid, _ := strconv.Atoi(uidS.Gid)

	if len(params) == 3 {
		gidS, err := user.LookupGroup(params[2])
		if err != nil {
			return nil
		}
		gid, _ = strconv.Atoi(gidS.Gid)
	}

	_ = pf.Chown(uid, gid)

	return nil
}

// isProcessActive checks whether the process with the provided PID is running.
func isProcessActive(pid int) (bool, error) {
	if pid <= 0 {
		return false, errors.New("invalid process ID")
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		// On Unix systems, os.FindProcess always succeeds and returns a process with the given pid, irrespective of whether the process exists.
		return false, nil
	}

	err = process.Signal(syscall.Signal(0))
	if err != nil {
		if err == syscall.ESRCH || errors.Is(err, os.ErrProcessDone) {
			// The process does not exist
			return false, nil
		}
		// Some other unexpected error
		return false, fmt.Errorf("error signaling process: %w", err)
	}

	// The process exists and is active
	return true, nil
}

// readPIDValue reads the PID value from the specified PID file.
func readPIDValue(filename string) (int, error) {
	value, err := os.ReadFile(filename)
	if err != nil {
		if !os.IsNotExist(err) {
			return 0, fmt.Errorf("error reading PID file: %w", err)
		}
		return 0, nil // PID file does not exist
	}
	pid, err := strconv.Atoi(string(value))
	if err != nil {
		return 0, fmt.Errorf("error parsing PID value: %w", err)
	}
	return pid, nil
}
