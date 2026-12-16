-- The tables the event store writes, as the deployment repository's schema file makes them. The
-- live acceptance loads this file as the schema loader's user, twice.

-- One row per fact the store keeps: a redelivered message, or one fact stored at two sequences (a
-- webhook delivered twice, a message a restored stream holds at a new sequence), has one
-- message_key, and the engine keeps one row of it. Until a merge has run, readers collapse the
-- copies with LIMIT 1 BY (stream, message_key), or FINAL for a whole-table aggregate. subject is
-- determined by message_key, so putting it first changes no dedup decision and lets
-- subject-filtered reads prune.
-- seq_coverage is the sequences the store has written for each stream incarnation
-- (stream_created, the stream's creation time), as one bitmap per 65,536 sequences. It lives in the
-- same parts as the rows, so an insert, a backup and a restore change both together, and the
-- store's question of which sequences it lacks reads the projection, never the rows.
-- deduplicate_merge_projection_mode = 'ignore' merges the projection's bitmaps as they are, so a
-- merge that keeps one row of a fact stored at two sequences keeps both sequences in the coverage;
-- 'rebuild' would rebuild it from the kept row and lose the other (the live acceptance's
-- coverage-survives-merges case shows both).
CREATE TABLE IF NOT EXISTS events.bus (
    stream LowCardinality(String),
    stream_created DateTime64(9, 'UTC'),
    stream_seq UInt64,
    subject String,
    published_at DateTime64(9, 'UTC'),
    written_at DateTime64(3, 'UTC'),
    raw String CODEC(ZSTD(3)),
    -- The identity the message's own lane proves, where it has one, and '' where it has none.
    message_id String DEFAULT '',
    -- The headers the store verified, kept as evidence; empty for a lane with no verified headers.
    headers Map(LowCardinality(String), String) DEFAULT map(),
    message_key String MATERIALIZED lower(hex(SHA256(
        if(message_id != '',
           concat(subject, '\n', message_id),
           concat(subject, '\n', toString(toUnixTimestamp64Nano(published_at)), '\n', raw))))),
    INDEX written_idx written_at TYPE minmax GRANULARITY 1,
    INDEX key_bf message_key TYPE bloom_filter(0.001) GRANULARITY 1,
    PROJECTION seq_coverage (
        SELECT stream, stream_created, intDiv(stream_seq, 65536), groupBitmapState(toUInt32(stream_seq % 65536))
        GROUP BY stream, stream_created, intDiv(stream_seq, 65536)
    )
) ENGINE = ReplicatedReplacingMergeTree
PARTITION BY toYYYYMM(published_at)
ORDER BY (stream, subject, message_key)
SETTINGS deduplicate_merge_projection_mode = 'ignore';

-- One row per range of stream sequences the reconciler found the stream no longer held and the
-- store did not hold, and when it found it: an observation, never changed and never deleted. A
-- loss is not stored anywhere; the store computes it at every reading from this table, the
-- coverage above and below, and events.gaps_accepted: the sequences of a range found at least
-- the store's window ago that the store does not hold and an operator has not waived. A write
-- that lands late fills the coverage, and the sequence leaves the count.
-- The row also accounts for the range in the reconciler's walk, so a restore that brings back an
-- older events.gaps brings back the hole, and the reconciler records it again. found_at is in
-- the key and the engine replaces nothing, so a merge never drops the earliest observation of a
-- range; readers take the earliest found_at of each range and count unions of ranges, so a
-- repeated observation changes nothing. Reason "before the store first read this stream" marks
-- declared history, which needs no page.
CREATE TABLE IF NOT EXISTS events.gaps (
    stream LowCardinality(String),
    stream_created DateTime64(9, 'UTC'),
    first_seq UInt64,
    last_seq UInt64,
    reason String,
    found_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedMergeTree
ORDER BY (stream, stream_created, first_seq, last_seq, reason, found_at);

-- One row per range of one stream incarnation's sequences an operator has accepted as lost: a
-- permanent waiver of those exact sequences, which the loss count subtracts. It does not rearm:
-- if a waived sequence is later stored and then lost again, it stays waived. The store reads it
-- and never writes it; an operator inserts a row with the schema login.
CREATE TABLE IF NOT EXISTS events.gaps_accepted (
    stream LowCardinality(String),
    stream_created DateTime64(9, 'UTC'),
    first_seq UInt64,
    last_seq UInt64,
    accepted_at DateTime64(3, 'UTC'),
    note String
) ENGINE = ReplicatedMergeTree
ORDER BY (stream, stream_created, first_seq, last_seq, accepted_at);

-- The stream sequences the store has accounted for that hold no row of events.bus and no lost
-- range: a message it read and does not keep, and a sequence the reconciler read and found nothing
-- to keep at. One row per stream incarnation and bucket of 65,536 sequences; seqs holds each
-- sequence's offset in its bucket, and full is 1 once an insert accounted for the whole bucket at
-- once. The bitmap and max are idempotent, so a replayed insert changes nothing. Nothing here
-- claims a row or a loss, so a backup that copies the three tables at different moments restores
-- no claim that hides a row events.bus lacks or a gap events.gaps lacks.
CREATE TABLE IF NOT EXISTS events.bus_accounted (
    stream LowCardinality(String),
    created DateTime64(9, 'UTC'),
    bucket UInt64,
    seqs AggregateFunction(groupBitmap, UInt32),
    full SimpleAggregateFunction(max, UInt8),
    at SimpleAggregateFunction(max, DateTime64(3, 'UTC'))
) ENGINE = ReplicatedAggregatingMergeTree
ORDER BY (stream, created, bucket);
