//go:build linux || darwin || dragonfly || freebsd || netbsd || openbsd

package pidfile_test

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/Kiba70/pidfile"
)

// ExampleCreateOrUpdatePIDFile демонстрирует типичный сценарий: создание
// PID-файла с проверкой на уже запущенный экземпляр и удаление файла при
// завершении.
func ExampleCreateOrUpdatePIDFile() {
	// В реальном приложении это был бы путь вроде /var/run/myapp.pid.
	path := filepath.Join(os.TempDir(), "myapp-example.pid")

	if err := pidfile.CreateOrUpdatePIDFile(pidfile.Options{Path: path}); err != nil {
		if errors.Is(err, pidfile.ErrPIDExists) {
			log.Fatalf("another instance is already running: %v", err)
		}
		log.Fatalf("creating pid file: %v", err)
	}
	defer pidfile.RemovePIDFile(path)

	fmt.Println("started")
	// Output: started
}
