// Package window defines the input file format of a recorded window for legion-sim:
// one gzip-compressed JSON object (Format 3) holding the window's span, reach, daemon
// parts, boots and down spans, issues with their facts over time and recorded timelines,
// repositories with their default branch, pull requests, reviews with the time of each
// dismissal, checks, merge queues, settings, complete reads, the base commits of each base
// branch, interned path sets and git verdicts, signals series, unreadable inputs, raw input
// digests, and a validation section that no simulation run reads.
//
// The two fields Format 3 gained after its first files were written, a review's dismissal
// (Review.Dismissed) and a repository's complete reads (Repository.CompleteReads), are
// optional. A file written before them reads as it stands: each review GitHub called
// dismissed is dismissed from its submission, the base branch is the one its reader gave, the
// branch of the earliest merge it read, where this reader gives the repository's default
// branch (Repository.BaseBranch), and no repository holds a complete read, so the time of
// each read of a repository's queue and approvals stays unknown.
//
// Write encodes a Window as deterministic gzip-compressed JSON and returns its sha256
// and byte size. Read verifies the format number, the expected sha256 (when supplied) and
// the time order of each repository's complete reads, accepting both gzip-compressed files
// and uncompressed hand-written JSON files.
//
// A path set is written as its first path index and the difference between each later
// index and the one before it, and read back as the plain increasing indices, so every
// reader of a Window sees the indices themselves and the file holds small numbers.
package window
