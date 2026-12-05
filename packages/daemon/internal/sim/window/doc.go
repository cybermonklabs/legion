// Package window defines the input file format of a recorded window for legion-sim:
// one gzip-compressed JSON object (Format 2) holding the window's span, reach, daemon
// parts, boots and down spans, issues with their facts over time and recorded timelines,
// repositories with their pull requests, reviews, checks, merge queues, settings, base
// commits, interned path sets and git verdicts, signals series, unreadable inputs, raw
// input digests, and a validation section that no simulation run reads.
//
// Write encodes a Window as deterministic gzip-compressed JSON and returns its sha256
// and byte size. Read verifies the format number and expected sha256 (when supplied),
// accepting both gzip-compressed files and uncompressed hand-written JSON files.
//
// A path set is written as its first path index and the difference between each later
// index and the one before it, and read back as the plain increasing indices, so every
// reader of a Window sees the indices themselves and the file holds small numbers.
package window
