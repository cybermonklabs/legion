// Package volumestat reads disk usage for the pod's volume trimmer.
package volumestat

// Reading is one statfs of a volume, in bytes: its size (the total blocks), what is used (the total
// blocks less the free ones), and what is available, f_bavail, which is what an unprivileged writer
// may still use. On a filesystem with a reserve the available bytes are fewer than the free ones,
// so UsedBytes plus AvailableBytes may be less than SizeBytes.
type Reading struct {
	SizeBytes      uint64
	UsedBytes      uint64
	AvailableBytes uint64
}
