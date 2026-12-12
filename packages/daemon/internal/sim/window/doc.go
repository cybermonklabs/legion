// Package window defines the input file format of a recorded window for legion-sim:
// one gzip-compressed JSON object (Format 3) holding the window's span, reach, daemon
// parts, boots and down spans, issues with their facts over time and recorded timelines,
// repositories with their default branch, pull requests, reviews with the time of each
// dismissal, checks, merge queues, settings, the base commits of each base branch, interned
// path sets and git verdicts, signals series, unreadable inputs, raw input digests, and a
// validation section that no simulation run reads.
//
// Optional fields added to Format 3 remain absent in older saved files. A review's dismissal
// (Review.Dismissed) is optional. A file written before it reads as it stands: each review
// GitHub called dismissed is dismissed from its submission, and the base branch is the one its
// reader gave, the branch of the earliest merge it read, where this reader gives the
// repository's default branch (Repository.BaseBranch).
//
// IssueTimeline.Handovers preserves native handover evidence and a later bound proving
// promotion cleared its mark. Ownership changes alone cannot establish that clear, so a
// judgement that needs it is incomplete input (UnknownInitialHandover).
// IssueTimeline.Moves also retains a carried physical phase's source observation at its
// original time, without a derived execution cause. It proves native phase and membership,
// not an earlier work segment, workflow start or handover timestamp. A pre-reach observation
// cannot open or end a stretch before the first work segment.
//
// IssueTimeline.Workflow separates positive pre-workflow history, unknown
// start/lifecycle intervals, and unknown first-run anchors, without executable segments.
// QueuedDecisions retains the native issue/root/decision identities that establish queued state.
// A reader rebuilds older raw inputs to obtain these fields; absence in a legacy
// hand-written window is not a new historical observation. Dependent projections
// use UnreadableInput rather than interpreting an unknown interval as false.
//
// Write encodes a Window as deterministic gzip-compressed JSON and returns its sha256
// and byte size. Read verifies the format number and expected sha256 (when supplied),
// accepting both gzip-compressed files and uncompressed hand-written JSON files.
//
// A path set is written as its first path index and the difference between each later
// index and the one before it, and read back as the plain increasing indices, so every
// reader of a Window sees the indices themselves and the file holds small numbers.
package window
