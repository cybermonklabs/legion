import { DESIGN_GATE_STEPS } from "@legion/contracts/legion-roles";

import type { ArtifactWithTrees, IssueDetails } from "../../api/types";

/** A design-gate step this build draws: the steps a deployment gates. */
type DesignGateStep = (typeof DESIGN_GATE_STEPS)[number];

/** What the page calls the document each design-gate step reviews: Dispatch's own name for that
 *  document, so a reader is told which document waits rather than the enumeration's word for the
 *  step (`criteria` names the Verification document). */
export const STEP_LABELS: Record<DesignGateStep, string> = {
  criteria: "Verification",
  spec: "Spec",
};

/** One design-gate step of a root issue: the step, the name the page draws for it, the document
 *  it reviews - undefined for an issue that holds no document for the step, which is the step
 *  nobody has written yet - and whether the tree's gate waits on that document's approval. The
 *  document is the issue details' own row, so its approval carries the tree of its review
 *  reason. */
export interface StepEntry {
  step: DesignGateStep;
  label: string;
  document: ArtifactWithTrees | undefined;
  /** Whether the daemon's gate holds the tree on this step (the issue read's `design_gates`,
   *  `holds`): the Review group says "The tree waits on its approval" under such a step while
   *  its document is not approved (the design's 11.2, Review). Left out where no gate of the
   *  issue names the step - a list built from the project's published steps alone - which holds
   *  nothing. */
  holds?: boolean;
}

/**
 * The issue's named approval steps, with Spec first as the Review group draws it.
 * The server's approval_gate names the documents; design_gates says which steps hold the tree.
 * An unnamed primary-document line or an older read with no gate leaves the single chip in place.
 */
export function gatedStepEntries(issue: IssueDetails | undefined): StepEntry[] {
  if (issue?.approval_gate === undefined) return [];
  const entries: StepEntry[] = [];
  for (const { artifact_id, step } of issue.approval_gate) {
    if (step === undefined || !isDesignGateStep(step)) continue;
    const document =
      artifact_id === null
        ? undefined
        : issue.artifacts?.find((artifact) => artifact.id === artifact_id);
    entries.push({
      document,
      holds: issue.design_gates?.some((gate) => gate.step === step && gate.holds === true) === true,
      label: STEP_LABELS[step],
      step,
    });
  }
  return specFirst(entries);
}

/** The steps in the order the Review group draws them: the spec's approval first, then each
 *  other gated document in the order the read answers them (the design's 11.2, Review: "The
 *  spec's approval … On a gated issue, each other gated document by name"). The read answers
 *  them in the route's own step order, `criteria` then `spec`, which put Verification above Spec
 *  on every sidebar of the second picture round (`sidebar-1196-new-1440x900-whole-2.png`). The
 *  rest keep that order, so the list is stable for a Dispatch that gates a step this build draws
 *  after the spec. */
function specFirst(entries: StepEntry[]): StepEntry[] {
  const spec = entries.filter((entry) => entry.step === "spec");
  return spec.length === 0
    ? entries
    : [...spec, ...entries.filter((entry) => entry.step !== "spec")];
}

/** The page's label for a gate line, if this build draws its step. */
export function gateStepLabel(step: string | undefined): string | undefined {
  return step !== undefined && isDesignGateStep(step) ? STEP_LABELS[step] : undefined;
}

/** Whether this build draws the step word, including reads from older and newer servers. */
export function isDesignGateStep(step: string): step is DesignGateStep {
  return (DESIGN_GATE_STEPS as readonly string[]).includes(step);
}
