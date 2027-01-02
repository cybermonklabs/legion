import type { IssueComponentsInput } from "@legion/contracts";
import type {
  ArchitectureTree,
  ArchitectureTreeComponent,
  ArchitectureTreeDependency,
  ArchitectureTreeIssue,
  ArchitectureTreeIssueRef,
  ArchitectureTreeSource,
} from "@legion/contracts/dispatch-api-v2";
import { isIssueStatus, issueStatuses } from "../../../lib/issue-status";
import { compareTimestamps } from "../../../lib/timestamps";

export const STALE_AFTER_MS = 70 * 60_000;

export type ComponentTone =
  | "external"
  | "no-work"
  | "untouched"
  | "partial"
  | "done"
  | "done-with-gaps";

export type ComponentIndex = ReadonlyMap<string, ArchitectureTreeComponent>;

export function indexComponents(tree: Pick<ArchitectureTree, "components">): ComponentIndex {
  return new Map((tree.components ?? []).map((component) => [component.id, component]));
}

export function childComponents(
  components: readonly ArchitectureTreeComponent[],
  parent: string | null
): ArchitectureTreeComponent[] {
  return components.filter((component) => component.parent === parent);
}

export function dependencyEdges(
  component: Pick<ArchitectureTreeComponent, "dependencies" | "depends_on">
): readonly ArchitectureTreeDependency[] {
  return component.dependencies ?? (component.depends_on ?? []).map((id) => ({ id, kind: null }));
}

export type DependencyTarget = ArchitectureTreeDependency & { readonly title: string | undefined };

export function dependencyTargets(
  tree: Pick<ArchitectureTree, "components">,
  component: Pick<ArchitectureTreeComponent, "dependencies" | "depends_on">
): DependencyTarget[] {
  const titles = new Map((tree.components ?? []).map(({ id, title }) => [id, title]));
  return dependencyEdges(component).map(({ id, kind }) => ({ id, kind, title: titles.get(id) }));
}

export function dependents(
  tree: Pick<ArchitectureTree, "components">,
  id: string
): DependencyTarget[] {
  return (tree.components ?? []).flatMap((component) => {
    const edge = dependencyEdges(component).find((candidate) => candidate.id === id);
    return edge === undefined || component.id === id
      ? []
      : [{ id: component.id, kind: edge.kind, title: component.title }];
  });
}

export function descendantComponents(
  components: readonly ArchitectureTreeComponent[],
  id: string
): ArchitectureTreeComponent[] {
  const byParent = new Map<string | null, ArchitectureTreeComponent[]>();
  for (const component of components) {
    const siblings = byParent.get(component.parent);
    if (siblings === undefined) {
      byParent.set(component.parent, [component]);
    } else {
      siblings.push(component);
    }
  }
  const result: ArchitectureTreeComponent[] = [];
  const queue = [id];
  for (let cursor = 0; cursor < queue.length; cursor += 1) {
    for (const child of byParent.get(queue[cursor] as string) ?? []) {
      result.push(child);
      queue.push(child.id);
    }
  }
  return result;
}

export function componentTone(
  component: ArchitectureTreeComponent,
  components: readonly ArchitectureTreeComponent[]
): ComponentTone {
  if (component.external) {
    return "external";
  }
  if (component.total === 0) {
    return "no-work";
  }
  if (component.done === 0) {
    return "untouched";
  }
  if (component.done < component.total) {
    return "partial";
  }
  const gaps = descendantComponents(components, component.id).some(
    (descendant) => !descendant.external && descendant.total === 0
  );
  return gaps ? "done-with-gaps" : "done";
}

export function componentPath(index: ComponentIndex, id: string): ArchitectureTreeComponent[] {
  const path: ArchitectureTreeComponent[] = [];
  let current = index.get(id);
  while (current !== undefined && path.length <= index.size) {
    path.unshift(current);
    current = current.parent === null ? undefined : index.get(current.parent);
  }
  return path;
}

export type SourceState = "never-synced" | "stale" | "fresh";

export function sourceState(source: ArchitectureTreeSource, now: number): SourceState {
  if (source.last_commit === null || source.last_sync_at === null) {
    return "never-synced";
  }
  return now - new Date(source.last_sync_at).getTime() > STALE_AFTER_MS ? "stale" : "fresh";
}

export function distrustedSources(
  sources: readonly ArchitectureTreeSource[],
  now: number
): ReadonlySet<string> {
  return new Set(
    sources
      .filter((source) => source.last_error !== null || sourceState(source, now) === "stale")
      .map((source) => source.repo)
  );
}

function statusRank(status: string): number {
  return isIssueStatus(status) ? issueStatuses.indexOf(status) : issueStatuses.length;
}

export function splitWork(issues: readonly ArchitectureTreeIssue[]): {
  open: ArchitectureTreeIssue[];
  done: ArchitectureTreeIssue[];
} {
  const byActivity = (left: ArchitectureTreeIssue, right: ArchitectureTreeIssue) =>
    compareTimestamps(right.updated_at, left.updated_at) || left.key.localeCompare(right.key);
  const open = issues
    .filter((issue) => issue.status !== "done")
    .sort(
      (left, right) => statusRank(left.status) - statusRank(right.status) || byActivity(left, right)
    );
  const done = issues.filter((issue) => issue.status === "done").sort(byActivity);
  return { done, open };
}

export type ChildPlacement =
  | { kind: "here"; issue: ArchitectureTreeIssue }
  | { kind: "elsewhere"; component: string }
  | { kind: "not-architectural" }
  | { kind: "unassigned" }
  | { kind: "uncounted" };

export function placeChild(tree: ArchitectureTree, component: string, key: string): ChildPlacement {
  const here = (tree.components ?? [])
    .find((candidate) => candidate.id === component)
    ?.issues?.find((issue) => issue.key === key);
  if (here !== undefined) {
    return { issue: here, kind: "here" };
  }
  for (const candidate of tree.components ?? []) {
    if ((candidate.issues ?? []).some((issue) => issue.key === key)) {
      return { component: candidate.id, kind: "elsewhere" };
    }
  }
  if ((tree.not_architectural ?? []).some((issue) => issue.key === key)) {
    return { kind: "not-architectural" };
  }
  if ((tree.unassigned ?? []).some((issue) => issue.key === key)) {
    return { kind: "unassigned" };
  }
  return { kind: "uncounted" };
}

export function expansionStorageKey(project: string, component: string): string {
  return `dispatch.architecture.expanded:${project}:${component}`;
}

type Mutable<T> = { -readonly [K in keyof T]: T[K] };
type PredictedComponent = Mutable<Omit<ArchitectureTreeComponent, "issues">> & {
  issues: ArchitectureTreeIssue[];
};

export function predictTree(
  tree: ArchitectureTree,
  issue: ArchitectureTreeIssueRef,
  input: IssueComponentsInput,
  now: string
): ArchitectureTree {
  const isDone = issue.status === "done" ? 1 : 0;
  const components: PredictedComponent[] = (tree.components ?? []).map((component) => {
    const row = (component.issues ?? []).find((candidate) => candidate.key === issue.key);
    if (row === undefined) {
      return { ...component, issues: [...(component.issues ?? [])] };
    }
    const own = row.attached === "direct" ? 1 : 0;
    return {
      ...component,
      done: component.done - isDone,
      issues: (component.issues ?? []).filter((candidate) => candidate.key !== issue.key),
      own_done: component.own_done - isDone * own,
      own_total: component.own_total - own,
      total: component.total - 1,
    };
  });
  const index = new Map(components.map((component) => [component.id, component]));
  const notArchitectural = (tree.not_architectural ?? []).filter((row) => row.key !== issue.key);
  const unassigned = (tree.unassigned ?? []).filter((row) => row.key !== issue.key);
  const retired = (tree.retired_links ?? []).filter((row) => row.key !== issue.key);

  const rowBase = {
    external_links: [],
    key: issue.key,
    parent: null,
    priority: null,
    priority_from: null,
    resolved_priority: null,
    status: issue.status,
    title: issue.title,
    updated_at: now,
  };
  if (input.mode === "explicit") {
    const counted = new Set<string>();
    const count = (component: PredictedComponent, row: ArchitectureTreeIssue) => {
      counted.add(component.id);
      component.issues.push(row);
      component.total += 1;
      component.done += isDone;
      if (row.attached === "direct") {
        component.own_total += 1;
        component.own_done += isDone;
      }
    };
    for (const id of input.ids ?? []) {
      const target = index.get(id);
      if (target === undefined || counted.has(id)) {
        continue;
      }
      count(target, { ...rowBase, attached: "direct" });
      let parent = target.parent === null ? undefined : index.get(target.parent);
      while (parent !== undefined && !counted.has(parent.id)) {
        count(parent, { ...rowBase, attached: "contained", via: id });
        parent = parent.parent === null ? undefined : index.get(parent.parent);
      }
    }
  } else if (input.mode === "none") {
    notArchitectural.push({
      inherited_from: null,
      key: issue.key,
      reason: input.reason ?? "",
      status: issue.status,
      title: issue.title,
    });
  }
  return {
    ...tree,
    components,
    not_architectural: notArchitectural,
    retired_links: retired,
    totals: {
      ...tree.totals,
      components_without_work: components.filter(
        (component) => !component.external && component.total === 0
      ).length,
      not_architectural: notArchitectural.length,
      retired_links: retired.length,
      unassigned: unassigned.length,
    },
    unassigned,
  };
}
