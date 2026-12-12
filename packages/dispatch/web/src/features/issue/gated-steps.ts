import { DESIGN_GATE_STEPS } from "@legion/contracts/legion-roles";

import { isDocument } from "../../api/issue-cache";
import type { ArtifactWithTrees, IssueDetails } from "../../api/types";

/** A design-gate step this build draws: the steps a deployment gates. */
type DesignGateStep = (typeof DESIGN_GATE_STEPS)[number];

/** The document a design-gate step reviews, as the entry draws and links it: the fields the
 *  steps read of it, so an issue read that lists its artifacts without their authors - the new
 *  issue page's brief read - names the step's document as the whole read does. */
export type StepDocument = Pick<
  ArtifactWithTrees,
  "approval" | "id" | "issue_key" | "name" | "project" | "slug"
>;

/** The issue's gate lines and artifact fields each step reads, from either the whole or brief read. */
type GatedIssue = Pick<IssueDetails, "approval_gate"> & {
  readonly artifacts:
    | readonly (
        | (StepDocument & Pick<ArtifactWithTrees, "kind">)
        | Pick<ArtifactWithTrees, "id" | "kind">
      )[]
    | null;
};

/** What the page calls the document each design-gate step reviews: Dispatch's own name for that
 *  document, so a reader is told which document waits rather than the enumeration's word for the
 *  step (`criteria` names the Verification document). */
export const STEP_LABELS: Record<DesignGateStep, string> = {
  criteria: "Verification",
  spec: "Spec",
};

/** One design-gate step of a root issue: the step, the name the page draws for it, and the
 *  document it reviews - undefined for an issue that holds no document for the step, which is
 *  the step nobody has written yet. The document is the issue details' own row, so its approval
 *  carries the tree of its review reason. */
export interface StepEntry {
  step: DesignGateStep;
  label: string;
  document: StepDocument | undefined;
}

/**
 * The issue's named gate steps in the server's order. Each uses the actual document row so
 * review actions and reason trees still use its full metadata. An unnamed primary-document
 * line or an older reply without `approval_gate` leaves the header's single chip in place.
 *
 * A step word this build does not draw is left out rather than drawn without a name: a Dispatch
 * newer than this build may gate another step.
 */
export function gatedStepEntries(issue: GatedIssue | undefined): StepEntry[] {
  if (issue?.approval_gate === undefined) return [];
  const entries: StepEntry[] = [];
  for (const { artifact_id, step } of issue.approval_gate) {
    if (step === undefined || !isDesignGateStep(step)) continue;
    const artifact =
      artifact_id === null
        ? undefined
        : issue.artifacts?.find((artifact) => artifact.id === artifact_id);
    const document = artifact !== undefined && isDocument(artifact) ? artifact : undefined;
    entries.push({ document, label: STEP_LABELS[step], step });
  }
  return entries;
}

/** The page's label for a gate line, if this build draws its step. */
export function gateStepLabel(step: string | undefined): string | undefined {
  return step !== undefined && isDesignGateStep(step) ? STEP_LABELS[step] : undefined;
}

/** Whether this build draws a step word. A gate line's step is a plain string in the generated
 *  document, because a Dispatch newer than this build may gate another step, so this is where one
 *  it does not draw is left out rather than drawn without a name. */
function isDesignGateStep(step: string): step is DesignGateStep {
  return (DESIGN_GATE_STEPS as readonly string[]).includes(step);
}
