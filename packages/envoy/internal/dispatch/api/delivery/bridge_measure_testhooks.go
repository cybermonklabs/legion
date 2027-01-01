//go:build testhooks

package delivery

import "time"

func CheckStatesSettledLongestForTest(v *checkStatesSettled) time.Duration { return v.longest }
