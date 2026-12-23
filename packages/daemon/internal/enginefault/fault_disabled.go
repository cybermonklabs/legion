//go:build !enginefault

package enginefault

func Crash(string)                 {}
func SkipReleaseDrain() bool       { return false }
func RefuseLostRoleAtApply() bool  { return false }
func HoldAnswer(string) bool       { return false }
func SkipSnapshotAfterGap() bool   { return false }
func SkipReceiptEpoch() bool       { return false }
func ParkOldCursor() bool          { return false }
func DropEngineEvents(string) bool { return false }
