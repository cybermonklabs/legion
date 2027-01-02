import type { ActivityIssueRow, StuckLine } from "./stuck-answer";

export interface StuckItem {
  readonly children: StuckItem[];
  readonly href: string;
  readonly id: string;
  readonly line: StuckLine;
  readonly name: string;
  readonly outside: boolean;
  readonly title: string;
  readonly waitAt: number;
}

export interface StuckGroup {
  readonly head: string;
  readonly items: StuckItem[];
  readonly name: string;
}

export const WAITS_FOR_PERSON = "person";

export const GROUP_HEADS: Readonly<Record<string, string>> = {
  agent: "Agent stopped",
  blocked: "Blocked by another issue",
  check: "Check failed",
  merge: "Approved, not merged",
  person: "Waits for a person",
  unclaimed: "Nobody claimed it",
};

const GROUP_OF_KIND: Readonly<Record<string, string>> = {
  agent: "agent",
  ask: WAITS_FOR_PERSON,
  blocker: "blocked",
  changes_requested: WAITS_FOR_PERSON,
  check: "check",
  merge: "merge",
  none: "unclaimed",
  queue: "merge",
  review: WAITS_FOR_PERSON,
  unclaimed: "unclaimed",
};

function waitAt(line: StuckLine): number {
  const at = Date.parse(line.waits_on.since ?? line.last_moved_at);
  return Number.isNaN(at) ? Date.parse(line.last_moved_at) : at;
}

export function stuckItems(rows: readonly ActivityIssueRow[]): StuckItem[] {
  const items: StuckItem[] = [];
  for (const row of rows) {
    const stuck = row.stuck;
    if (stuck === null || stuck === undefined) continue;
    if (stuck.line !== null) {
      items.push({
        children: [],
        href: `/issues/${row.key}`,
        id: row.key,
        line: stuck.line,
        name: row.key,
        outside: false,
        title: row.title,
        waitAt: waitAt(stuck.line),
      });
    }
    for (const pull of stuck.pulls) {
      items.push({
        children: [],
        href: pull.url,
        id: `${pull.repo}#${pull.number}`,
        line: pull.line,
        name: `${pull.repo.split("/").at(-1) ?? pull.repo} #${pull.number}`,
        outside: true,
        title: pull.title ?? "",
        waitAt: waitAt(pull.line),
      });
    }
  }
  return items;
}

function heldUp(item: StuckItem): number {
  return 1 + item.children.reduce((count, child) => count + heldUp(child), 0);
}

function sortDeep(items: StuckItem[]): void {
  items.sort((one, other) => one.waitAt - other.waitAt);
  for (const item of items) sortDeep(item.children);
}

export function stuckGroups(rows: readonly ActivityIssueRow[]): StuckGroup[] {
  const items = stuckItems(rows);
  const byKey = new Map(items.map((item) => [item.id, item]));
  const nested = new Set<string>();
  for (const item of items) {
    const blocks = item.line.blocked_by;
    if (item.line.waits_on.kind !== "blocker" || blocks === null) continue;
    const holder = byKey.get(blocks);
    if (holder === undefined || holder === item) continue;
    holder.children.push(item);
    nested.add(item.id);
  }
  const groups = new Map<string, StuckItem[]>();
  for (const item of items) {
    if (nested.has(item.id)) continue;
    const name = GROUP_OF_KIND[item.line.waits_on.kind] ?? "unclaimed";
    const held = groups.get(name);
    if (held === undefined) groups.set(name, [item]);
    else held.push(item);
  }
  const drawn: StuckGroup[] = [];
  for (const [name, held] of groups) {
    sortDeep(held);
    drawn.push({ head: GROUP_HEADS[name] ?? GROUP_HEADS.unclaimed, items: held, name });
  }
  drawn.sort((one, other) => groupWeight(other) - groupWeight(one));
  return drawn;
}

export function groupWeight(group: StuckGroup): number {
  return group.items.reduce((count, item) => count + heldUp(item), 0);
}
