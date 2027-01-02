import { useQuery } from "@tanstack/react-query";
import type { Selection } from "../../../../shared/contract";
import { windowTime } from "./answer-time";
import {
  type ExperimentItem,
  experimentItemQuery,
  isExperimentScope,
  itemPath,
} from "./item-query";

export type ExperimentProofCount = {
  id: string;
  label: string;
  value: number | null;
  reason: string | null;
  detail: string | null;
};

export type ExperimentProofCounts =
  | { state: "loading" }
  | { state: "unread"; reason: string }
  | { state: "failed"; error: string }
  | {
      state: "ready";
      delivered: readonly ExperimentProofCount[];
      graded: readonly ExperimentProofCount[];
      from: string;
      through: string;
    };

type Measure = ExperimentItem["grades"]["measures"][number];
type Added = NonNullable<Measure["added"]>;
export type CountName = keyof ExperimentItem["proofs"];
type GraderCount = ExperimentItem["proofs"][CountName];

const count = new Intl.NumberFormat();
/** Each grader count as the page names it. */
export const countNames: Record<CountName, { one: string; many: string; label: string }> = {
  points: { one: "point theorem", many: "point theorems", label: "Point theorems added" },
  functions: { one: "proved function", many: "proved functions", label: "Proved functions added" },
};
const signed = (value: number) => (value > 0 ? `+${count.format(value)}` : count.format(value));

export function gradeAddedText(added: Added): string {
  const functions = added.build_functions === null ? "unknown" : signed(added.build_functions);
  const points = added.points === null ? "unknown" : signed(added.points);
  const start = added.covers_window
    ? ""
    : " The change starts at the window's first graded run: no push in the seven days before the window has a graded run.";
  return `Built functions ${functions} and points ${points} from ${windowTime(added.from)} to ${windowTime(added.through)} UTC.${start}`;
}

/**
 * Where a grader count starts and ends, of the release's total at its end, and for proved
 * functions how many of them are linked and how many functions the grader could not judge.
 */
export function countDetail(graded: GraderCount) {
  const of = graded.total === null ? "" : ` of ${count.format(graded.total)}`;
  const span =
    graded.start !== null && graded.end !== null
      ? `From ${count.format(graded.start)} to ${count.format(graded.end)}${of}`
      : graded.end !== null
        ? `${count.format(graded.end)}${of} at the window's last graded reading`
        : "No graded reading in the window";
  if (!("linked" in graded) || graded.linked === null || graded.unmeasured === null) return span;
  return `${span}; ${count.format(graded.linked)} of them linked, ${count.format(graded.unmeasured)} not judged`;
}

function deliveredCounts({ proofs }: ExperimentItem): ExperimentProofCount[] {
  return (["points", "functions"] as const).map((kind) => {
    const graded = proofs[kind];
    return {
      id: `delivered-proofs:${kind}`,
      label: countNames[kind].label,
      value: graded.added,
      reason: graded.added === null ? (graded.reason ?? "The answer gives no reason.") : null,
      detail: countDetail(graded),
    };
  });
}

function gradedCounts({ grades }: ExperimentItem): ExperimentProofCount[] {
  if (grades.measures.length === 0)
    return [
      {
        id: "graded-proofs",
        label: "Built functions the grader adds",
        value: null,
        reason: grades.reason ?? "No grade measure is listed for this window.",
        detail: null,
      },
    ];
  return grades.measures.map(({ measure, added, reason }) => {
    const value = added?.build_functions ?? null;
    return {
      id: `graded-proofs:${measure}`,
      label: `Built functions the grader adds (${measure})`,
      value,
      reason:
        value === null
          ? (reason ?? grades.reason ?? "The window has no graded run to count from.")
          : null,
      detail: added === null ? null : gradeAddedText(added),
    };
  });
}

export function experimentProofCounts(item: ExperimentItem): ExperimentProofCounts {
  return {
    state: "ready",
    delivered: deliveredCounts(item),
    graded: gradedCounts(item),
    from: item.window.from,
    through: item.window.to,
  };
}

export function useExperimentProofCounts(
  selection: Selection,
  enabled = true
): ExperimentProofCounts {
  const { scope } = selection;
  const readable = isExperimentScope(scope) && itemPath(scope) !== null;
  const query = useQuery(experimentItemQuery(selection, enabled && readable));
  if (!readable)
    return {
      state: "unread",
      reason:
        scope.kind === "experiments"
          ? `The counts are read for one experiment at a time: choose one of the ${scope.ids.length}.`
          : "The scope selects no experiment.",
    };
  if (query.data) return experimentProofCounts(query.data);
  if (query.error) return { state: "failed", error: query.error.message };
  return { state: "loading" };
}
