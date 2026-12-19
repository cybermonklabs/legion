import type { Artifact } from "../../../api/types";
import { parseNodeReference } from "../../refs/routes";
import { documentOfNode } from "../issue-artifacts";
import type { NodeChip, TreeNode } from "../issue-tree";
import { BLOCK_ATTRIBUTE_LABELS } from "../page-words";
import { blockNodeId } from "../statement-rules";
import { axisOf, dayEnd, type GanttAxis, HOUR, MINUTE, wallClock } from "./gantt-time";

/**
 * The Gantt chart's one order and one layout, over rows of its own type.
 *
 * The order keeps the Plan view's walk: begin with each row nothing depends on, in the order
 * handed over, place its dependencies in that same order, then place the row. A chain stays
 * together. Rows that depend on each other form one cycle, drawn as one line with no bar.
 *
 * The layout works out each row's times from its dependencies, whatever the order of the
 * entries. A cycle's members plan from their dependencies outside the cycle. Missing keys
 * give no edge. The axis spans the drawn shapes, now and the end of the due day in the reader's
 * time zone, on the local-time calendar of `gantt-time.ts`. Both functions are pure: no React,
 * reads or clock.
 */

/** A chart row. Estimates are whole minutes; times are epoch milliseconds. */
export interface GanttRow {
  readonly key: string;
  readonly label: string;
  readonly estimate?: number;
  readonly start?: number;
  readonly end?: number;
  /** The keys of the rows this row is blocked by. */
  readonly dependsOn: readonly string[];
  /** The start to plan from when blocked by nothing; now when absent. */
  readonly plansFrom?: number;
  /** No longer open, even without an actual end: the default that carries it has ended, or the
   *  issue has closed while its steps read stands refused. */
  readonly ended?: boolean;
  /** Where the issue closed, on the row of a task that never ran: neither it nor the default that
   *  carries it has a record. No longer open, with no end and no plan. */
  readonly closed?: number;
}

export interface GanttCycle {
  readonly kind: "cycle";
  readonly rows: readonly GanttRow[];
}

export type GanttEntry = GanttCycle | { readonly kind: "row"; readonly row: GanttRow };

/** The document part of a block node's id, `<slug>#b-<block id>` (`statement-rules.ts`'s
 *  `blockNodeId`), and `""` for a node that is no block of a document. */
function documentOf(id: string): string {
  const at = id.lastIndexOf("#b-");
  return at === -1 ? "" : id.slice(0, at);
}

/** One chip's needs target, shared by `neededIds` and `needsChip`. */
function neededId(task: TreeNode, chip: NodeChip): string | undefined {
  if (task.type !== "plan_task" || chip.label !== BLOCK_ATTRIBUTE_LABELS.needs) return undefined;
  const route = parseNodeReference(chip.ref);
  const block = route !== undefined && "block" in route ? route.block : undefined;
  return block === undefined ? undefined : blockNodeId(documentOf(task.id), block.id);
}

/**
 * Needs chips name tasks in the node's own document. A pin or the reference's spelling of its
 * document changes no target: block ids are unique within the document alone. Other chips
 * (citations and also-under, for example) give no dependency. Each target occurs once.
 */
export function neededIds(task: TreeNode): readonly string[] {
  return [
    ...new Set(
      task.chips.flatMap((chip) => {
        const id = neededId(task, chip);
        return id === undefined ? [] : [id];
      })
    ),
  ];
}

/**
 * The documents the plan's tasks are blocks of (`issue-artifacts.ts`'s `documentOfNode`, which
 * reads a block node's id against the issue's artifacts by slug), each once, in the order of its
 * first task in `tasks`: the documents whose block lists give the plan's own order
 * (`writtenOrder`). A node that is no block of a document the issue holds names none.
 */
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

/**
 * `tasks` in the order the plan is written in, which is the plan's own order: the order
 * `planOrder` follows wherever the `needs` leave it a choice. The Plan filter's view hands the
 * tasks over grouped by the statement each one serves, which is the spec's order and not the
 * plan's, so the view hands them to `planOrder` through this.
 *
 * `written` holds the block ids of each document the tasks are blocks of, by the document's id,
 * in the order the document writes them, as the page's blocks read holds them (`useIssueTree.ts`
 * reads them under the same key, so the view sends no request of its own). The documents stand
 * in the map's own order, and a document whose read has not answered is not in it: a task the
 * page holds no place for - its document unread or not the issue's, its block not in the list -
 * keeps the place `tasks` gives it, after the rest.
 */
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
  // What each node needs, by index. A need naming a task this plan does not hold is no edge,
  // and puts the task under no order.
  const needs = nodes.map((node) =>
    node.dependsOn.flatMap((key) => {
      const index = at.get(key);
      return index === undefined ? [] : [index];
    })
  );
  // Every task each task needs, through the rest as well as directly, which is what tells a
  // cycle from a chain: a task is in a cycle with every task it needs that needs it back.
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
  // The group each task is in, named by the earliest task in it: a task on its own, or every
  // task of one cycle, which all answer to the same name because needing each other both ways
  // holds between every pair of them.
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
  // Which groups each group waits on, and every group some other group waits on. An edge inside
  // one group is no wait: that is what being one group means.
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
  // The order is a depth-first walk that places the groups a group needs, each the same way,
  // before the group itself, so a need stands above the first group that needs it, past only
  // that group's other needs, and a chain reads down the page. It starts from each group no other
  // group needs, in the plan's own order, and takes the groups one needs in that order too. A
  // group placed already keeps its place. Every group is reached from a start, since groups never
  // wait on each other in a circle: the tasks of such a circle would be one group.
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
/** One shape on the time axis. */
export interface GanttSpan {
  readonly from: number;
  readonly to: number;
}

/** Why a row draws no planned bar, in the order `planChart` tests: an unknown dependency end; a
 *  task that never ran on a closed issue, at the close; its own end with no start, at that end; no
 *  estimate; else, for a row that is ended with no end and no planned start - a task with an
 *  estimate and no record of its own, carried by a default that has ended or on an issue closed
 *  while its steps read stands refused - no time recorded for it. */
export type GanttReason =
  | { readonly kind: "waits"; readonly key: string }
  | { readonly kind: "no-start"; readonly end: number }
  | { readonly kind: "not-run"; readonly closed: number }
  | { readonly kind: "no-time" }
  | { readonly kind: "no-estimate" };

export interface GanttBars {
  readonly kind: "row";
  readonly row: GanttRow;
  readonly actual?: GanttSpan;
  readonly planned?: GanttSpan;
  readonly overrun?: GanttSpan;
  readonly end?: number;
  readonly reason?: GanttReason;
}

export type GanttLine = GanttBars | GanttCycle;

export interface GanttArrow {
  readonly from: string;
  readonly fromAt: number;
  readonly to: string;
  readonly toAt: number;
  readonly warning: boolean;
}

export interface GanttLayout {
  readonly arrows: readonly GanttArrow[];
  readonly axis: GanttAxis;
  readonly due?: number;
  readonly now: number;
  readonly rows: readonly GanttLine[];
}

export interface GanttOptions {
  readonly due?: string | undefined;
  readonly now: number;
  readonly ticks: number;
  readonly timeZone: string;
}

interface RowTimes {
  readonly end?: number;
  readonly open: boolean;
  readonly plannedEnd?: number;
  readonly start?: number;
}

/** The latest end when all are known; minus infinity when there are none. */
function latest(ends: readonly (number | undefined)[]): number | undefined {
  let found = Number.NEGATIVE_INFINITY;
  for (const end of ends) {
    if (end === undefined) return undefined;
    found = Math.max(found, end);
  }
  return found;
}

/** The chart's shapes, arrows and local-time axis, at the caller's clock. */
export function planChart(entries: readonly GanttEntry[], options: GanttOptions): GanttLayout {
  const { now } = options;
  const all = entries.flatMap((entry) => (entry.kind === "row" ? [entry.row] : entry.rows));
  const rowOf = new Map<string, GanttRow>();
  for (const row of all) if (!rowOf.has(row.key)) rowOf.set(row.key, row);
  const drawnAt = new Map([...rowOf.keys()].map((key, index) => [key, index]));
  const cycleOf = new Map<string, number>();
  entries.forEach((entry, index) => {
    if (entry.kind === "cycle") for (const row of entry.rows) cycleOf.set(row.key, index);
  });
  // A missing row, the row itself or a member of its own cycle gives no dependency here.
  const dependenciesOf = (row: GanttRow): readonly string[] => {
    const cycle = cycleOf.get(row.key);
    return row.dependsOn.filter(
      (key) =>
        key !== row.key && rowOf.has(key) && (cycle === undefined || cycleOf.get(key) !== cycle)
    );
  };
  // Work out each row once, recursively, so entry order changes no time.
  const times = new Map<string, RowTimes>();
  const walking = new Set<string>();
  const timesOf = (row: GanttRow): RowTimes => {
    const held = times.get(row.key);
    if (held !== undefined) return held;
    walking.add(row.key);
    const blockers = dependenciesOf(row).flatMap((key) => {
      const other = rowOf.get(key);
      return other === undefined || walking.has(other.key) ? [] : [timesOf(other).end];
    });
    const open = row.end === undefined && row.ended !== true && row.closed === undefined;
    // The planned start: the actual start, else the latest end of the row's blockers, else where
    // it plans from, and now for an open row blocked by nothing. A row that is done never plans
    // from now, and one whose end came before its start (records land in either order) has no
    // planned start at all: it is done whichever record arrived first. Nor has a task that never
    // ran on a closed issue.
    const start =
      row.start ??
      (row.end !== undefined || row.closed !== undefined
        ? undefined
        : blockers.length === 0
          ? (row.plansFrom ?? (open ? now : undefined))
          : latest(blockers));
    const plannedEnd =
      start === undefined || row.estimate === undefined ? undefined : start + row.estimate * MINUTE;
    // The actual end, never before the actual start (a server clock ahead of the browser's, or a
    // close before the first record), else the planned end, held at now while the row is open.
    let end =
      row.end === undefined || row.start === undefined ? row.end : Math.max(row.start, row.end);
    if (end === undefined && plannedEnd !== undefined) {
      end = open ? Math.max(plannedEnd, now) : plannedEnd;
    }
    walking.delete(row.key);
    const found: RowTimes = {
      ...(end === undefined ? {} : { end }),
      open,
      ...(plannedEnd === undefined ? {} : { plannedEnd }),
      ...(start === undefined ? {} : { start }),
    };
    times.set(row.key, found);
    return found;
  };
  const lines = entries.map((entry): GanttLine => {
    if (entry.kind === "cycle") return entry;
    const { row } = entry;
    const { end, open, plannedEnd, start } = timesOf(row);
    const planned =
      start === undefined || plannedEnd === undefined || end === undefined
        ? undefined
        : { from: start, to: plannedEnd };
    // A done row waits on nothing. Each row with no planned bar says why, in `GanttReason`'s order.
    let reason: GanttReason | undefined;
    if (planned === undefined) {
      const waitsOn =
        start === undefined && open
          ? dependenciesOf(row)
              .filter((key) => {
                const other = rowOf.get(key);
                return other !== undefined && timesOf(other).end === undefined;
              })
              .sort(
                (one, other) =>
                  (drawnAt.get(one) ?? Number.POSITIVE_INFINITY) -
                  (drawnAt.get(other) ?? Number.POSITIVE_INFINITY)
              )[0]
          : undefined;
      if (waitsOn !== undefined) reason = { key: waitsOn, kind: "waits" };
      else if (row.closed !== undefined) reason = { closed: row.closed, kind: "not-run" };
      else if (row.end !== undefined && row.start === undefined) {
        reason = { end: row.end, kind: "no-start" };
      } else if (open || row.estimate === undefined) reason = { kind: "no-estimate" };
      else if (row.ended === true && start === undefined) reason = { kind: "no-time" };
    }
    return {
      kind: "row",
      row,
      ...(row.start === undefined
        ? {}
        : { actual: { from: row.start, to: Math.max(row.start, row.end ?? now) } }),
      ...(planned === undefined ? {} : { planned }),
      ...(planned === undefined || !open || now <= planned.to
        ? {}
        : { overrun: { from: planned.to, to: now } }),
      ...(end === undefined ? {} : { end }),
      ...(reason === undefined ? {} : { reason }),
    };
  });
  const barsOf = new Map(
    lines.flatMap((line) => (line.kind === "row" ? [[line.row.key, line] as const] : []))
  );
  const shapesOf = (bars: GanttBars): readonly GanttSpan[] =>
    [bars.actual, bars.planned, bars.overrun].flatMap((shape) =>
      shape === undefined ? [] : [shape]
    );
  // An arrow needs a drawn shape at each end: it runs from the end of the row depended on to the
  // dependent's actual start, else its planned start. Warning colours reflect actual times alone.
  const arrows = lines.flatMap((line): GanttArrow[] => {
    if (line.kind === "cycle") return [];
    const { row } = line;
    const dependent = timesOf(row);
    return dependenciesOf(row).flatMap((key): GanttArrow[] => {
      const before = barsOf.get(key);
      const fromAt = before?.end;
      if (before === undefined || fromAt === undefined) return [];
      if (!shapesOf(before).some((shape) => shape.to === fromAt)) return [];
      const toAt = row.start ?? dependent.start;
      if (toAt === undefined || !shapesOf(line).some((shape) => shape.from === toAt)) return [];
      const ended = before.row.end;
      const warning = row.start !== undefined && (ended === undefined || ended > row.start);
      return [{ from: key, fromAt, to: row.key, toAt, warning }];
    });
  });
  const clock = wallClock(options.timeZone);
  const due = options.due === undefined ? undefined : dayEnd(options.due, clock);
  const drawn = [...barsOf.values()].flatMap(shapesOf);
  const marks = due === undefined ? [now] : [now, due];
  const from = Math.min(...marks, ...drawn.map((shape) => shape.from));
  const to = Math.max(from + HOUR, ...marks, ...drawn.map((shape) => shape.to));
  return {
    arrows,
    axis: axisOf(from, to, options.ticks, clock),
    ...(due === undefined ? {} : { due }),
    now,
    rows: lines,
  };
}

/**
 * The chip of `task` that names `needed` as a need: the first `needs` pointer of `task` that
 * names it (`neededId`), or undefined where no chip of `task` points at `needed`.
 *
 * The chart names each need by this chip's own name, as the tree names it (`buildIssueTree`):
 * the needed task's first line, and the page's word for its kind where that task holds no
 * words. The steps' rows draw the same chip through `NodeRow.tsx`'s `Chip`, so the switch
 * changes the drawing alone and no edge is named twice: the view gives the rows no chips
 * renamed by the chart's line for the task, which would be a second naming of what the tree
 * already names.
 */
export function needsChip(task: TreeNode, needed: TreeNode): NodeChip | undefined {
  return task.chips.find((chip) => neededId(task, chip) === needed.id);
}
