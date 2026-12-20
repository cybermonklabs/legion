import type { HandoffSummary } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import type { TrackStep } from "./phase-track";

/**
 * The rounds the phase track draws on its counted steps:
 * the issue's handoffs (`GET /api/v1/issues/{key}/handoffs`, read under `["handoffs", key]`, the
 * key `conversation/ConversationTab.tsx` reads them under) counted by phase, each count with the
 * id of its phase's newest handoff. Pure: it counts what the read holds and lists no handoff.
 */

/** The steps that carry a count of rounds, in the track's order. Admitted, Accepting, Retro and
 *  Merging count none. */
const COUNTED_STEPS = [
  "planning",
  "implementing",
  "testing",
  "reviewing",
] as const satisfies readonly TrackStep[];

type CountedStep = (typeof COUNTED_STEPS)[number];

/** The handoff phase each counted step counts (`api/handoffs.go`: Legion writes `plan`,
 *  `implement`, `test` and `review`). */
const ROUND_PHASES: Readonly<Record<CountedStep, string>> = {
  implementing: "implement",
  planning: "plan",
  reviewing: "review",
  testing: "test",
};

/** A handoff as the counts read it: its phase, its version and `created_at`, which pick the
 *  newest of its phase, and its id. */
export type RoundHandoff = Pick<HandoffSummary, "created_at" | "id" | "phase" | "version">;

/** The rounds of one counted step: their number, and the id of the newest. */
export type StepRounds = { count: number; latestId: string };

/** Whether `handoff` is newer than `than`, a handoff of its phase: it is when its version is
 *  higher. Of two with one version, which the server's unique `(issue_key, phase, version)` never
 *  writes, the later `created_at` is the newer. */
function isNewer(
  handoff: Pick<HandoffSummary, "created_at" | "version">,
  than: Pick<HandoffSummary, "created_at" | "version">
): boolean {
  if (handoff.version !== than.version) return handoff.version > than.version;
  return compareTimestamps(handoff.created_at, than.created_at) > 0;
}

/** The rounds of each counted step that has at least one: their number, and the id of the newest,
 *  whatever the order of the list. A counted step with no handoff has no entry, so the track
 *  draws no count for it. */
export function roundCounts(
  handoffs: readonly RoundHandoff[] | undefined
): Readonly<Partial<Record<CountedStep, StepRounds>>> {
  const counts: Partial<Record<CountedStep, StepRounds>> = {};
  for (const step of COUNTED_STEPS) {
    const rounds = (handoffs ?? []).filter(({ phase }) => phase === ROUND_PHASES[step]);
    if (rounds.length === 0) continue;
    const newest = rounds.reduce((newer, handoff) => (isNewer(handoff, newer) ? handoff : newer));
    counts[step] = { count: rounds.length, latestId: newest.id };
  }
  return counts;
}
