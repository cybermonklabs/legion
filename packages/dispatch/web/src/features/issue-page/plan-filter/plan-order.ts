import type { Artifact } from "../../../api/types";
import { documentOfNode } from "../issue-artifacts";
import type { NodeChip, TreeNode } from "../issue-tree";

export interface PlanStep {
  readonly kind: "step";
  readonly task: TreeNode;
}

export interface PlanCycle {
  readonly kind: "cycle";
  readonly tasks: readonly TreeNode[];
}

export type PlanEntry = PlanCycle | PlanStep;

function neededIds(task: TreeNode): readonly string[] {
  if (task.type !== "plan_task") return [];
  let ids: Set<string> | undefined;
  for (const { localNeedId } of task.chips) {
    if (localNeedId === undefined) continue;
    ids ??= new Set();
    ids.add(localNeedId);
  }
  return ids === undefined ? [] : [...ids];
}

export function taskDocumentIds(
  tasks: readonly TreeNode[],
  artifacts: ReadonlyMap<string, Artifact>
): readonly string[] {
  return [
    ...new Set(
      tasks.flatMap((task) => {
        const held = documentOfNode(task.id, artifacts);
        return held === undefined ? [] : [held.artifact.id];
      })
    ),
  ];
}

export function writtenOrder(
  tasks: readonly TreeNode[],
  artifacts: ReadonlyMap<string, Artifact>,
  written: ReadonlyMap<string, readonly string[]>
): readonly TreeNode[] {
  const places = new Map<string, number>();
  let place = 0;
  for (const [id, blocks] of written) {
    for (const block of blocks) {
      places.set(`${id} ${block}`, place);
      place += 1;
    }
  }
  const placeOf = (task: TreeNode): number => {
    const held = documentOfNode(task.id, artifacts);
    const at = held === undefined ? undefined : places.get(`${held.artifact.id} ${held.blockId}`);
    return at ?? Number.POSITIVE_INFINITY;
  };
  return tasks
    .map((task, index) => ({ index, place: placeOf(task), task }))
    .sort((one, other) =>
      one.place === other.place ? one.index - other.index : one.place - other.place
    )
    .map((held) => held.task);
}

export function planOrder(drawn: readonly TreeNode[]): readonly PlanEntry[] {
  const seen = new Set<string>();
  const nodes = drawn.filter((node) => {
    if (seen.has(node.id)) return false;
    seen.add(node.id);
    return true;
  });
  const at = new Map(nodes.map((node, index) => [node.id, index]));
  const needs = nodes.map((node) =>
    neededIds(node).flatMap((needed) => {
      const index = at.get(needed);
      return index === undefined || nodes[index]?.type !== "plan_task" ? [] : [index];
    })
  );
  const reaches = nodes.map((_node, from) => {
    const found = new Set<number>();
    const walking = [...(needs[from] ?? [])];
    while (walking.length > 0) {
      const next = walking.pop();
      if (next === undefined || found.has(next)) continue;
      found.add(next);
      walking.push(...(needs[next] ?? []));
    }
    return found;
  });
  const groupOf = nodes.map((_node, index) => {
    let earliest = index;
    for (const other of reaches[index] ?? []) {
      if (other < earliest && reaches[other]?.has(index) === true) earliest = other;
    }
    return earliest;
  });
  const members = new Map<number, number[]>();
  groupOf.forEach((group, index) => {
    const held = members.get(group);
    if (held === undefined) members.set(group, [index]);
    else held.push(index);
  });
  const waitsOn = new Map<number, Set<number>>();
  const waitedOn = new Set<number>();
  needs.forEach((needed, index) => {
    const group = groupOf[index] ?? index;
    for (const one of needed) {
      const before = groupOf[one] ?? one;
      if (before === group) continue;
      const waiting = waitsOn.get(group) ?? new Set<number>();
      waiting.add(before);
      waitsOn.set(group, waiting);
      waitedOn.add(before);
    }
  });
  const entries: PlanEntry[] = [];
  const placed = new Set<number>();
  const place = (group: number): void => {
    if (placed.has(group)) return;
    placed.add(group);
    for (const before of [...(waitsOn.get(group) ?? [])].sort((one, other) => one - other)) {
      place(before);
    }
    const tasks = (members.get(group) ?? []).flatMap((index) => {
      const node = nodes[index];
      return node === undefined ? [] : [node];
    });
    const alone = tasks.length === 1 && (needs[group] ?? []).every((one) => one !== group);
    const first = tasks[0];
    if (alone && first !== undefined) entries.push({ kind: "step", task: first });
    else entries.push({ kind: "cycle", tasks });
  };
  for (const group of [...members.keys()].sort((one, other) => one - other)) {
    if (!waitedOn.has(group)) place(group);
  }
  return entries;
}

export interface PlanBar {
  readonly kind: "bar";
  readonly needs: readonly TreeNode[];
  readonly start: number;
  readonly task: TreeNode;
}

export type PlanChartRow = PlanBar | PlanCycle;

export interface PlanChart {
  readonly end: number;
  readonly rows: readonly PlanChartRow[];
}

export function planChart(entries: readonly PlanEntry[]): PlanChart {
  const ends = new Map<string, number>();
  const tasks = new Map<string, TreeNode>();
  const endOf = (ids: readonly string[]): number =>
    Math.max(0, ...ids.map((id) => ends.get(id) ?? 0));
  const rows = entries.map((entry): PlanChartRow => {
    if (entry.kind === "cycle") {
      const inside = new Set(entry.tasks.map((task) => task.id));
      const start = endOf(
        entry.tasks.flatMap((task) => neededIds(task).filter((id) => !inside.has(id)))
      );
      for (const task of entry.tasks) {
        ends.set(task.id, start + 1);
        tasks.set(task.id, task);
      }
      return entry;
    }
    const needs = neededIds(entry.task).flatMap((id) => {
      const needed = tasks.get(id);
      return needed === undefined ? [] : [needed];
    });
    const start = endOf(needs.map((needed) => needed.id));
    ends.set(entry.task.id, start + 1);
    tasks.set(entry.task.id, entry.task);
    return { kind: "bar", needs, start, task: entry.task };
  });
  return { end: Math.max(1, ...ends.values()), rows };
}

export function needsChip(task: TreeNode, needed: TreeNode): NodeChip | undefined {
  if (task.type !== "plan_task") return undefined;
  return task.chips.find((chip) => chip.localNeedId === needed.id);
}
