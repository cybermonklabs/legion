import type { DispatchEvent } from "../../api/types";
import type {
  ChartMark,
  ChartState,
  CountBucket,
  MarkKind,
  StageDot,
  WorkBucket,
} from "../activity-strip/chart-model";
import { agoWords, roleName, utcDayClock, whenWords } from "../activity-strip/design-words";
import type {
  IssueAgent,
  IssueSessions,
  SessionCompaction,
  SessionEnd,
  SpanBucket,
  SpanTime,
  SubagentBucket,
  SubagentSum,
  ToolTime,
} from "./activity-contract";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;

export const AT_WORK_MS = 30 * MINUTE;

export function endedOf(figures: {
  readonly alive: boolean | null;
  readonly ended: SessionEnd | null;
}): SessionEnd | null {
  return figures.alive === false ? figures.ended : null;
}

const SUBAGENTS_AT_WORK_MS = 90 * MINUTE;

const RESULT_ROUND_MS = 15 * MINUTE;

function timeOf(at: string | null | undefined): number | null {
  if (at === null || at === undefined) return null;
  const parsed = Date.parse(at);
  return Number.isNaN(parsed) ? null : parsed;
}

export interface AgentFacts {
  readonly agent: IssueAgent;
  readonly failed: boolean;
  readonly last: number | null;
  readonly name: string;
  readonly open: boolean;
  readonly results: readonly StageDot[];
  readonly start: number | null;
  readonly stop: number | null;
}

interface Named {
  readonly claimed_at: string | null;
  readonly role: string | null;
  readonly session_id: string;
  readonly started_at: string | null;
}

export function agentNames(agents: readonly Named[]): ReadonlyMap<string, string> {
  const startOf = (agent: Named) =>
    timeOf(agent.started_at) ?? timeOf(agent.claimed_at) ?? Number.POSITIVE_INFINITY;
  const ordered = [...agents].sort(
    (a, b) => startOf(a) - startOf(b) || a.session_id.localeCompare(b.session_id)
  );
  const totals = new Map<string, number>();
  for (const agent of ordered) {
    const role = roleName(agent.role);
    totals.set(role, (totals.get(role) ?? 0) + 1);
  }
  const seen = new Map<string, number>();
  const names = new Map<string, string>();
  for (const agent of ordered) {
    const role = roleName(agent.role);
    const number = (seen.get(role) ?? 0) + 1;
    seen.set(role, number);
    names.set(agent.session_id, (totals.get(role) ?? 0) > 1 ? `${role} ${number}` : role);
  }
  return names;
}

function resultDots(events: readonly DispatchEvent[], session: string): StageDot[] {
  const dots: StageDot[] = [];
  for (const event of events) {
    if (event.type !== "result.recorded") continue;
    if (event.actor.kind !== "session" || event.actor.id !== session) continue;
    const verdict = event.payload.verdict;
    if (verdict === undefined) continue;
    const at = Date.parse(event.created_at);
    dots.push({
      at,
      passed: verdict === "pass",
      title: `${event.payload.role ?? "result"} ${verdict === "pass" ? "passed" : "failed"} ${utcDayClock(at)}`,
    });
  }
  return dots.sort((a, b) => b.at - a.at);
}

function newestRoundFailed(dots: readonly StageDot[]): boolean {
  const newest = dots[0];
  if (newest === undefined) return false;
  return dots.some((dot) => newest.at - dot.at < RESULT_ROUND_MS && !dot.passed);
}

export function agentFacts(
  agents: readonly IssueAgent[],
  events: readonly DispatchEvent[]
): AgentFacts[] {
  const names = agentNames(agents);
  return agents
    .map((agent): AgentFacts => {
      const ended = endedOf(agent);
      const results = resultDots(events, agent.session_id);
      return {
        agent,
        failed: newestRoundFailed(results),
        last: timeOf(agent.last_step?.at),
        name: names.get(agent.session_id) ?? roleName(agent.role),
        open: ended === null && agent.alive !== false,
        results,
        start: timeOf(agent.started_at) ?? timeOf(agent.claimed_at),
        stop: ended === null ? null : timeOf(ended.at),
      };
    })
    .sort(
      (a, b) =>
        Number(b.open) - Number(a.open) ||
        (b.last ?? Number.NEGATIVE_INFINITY) - (a.last ?? Number.NEGATIVE_INFINITY)
    );
}

export function atWork(facts: AgentFacts, now: number): boolean {
  return facts.open && facts.last !== null && now - facts.last < AT_WORK_MS;
}

export function noStepWords(figures: { readonly time_by_part: SpanTime | null }): string {
  return figures.time_by_part === null ? "no agent data" : "no step in these days";
}

export function agentState(facts: AgentFacts, now: number): ChartState {
  const title = facts.last === null ? undefined : `last step ${utcDayClock(facts.last)}`;
  if (facts.open) {
    if (facts.last === null) {
      return { text: `open · ${noStepWords(facts.agent)}`, tone: "still" };
    }
    const quiet = now - facts.last;
    return quiet < AT_WORK_MS
      ? { text: `last step ${agoWords(quiet)} ago`, title, tone: "work" }
      : { text: `open · last step ${agoWords(quiet)} ago`, title, tone: "still" };
  }
  const stopped = facts.stop ?? facts.last;
  const words = [
    stopped === null ? "stopped" : `stopped ${agoWords(now - stopped)} ago`,
    facts.last === null ? noStepWords(facts.agent) : `last step ${whenWords(facts.last, now)}`,
  ].filter((part): part is string => part !== null);
  return facts.failed
    ? { lead: "failed", text: words.join(" · "), title, tone: "bad" }
    : { text: words.join(" · "), title, tone: "plain" };
}

export function workBuckets(activity: readonly SpanBucket[], bucketMs: number): WorkBucket[] {
  return activity.map((bucket) => ({
    ms: bucketMs,
    start: Date.parse(bucket.at),
    waitMs: Math.min(bucketMs, bucket.waiting_ms),
    workMs: Math.min(bucketMs, Math.max(0, bucket.model_ms + bucket.tool_ms - bucket.waiting_ms)),
  }));
}

export function countBuckets(activity: readonly SubagentBucket[], bucketMs: number): CountBucket[] {
  return activity
    .filter((bucket) => bucket.active > 0)
    .map((bucket) => ({ count: bucket.active, ms: bucketMs, start: Date.parse(bucket.at) }));
}

export function subagentCounts(
  subagents: readonly { readonly activity: readonly SpanBucket[] }[],
  bucketMs: number
): CountBucket[] {
  const counts = new Map<string, number>();
  for (const subagent of subagents) {
    for (const bucket of subagent.activity) {
      if (bucket.model_ms + bucket.tool_ms + bucket.model_calls + bucket.tool_starts === 0)
        continue;
      counts.set(bucket.at, (counts.get(bucket.at) ?? 0) + 1);
    }
  }
  return [...counts]
    .map(([at, count]) => ({ count, ms: bucketMs, start: Date.parse(at) }))
    .sort((a, b) => a.start - b.start);
}

export function subagentState(counts: readonly CountBucket[], now: number): ChartState {
  const peak = Math.max(0, ...counts.map((bucket) => bucket.count));
  const newest = counts.at(-1);
  if (newest === undefined) return { text: "no agent data", tone: "muted" };
  const end = Math.min(now, newest.start + newest.ms);
  if (now - end < SUBAGENTS_AT_WORK_MS && newest.start + newest.ms >= now - HOUR) {
    return { text: `${newest.count} at work this hour · peak ${peak}`, tone: "muted" };
  }
  return { text: `peak ${peak} at once · last ${whenWords(end, now)}`, tone: "muted" };
}

export function subagentsLastAt(counts: readonly CountBucket[], now: number): number | null {
  const newest = counts.at(-1);
  return newest === undefined ? null : Math.min(now, newest.start + newest.ms);
}

export interface WorkSplit {
  readonly idle: number;
  readonly model: number;
  readonly tools: number;
  readonly waiting: number;
  readonly work: number;
}

export function workSplit(time: SpanTime): WorkSplit {
  const model = Math.max(0, time.active_ms - time.tool_ms);
  const tools = Math.max(0, time.tool_ms - time.waiting_ms);
  return {
    idle: Math.max(0, time.span_ms - time.active_ms),
    model,
    tools,
    waiting: time.waiting_ms,
    work: model + tools,
  };
}

export function sumTimes(times: readonly (SpanTime | null)[]): SpanTime | null {
  const known = times.filter((time): time is SpanTime => time !== null);
  if (known.length === 0) return null;
  const byTool: Record<string, ToolTime> = {};
  for (const time of known) {
    for (const [tool, held] of Object.entries(time.by_tool)) {
      const sum = byTool[tool] ?? { calls: 0, ms: 0 };
      byTool[tool] = { calls: sum.calls + held.calls, ms: sum.ms + held.ms };
    }
  }
  const add = (pick: (time: SpanTime) => number) =>
    known.reduce((total, time) => total + pick(time), 0);
  return {
    active_ms: add((time) => time.active_ms),
    by_tool: byTool,
    model_ms: add((time) => time.model_ms),
    span_ms: add((time) => time.span_ms),
    tool_ms: add((time) => time.tool_ms),
    waiting_ms: add((time) => time.waiting_ms),
  };
}

export function compactionTimes(compactions: readonly SessionCompaction[]): number[] {
  return compactions.map((compaction) => Date.parse(compaction.at));
}

export function subagentSums(sessions: IssueSessions): readonly SubagentSum[] {
  const sums = sessions.items.map((agent) => agent.subagents);
  const other = sessions.subagents_parent_unknown;
  return other === null ? sums : [...sums, other];
}

export function chartSpan(
  facts: readonly AgentFacts[],
  sums: readonly SubagentSum[],
  sessions: IssueSessions,
  now: number
): { readonly first: number; readonly last: number } {
  const windowStart = Date.parse(sessions.window.from);
  const starts: number[] = [];
  const ends: number[] = [];
  for (const one of facts) {
    if (one.start !== null) starts.push(one.start);
    const end = one.open ? now : (one.stop ?? one.last);
    if (end !== null) ends.push(end);
  }
  for (const sum of sums) {
    const counts = countBuckets(sum.activity, sessions.bucket_ms);
    const first = counts[0];
    if (first !== undefined) starts.push(first.start);
    const last = subagentsLastAt(counts, now);
    if (last !== null) ends.push(last);
  }
  if (starts.length === 0) return { first: now - 8 * HOUR, last: now };
  return {
    first: Math.max(windowStart, Math.min(...starts)),
    last: Math.min(now, Math.max(...ends, Math.min(...starts))),
  };
}

export function peopleMark(event: DispatchEvent, words: string): ChartMark | null {
  const at = Date.parse(event.created_at);
  const title = `${utcDayClock(at)}: ${words.slice(0, 120)}`;
  let kind: MarkKind | null = null;
  if (event.type === "ask.opened") kind = "question";
  else if (event.type === "issue.closed") kind = "closed";
  else if (event.type === "pull_request.finalized" && event.payload.state === "merged") {
    kind = "merged";
  } else if (event.actor.kind === "user") kind = "person";
  return kind === null ? null : { at, kind, title };
}
