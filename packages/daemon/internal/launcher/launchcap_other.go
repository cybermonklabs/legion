//go:build !linux

package launcher

import "os"

// detectLaunchReporter selects the legacy launch on systems without the launch reporting transport.
func detectLaunchReporter(_ string) (bool, error) { return false, nil }

// verifyLaunchReporter reports no capability on systems without the launch reporting transport.
func verifyLaunchReporter(_ *os.File, _ uint32, _ string) (bool, error) { return false, nil }
