// The service's withdrawal marks (src/marks.mjs, the logic of f3's base/lib/marks.mjs): the union over buckets, a mark
// once read stays, a failed read keeps the marks, the one-hour staleness with a one-minute retry, and the marks file
// that a restart on the same /data reads back.
import assert from "node:assert/strict";
import path from "node:path";
import { test } from "node:test";
import {
  createMarks,
  indexWithdrawals,
  MAX_AGE_MS,
  READ_EVERY_MS,
  RETRY_MS,
} from "../src/marks.mjs";
import { tmpdir } from "./helpers.mjs";

const KEY = `v1/github.com/cybermonklabs/legion/repositories/1146927990/engines/${"e".repeat(64)}`;
const C1 = "1".repeat(40);
const C2 = "2".repeat(40);
const BUCKETS = ["a", "b"];

test("the schedule of the contract: every 30 minutes, an answer's read when over an hour old, a failed read retried after a minute", () => {
  assert.deepEqual([READ_EVERY_MS, MAX_AGE_MS, RETRY_MS], [1_800_000, 3_600_000, 60_000]);
});

test("an index withdraws the generations of its withdrawn list and its entries marked withdrawn, each with its field", () => {
  const index = {
    withdrawn: ["g1"],
    entries: [
      { generation: "g2", withdrawn: true },
      { generation: "g3", withdrawn: false },
      { generation: "g1", withdrawn: true },
    ],
  };
  assert.deepEqual(
    [...indexWithdrawals(index)],
    [
      ["g1", "withdrawn"],
      ["g2", "entries.withdrawn"],
    ]
  );
  assert.deepEqual([...indexWithdrawals(null)], []);
  assert.deepEqual([...indexWithdrawals({ withdrawn: "g1", entries: "x" })], []);
});

test("a withdrawal in either bucket counts, with the commit another bucket's entry names; a mark once read stays", () => {
  let t = 1_000;
  const marks = createMarks({ file: path.join(tmpdir("cgq-marks."), "marks.json"), now: () => t });
  assert.deepEqual(
    marks.record(KEY, "a", {
      entries: [
        { generation: "g1", commit: C1 },
        { generation: "g2", commit: C2 },
      ],
    }),
    []
  );
  assert.equal(marks.isWithdrawn(KEY, "g1"), false);
  assert.deepEqual(marks.record(KEY, "b", { withdrawn: ["g1"], entries: [] }), [
    { generation: "g1", field: "withdrawn" },
  ]);
  assert.equal(
    marks.isWithdrawn(KEY, "g1"),
    true,
    "bucket b's list withdraws bucket a's generation"
  );
  assert.deepEqual(
    [...marks.commits(KEY)],
    [C1],
    "the withdrawn generation's commit, from bucket a's entry"
  );
  assert.deepEqual(
    marks.record(KEY, "b", { withdrawn: ["g1"], entries: [] }),
    [],
    "a mark is news only once per bucket"
  );
  t += 10;
  assert.deepEqual(marks.record(KEY, "b", { withdrawn: [], entries: [] }), []);
  assert.deepEqual(marks.record(KEY, "a", { entries: [{ generation: "g1", commit: C1 }] }), []);
  assert.equal(
    marks.isWithdrawn(KEY, "g1"),
    true,
    "a later read without the mark does not take it back"
  );
  marks.record(KEY, "a", undefined);
  assert.equal(marks.isWithdrawn(KEY, "g1"), true, "a failed read keeps the marks");
  assert.deepEqual(
    marks.readAt(KEY),
    { a: 1_010, b: 1_010 },
    "a failed read keeps the last read time"
  );
  assert.equal(marks.isWithdrawn(KEY, "g2"), false);
  assert.equal(
    marks.isWithdrawn(KEY.replace("1146927990", "1418087578"), "g1"),
    false,
    "marks are per chain"
  );
});

test("stale: never read, or read over an hour ago in any bucket, unless a read of it failed in the last minute", () => {
  let t = 0;
  const marks = createMarks({ file: path.join(tmpdir("cgq-marks."), "marks.json"), now: () => t });
  assert.equal(marks.stale(KEY, BUCKETS), true, "never read");
  marks.record(KEY, "a", null);
  assert.equal(marks.stale(KEY, BUCKETS), true, "bucket b never read");
  marks.record(KEY, "b", null);
  t = MAX_AGE_MS;
  assert.equal(marks.stale(KEY, BUCKETS), false);
  t = MAX_AGE_MS + 1;
  assert.equal(marks.stale(KEY, BUCKETS), true);
  marks.record(KEY, "b", undefined);
  marks.record(KEY, "a", null);
  t += RETRY_MS - 1;
  assert.equal(marks.stale(KEY, BUCKETS), false, "a failed read waits a minute before the next");
  t += 1;
  assert.equal(marks.stale(KEY, BUCKETS), true);
});

test("the marks file keeps the marks, their commits and read times for a restarted process", () => {
  const file = path.join(tmpdir("cgq-marks."), "marks.json");
  const first = createMarks({ file, now: () => 5_000 });
  first.record(KEY, "a", { entries: [{ generation: "g7", commit: C2, withdrawn: true }] });
  first.record(KEY, "b", null);
  first.noteCommit(KEY, "g8", C1);
  const again = createMarks({ file, now: () => 6_000 });
  assert.equal(again.isWithdrawn(KEY, "g7"), true);
  assert.deepEqual([...again.commits(KEY)].sort(), [C1, C2].sort());
  assert.deepEqual(again.readAt(KEY), { a: 5_000, b: 5_000 });
  assert.equal(again.stale(KEY, BUCKETS), false);
  assert.deepEqual([...again.withdrawn(KEY)], ["g7"]);
});

test("a generation's commit, seen in an index entry, is kept by chain for a restarted process: a later withdrawal of that generation, with its entry gone, names the commit", () => {
  const file = path.join(tmpdir("cgq-marks."), "marks.json");
  const other = KEY.replace("1146927990", "1418087578");
  const first = createMarks({ file, now: () => 5_000 });
  first.record(KEY, "a", { entries: [{ generation: "g9", commit: C1 }] });
  first.record(other, "a", { entries: [{ generation: "g10", commit: C2 }] });
  assert.deepEqual([...first.commits(KEY)], [], "g9 is not withdrawn yet");
  first.record(KEY, "b", { withdrawn: ["g10"], entries: [] });
  assert.deepEqual(
    [...first.commits(KEY)],
    [],
    "another chain's entry of the same generation names no commit of this chain"
  );
  const again = createMarks({ file, now: () => 6_000 });
  assert.deepEqual(again.record(KEY, "b", { withdrawn: ["g9", "g10"], entries: [] }), [
    { generation: "g9", field: "withdrawn" },
  ]);
  assert.deepEqual([...again.commits(KEY)], [C1], "the commit g9's entry named before the restart");
});

test("noteCommit keeps only a 40-hex commit ID", () => {
  const marks = createMarks({ file: path.join(tmpdir("cgq-marks."), "marks.json") });
  marks.noteCommit(KEY, "g1", "not-a-commit");
  marks.noteCommit(KEY, "g2", C2);
  assert.deepEqual([...marks.commits(KEY)], [C2]);
});

test("noteSeen keeps a generation's commit as an index entry would: build-only at once when already withdrawn, else on the withdrawal's read, also after a restart", () => {
  const file = path.join(tmpdir("cgq-marks."), "marks.json");
  const marks = createMarks({ file, now: () => 1_000 });
  marks.record(KEY, "a", { withdrawn: ["g1"], entries: [] });
  marks.noteSeen(KEY, "g1", C1); // already withdrawn: its commit is build-only now
  marks.noteSeen(KEY, "g2", C2); // not withdrawn: its commit is not build-only yet
  marks.noteSeen(KEY, "g3", "not-a-commit");
  assert.deepEqual([...marks.commits(KEY)], [C1]);
  const again = createMarks({ file, now: () => 2_000 });
  again.record(KEY, "b", { withdrawn: ["g2", "g3"], entries: [] });
  assert.deepEqual(
    [...again.commits(KEY)].sort(),
    [C1, C2],
    "g2's commit, kept across the restart"
  );
});
