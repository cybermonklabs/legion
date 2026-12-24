//go:build !enginefault

package enginefault

func Crash(string)           {}
func SkipReceiptEpoch() bool { return false }
