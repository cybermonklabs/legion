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
      merged: ExperimentProofCount;
      graded: readonly ExperimentProofCount[];
      from: string;
      through: string;
    };

type Measure = ExperimentItem["grades"]["measures"][number];
type Added = NonNullable<Measure["added"]>;

const count = new Intl.NumberFormat();
const signed = (value: number) => (value > 0 ? `+${count.format(value)}` : count.format(value));

export function gradeAddedText(added: Added): string {
  const functions = added.build_functions === null ? "unknown" : signed(added.build_functions);
  const points = added.points === null ? "unknown" : signed(added.points);
  const start = added.covers_window
    ? ""
    : " The change starts at the window's first graded run: no push in the seven days before the window has a graded run.";
  return `Built functions ${functions} and points ${points} from ${windowTime(added.from)} to ${windowTime(added.through)} UTC.${start}`;
}

function mergedCount({ delivered }: ExperimentItem): ExperimentProofCount {
  return {
    id: "merged-proofs",
    label: "Merged pull requests that add a proof",
    value: delivered.proofs,
    reason: delivered.proofs === null ? (delivered.reason ?? "The answer gives no reason.") : null,
    detail:
      delivered.merges === null
        ? null
        : `Of ${count.format(delivered.merges)} merged pull request${delivered.merges === 1 ? "" : "s"}.`,
  };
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
    merged: mergedCount(item),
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
