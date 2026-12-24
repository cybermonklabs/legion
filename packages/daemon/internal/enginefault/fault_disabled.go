//go:build !enginefault

package enginefault

func Crash(string)           {}
func HoldAnswer(string) bool { return false }
func SkipReceiptEpoch() bool { return false }
func ParkOldCursor() bool    { return false }
