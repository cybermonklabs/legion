/** `legRowFaults` (e2e/leg-rows.ts): each way the legs' lists can disagree is a fault that
 *  names its rows and legs, and lists that agree are none. */
import { expect, test } from "bun:test";

import { legRowFaults, rowId, shownRow } from "../leg-rows";

const selection = ["a", "b", "c", "d"];
const leg = (name: string, ran: string[], read: string[] = selection) => ({
  leg: name,
  ran,
  selection: read,
});

test("legs that read one selection and ran each of its rows once have no fault", () => {
  expect(
    legRowFaults([leg("shard-1", ["a", "c"]), leg("shard-2", ["b"]), leg("shard-3", ["d"])])
  ).toEqual([]);
});

test("a row no leg ran is named, as the planted reporter that dropped the last file left it", () => {
  expect(legRowFaults([leg("shard-1", ["a", "c"]), leg("shard-2", ["b"])])).toEqual([
    "1 rows of the selection ran on no leg: d",
  ]);
});

test("a row two legs ran is named with both legs", () => {
  expect(legRowFaults([leg("shard-1", ["a", "b"]), leg("shard-2", ["b", "c", "d"])])).toEqual([
    "1 rows ran on more than one leg: b (on shard-1, shard-2)",
  ]);
});

test("a row repeated within one leg is a duplicate", () => {
  expect(legRowFaults([leg("shard-1", ["a", "a"], ["a"])])).toEqual([
    "1 rows ran more than once: a (on shard-1, shard-1)",
  ]);
});

test("legs that read different selections, and a row outside the selection, are faults", () => {
  expect(
    legRowFaults([leg("shard-1", ["a", "b"]), leg("shard-2", ["c", "d", "e"], [...selection, "e"])])
  ).toEqual([
    "shard-2 read a selection of 5 rows and shard-1 one of 4, so the legs placed different selections: only shard-2's holds e, only shard-1's holds nothing",
    "1 rows ran that the selection does not hold: e",
  ]);
});

test("no legs at all is a fault, never a pass", () => {
  expect(legRowFaults([])).toEqual([
    "no leg's row lists were read, so no row can be said to have run",
  ]);
});

test("legs whose selection holds no row are a fault, never a pass", () => {
  expect(legRowFaults([leg("shard-1", [], []), leg("shard-2", [], [])])).toEqual([
    "the legs' selection holds no row, so no row can be said to have run",
  ]);
});

test("spec groups with their own selections are each held to theirs, and pass when each ran its rows", () => {
  expect(
    legRowFaults([
      leg("full-shard-1", ["a", "b"], ["a", "b"]),
      leg("full-shard-2", ["c"], ["c"]),
      leg("full-shard-301", ["x"], ["x", "y"]),
      leg("full-shard-302", ["y"], ["x", "y"]),
      leg("pull-request-shard-3", [], []),
    ])
  ).toEqual([]);
});

test("a spec group that left a row of its own selection unrun is named, whatever the other groups ran", () => {
  expect(
    legRowFaults([leg("full-shard-1", ["a", "b"], ["a", "b"]), leg("full-shard-2", [], ["c"])])
  ).toEqual(["1 rows of the selection ran on no leg: c"]);
});

test("the targets that split one group's rows are one group: a row neither ran is named", () => {
  expect(
    legRowFaults([
      leg("full-shard-301", ["x"], ["x", "y", "z"]),
      leg("full-shard-302", ["y"], ["x", "y", "z"]),
    ])
  ).toEqual(["1 rows of the selection ran on no leg: z"]);
});

test("two groups whose selections share a row are held to one selection, so a spec in two groups is a fault", () => {
  expect(
    legRowFaults([
      leg("full-shard-1", ["a", "b"], ["a", "b"]),
      leg("full-shard-2", ["b", "c"], ["b", "c"]),
    ])
  ).toEqual([
    "full-shard-2 read a selection of 2 rows and full-shard-1 one of 2, so the legs placed different selections: only full-shard-2's holds c, only full-shard-1's holds a",
    "1 rows ran on more than one leg: b (on full-shard-1, full-shard-2)",
    "1 rows ran that the selection does not hold: c",
  ]);
});

test("a group that ran a row another group selected is a fault in its own group", () => {
  expect(
    legRowFaults([leg("full-shard-1", ["a", "c"], ["a"]), leg("full-shard-2", ["c"], ["c"])])
  ).toEqual(["1 rows ran that the selection does not hold: c"]);
});

test("a fault names at most ten rows and counts the rest", () => {
  const many = Array.from({ length: 12 }, (_, index) => `r${String(index).padStart(2, "0")}`);
  expect(legRowFaults([leg("shard-1", [], many)])).toEqual([
    "12 rows of the selection ran on no leg: r00; r01; r02; r03; r04; r05; r06; r07; r08; r09; and 2 more",
  ]);
});

test("a row is named by its project, file and titles, and shown as the list reporter prints it", () => {
  const row = rowId(["", "stub-phone", "spec-primary.stub.e2e.ts", "a describe", "a row"]);
  expect(row).toBe('["stub-phone","spec-primary.stub.e2e.ts","a describe","a row"]');
  expect(shownRow(row)).toBe("[stub-phone] › spec-primary.stub.e2e.ts › a describe › a row");
  expect(legRowFaults([leg("shard-1", [], [row])], shownRow)).toEqual([
    "1 rows of the selection ran on no leg: [stub-phone] › spec-primary.stub.e2e.ts › a describe › a row",
  ]);
});
