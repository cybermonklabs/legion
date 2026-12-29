//go:build testhooks

package codegraphbases

var installBoundary func(staging, base string, renamed bool)

func reachInstallBoundary(staging, base string, renamed bool) {
	if installBoundary != nil {
		installBoundary(staging, base, renamed)
	}
}
