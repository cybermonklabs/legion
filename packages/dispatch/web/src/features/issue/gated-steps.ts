import { DESIGN_GATE_STEPS } from "@legion/contracts/legion-roles";

import { primarySpec, roleDocument } from "../../api/issue-cache";
import type { ArtifactWithTrees, IssueDetails, Project } from "../../api/types";
import { issueProject } from "../../lib/issue-key";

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

/** The document the issue holds for `step`, by the id the issue names for it, never by the
 *  document's role or name among `issue.artifacts`. */
function stepDocument(issue: IssueDetails, step: DesignGateStep): ArtifactWithTrees | undefined {
  switch (step) {
    case "spec":
      return primarySpec(issue);
    case "criteria":
      return roleDocument(issue, "verification");
  }
}

/** Whether the issue is a root of its own project, the issue that stands in the design gate: it
 *  has no parent, or its parent is an issue of another project (`issueProject`, the one
 *  key-to-project rule), which passes nothing on, so the issue is its own project's root. */
export function isProjectRoot(issue: { parent: string | null; project: string }): boolean {
  return issue.parent === null || issueProject(issue.parent) !== issue.project;
}

/**
 * The design-gate steps the issue's header and the sidebar's Review group draw: one for each
 * step the issue stands in. The issue read's own gates (`design_gates`) are the first source -
 * each names its step, the document that step reviews and whether the gate holds the tree on it
 * - and the project's published steps are the second, for a read that carries no gate of its
 * own, where the document is the issue's role document for the step and no step holds. It is
 * empty - which leaves the header its one chip for the issue's primary document - until the
 * issue is read, and for an issue in no gate whose project gates nothing.
 *
 * An issue that carries gates of its own draws them wherever it stands in the tree: INFRA-481
 * is a child and is gated, and its Review named no gated document and never said "The tree
 * waits on its approval" while only a project's root drew any (the triage's item 10; the
 * design's 11.2, Review). The project's published steps are the root's alone: they say what a
 * tree is gated on, and a child that stands in none of them is in no gate.
 *
 * A step word this build does not draw is left out rather than drawn without a name: a Dispatch
 * newer than this build may gate another step, and a Dispatch of the release before may still
 * answer `decisions`, a step that is gone.
 */
export function gatedStepEntries(
  project: Project | undefined,
  issue: IssueDetails | undefined
): StepEntry[] {
  if (issue === undefined) {
    return [];
  }
  // The issue read's own gates, where it carries any: each names the step, the document that
  // step reviews by its id, and whether the gate holds the tree on it. They are the steps this
  // issue stands in, which the project's list cannot say - the deployment gates a step, the
  // daemon holds a tree on it - and they name the document even where the issue's roles do not
  // (step 9's review, fix 13; the design's 11.2, Review).
  const gates = issue.design_gates ?? [];
  if (gates.length > 0) {
    return specFirst(
      gates
        .filter((gate) => isDesignGateStep(gate.step))
        .map((gate) => ({
          document:
            issue.artifacts?.find((artifact) => artifact.id === gate.artifact_id) ??
            stepDocument(issue, gate.step as DesignGateStep),
          holds: gate.holds === true,
          label: STEP_LABELS[gate.step as DesignGateStep],
          step: gate.step as DesignGateStep,
        }))
    );
  }
  // The project's published steps say what a tree is gated on, so they are the root's: a child
  // that carries no gate of its own stands in none of them.
  const steps = isProjectRoot(issue) ? project?.gated_steps : undefined;
  if (steps === undefined || steps === null || steps.length === 0) {
    return [];
  }
  return specFirst(
    steps.filter(isDesignGateStep).map((step) => ({
      document: stepDocument(issue, step),
      holds: false,
      label: STEP_LABELS[step],
      step,
    }))
  );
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

/** Whether `step` is a step word this build draws: one of `DESIGN_GATE_STEPS`, so a key of
 *  `STEP_LABELS`. A step word can be one this build does not draw, because a Dispatch newer than
 *  this build may gate another step and one of the release before may still answer
 *  `decisions`: `Project.gated_steps` is a list of plain strings in the generated document, and
 *  an Inbox row's gate names each step as a plain string (`ApprovalGateLine`). */
export function isDesignGateStep(step: string): step is DesignGateStep {
  return (DESIGN_GATE_STEPS as readonly string[]).includes(step);
}
