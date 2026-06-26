package pidfile

import (
	"errors"
	"fmt"
	"os"
)

// Ошибки, возвращаемые пакетом. Для сопоставления используйте errors.Is.
var (
	// ErrPIDExists возвращается, когда PID-файл уже содержит PID активного
	// процесса, отличного от текущего.
	ErrPIDExists = errors.New("PID file already exists with an active process")
	// ErrLockFailed возвращается, когда не удаётся захватить эксклюзивную
	// блокировку PID-файла (файл удерживается другим процессом).
	ErrLockFailed = errors.New("failed to acquire a lock on the PID file")
	// ErrParams возвращается при некорректных параметрах вызова.
	ErrParams = errors.New("invalid params")
	// ErrUnsupportedPlatform возвращается на платформах без flock(2)
	// (например, Windows).
	ErrUnsupportedPlatform = errors.New("pidfile: unsupported platform")
)

// DefaultPIDFileMode — права по умолчанию для создаваемого PID-файла:
// владелец читает и пишет, группа только читает.
const DefaultPIDFileMode os.FileMode = 0640

// Options управляет созданием PID-файла.
type Options struct {
	// Path — расположение PID-файла. Обязательный параметр.
	Path string

	// User, если задан, запрашивает смену владельца файла на этого
	// пользователя. Имеет смысл только для процессов с соответствующими
	// привилегиями (как правило, root).
	User string

	// Group, если задан совместно с User, запрашивает смену группы файла.
	// Если пусто, используется первичная группа пользователя User.
	Group string

	// Mode, если не ноль, переопределяет DefaultPIDFileMode для вновь
	// создаваемых файлов.
	Mode os.FileMode
}

// RemovePIDFile удаляет PID-файл по указанному пути. Отсутствие файла не
// считается ошибкой. Предназначен для вызова из обработчика корректного
// завершения процесса.
func RemovePIDFile(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("error removing PID file: %w", err)
	}
	return nil
}
