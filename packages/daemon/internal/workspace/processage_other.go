//go:build !linux

package workspace

import "time"

func processAge(int) (time.Duration, bool) { return 0, false }
