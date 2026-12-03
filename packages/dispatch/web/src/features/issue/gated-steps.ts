import { GATED_STEPS } from "@legion/contracts/legion-roles";

import type { ArtifactWithTrees, GatedStep, IssueDetails } from "../../api/types";

/** What the page calls the document each design-gate step reviews: Dispatch's own name for that
 *  document, so a reader is told which document waits rather than the enumeration's word for the
 *  step (`criteria` names the Verification document). */
export const STEP_LABELS: Record<GatedStep, string> = {
  decisions: "Decisions",
  criteria: "Verification",
  spec: "Spec",
};

/** One design-gate step of a root issue: the step, the name the page draws for it, and the
 *  document it reviews - undefined for an issue that holds no document for the step, which is
 *  the step nobody has written yet. The document is the issue details' own row, so its approval
 *  carries the tree of its review reason. */
export interface StepEntry {
  step: GatedStep;
  label: string;
  document: ArtifactWithTrees | undefined;
}

/**
 * The issue's named gate steps in the server's order. Each uses the actual document row so
 * review actions and reason trees still use its full metadata. An unnamed primary-document
 * line or an older reply without `approval_gate` leaves the header's single chip in place.
 */
export function gatedStepEntries(issue: IssueDetails | undefined): StepEntry[] {
  if (issue?.approval_gate === undefined) return [];
  const entries: StepEntry[] = [];
  for (const { artifact_id, step } of issue.approval_gate) {
    if (step === undefined || !isGatedStep(step)) continue;
    const document =
      artifact_id === null
        ? undefined
        : issue.artifacts?.find((artifact) => artifact.id === artifact_id);
    entries.push({ document, label: STEP_LABELS[step], step });
  }
  return entries;
}

/** The page's label for a gate line, if this build knows its step. */
export function gateStepLabel(step: string | undefined): string | undefined {
  return step !== undefined && isGatedStep(step) ? STEP_LABELS[step] : undefined;
}

function isGatedStep(step: string): step is GatedStep {
  return (GATED_STEPS as readonly string[]).includes(step);
}
