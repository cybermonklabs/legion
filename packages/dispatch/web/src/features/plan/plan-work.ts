import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";

import { legionIssueQuery } from "../../api/legion-issue";
import { type PlanItem, planItemsKey, planItemsQuery } from "../../api/plan-items";
import { issueStepsQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import type { IssueSteps, StepRecord } from "../../api/types";
import { useRecordedStepRuns } from "../steps/StepRuns";
import { plannedStep, type StepTaskRows, stepRow, stepVariant } from "../steps/steps-model";

export interface PlanWorkRow {
  readonly item: PlanItem | undefined;
  readonly runs: StepTaskRows | undefined;
}

type ExtraRow = PlanWorkRow & { readonly key: string; readonly title: string };

export interface UnmatchedPlanRuns extends StepTaskRows {
  readonly key: string;
  readonly document: StepRecord["plan_document"];
}

export type PlanStepTask = NonNullable<IssueSteps["tasks"]>[number];

export interface JoinedPlanWork {
  readonly byBlock: ReadonlyMap<string, PlanWorkRow>;
  readonly extra: readonly ExtraRow[];
  readonly unmatched: readonly UnmatchedPlanRuns[];
}

export function joinPlanWork(
  blocks: ReadonlySet<string>,
  items: readonly PlanItem[] | undefined,
  steps: readonly PlanStepTask[]
): JoinedPlanWork {
  const selected = new Map<string, { document: StepRecord["plan_document"]; work: StepTaskRows }>();
  const unmatched = new Map<string, UnmatchedPlanRuns>();
  const byBlock = new Map<string, PlanWorkRow>();
  const extra: ExtraRow[] = [];
  for (const item of items ?? []) {
    const removed = item.kind === "owner" && Boolean(item.removed_at);
    const block = item.block_id;
    let runs: StepTaskRows | undefined;
    if (item.kind === "legion") {
      const task = item.item_id.slice(item.item_id.lastIndexOf("/") + 1);
      runs = {
        needs: null,
        planned: (item.steps ?? []).map(plannedStep),
        rows: [],
        task,
      };
      if (item.plan_document || !item.block_id) {
        selected.set(item.item_id, { document: item.plan_document ?? null, work: runs });
      }
      // C4 supplies planned roles and their states together with the item. The Steps read
      // supplies attempts only: the two responses can name different plan versions.
    }
    if (!removed && block && blocks.has(block)) byBlock.set(block, { item, runs });
    else extra.push({ item, key: item.item_id, runs, title: item.title });
  }
  for (const task of steps) {
    for (const record of task.steps ?? []) {
      const itemId = record.plan_id ? `${record.plan_id}/${task.task}` : undefined;
      const match = itemId === undefined ? undefined : selected.get(itemId);
      const document = record.plan_document ?? null;
      const sameDocument =
        match?.document?.artifact_id === document?.artifact_id &&
        match?.document?.version === document?.version;
      const row = stepRow(record);
      if (match !== undefined && sameDocument) {
        match.work.rows.push(row);
        continue;
      }
      const key = JSON.stringify([
        task.task,
        record.plan_id,
        document?.artifact_id,
        document?.version,
      ]);
      let group = unmatched.get(key);
      if (group === undefined) {
        group = { document, key, needs: null, planned: [], rows: [], task: task.task };
        unmatched.set(key, group);
      }
      group.rows.push(row);
    }
  }
  return { byBlock, extra, unmatched: [...unmatched.values()] };
}

const NO_STEPS: readonly PlanStepTask[] = [];

export function usePlanWork(issue: string, active = true) {
  const items = useQuery({ ...planItemsQuery(issue), enabled: active });
  const steps = useRecordedStepRuns(issue, active);
  const queryClient = useQueryClient();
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
    const runsChanged = runsRevision !== undefined && runsRevision !== (previous?.runs ?? 0);
    const tasksChanged = taskRevision !== undefined && taskRevision !== (previous?.tasks ?? 0);
    if (planChanged || runsChanged) {
      targets.push({ exact: true, queryKey: issueStepsQuery(issue).queryKey });
    }
    // A new step run can change a planned badge without changing the state of the whole task.
    if (planChanged || runsChanged || tasksChanged) {
      targets.push({ exact: true, queryKey: planItemsKey(issue) });
    }
    refreshQueries(queryClient, targets);
  }, [active, issue, planRevision, queryClient, runsRevision, taskRevision]);
  const answer = steps.data;
  return {
    items,
    steps,
    tasks: answer?.tasks ?? NO_STEPS,
    variant: answer === undefined ? null : stepVariant(answer),
  };
}
