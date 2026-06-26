//go:build !linux && !darwin && !dragonfly && !freebsd && !netbsd && !openbsd

package pidfile

// CreateOrUpdatePIDFile не реализован на платформах без flock(2)
// (например, Windows). Файл не создаётся.
func CreateOrUpdatePIDFile(opts Options) error {
	return ErrUnsupportedPlatform
}
