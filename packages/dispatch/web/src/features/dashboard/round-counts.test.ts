import { expect, test } from "bun:test";

import type { HandoffSummary } from "../../api/types";
import handoffsBody from "./fixtures/handoffs-v2.json";
import { roundCounts } from "./round-counts";

// Ten rows of a handoffs list production answered on `/api/v2` (`fixtures/README.md`): both `plan`
// rows, three `implement`, three `test` and two `review`.
const HANDOFFS: readonly HandoffSummary[] = handoffsBody;

/** The captured row whose id is `id`. */
function captured(id: string): HandoffSummary {
  const row = HANDOFFS.find((handoff) => handoff.id === id);
  if (row === undefined) throw new Error(`the captured handoffs list holds no row ${id}`);
  return row;
}

// The captured row of each phase's highest version, and the `implement` row one version below it.
const IMPLEMENT_39 = captured("dd3bb33a-cd76-4bf2-a01f-a05431dc1c99");
const IMPLEMENT_38 = captured("1c0e142f-5754-46be-a33e-64c71259ad6f");
const PLAN_2 = captured("ed43a395-0a8f-4775-8464-b7c699f8a813");
const REVIEW_13 = captured("d3d924ab-1b86-4f69-8cfb-1ce364fe57bc");
const TEST_22 = captured("136645d0-eca5-4744-bbd6-5315bd8d3eeb");

// The whole capture's rounds: each counted step's count, and the id of its phase's highest version.
const CAPTURED_ROUNDS = {
  implementing: { count: 3, latestId: IMPLEMENT_39.id },
  planning: { count: 2, latestId: PLAN_2.id },
  reviewing: { count: 2, latestId: REVIEW_13.id },
  testing: { count: 3, latestId: TEST_22.id },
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
    [IMPLEMENT_39, IMPLEMENT_38, PLAN_2, REVIEW_13, TEST_22].map(({ phase, version }) => [
      phase,
      version,
    ])
  ).toEqual([
    ["implement", 39],
    ["implement", 38],
    ["plan", 2],
    ["review", 13],
    ["test", 22],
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
  expect([IMPLEMENT_38.created_at, IMPLEMENT_39.created_at]).toEqual([
    "2026-11-28T02:53:00.651543Z",
    "2026-11-28T05:46:09.177815Z",
  ]);
  // Version 39 lowered to 38: it ties version 38, which was written before it.
  const ties = withVersion(IMPLEMENT_39.id, IMPLEMENT_38.version);
  expect(roundCounts(ties)).toStrictEqual(CAPTURED_ROUNDS);
  expect(roundCounts([...ties].reverse())).toStrictEqual(CAPTURED_ROUNDS);
});

test("U3: a tie of versions goes to the later created_at, so a changed row that ties and is earlier loses", () => {
  // Version 38 raised to 39: it ties version 39, which was written after it.
  const ties = withVersion(IMPLEMENT_38.id, IMPLEMENT_39.version);
  expect(roundCounts(ties)).toStrictEqual(CAPTURED_ROUNDS);
  expect(roundCounts([...ties].reverse())).toStrictEqual(CAPTURED_ROUNDS);
});

test("U4: a counted step with no handoff has no entry, and a phase no step counts gives no count", () => {
  const noReview = HANDOFFS.filter((handoff) => handoff.phase !== "review");
  // The newest review row, moved to a phase that no step counts.
  const design = { ...REVIEW_13, phase: "design" };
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
