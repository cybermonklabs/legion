import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo } from "react";
import { useLocation } from "react-router-dom";

import { artifactBlocksQuery, heldIssueQuery } from "../../api/queries";
import type { Artifact, ReferenceTarget } from "../../api/types";
import { EVENT_FRESH } from "../refs/reference-target";
import type { PlanEntry } from "./plan-order";
import {
  orderedPlanTasks,
  type PlanTask,
  planTaskKey,
  planTaskNamesQuery,
  planTasks,
} from "./plan-tasks";
import { childPlanTasks, planTreeQuery } from "./plan-tree";
import { keptByWords } from "./words";

export interface PlanSteps {
  readonly all: readonly PlanTask[];
  readonly entries: readonly PlanEntry<PlanTask>[];
  readonly failed: boolean;
  readonly kept: ReadonlySet<string> | undefined;
  readonly loading: boolean;
  readonly order: readonly string[];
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
  const data = blocks.isError ? undefined : blocks.data;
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
  const order = useMemo(
    () =>
      entries.flatMap((entry) =>
        (entry.kind === "row" ? [entry.row] : entry.rows).map((task) => planTaskKey(task))
      ),
    [entries]
  );
  const names = useMemo(() => planTaskNamesQuery(all), [all]);
  const named = useQuery({ ...names, ...EVENT_FRESH }).data;
  const targets = useMemo(
    () => new Map(named?.targets.map((target) => [target.ref, target])),
    [named]
  );
  const words = new URLSearchParams(useLocation().search).get("q");
  const kept = useMemo(
    () =>
      keptByWords(
        all,
        words,
        (task) => task.words ?? targets.get(task.reference)?.name ?? "",
        planTaskKey
      ),
    [all, targets, words]
  );
  return {
    all,
    entries,
    failed: artifact !== undefined && blocks.isError,
    kept,
    loading: artifact !== undefined && blocks.isPending,
    order,
    own,
    pending: childOrder.length > 0 && tree.isPending,
    targets,
  };
}
