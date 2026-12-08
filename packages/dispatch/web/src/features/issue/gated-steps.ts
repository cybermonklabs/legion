import { DESIGN_GATE_STEPS } from "@legion/contracts/legion-roles";

import { isDocument, primarySpec, roleDocument } from "../../api/issue-cache";
import type { ArtifactWithTrees, IssueDetails, Project } from "../../api/types";
import { issueProject } from "../../lib/issue-key";

/** A design-gate step this build draws: the steps a deployment gates. */
type DesignGateStep = (typeof DESIGN_GATE_STEPS)[number];

/** The document a design-gate step reviews, as the entry draws and links it: the fields the
 *  steps read of it, so an issue read that lists its artifacts without their authors - the new
 *  issue page's brief read - names the step's document as the whole read does. */
export type StepDocument = Pick<
  ArtifactWithTrees,
  "approval" | "id" | "issue_key" | "name" | "project" | "slug"
>;

/** The issue a step's document is read from: what `primarySpec` and `roleDocument` name it by,
 *  and what `isProjectRoot` judges, listing its artifacts in either read's shape: each document
 *  with the fields the steps read, and each file and picture, which the brief read answers with
 *  its identity alone and which no step reviews. */
type GatedIssue = Pick<
  IssueDetails,
  "parent" | "plan_artifact_id" | "primary_artifact_id" | "project" | "verification_artifact_id"
> & {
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

/** The document the issue holds for `step`, by the id the issue names for it, never by the
 *  document's role or name among `issue.artifacts`. */
function stepDocument(issue: GatedIssue, step: DesignGateStep): StepDocument | undefined {
  const document = step === "spec" ? primarySpec(issue) : roleDocument(issue, "verification");
  return document !== undefined && isDocument(document) ? document : undefined;
}

/** Whether the issue is a root of its own project, the issue that stands in the design gate: it
 *  has no parent, or its parent is an issue of another project (`issueProject`, the one
 *  key-to-project rule), which passes nothing on, so the issue is its own project's root. */
export function isProjectRoot(issue: { parent: string | null; project: string }): boolean {
  return issue.parent === null || issueProject(issue.parent) !== issue.project;
}

/**
 * The design-gate steps the issue's header draws, one for each step the project's deployment
 * gates, in the order the deployment published them. It is empty - which leaves the header its
 * one chip for the issue's primary document - until the project and the issue are both read, for
 * a project whose deployment gates nothing, and for an issue that is not a root of its project
 * (`isProjectRoot`), since only a root issue stands in the gate.
 *
 * A step word this build does not draw is left out rather than drawn without a name: a Dispatch
 * newer than this build may gate another step, and a Dispatch of the release before may still
 * answer `decisions`, a step that is gone.
 */
export function gatedStepEntries(
  project: Project | undefined,
  issue: GatedIssue | undefined
): StepEntry[] {
  const steps = project?.gated_steps;
  if (steps === undefined || steps === null || steps.length === 0) {
    return [];
  }
  if (issue === undefined || !isProjectRoot(issue)) {
    return [];
  }
  return steps
    .filter(isDesignGateStep)
    .map((step) => ({ step, label: STEP_LABELS[step], document: stepDocument(issue, step) }));
}

/** Whether this build draws a step word. `Project.gated_steps` is a list of plain strings in the
 *  generated document, because a Dispatch newer than this build may gate another step, so this is
 *  where one it does not draw is left out rather than drawn without a name. */
function isDesignGateStep(step: string): step is DesignGateStep {
  return (DESIGN_GATE_STEPS as readonly string[]).includes(step);
}
