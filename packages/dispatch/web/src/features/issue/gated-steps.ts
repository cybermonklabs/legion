import { DESIGN_GATE_STEPS } from "@legion/contracts/legion-roles";

import type { ArtifactWithTrees, IssueDetails } from "../../api/types";

type DesignGateStep = (typeof DESIGN_GATE_STEPS)[number];

export const STEP_LABELS: Record<DesignGateStep, string> = {
  criteria: "Verification",
  spec: "Spec",
};

export interface StepEntry {
  step: DesignGateStep;
  label: string;
  document: ArtifactWithTrees | undefined;
  holds?: boolean;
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
    const holds = issue.design_gates?.some((gate) => gate.step === step && gate.holds === true);
    entries.push({ document, label: STEP_LABELS[step], step, ...(holds ? { holds } : {}) });
  }
  return entries;
}

export function gateStepLabel(step: string | undefined): string | undefined {
  return step !== undefined && isDesignGateStep(step) ? STEP_LABELS[step] : undefined;
}

function isDesignGateStep(step: string): step is DesignGateStep {
  return (DESIGN_GATE_STEPS as readonly string[]).includes(step);
}
