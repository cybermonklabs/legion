import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";

import { legionIssueQuery } from "../../api/legion-issue";
import { type PlanItem, planItemsKey, planItemsQuery } from "../../api/plan-items";
import { issueStepsQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import type { Artifact, IssueSteps, StepRecord } from "../../api/types";
import { useRecordedStepRuns } from "../steps/StepRuns";
import { plannedStep, type StepTaskRows, stepRow, stepVariant } from "../steps/steps-model";

export interface PlanWorkRow {
  readonly item: PlanItem | undefined;
  readonly runs: PlanRuns | undefined;
}

type ExtraRow = PlanWorkRow & { readonly key: string; readonly title: string };

interface PlanRuns extends Omit<StepTaskRows, "needs"> {
  recordedTask?: PlanStepTask;
}

export interface UnmatchedPlanRuns extends PlanRuns {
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
  steps: readonly PlanStepTask[],
  planDocument?: Pick<Artifact, "id" | "versions">
): JoinedPlanWork {
  const currentVersion = planDocument?.versions?.at(-1)?.number;
  let defaultPlan: { id: string; work: PlanRuns } | undefined;
  const unmatched = new Map<string, UnmatchedPlanRuns>();
  const byBlock = new Map<string, PlanWorkRow>();
  const extra: ExtraRow[] = [];
  let extraRuns:
    | Map<string, { document: NonNullable<StepRecord["plan_document"]>; work: PlanRuns }>
    | undefined;
  for (const item of items ?? []) {
    const removed = item.kind === "owner" && Boolean(item.removed_at);
    const block = item.block_id;
    let runs: PlanRuns | undefined;
    if (item.kind === "legion" && item.task_id) {
      runs = {
        planned: (item.steps ?? []).map(plannedStep),
        rows: [],
        task: item.task_id,
      };
      if (!block && item.task_id === "default" && !item.plan_document && item.plan_id) {
        defaultPlan = { id: item.plan_id, work: runs };
      }
      // The items read supplies planned badges; the steps read supplies recorded needs and runs.
    }
    if (!removed && block && blocks.has(block)) {
      byBlock.set(block, { item, runs });
    } else {
      extra.push({ item, key: item.item_id, runs, title: item.title });
      if (runs !== undefined && item.plan_document) {
        extraRuns ??= new Map();
        extraRuns.set(runs.task, { document: item.plan_document, work: runs });
      }
    }
  }
  const runsForDocumentTask = (
    taskId: string,
    artifactId: string,
    recordedTask?: PlanStepTask
  ): PlanRuns | undefined => {
    if (artifactId !== planDocument?.id || !blocks.has(taskId)) {
      // Legion can still be running the earlier document while Plan shows its replacement.
      const row = byBlock.get(taskId);
      if (
        row?.item?.kind === "legion" &&
        row.item.task_id === taskId &&
        row.item.plan_document?.artifact_id === artifactId
      ) {
        return row.runs;
      }
      const entry = extraRuns?.get(taskId);
      return entry?.document.artifact_id === artifactId ? entry.work : undefined;
    }
    const entry = byBlock.get(taskId);
    if (entry?.runs !== undefined) return entry.runs;
    const work: PlanRuns = {
      planned: recordedTask?.planned?.map(plannedStep) ?? [],
      rows: [],
      task: taskId,
    };
    byBlock.set(taskId, { item: entry?.item, runs: work });
    return work;
  };
  for (const task of steps) {
    // The task metadata is for the selected plan, not necessarily the version of a historical run.
    const taskDocument = task.document ?? null;
    const selected =
      taskDocument !== null
        ? runsForDocumentTask(task.task, taskDocument.artifact_id, task)
        : task.task === "default"
          ? defaultPlan?.work
          : undefined;
    if (selected !== undefined) selected.recordedTask = task;
    for (const record of task.steps ?? []) {
      const taskId = record.task;
      const document = record.plan_document ?? null;
      const row = stepRow(record);
      if (document !== null) {
        const work = runsForDocumentTask(taskId, document.artifact_id);
        if (work !== undefined) {
          const version =
            document.artifact_id === planDocument?.id
              ? currentVersion
              : (byBlock.get(taskId)?.item?.plan_document ?? extraRuns?.get(taskId)?.document)
                  ?.version;
          if (document.version !== version) row.planVersion = document.version;
          work.rows.push(row);
          continue;
        }
      }
      if (
        document === null &&
        taskId === "default" &&
        defaultPlan !== undefined &&
        defaultPlan.id === record.plan_id
      ) {
        defaultPlan.work.rows.push(row);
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
        group = { document, key, planned: [], rows: [], task: task.task };
        if (
          document !== null &&
          taskDocument !== null &&
          document.artifact_id === taskDocument.artifact_id &&
          document.version === taskDocument.version
        ) {
          group.recordedTask = task;
        }
        unmatched.set(key, group);
      }
      group.rows.push(row);
    }
  }
  return { byBlock, extra, unmatched: [...unmatched.values()] };
}

const NO_STEPS: readonly PlanStepTask[] = [];

export function usePlanWork(issue: string, active = true) {
  const queryClient = useQueryClient();
  const { data: live, isFetchedAfterMount: liveArrived } = useQuery({
    ...legionIssueQuery(issue),
    enabled: active,
  });
  const items = useQuery({ ...planItemsQuery(issue), enabled: active });
  const steps = useRecordedStepRuns(issue, active);
  const itemsRead = items.fetchStatus !== "idle" || items.isFetchedAfterMount;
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
    const previous = last?.issue === issue ? last : undefined;
    // Only a cached snapshot is known to precede the initial reads.
    const cachedBaseline = previous === undefined && !liveArrived;
    const targets = [];
    const planChanged = planRevision !== undefined && planRevision !== (previous?.plans ?? 0);
    const runsChanged = runsRevision !== undefined && runsRevision !== (previous?.runs ?? 0);
    const tasksChanged = taskRevision !== undefined && taskRevision !== (previous?.tasks ?? 0);
    if (!cachedBaseline && (planChanged || runsChanged)) {
      targets.push({ exact: true, queryKey: issueStepsQuery(issue).queryKey });
    }
    // A new step run can change a planned badge without changing the state of the whole task.
    // A cached baseline cannot vouch for items served from cache without a read.
    if ((!cachedBaseline || !itemsRead) && (planChanged || runsChanged || tasksChanged)) {
      targets.push({ exact: true, queryKey: planItemsKey(issue) });
    }
    refreshQueries(queryClient, targets);
  }, [
    active,
    issue,
    itemsRead,
    liveArrived,
    planRevision,
    queryClient,
    runsRevision,
    taskRevision,
  ]);
  const answer = steps.data;
  return {
    items,
    steps,
    tasks: answer?.tasks ?? NO_STEPS,
    variant: answer === undefined ? null : stepVariant(answer),
  };
}
