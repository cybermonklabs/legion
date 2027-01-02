import { RUN_STATE_WORDS } from "../../going/run-states";
import type { ChangeRun } from "../plan-card/run-api";
import { runEnded } from "../plan-card/run-api";
import { phaseOf } from "../plan-card/useRun";

export type ChipKind = keyof typeof RUN_STATE_WORDS;

export function chipKind(run: ChangeRun | undefined): ChipKind | undefined {
  if (run === undefined) return undefined;
  const { phase } = phaseOf(run);
  if (phase === "rejected") return undefined;
  if (!runEnded(run.state)) return phase === "review" ? "approval" : "working";
  if (run.state === "done") return "done";
  if (run.state === "failed") return "failed";
  return "stopped";
}

export function chipWord(run: ChangeRun | undefined): string | undefined {
  const kind = chipKind(run);
  return kind === undefined ? undefined : RUN_STATE_WORDS[kind];
}

export function drawnWords(drawn: number, changes: number): string {
  if (changes === 1 && drawn === 1) {
    return "The one change is drawn on the page; the plan card holds it too";
  }
  return drawn === changes
    ? `All ${changes} drawn on the page; the plan card holds them too`
    : `${drawn} of ${changes} drawn on the page; the plan card holds them all`;
}
