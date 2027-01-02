package shim

// SetSlotSent installs hook to see each completed slot send before the release; its answer says
// whether the shim may release the trampoline. The returned function restores the previous hook.
func SetSlotSent(hook func(pid int, err error) bool) (restore func()) {
	previous := slotSent.Swap(&hook)
	return func() { slotSent.Store(previous) }
}
