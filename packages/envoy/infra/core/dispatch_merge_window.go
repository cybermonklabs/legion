package core

const (
	// DispatchMergeWindowPort is the merge-window image's HTTP port.
	DispatchMergeWindowPort = 8780
	// DispatchMergeWindowGitDir is the writable mount for the worker's Git cache.
	DispatchMergeWindowGitDir = "/var/lib/merge-window"
	// DispatchMergeWindowUID is the image's unprivileged user and group ID.
	DispatchMergeWindowUID = 10001
	// DispatchMergeWindowCacheGiB is the worker's initial writable cache capacity.
	DispatchMergeWindowCacheGiB = 20
)
