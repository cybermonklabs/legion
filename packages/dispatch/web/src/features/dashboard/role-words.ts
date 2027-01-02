import type { LegionRoleClaim } from "@legion/contracts";
import type { LegionClaimState } from "@legion/contracts/legion-api";
import { ROLE_STATE_WORDS } from "../issue-page/page-words";

const CLAIM_STATE_WORDS: Readonly<Record<LegionClaimState, keyof typeof ROLE_STATE_WORDS | null>> =
  {
    queued: "starting",
    starting: "starting",
    running: "idle",
    "failed to start": "failed",
    launch_uncertain: "starting",
    launching: "starting",
    shim_connected: "starting",
    registered: "idle",
    ready: "idle",
    working: "in_turn",
    idle: "idle",
    suspended: "paused",
    failed: "failed",
    exhausted: "failed",
    retired: null,
  };

function isClaimState(state: string): state is LegionClaimState {
  return Object.hasOwn(CLAIM_STATE_WORDS, state);
}

export interface AgentLine {
  readonly role: string;
  readonly words: string;
}

export function roleStateWord(state: string, inTurn: boolean): string | undefined {
  if (inTurn) return ROLE_STATE_WORDS.in_turn;
  if (!isClaimState(state)) return ROLE_STATE_WORDS.another;
  const word = CLAIM_STATE_WORDS[state];
  return word === null ? undefined : ROLE_STATE_WORDS[word];
}

export function agentsAtWork(
  roles: readonly LegionRoleClaim[] | null | undefined
): readonly AgentLine[] {
  return (roles ?? []).flatMap(({ role, state, in_turn }) => {
    const words = roleStateWord(state, in_turn);
    return words === undefined ? [] : [{ role, words }];
  });
}
