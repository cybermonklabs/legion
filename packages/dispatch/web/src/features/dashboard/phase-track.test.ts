import { describe, expect, test } from "bun:test";

import { capturedAnswer } from "../../__tests__/captured-answers";
import type { LegionIssueResponse } from "../../api/types";
import { PHASE_WORDS } from "../issue-page/page-words";
import { legionRuns, type PhaseTrack, phaseTrack, TRACK_STEPS } from "./phase-track";

const accepting = capturedAnswer("dashboard/legion-issue/accepting.json");
const admitted = capturedAnswer("dashboard/legion-issue/admitted.json");
const another = capturedAnswer("dashboard/legion-issue/another.json");
const awaitingMerge = capturedAnswer("dashboard/legion-issue/awaiting_merge.json");
const awaitingPerson = capturedAnswer("dashboard/legion-issue/awaiting_person.json");
const configuredFalse = capturedAnswer("dashboard/legion-issue/configured-false.json");
const done = capturedAnswer("dashboard/legion-issue/done.json");
const held = capturedAnswer("dashboard/legion-issue/held.json");
const implementing = capturedAnswer("dashboard/legion-issue/implementing.json");
const integrating = capturedAnswer("dashboard/legion-issue/integrating.json");
const merging = capturedAnswer("dashboard/legion-issue/merging.json");
const planning = capturedAnswer("dashboard/legion-issue/planning.json");
const retro = capturedAnswer("dashboard/legion-issue/retro.json");
const reviewing = capturedAnswer("dashboard/legion-issue/reviewing.json");
const stateNull = capturedAnswer("dashboard/legion-issue/state-null.json");
const testing = capturedAnswer("dashboard/legion-issue/testing.json");
const unrecorded = capturedAnswer("dashboard/legion-issue/unrecorded.json");

/** One row of the plan's phase table: the body the server at this branch's head answered for
 *  the case (`fixtures/README.md`), the `configured` and `state.phase` it holds, and the track
 *  Dashboard draws for it - none, or the step it marks and the words beside it. */
interface PhaseRow {
  readonly row: string;
  readonly body: LegionIssueResponse;
  readonly configured: boolean;
  readonly phase: string | null;
  readonly track: PhaseTrack | undefined;
}

const STEPS_MARKED: readonly Pick<PhaseRow, "body" | "phase" | "track">[] = [
  { body: admitted, phase: "admitted", track: { marked: "admitted" } },
  { body: implementing, phase: "implementing", track: { marked: "implementing" } },
  { body: testing, phase: "testing", track: { marked: "testing" } },
  { body: reviewing, phase: "reviewing", track: { marked: "reviewing" } },
  { body: accepting, phase: "accepting", track: { marked: "accepting" } },
  { body: retro, phase: "retro", track: { marked: "retro" } },
  { body: merging, phase: "merging", track: { marked: "merging" } },
];

const EACH_STEP: readonly PhaseRow[] = STEPS_MARKED.map((row) => ({
  ...row,
  configured: true,
  row: `each step: ${row.phase}`,
}));

/** The captured `another` with only its phase changed to `phase`. */
function anotherIn(phase: string): LegionIssueResponse {
  if (another.state === null) throw new Error("the captured another.json holds no state");
  return { ...another, state: { ...another.state, phase } };
}

/** `awaiting_children`, the phase a parent waits in while a child of it is open. No captured body
 *  holds it, so this one is the captured `another` with only its phase changed, as
 *  `waiting-items.test.ts` changes one member of a captured body for a case the seed does not
 *  hold (`fixtures/README.md`). */
const awaitingChildren = anotherIn("awaiting_children");

/** `step`, a step of a role the deployment defines, which may stand at any place of the plan, so
 *  it marks no step of the track. No captured body holds it, so this one is the captured `another`
 *  with only its phase changed, as `awaitingChildren` is. */
const atDeploymentStep = anotherIn("step");

/** `verifying`, the phase a merged issue waits in while its close is pending. No captured body
 *  holds it, so this one is the captured `another` with only its phase changed, as
 *  `awaiting_children` above is (`fixtures/README.md`). */
const verifying = anotherIn("verifying");

const PHASE_TABLE: readonly PhaseRow[] = [
  {
    body: planning,
    configured: true,
    phase: "planning",
    row: "planning",
    track: { marked: "planning" },
  },
  {
    body: awaitingPerson,
    configured: true,
    phase: "awaiting_person",
    row: "awaiting_person",
    track: { marked: "admitted", words: PHASE_WORDS.awaiting_person },
  },
  {
    body: held,
    configured: true,
    phase: "held",
    row: "held",
    track: { words: PHASE_WORDS.held },
  },
  {
    body: integrating,
    configured: true,
    phase: "integrating",
    row: "integrating",
    track: { marked: "merging", words: PHASE_WORDS.integrating },
  },
  {
    body: awaitingMerge,
    configured: true,
    phase: "awaiting_merge",
    row: "awaiting_merge",
    track: { marked: "merging" },
  },
  {
    body: verifying,
    configured: true,
    phase: "verifying",
    row: "verifying",
    track: { marked: "merging", words: PHASE_WORDS.verifying },
  },
  {
    body: another,
    configured: true,
    phase: "unknown_state",
    row: "another",
    track: { words: PHASE_WORDS.another },
  },
  {
    body: awaitingChildren,
    configured: true,
    phase: "awaiting_children",
    row: "awaiting_children",
    // R3's step and words as written, not through the page's list.
    track: { marked: "admitted", words: "Waiting on children" },
  },
  {
    body: atDeploymentStep,
    configured: true,
    phase: "step",
    row: "step",
    track: { words: PHASE_WORDS.step },
  },
  ...EACH_STEP,
  { body: done, configured: true, phase: "done", row: "done", track: undefined },
  { body: unrecorded, configured: true, phase: "unrecorded", row: "unrecorded", track: undefined },
  { body: stateNull, configured: true, phase: null, row: "state null", track: undefined },
  {
    body: configuredFalse,
    configured: false,
    phase: null,
    row: "configured false",
    track: undefined,
  },
];

describe("the phase table", () => {
  for (const { body, configured, phase, row, track } of PHASE_TABLE) {
    test(row, () => {
      // The captured body is the case the row names.
      expect(body.configured).toBe(configured);
      expect(body.state?.phase ?? null).toBe(phase);
      // "An issue Legion runs" (R3) is one that draws a track, and no other.
      expect(legionRuns(body)).toBe(track !== undefined);
      expect(phaseTrack(body)).toEqual(track);
    });
  }
});

test("the track's eight steps stand in R3's order, under the page's words for them", () => {
  expect(TRACK_STEPS.map((step) => PHASE_WORDS.steps[step])).toEqual([
    "Admitted",
    "Planning",
    "Implementing",
    "Testing",
    "Reviewing",
    "Accepting",
    "Retro",
    "Merging",
  ]);
  expect([
    PHASE_WORDS.awaiting_person,
    PHASE_WORDS.integrating,
    PHASE_WORDS.verifying,
    PHASE_WORDS.held,
    PHASE_WORDS.another,
  ]).toEqual(["Waiting on a person", "Integrating", "Verifying", "Held", "In another phase"]);
});

test("no Legion state read yet is no issue Legion runs, and draws no track", () => {
  expect(legionRuns(undefined)).toBe(false);
  expect(phaseTrack(undefined)).toBeUndefined();
});
