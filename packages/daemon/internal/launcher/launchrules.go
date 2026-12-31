package launcher

import "github.com/sjawhar/legion/daemon/internal/shimwire"

// CheckLaunchRules is the stub the failing tests compile against; it refuses nothing.
func CheckLaunchRules(command shimwire.LauncherStart, privateDir string) error {
	_, _ = command, privateDir
	return nil
}
