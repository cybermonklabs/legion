import { expect, test } from "bun:test";
import { queries } from "./queries";

// The store keeps every version a classifier run wrote for a session until it merges them, and
// each version holds the session's whole interval array. A read of one version by its key reads
// that array alone; a read under FINAL, or one that filters the version after the PREWHERE, reads
// every stored version's array (220 MB instead of 29 MB for one long session on 27 Dec).
test("each classifier interval read reads the intervals of one stored version per session", () => {
  for (const sql of [queries.intervals, queries.previousIntervals, queries.recoverableWork]) {
    expect(sql).not.toContain("session_state_sets FINAL");
    expect(sql).toMatch(
      /FROM events\.session_state_sets\s+PREWHERE \(host, session_id, version\) IN \(/
    );
  }
});

// `events.session_batches` is ordered by host and batch, so a read of a session's batches scans
// its host's batches. ClickHouse evaluates a CTE at each reference, so a second reference scans
// them again.
test("each read of the sessions' batches scans them once", () => {
  for (const sql of [
    queries.selectedIntervalRevisions,
    queries.memberRangeIntervalRevisions,
    queries.recoverableWork,
    queries.recoverableWorkProofs,
  ]) {
    expect(sql.match(/FROM events\.session_batches/g)).toHaveLength(1);
    expect(sql.match(/\bmember_batches\b/g)).toHaveLength(2);
  }
});

// `transcripts.messages` is ordered by kind first, then session. A filter that leaves the kind open
// (a compaction is named by its role) reads the messages of every kind of the sessions.
test("the activity read fixes the kinds of the messages it counts, so the store finds them by key", () => {
  expect(queries.activity).toContain(
    "FROM transcripts.messages WHERE kind IN ('assistant', 'system') AND (host, session_id) IN"
  );
});

// A read of named sessions' compactions finds their member rows and transcripts by the sessions,
// and reads the members once, not again for each reference.
test("the compactions of named sessions read only those sessions' links and transcripts", () => {
  expect(queries.compactions).toContain(
    "FROM transcripts.sessions\n    WHERE (host, session_id) IN"
  );
  expect(queries.compactions.match(/\bmembers\b/g)).toHaveLength(2);
});
