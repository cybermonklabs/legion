import { describe, expect, test } from "bun:test";
import { LEGION_CLAIM_STATES } from "@legion/contracts/legion-api";

import type { LegionIssueResponse } from "../../api/types";
import { ROLE_STATE_WORDS } from "../issue-page/page-words";
import awaitingPersonBody from "./fixtures/legion-issue/awaiting_person.json";
import planningBody from "./fixtures/legion-issue/planning.json";
import { agentsAtWork, roleStateWord } from "./role-words";

// The bodies the server at this branch's head answered (`fixtures/README.md`): at planning, one
// role per claim state the daemon names, one `running` in a turn beside the one out of a turn,
// and `role-unlisted` in a state it does not; awaiting a person, the architect working and the
// planner idle.
const PLANNING: LegionIssueResponse = planningBody;
const AWAITING_PERSON: LegionIssueResponse = awaitingPersonBody;

/** A claim state no list holds, which the planning body's `role-unlisted` is in. */
const UNKNOWN = "unknown_state";

/** The plan's role table: each claim state of `LEGION_CLAIM_STATES` and one unknown, each with
 *  whether the server answers it in a turn, with the role words Dashboard draws for it, or none for
 *  a claim that is not listed. A claim in a turn reads "in a turn" whatever its state: `running`
 *  in a turn, and an older daemon's `working`, which Dispatch answers in a turn. */
const ROLE_TABLE: readonly {
  readonly state: string;
  readonly inTurn: boolean;
  readonly words: string | undefined;
}[] = [
  { state: "working", inTurn: true, words: ROLE_STATE_WORDS.in_turn },
  { state: "running", inTurn: true, words: ROLE_STATE_WORDS.in_turn },
  { state: "running", inTurn: false, words: ROLE_STATE_WORDS.idle },
  { state: "ready", inTurn: false, words: ROLE_STATE_WORDS.idle },
  { state: "idle", inTurn: false, words: ROLE_STATE_WORDS.idle },
  { state: "registered", inTurn: false, words: ROLE_STATE_WORDS.idle },
  { state: "suspended", inTurn: false, words: ROLE_STATE_WORDS.paused },
  { state: "queued", inTurn: false, words: ROLE_STATE_WORDS.starting },
  { state: "starting", inTurn: false, words: ROLE_STATE_WORDS.starting },
  { state: "launching", inTurn: false, words: ROLE_STATE_WORDS.starting },
  { state: "launch_uncertain", inTurn: false, words: ROLE_STATE_WORDS.starting },
  { state: "shim_connected", inTurn: false, words: ROLE_STATE_WORDS.starting },
  { state: "failed", inTurn: false, words: ROLE_STATE_WORDS.failed },
  { state: "failed to start", inTurn: false, words: ROLE_STATE_WORDS.failed },
  { state: "retired", inTurn: false, words: undefined },
  { state: UNKNOWN, inTurn: false, words: ROLE_STATE_WORDS.another },
];

const ROLES = PLANNING.state?.roles ?? [];

describe("the role table", () => {
  for (const { state, inTurn, words } of ROLE_TABLE) {
    test(`${state}${inTurn ? " in a turn" : ""}: ${words ?? "not listed"}`, () => {
      // The captured body holds a role in this state, in a turn or out of one as the row says.
      const role = ROLES.find((claim) => claim.state === state && claim.in_turn === inTurn)?.role;
      if (role === undefined) {
        throw new Error(`the captured body holds no role in ${state}, in a turn ${inTurn}`);
      }
      expect(roleStateWord(state, inTurn)).toBe(words);
      const drawn = agentsAtWork(ROLES).filter((line) => line.role === role);
      expect(drawn).toEqual(words === undefined ? [] : [{ role, words }]);
    });
  }

  test("each role that holds a claim stands in the order the state gives, a retired one left out", () => {
    for (const body of [PLANNING, AWAITING_PERSON]) {
      const roles = body.state?.roles ?? [];
      expect(agentsAtWork(roles).map((line) => line.role)).toEqual(
        roles.filter((claim) => claim.state !== "retired").map((claim) => claim.role)
      );
    }
    expect(agentsAtWork(AWAITING_PERSON.state?.roles).map((line) => line.role)).toEqual([
      "architect",
      "planner",
    ]);
  });
});

test("the table holds every claim state the daemon names, and one it does not", () => {
  expect([...new Set(ROLE_TABLE.map((row) => row.state))].sort()).toEqual(
    [...LEGION_CLAIM_STATES, UNKNOWN].sort()
  );
});

test("the role words are INFRA-1336's words for the state, each once", () => {
  const words: readonly string[] = Object.values(ROLE_STATE_WORDS);
  expect([...words].sort()).toEqual(
    ["in a turn", "idle", "paused", "starting", "failed", "in another state"].sort()
  );
});

test("a state with no roles read draws no agent", () => {
  expect(agentsAtWork(null)).toEqual([]);
  expect(agentsAtWork(undefined)).toEqual([]);
});
