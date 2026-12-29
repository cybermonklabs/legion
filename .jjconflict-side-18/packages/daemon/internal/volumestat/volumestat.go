package volumestat

type Reading struct {
	SizeBytes      uint64
	UsedBytes      uint64
	AvailableBytes uint64
}
