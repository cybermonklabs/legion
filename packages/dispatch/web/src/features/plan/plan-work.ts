import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useRef } from "react";

import { legionIssueQuery } from "../../api/legion-issue";
import { type PlanItem, planItemsKey, planItemsQuery } from "../../api/plan-items";
import { issueStepsQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import { useCatchUp } from "../steps/StepsTab";
import { type StepTaskRows, stepTasks, stepVariant } from "../steps/steps-model";

export interface PlanWorkRow {
  readonly item: PlanItem | undefined;
  readonly runs: StepTaskRows | undefined;
}

type ExtraRow = PlanWorkRow & { readonly key: string; readonly title: string };

export interface JoinedPlanWork {
  readonly byBlock: ReadonlyMap<string, PlanWorkRow>;
  readonly extra: readonly ExtraRow[];
  readonly unmatched: readonly StepTaskRows[];
}

export function joinPlanWork(
  blocks: ReadonlySet<string>,
  items: readonly PlanItem[] | undefined,
  steps: readonly StepTaskRows[]
): JoinedPlanWork {
  const runsByTask = new Map(steps.map((task) => [task.task, task]));
  const byBlock = new Map<string, PlanWorkRow>();
  const extra: ExtraRow[] = [];
  for (const item of items ?? []) {
    const removed = item.kind === "owner" && Boolean(item.removed_at);
    const block = item.block_id;
    const runs =
      item.kind === "legion"
        ? runsByTask.get(item.item_id.slice(item.item_id.lastIndexOf("/") + 1))
        : undefined;
    if (runs !== undefined) runsByTask.delete(runs.task);
    if (!removed && block && blocks.has(block)) byBlock.set(block, { item, runs });
    else extra.push({ item, key: item.item_id, runs, title: item.title });
  }
  // A run of a task that left the plan is still a record, not a current task.
  const unmatched: StepTaskRows[] = [];
  for (const [task, runs] of runsByTask) {
    if (blocks.has(task) && !byBlock.has(task)) byBlock.set(task, { item: undefined, runs });
    else unmatched.push(runs);
  }
  return { byBlock, extra, unmatched };
}

const NO_STEPS: readonly StepTaskRows[] = [];

export function usePlanWork(issue: string, active = true) {
  const items = useQuery({ ...planItemsQuery(issue), enabled: active });
  const steps = useQuery({ ...issueStepsQuery(issue), enabled: false, retry: false });
  const queryClient = useQueryClient();
  useCatchUp(issue, active);
  const live = useQuery({ ...legionIssueQuery(issue), enabled: active }).data;
  const runsRevision = live?.runs_revision;
  const taskRevision = live?.task_state_revision;
  const planRevision = live?.plans_revision;
  const seen = useRef<
    | {
        issue: string;
        plans: number | undefined;
        runs: number | undefined;
        tasks: number | undefined;
      }
    | undefined
  >(undefined);
  useEffect(() => {
    if (
      !active ||
      (runsRevision === undefined && taskRevision === undefined && planRevision === undefined)
    )
      return;
    const last = seen.current;
    seen.current = { issue, plans: planRevision, runs: runsRevision, tasks: taskRevision };
    const targets = [];
    const previous = last?.issue === issue ? last : undefined;
    const planChanged = planRevision !== undefined && planRevision !== (previous?.plans ?? 0);
    if (planChanged || (last?.issue === issue && last.runs !== runsRevision)) {
      targets.push({ exact: true, queryKey: issueStepsQuery(issue).queryKey });
    }
    // The first snapshot can arrive after the HTTP read took its own snapshot.
    if (planChanged || (taskRevision !== undefined && taskRevision !== (previous?.tasks ?? 0))) {
      targets.push({ exact: true, queryKey: planItemsKey(issue) });
    }
    refreshQueries(queryClient, targets);
  }, [active, issue, planRevision, queryClient, runsRevision, taskRevision]);
  const answer = steps.data;
  return {
    items,
    steps,
    tasks: useMemo(() => (answer === undefined ? NO_STEPS : stepTasks(answer)), [answer]),
    variant: answer === undefined ? null : stepVariant(answer),
  };
}
