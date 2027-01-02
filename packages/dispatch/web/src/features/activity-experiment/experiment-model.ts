export type RunState =
  | "still"
  | "grade_failed"
  | "check_failed"
  | "waiting_grade"
  | "working"
  | "graded"
  | "ended";

export interface Run {
  readonly key: string;
  readonly title: string;
  readonly state: RunState;
  readonly startedAt: string;
  readonly lastStepAt: string;
  readonly endedAt: string | null;
  readonly agents: number;
  readonly agentHours: number;
  readonly usd: number | null;
  readonly usdReason: string | null;
  readonly functions: number | null;
  readonly pull: number | null;
  readonly waitsOn: string;
  readonly who: string;
}

export type GradeState = "graded" | "failed" | "running";

export interface GradeRun {
  readonly at: string;
  readonly state: GradeState;
  readonly functions: number | null;
  readonly reason: string | null;
}

export interface MergeBucket {
  readonly from: string;
  readonly proof: number;
  readonly other: number;
}

export interface RoleSplit {
  readonly role: string;
  readonly agents: number;
  readonly hours: number;
  readonly idleShare: number;
  readonly usd: number;
  readonly usdMissing: number;
}

export interface TimePart {
  readonly name: string;
  readonly hours: number;
  readonly tone: "work" | "wait" | "still" | "other";
}

export interface ToolTime {
  readonly name: string;
  readonly hours: number;
}

export interface Arm {
  readonly experiment: string;
  readonly project: string;
  readonly window: { readonly from: string; readonly to: string };
  readonly dataAt: string;
  readonly functions: number;
  readonly functionsTotal: number;
  readonly functionsBefore: number;
  readonly recordFunctions: number;
  readonly recordAt: string;
  readonly grades: readonly GradeRun[];
  readonly merges: readonly MergeBucket[];
  readonly sessions: number;
  readonly unpricedSessions: number;
  readonly roles: readonly RoleSplit[];
  readonly time: readonly TimePart[];
  readonly waitCausesMissing: string;
  readonly tools: readonly ToolTime[];
  readonly runs: readonly Run[];
}

export interface ArmSummary {
  readonly added: number;
  readonly merged: number;
  readonly proofMerges: number;
  readonly graded: number;
  readonly waitingGrade: number;
  readonly still: readonly Run[];
  readonly gradeFailures: number;
  readonly agentHours: number;
  readonly usdRecorded: number;
  readonly usdComplete: boolean;
  readonly perProofHours: number | null;
  readonly perProofUsd: number | null;
}

const MERGED: Readonly<Record<RunState, boolean>> = {
  still: false,
  grade_failed: true,
  check_failed: false,
  waiting_grade: true,
  working: false,
  graded: true,
  ended: false,
};

export function summarize(arm: Arm): ArmSummary {
  const merged = arm.runs.filter((run) => MERGED[run.state]);
  const agentHours = arm.runs.reduce((sum, run) => sum + run.agentHours, 0);
  const usdRecorded = arm.runs.reduce((sum, run) => sum + (run.usd ?? 0), 0);
  const usdComplete = arm.unpricedSessions === 0 && arm.runs.every((run) => run.usd !== null);
  const added = arm.functions - arm.functionsBefore;
  return {
    added,
    merged: arm.merges.reduce((sum, bucket) => sum + bucket.proof + bucket.other, 0),
    proofMerges: merged.length,
    graded: arm.runs.filter((run) => run.state === "graded").length,
    waitingGrade: arm.runs.filter((run) => run.state === "waiting_grade").length,
    still: arm.runs.filter((run) => run.state === "still"),
    gradeFailures: arm.grades.filter((grade) => grade.state === "failed").length,
    agentHours,
    usdRecorded,
    usdComplete,
    perProofHours: added > 0 ? agentHours / added : null,
    perProofUsd: added > 0 && usdComplete ? usdRecorded / added : null,
  };
}

export const RUN_GROUPS: readonly { readonly state: RunState; readonly title: string }[] = [
  { state: "still", title: "Standing still" },
  { state: "grade_failed", title: "Grader failed" },
  { state: "check_failed", title: "Check failed" },
  { state: "waiting_grade", title: "Merged, waits for the grader" },
  { state: "working", title: "Working" },
  { state: "graded", title: "Graded" },
  { state: "ended", title: "Closed without a merge" },
];

export function hoursBetween(from: string, to: string): number {
  return (Date.parse(to) - Date.parse(from)) / 3_600_000;
}
