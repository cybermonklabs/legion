import { outlineKind } from "../outline/node-kind-tables";
import { type NodeMark, resolveNodeMarks } from "../outline/node-marks";
import type { OutlineNode, OutlineSource } from "../outline/outline-source";
import { PLAN_VIEW_WORDS } from "../page-words";

/** Times use epoch milliseconds; estimates use whole minutes, as GanttRow does. */
export interface PlanSpan {
  readonly from: number;
  readonly to: number;
}

/** A timing read must identify the owning issue AND the complete stored node id.
 * The host adapts its supported steps read, never a document-local block-id join.
 * plansFrom is a supplied planning origin, not a stored planned-start field. */
export interface PlanTaskTiming {
  readonly nodeId: string;
  readonly issueKey: string;
  readonly start?: number;
  readonly end?: number;
  readonly plansFrom?: number;
  readonly ended?: boolean;
  readonly state?: string;
}

export interface PlanTaskLink {
  readonly nodeId: string;
  readonly issueKey: string;
  readonly label: string;
}

/** The key/label/estimate/start/end/dependsOn/plansFrom/ended fields are structurally
 * compatible with the supplier's GanttRow. No chart, axis or scheduler lives in this model.
 * All additional fields describe the same canonical task for Steps and chart facts. */
export interface PlanChartRow {
  readonly key: string;
  readonly label: string;
  readonly estimate?: number;
  readonly start?: number;
  readonly end?: number;
  readonly plansFrom?: number;
  readonly ended?: boolean;
  readonly dependsOn: readonly string[];
  readonly nodeId: string;
  readonly issueKey: string;
  readonly node: OutlineNode;
  readonly foreign: boolean;
  readonly position: number | null;
  readonly state: string;
  readonly marks: readonly NodeMark[];
  readonly needs: readonly PlanTaskLink[];
  readonly serves: readonly PlanTaskLink[];
  readonly inCycle: boolean;
  readonly cycleMembers: readonly PlanTaskLink[];
  readonly estimateLabel: string;
  readonly noBarReason: string | null;
  readonly timingReason: string | null;
  /** Derived, transient eligibility and bounds; never written back to the task. */
  readonly planned: PlanSpan | null;
  readonly actual: PlanSpan | null;
}

/** A Chart wrapper can pass rows directly to the supplier's planOrder/planChart.
 * It must retain noBarReason and omit planned shapes where planned is null, rather than
 * applying the supplier's default-now origin to a task whose start is unavailable. */
export interface PlanChartAdapter {
  readonly issueKey: string;
  readonly rows: readonly PlanChartRow[];
}

const MINUTE = 60_000;
const NO_LINKS: readonly PlanTaskLink[] = [];

/** Strictly reads the recorded size carrier. Prose and actual elapsed time are not inputs. */
export function recordedPlanEstimate(size: unknown): number | undefined {
  if (typeof size !== "string") return undefined;
  const match = /^(?:(\d+)h(?:(\d+)m)?|(\d+)m)$/u.exec(size);
  if (match === null) return undefined;
  const minutes = Number(match[1] ?? 0) * 60 + Number(match[2] ?? match[3] ?? 0);
  return Number.isSafeInteger(minutes) && minutes > 0 && minutes <= 10_000 ? minutes : undefined;
}

function issueOf(node: OutlineNode, hostIssue: string): string {
  const slash = node.id.indexOf("/");
  return node.issue ?? (slash > 0 ? node.id.slice(0, slash) : hostIssue);
}

function timingKey(issueKey: string, nodeId: string): string {
  return JSON.stringify([issueKey, nodeId]);
}

function finite(time: number | undefined): number | undefined {
  return time !== undefined && Number.isFinite(time) ? time : undefined;
}

function taskLink(source: OutlineSource, id: string, hostIssue: string): PlanTaskLink {
  const node = source.nodes.get(id);
  return {
    nodeId: id,
    issueKey: node === undefined ? (id.split("/")[0] ?? hostIssue) : issueOf(node, hostIssue),
    label: node?.text || id,
  };
}

interface TaskGroup {
  readonly members: readonly string[];
  readonly inCycle: boolean;
}

/** Collapse strongly connected dependencies before walking them. Both walks are iterative,
 * so a long chain or a cycle never consumes the JavaScript call stack. */
function taskGroups(ids: readonly string[], needs: ReadonlyMap<string, readonly string[]>) {
  const selected = new Set(ids);
  const readOrder = new Map(ids.map((id, index) => [id, index]));
  const incoming = new Map<string, string[]>();
  for (const id of ids) {
    for (const need of needs.get(id) ?? []) {
      if (!selected.has(need)) continue;
      const held = incoming.get(need);
      if (held === undefined) incoming.set(need, [id]);
      else held.push(id);
    }
  }
  const visited = new Set<string>();
  const finished: string[] = [];
  for (const id of ids) {
    const stack: { readonly id: string; readonly leaving: boolean }[] = [{ id, leaving: false }];
    while (stack.length > 0) {
      const next = stack.pop();
      if (next === undefined) break;
      if (next.leaving) {
        finished.push(next.id);
        continue;
      }
      if (visited.has(next.id)) continue;
      visited.add(next.id);
      stack.push({ id: next.id, leaving: true });
      for (const need of [...(needs.get(next.id) ?? [])].reverse()) {
        if (selected.has(need) && !visited.has(need)) stack.push({ id: need, leaving: false });
      }
    }
  }
  const groupOf = new Map<string, number>();
  const members = new Map<number, string[]>();
  for (const id of finished.reverse()) {
    if (groupOf.has(id)) continue;
    const group = members.size;
    members.set(group, []);
    const stack = [id];
    while (stack.length > 0) {
      const next = stack.pop();
      if (next === undefined || groupOf.has(next)) continue;
      groupOf.set(next, group);
      for (const parent of incoming.get(next) ?? []) stack.push(parent);
    }
  }
  // Restore the read's order inside each component; traversal order is not a task position.
  for (const id of ids) {
    const group = groupOf.get(id);
    if (group !== undefined) members.get(group)?.push(id);
  }
  const groups = new Map<number, TaskGroup>();
  for (const [group, tasks] of members) {
    const first = tasks[0];
    groups.set(group, {
      members: tasks,
      inCycle:
        tasks.length > 1 || (first !== undefined && needs.get(first)?.includes(first) === true),
    });
  }
  const ordered: TaskGroup[] = [];
  const placed = new Set<number>();
  // The read breaks ties. An already dependency-ordered read keeps exactly its original order.
  for (const id of ids) {
    const first = groupOf.get(id);
    if (first === undefined) continue;
    const stack = [{ group: first, leaving: false }];
    while (stack.length > 0) {
      const next = stack.pop();
      if (next === undefined) break;
      const group = groups.get(next.group);
      if (group === undefined) continue;
      if (next.leaving) {
        ordered.push(group);
        continue;
      }
      if (placed.has(next.group)) continue;
      placed.add(next.group);
      stack.push({ group: next.group, leaving: true });
      const dependencies = new Set<number>();
      for (const member of group.members) {
        for (const need of needs.get(member) ?? []) {
          const before = groupOf.get(need);
          if (before !== undefined && before !== next.group) dependencies.add(before);
        }
      }
      const beforeInReadOrder = [...dependencies].sort((one, other) => {
        const oneId = members.get(one)?.[0] ?? "";
        const otherId = members.get(other)?.[0] ?? "";
        return (readOrder.get(oneId) ?? 0) - (readOrder.get(otherId) ?? 0);
      });
      for (const before of beforeInReadOrder.reverse()) {
        stack.push({ group: before, leaving: false });
      }
    }
  }
  return ordered;
}

/** The canonical read supplies membership, relationships and the tie-breaking order.
 * As in plan-filter/plan-order, needs precede dependents and cycles keep every member.
 * Unlike its legacy TreeNode adapter, this projection never joins by a bare block id. */
export function projectPlan(
  source: OutlineSource,
  timings: readonly PlanTaskTiming[] = []
): PlanChartAdapter {
  const issueKey = source.pages[0]?.issue ?? "";
  const tasks = [...source.nodes.values()].filter(
    (node) => outlineKind(node) === "plan_task" && !source.noRowNodes.has(node.id)
  );
  const needs = new Map<string, string[]>();
  const serves = new Map<string, string[]>();
  for (const tuple of source.tuples) {
    const links = tuple.kind === "needs" ? needs : tuple.kind === "serves" ? serves : undefined;
    if (links === undefined) continue;
    const held = links.get(tuple.from.id);
    if (held === undefined) links.set(tuple.from.id, [tuple.to.id]);
    else if (!held.includes(tuple.to.id)) held.push(tuple.to.id);
  }
  const live = tasks.filter((node) => node.state !== "overtaken");
  const overtaken = tasks.filter((node) => node.state === "overtaken");
  const groups = taskGroups(
    live.map((node) => node.id),
    needs
  );
  const byId = new Map(tasks.map((node) => [node.id, node]));
  const timingById = new Map(
    timings.map((timing) => [timingKey(timing.issueKey, timing.nodeId), timing])
  );
  const rows: PlanChartRow[] = [];
  const drawn = new Map<string, PlanChartRow>();
  let position = 0;
  const append = (node: OutlineNode, cycleMembers: readonly PlanTaskLink[]): void => {
    const ownIssue = issueOf(node, issueKey);
    const timing = timingById.get(timingKey(ownIssue, node.id));
    const estimate = recordedPlanEstimate(node.attributes.size);
    const start = finite(timing?.start);
    const end = start === undefined ? undefined : finite(timing?.end);
    const plansFrom = finite(timing?.plansFrom);
    const dependencies = needs.get(node.id) ?? [];
    const taskNeeds = dependencies.map((id) => taskLink(source, id, issueKey));
    const isOvertaken = node.state === "overtaken";
    const inCycle = cycleMembers.length > 0;
    let plannedStart = start ?? plansFrom;
    let waitsOn: PlanTaskLink | undefined;
    for (const need of taskNeeds) {
      const blocker = drawn.get(need.nodeId);
      const finish = blocker?.end ?? blocker?.planned?.to;
      if (finish === undefined) {
        waitsOn ??= need;
      } else {
        plannedStart = Math.max(plannedStart ?? finish, finish);
      }
    }
    let noBarReason: string | null = null;
    if (estimate === undefined) noBarReason = PLAN_VIEW_WORDS.no_estimate;
    else if (isOvertaken) noBarReason = "Overtaken";
    else if (inCycle) {
      noBarReason = `${PLAN_VIEW_WORDS.cycle}: ${cycleMembers.map((member) => member.nodeId).join(", ")}`;
    } else if (waitsOn !== undefined) {
      noBarReason = `${PLAN_VIEW_WORDS.waits_on} ${waitsOn.nodeId}`;
    } else if (plannedStart === undefined) noBarReason = PLAN_VIEW_WORDS.no_start;
    const planned =
      noBarReason !== null || estimate === undefined || plannedStart === undefined
        ? null
        : { from: plannedStart, to: plannedStart + estimate * MINUTE };
    if (!isOvertaken && !inCycle) position += 1;
    const row: PlanChartRow = {
      key: node.id,
      label: node.text,
      ...(estimate === undefined ? {} : { estimate }),
      ...(start === undefined ? {} : { start }),
      ...(end === undefined ? {} : { end }),
      ...(plansFrom === undefined ? {} : { plansFrom }),
      ...(timing?.ended === undefined ? {} : { ended: timing.ended }),
      dependsOn: dependencies,
      nodeId: node.id,
      issueKey: ownIssue,
      node,
      foreign: ownIssue !== issueKey,
      position: isOvertaken || inCycle ? null : position,
      state: timing?.state ?? node.state,
      marks: resolveNodeMarks(node.state, node.visibility),
      needs: taskNeeds,
      serves: (serves.get(node.id) ?? []).map((id) => taskLink(source, id, issueKey)),
      inCycle,
      cycleMembers,
      estimateLabel:
        estimate === undefined ? PLAN_VIEW_WORDS.no_estimate : String(node.attributes.size),
      noBarReason,
      timingReason:
        ownIssue !== issueKey && timing === undefined
          ? `${PLAN_VIEW_WORDS.timing_unavailable} ${ownIssue}`
          : null,
      planned,
      actual:
        start === undefined || end === undefined || end < start ? null : { from: start, to: end },
    };
    rows.push(row);
    drawn.set(node.id, row);
  };
  for (const group of groups) {
    const members = group.inCycle
      ? group.members.map((id) => taskLink(source, id, issueKey))
      : NO_LINKS;
    for (const id of group.members) {
      const node = byId.get(id);
      if (node !== undefined) append(node, members);
    }
  }
  // After all live steps also satisfies the per-issue boundary, without moving a child chain.
  for (const node of overtaken) append(node, NO_LINKS);
  return { issueKey, rows };
}
