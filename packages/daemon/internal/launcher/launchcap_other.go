//go:build !linux

package launcher

func detectLaunchReporter(_ string) (bool, error) { return false, nil }
