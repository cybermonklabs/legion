import type { Artifact, ArtifactBlock, ReferenceTarget } from "@legion/contracts";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo } from "react";
import { useLocation } from "react-router-dom";
import { artifactBlocksQuery, heldIssueQuery } from "../../api/queries";
import type { PlanEntry } from "../../lib/plan-order";
import { EVENT_FRESH } from "../refs/reference-queries";
import { standsFailed } from "../refs/reference-target";
import {
  orderedPlanTasks,
  type PlanTask,
  planTaskKey,
  planTaskNamesQuery,
  planTasks,
} from "./plan-tasks";
import { childPlanTasks, planTreeQuery } from "./plan-tree";
import { keptByWords } from "./words";

export interface PlanBlocksRead {
  readonly data: readonly ArtifactBlock[] | undefined;
  readonly errorUpdateCount: number;
  readonly failed: boolean;
  readonly fetching: boolean;
  readonly retry: () => void;
}

export interface ChildPlansRead {
  readonly errorUpdateCount: number;
  readonly failed: boolean;
  readonly fetching: boolean;
  readonly retry: () => void;
}

export interface PlanSteps {
  readonly all: readonly PlanTask[];
  readonly blocks: PlanBlocksRead;
  readonly childPlans: ChildPlansRead;
  readonly entries: readonly PlanEntry<PlanTask>[];
  readonly failed: boolean;
  readonly kept: ReadonlySet<string> | undefined;
  readonly loading: boolean;
  readonly own: readonly PlanTask[];
  readonly pending: boolean;
  readonly targets: ReadonlyMap<string, ReferenceTarget>;
}

export function usePlanSteps(
  issueKey: string,
  artifact: Artifact | undefined,
  active: boolean
): PlanSteps {
  const blocks = useQuery({
    ...artifactBlocksQuery(artifact?.id ?? ""),
    enabled: artifact !== undefined,
  });
  const data = blocks.data;
  const own = useMemo(() => planTasks(artifact, data), [artifact, data]);
  const client = useQueryClient();
  const children = useQuery({ ...heldIssueQuery(client, issueKey), enabled: false }).data?.children;
  const childOrder = useMemo(() => (children ?? []).map((child) => child.key), [children]);
  const tree = useQuery({ ...planTreeQuery(issueKey), enabled: active && childOrder.length > 0 });
  const all = useMemo(
    () => [...own, ...childPlanTasks(issueKey, tree.data ?? [], childOrder)],
    [childOrder, issueKey, own, tree.data]
  );
  const entries = useMemo(() => orderedPlanTasks(all), [all]);
  const names = useMemo(() => planTaskNamesQuery(all), [all]);
  const named = useQuery({ ...names, ...EVENT_FRESH }).data;
  const targets = useMemo(
    () => new Map(named?.targets.map((target) => [target.ref, target])),
    [named]
  );
  const words = new URLSearchParams(useLocation().search).get("q");
  const kept = useMemo(
    () => keptByWords(all, words, (task) => targets.get(task.reference)?.name ?? "", planTaskKey),
    [all, targets, words]
  );
  const addressed = new URLSearchParams(useLocation().search).get("task") || undefined;
  const keptOrAddressed = useMemo(
    () =>
      kept === undefined ||
      addressed === undefined ||
      !all.some((task) => planTaskKey(task) === addressed)
        ? kept
        : new Set([...kept, addressed]),
    [addressed, all, kept]
  );
  const { errorUpdateCount, isError, isFetching, refetch } = blocks;
  const read = useMemo(
    () => ({
      data,
      errorUpdateCount,
      failed: isError,
      fetching: isFetching,
      retry: () => {
        void refetch();
      },
    }),
    [data, errorUpdateCount, isError, isFetching, refetch]
  );
  const childrenFailed = childOrder.length > 0 && standsFailed(tree);
  const { errorUpdateCount: childErrors, isFetching: childFetching, refetch: childRefetch } = tree;
  const childPlans = useMemo(
    () => ({
      errorUpdateCount: childErrors,
      failed: childrenFailed,
      fetching: childFetching,
      retry: () => {
        void childRefetch();
      },
    }),
    [childErrors, childFetching, childRefetch, childrenFailed]
  );
  return {
    all,
    blocks: read,
    childPlans,
    entries,
    failed: artifact !== undefined && blocks.isError,
    kept: keptOrAddressed,
    loading: artifact !== undefined && blocks.isPending,
    own,
    pending: childOrder.length > 0 && tree.isPending,
    targets,
  };
}
