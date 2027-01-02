import type { LegionIssueResponse, LegionIssueState } from "@legion/contracts";
import type { LegionPhase } from "@legion/contracts/legion-api";
import { PHASE_WORDS } from "../issue-page/page-words";

export const TRACK_STEPS = [
  "admitted",
  "planning",
  "implementing",
  "testing",
  "reviewing",
  "accepting",
  "retro",
  "merging",
] as const satisfies readonly (keyof typeof PHASE_WORDS.steps)[];

export type TrackStep = (typeof TRACK_STEPS)[number];

export interface PhaseTrack {
  readonly marked?: TrackStep;
  readonly words?: string;
}

type RunningLegion = LegionIssueResponse & { readonly state: LegionIssueState };

const ENDED_PHASES: readonly string[] = ["done", "unrecorded"] satisfies LegionPhase[];

const PHASE_MARKS: Readonly<
  Record<Exclude<LegionPhase, "done" | "unrecorded"> | "awaiting_merge", PhaseTrack>
> = {
  admitted: { marked: "admitted" },
  awaiting_person: { marked: "admitted", words: PHASE_WORDS.awaiting_person },
  awaiting_children: { marked: "admitted", words: PHASE_WORDS.awaiting_children },
  planning: { marked: "planning" },
  implementing: { marked: "implementing" },
  testing: { marked: "testing" },
  reviewing: { marked: "reviewing" },
  accepting: { marked: "accepting" },
  retro: { marked: "retro" },
  merging: { marked: "merging" },
  integrating: { marked: "merging", words: PHASE_WORDS.integrating },
  awaiting_merge: { marked: "merging" },
  verifying: { marked: "merging", words: PHASE_WORDS.verifying },
  held: { words: PHASE_WORDS.held },
  step: { words: PHASE_WORDS.step },
};

function isMarkedPhase(phase: string): phase is keyof typeof PHASE_MARKS {
  return Object.hasOwn(PHASE_MARKS, phase);
}

export function legionRuns(legion: LegionIssueResponse | undefined): legion is RunningLegion {
  return (
    legion?.configured === true &&
    legion.state !== null &&
    !ENDED_PHASES.includes(legion.state.phase)
  );
}

export function phaseTrack(legion: LegionIssueResponse | undefined): PhaseTrack | undefined {
  if (!legionRuns(legion)) return undefined;
  const { phase } = legion.state;
  return isMarkedPhase(phase) ? PHASE_MARKS[phase] : { words: PHASE_WORDS.another };
}
