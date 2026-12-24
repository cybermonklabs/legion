import { describe, expect, test } from "bun:test";

import type { LegionIssueResponse } from "../../api/types";
import { ROLE_STATE_WORDS } from "../issue-page/page-words";
import awaitingPersonBody from "./fixtures/legion-issue/awaiting_person.json";
import planningBody from "./fixtures/legion-issue/planning.json";
import { agentsAtWork, roleStateWord } from "./role-words";

const PLANNING: LegionIssueResponse = planningBody;
const AWAITING_PERSON: LegionIssueResponse = awaitingPersonBody;

const UNKNOWN = "unknown_state";

const ROLE_TABLE: readonly { readonly state: string; readonly words: string | undefined }[] = [
  { state: "working", words: ROLE_STATE_WORDS.in_turn },
  { state: "ready", words: ROLE_STATE_WORDS.idle },
  { state: "idle", words: ROLE_STATE_WORDS.idle },
  { state: "registered", words: ROLE_STATE_WORDS.idle },
  { state: "suspended", words: ROLE_STATE_WORDS.paused },
  { state: "queued", words: ROLE_STATE_WORDS.starting },
  { state: "launching", words: ROLE_STATE_WORDS.starting },
  { state: "launch_uncertain", words: ROLE_STATE_WORDS.starting },
  { state: "shim_connected", words: ROLE_STATE_WORDS.starting },
  { state: "failed", words: ROLE_STATE_WORDS.failed },
  { state: "retired", words: undefined },
  { state: UNKNOWN, words: ROLE_STATE_WORDS.another },
];

const ROLES = PLANNING.state?.roles ?? [];

describe("the role table", () => {
  for (const { state, words } of ROLE_TABLE) {
    test(`${state}: ${words ?? "not listed"}`, () => {
      const role = ROLES.find((claim) => claim.state === state)?.role;
      if (role === undefined) throw new Error(`the captured body holds no role in ${state}`);
      expect(roleStateWord(state)).toBe(words);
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

test("a state with no roles read draws no agent", () => {
  expect(agentsAtWork(null)).toEqual([]);
  expect(agentsAtWork(undefined)).toEqual([]);
});
