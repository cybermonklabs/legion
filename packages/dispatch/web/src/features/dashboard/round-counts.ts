import type { HandoffSummary } from "@legion/contracts";
import { compareTimestamps } from "../../lib/timestamps";
import type { TrackStep } from "./phase-track";

const COUNTED_STEPS = [
  "planning",
  "implementing",
  "testing",
  "reviewing",
] as const satisfies readonly TrackStep[];

type CountedStep = (typeof COUNTED_STEPS)[number];

const ROUND_PHASES: Readonly<Record<CountedStep, string>> = {
  implementing: "implement",
  planning: "plan",
  reviewing: "review",
  testing: "test",
};

export type RoundHandoff = Pick<HandoffSummary, "created_at" | "id" | "phase" | "version">;

export type StepRounds = { count: number; latestId: string };

function isNewer(
  handoff: Pick<HandoffSummary, "created_at" | "version">,
  than: Pick<HandoffSummary, "created_at" | "version">
): boolean {
  if (handoff.version !== than.version) return handoff.version > than.version;
  return compareTimestamps(handoff.created_at, than.created_at) > 0;
}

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
