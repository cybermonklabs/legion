// Package window defines the input file format of a recorded window for legion-sim:
// one gzip-compressed JSON object (Format 3) holding the window's span, reach, daemon
// parts, boots and down spans, issues with their facts over time and recorded timelines,
// repositories with their default branch, pull requests, reviews with each
// dismissal time, Actions runs, merge queues, settings, complete reads, base
// commits, interned path sets and git verdicts, signals, unreadable inputs,
// raw input digests, and a validation section that no simulation run reads.
//
// Format 3's later fields are optional. RecordedFacts distinguishes collected
// absence from facts an older window never collected; UnreadSpans names each
// failed subject and interval. Draft, base and native stack courses, head refs,
// force-push before commits, per-head check runs and statuses, required contexts,
// reviewer permissions and linked issues can be recorded without rewriting
// older files. Old dismissed reviews stay dismissed from submission when no
// dismissal time is held, and absent complete reads leave the read clock unknown.
//
// Write encodes a Window as deterministic gzip-compressed JSON and returns its sha256
// and byte size. Read verifies the format number, the expected sha256 (when supplied) and
// the time order and bounds of recorded courses, accepting both gzip-compressed
// files and uncompressed hand-written JSON files.
//
// A path set is written as its first path index and the difference between each later
// index and the one before it, and read back as the plain increasing indices, so every
// reader of a Window sees the indices themselves and the file holds small numbers.
package window
