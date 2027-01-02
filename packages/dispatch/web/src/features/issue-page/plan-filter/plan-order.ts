import type { Artifact } from "@legion/contracts";
import { documentOfNode } from "../issue-artifacts";
import type { NodeChip, TreeNode } from "../issue-tree";

/**
 * The Gantt chart's one order, over rows of its own type.
 *
 * The order keeps the Plan view's walk: begin with each row nothing depends on, in the order
 * handed over, place its dependencies in that same order, then place the row. A chain stays
 * together. Rows that depend on each other form one cycle, drawn as one line with no bar.
 *
 * The chart's layout is the timeline's (`gantt-rows.ts`' `GanttLayout`). The order is pure: no
 * React, reads or clock.
 */

/** A chart row. Estimates are whole minutes. */
export interface GanttRow {
  readonly key: string;
  readonly label: string;
  readonly estimate?: number;
  /** The keys of the rows this row is blocked by. */
  readonly dependsOn: readonly string[];
}

export interface GanttCycle {
  readonly kind: "cycle";
  readonly rows: readonly GanttRow[];
}

export type GanttEntry = GanttCycle | { readonly kind: "row"; readonly row: GanttRow };

export function neededIds(task: TreeNode): readonly string[] {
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

/** Rows in the chart's order, each once at its first place. A dependency on a key no row has
 *  gives no edge. */
export function planOrder(drawn: readonly GanttRow[]): readonly GanttEntry[] {
  const seen = new Set<string>();
  const nodes = drawn.filter((node) => {
    if (seen.has(node.key)) return false;
    seen.add(node.key);
    return true;
  });
  const at = new Map(nodes.map((node, index) => [node.key, index]));
  const needs = nodes.map((node) =>
    node.dependsOn.flatMap((key) => {
      const index = at.get(key);
      return index === undefined ? [] : [index];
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
  const entries: GanttEntry[] = [];
  const placed = new Set<number>();
  const place = (group: number): void => {
    if (placed.has(group)) return;
    placed.add(group);
    for (const before of [...(waitsOn.get(group) ?? [])].sort((one, other) => one - other)) {
      place(before);
    }
    const rows = (members.get(group) ?? []).flatMap((index) => {
      const node = nodes[index];
      return node === undefined ? [] : [node];
    });
    const alone = rows.length === 1 && (needs[group] ?? []).every((one) => one !== group);
    const first = rows[0];
    if (alone && first !== undefined) entries.push({ kind: "row", row: first });
    else entries.push({ kind: "cycle", rows });
  };
  for (const group of [...members.keys()].sort((one, other) => one - other)) {
    if (!waitedOn.has(group)) place(group);
  }
  return entries;
}
export function needsChip(task: TreeNode, needed: TreeNode): NodeChip | undefined {
  if (task.type !== "plan_task") return undefined;
  return task.chips.find((chip) => chip.localNeedId === needed.id);
}
