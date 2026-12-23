import { expect, test } from "bun:test";

import type { HandoffSummary } from "../../api/types";
import handoffsBody from "./fixtures/handoffs.json";
import { roundCounts } from "./round-counts";

// Ten rows of a handoffs list production answered (`fixtures/README.md`): both `plan` rows, three
// `implement`, three `test` and two `review`.
const HANDOFFS: readonly HandoffSummary[] = handoffsBody;

/** The captured row whose id is `id`. */
function captured(id: string): HandoffSummary {
  const row = HANDOFFS.find((handoff) => handoff.id === id);
  if (row === undefined) throw new Error(`the captured handoffs list holds no row ${id}`);
  return row;
}

// The captured row of each phase's highest version, and the `implement` row one version below it.
const IMPLEMENT_27 = captured("2dda7916-dbc7-47af-8481-ff6f38e4cfeb");
const IMPLEMENT_26 = captured("5f27cd99-a7f9-4930-9170-057075198f7e");
const PLAN_2 = captured("ed43a395-0a8f-4775-8464-b7c699f8a813");
const REVIEW_4 = captured("aab45e67-5596-4da8-af57-59e41e262cb7");
const TEST_11 = captured("8a4cdddb-aeb5-4a9b-9c26-0a5812eba30f");

// The whole capture's rounds: each counted step's count, and the id of its phase's highest version.
const CAPTURED_ROUNDS = {
  implementing: { count: 3, latestId: IMPLEMENT_27.id },
  planning: { count: 2, latestId: PLAN_2.id },
  reviewing: { count: 2, latestId: REVIEW_4.id },
  testing: { count: 3, latestId: TEST_11.id },
};

/** The captured list with the row whose id is `id` changed to the version `version`. */
function withVersion(id: string, version: number): HandoffSummary[] {
  return HANDOFFS.map((handoff) => (handoff.id === id ? { ...handoff, version } : handoff));
}

test("U1: each counted step counts its phase's handoffs and names the newest of them", () => {
  expect(new Set(HANDOFFS.map((handoff) => handoff.phase))).toEqual(
    new Set(["implement", "plan", "review", "test"])
  );
  expect(
    [IMPLEMENT_27, IMPLEMENT_26, PLAN_2, REVIEW_4, TEST_11].map(({ phase, version }) => [
      phase,
      version,
    ])
  ).toEqual([
    ["implement", 27],
    ["implement", 26],
    ["plan", 2],
    ["review", 4],
    ["test", 11],
  ]);
  expect(roundCounts(HANDOFFS)).toStrictEqual(CAPTURED_ROUNDS);
});

test("U2: the newest does not depend on the order of the list", () => {
  expect(roundCounts([...HANDOFFS].reverse())).toStrictEqual(CAPTURED_ROUNDS);
  expect(roundCounts([...HANDOFFS.slice(3), ...HANDOFFS.slice(0, 3)])).toStrictEqual(
    CAPTURED_ROUNDS
  );
});

// The server never writes two handoffs of one phase with one version (its unique
// `(issue_key, phase, version)`), so each tie below changes the version of one captured row.
test("U3: a tie of versions goes to the later created_at, so a changed row that ties and is later wins", () => {
  expect([IMPLEMENT_26.created_at, IMPLEMENT_27.created_at]).toEqual([
    "2026-11-25T10:10:29.18617Z",
    "2026-11-25T12:18:13.571764Z",
  ]);
  // Version 27 lowered to 26: it ties version 26, which was written before it.
  const ties = withVersion(IMPLEMENT_27.id, IMPLEMENT_26.version);
  expect(roundCounts(ties)).toStrictEqual(CAPTURED_ROUNDS);
  expect(roundCounts([...ties].reverse())).toStrictEqual(CAPTURED_ROUNDS);
});

test("U3: a tie of versions goes to the later created_at, so a changed row that ties and is earlier loses", () => {
  // Version 26 raised to 27: it ties version 27, which was written after it.
  const ties = withVersion(IMPLEMENT_26.id, IMPLEMENT_27.version);
  expect(roundCounts(ties)).toStrictEqual(CAPTURED_ROUNDS);
  expect(roundCounts([...ties].reverse())).toStrictEqual(CAPTURED_ROUNDS);
});

test("U4: a counted step with no handoff has no entry, and a phase no step counts gives no count", () => {
  const noReview = HANDOFFS.filter((handoff) => handoff.phase !== "review");
  // The newest review row, moved to a phase that no step counts.
  const design = { ...REVIEW_4, phase: "design" };
  expect(roundCounts([...noReview, design])).toStrictEqual({
    implementing: CAPTURED_ROUNDS.implementing,
    planning: CAPTURED_ROUNDS.planning,
    testing: CAPTURED_ROUNDS.testing,
  });
});

test("U5: no handoffs read yet gives no entry", () => {
  expect(roundCounts(undefined)).toStrictEqual({});
  expect(roundCounts([])).toStrictEqual({});
});
