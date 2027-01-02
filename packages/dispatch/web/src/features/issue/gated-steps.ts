import type { ArtifactWithTrees, IssueDetails } from "@legion/contracts";
import { DESIGN_GATE_STEPS } from "@legion/contracts/legion-roles";

type DesignGateStep = (typeof DESIGN_GATE_STEPS)[number];

const STEP_LABELS: Record<DesignGateStep, string> = {
  criteria: "Verification",
  spec: "Spec",
};

export interface StepEntry {
  step: DesignGateStep;
  label: string;
  document: ArtifactWithTrees | undefined;
}

export function gatedStepEntries(issue: IssueDetails | undefined): StepEntry[] {
  if (issue?.approval_gate === undefined) return [];
  const entries: StepEntry[] = [];
  for (const { artifact_id, step } of issue.approval_gate) {
    if (step === undefined || !isDesignGateStep(step)) continue;
    const document =
      artifact_id === null
        ? undefined
        : issue.artifacts?.find((artifact) => artifact.id === artifact_id);
    entries.push({ document, label: STEP_LABELS[step], step });
  }
  return entries;
}

export function primaryStepEntry(document: ArtifactWithTrees): StepEntry {
  return { document, label: STEP_LABELS.spec, step: "spec" };
}

export function gateStepLabel(step: string | undefined): string | undefined {
  return step !== undefined && isDesignGateStep(step) ? STEP_LABELS[step] : undefined;
}

function isDesignGateStep(step: string): step is DesignGateStep {
  return (DESIGN_GATE_STEPS as readonly string[]).includes(step);
}
