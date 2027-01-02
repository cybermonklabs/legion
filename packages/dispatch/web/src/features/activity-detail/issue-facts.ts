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
} from "@legion/contracts/dispatch-api-v2";
import type { DispatchEvent } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import type {
  ChartMark,
  ChartState,
  CountBucket,
  MarkKind,
  StageDot,
  WorkBucket,
} from "../activity-strip/chart-model";
import { agoWords, roleName, utcDayClock, whenWords } from "../activity-strip/design-words";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;

export const AT_WORK_MS = 30 * MINUTE;

const RESULT_ROUND_MS = 15 * MINUTE;

export function endedOf(figures: {
  readonly alive: boolean | null;
  readonly ended: SessionEnd | null;
}): SessionEnd | null {
  return figures.alive === false ? figures.ended : null;
}

export function timeOf(at: string | null | undefined): number | null {
  if (at === null || at === undefined) return null;
  const parsed = Date.parse(at);
  return Number.isNaN(parsed) ? null : parsed;
}

export function newestFirst(events: readonly DispatchEvent[]): DispatchEvent[] {
  return [...events].sort((a, b) => compareTimestamps(b.created_at, a.created_at) || b.id - a.id);
}

export function newestEventAt(events: readonly DispatchEvent[]): number {
  return events.reduce(
    (newest, event) => Math.max(newest, Date.parse(event.created_at)),
    Number.NEGATIVE_INFINITY
  );
}

export function eventsUntil(events: readonly DispatchEvent[], until: number): DispatchEvent[] {
  return events.filter((event) => Date.parse(event.created_at) <= until);
}

export interface CheckResult {
  readonly at: number;
  readonly check: string;
  readonly passed: boolean;
}

export interface CheckResults {
  readonly failed: readonly string[];
  readonly results: readonly CheckResult[];
}

function checkLabel(blockId: string): string {
  return blockId.replace(/^b-/, "") || "check";
}

export function bySession(event: DispatchEvent, session: string): boolean {
  const { actor } = event;
  if (actor.kind === "session" && actor.id === session) return true;
  return "act" in actor && actor.act?.session === session && actor.act.session_proven === true;
}

export function checkResults(
  events: readonly DispatchEvent[],
  session: string,
  until: number,
  recording: ReadonlySet<string>
): CheckResults {
  const retracted = new Set<string>();
  for (const event of events) {
    if (event.type === "result.retracted" && Date.parse(event.created_at) <= until) {
      retracted.add(event.payload.result_id);
    }
  }
  const seen = new Set<string>();
  const found: (CheckResult & {
    readonly commit: string | null;
    readonly created: string;
    readonly id: number;
    readonly key: string;
    readonly request: string | null;
  })[] = [];
  for (const event of events) {
    if (event.type !== "result.recorded" || !bySession(event, session)) continue;
    const { check_block_id, check_issue, commit_sha, issue, request_id, result_id, verdict } =
      event.payload;
    const at = Date.parse(event.created_at);
    if (verdict === undefined || at > until || retracted.has(result_id) || seen.has(result_id)) {
      continue;
    }
    if (!recording.has(issue ?? event.issue_key ?? "")) continue;
    seen.add(result_id);
    found.push({
      at,
      check: checkLabel(check_block_id),
      commit: commit_sha ?? null,
      created: event.created_at,
      id: event.id,
      key: `${check_issue}/${check_block_id}`,
      passed: verdict === "pass",
      request: request_id ?? null,
    });
  }
  found.sort((a, b) => compareTimestamps(b.created, a.created) || b.id - a.id);
  const newest = found[0];
  const inRound = (one: (typeof found)[number]): boolean => {
    if (newest === undefined) return false;
    if (newest.request !== null) return one.request === newest.request;
    if (newest.commit !== null) return one.commit === newest.commit;
    return newest.at - one.at < RESULT_ROUND_MS;
  };
  const checked = new Set<string>();
  const failed: string[] = [];
  for (const one of found) {
    if (!inRound(one) || checked.has(one.key)) continue;
    checked.add(one.key);
    if (!one.passed && !failed.includes(one.check)) failed.push(one.check);
  }
  return { failed, results: found.map(({ at, check, passed }) => ({ at, check, passed })) };
}

export function resultDots(results: readonly CheckResult[]): StageDot[] {
  return results.map((one) => ({
    at: one.at,
    passed: one.passed,
    title: `${one.check} ${one.passed ? "passed" : "failed"} ${utcDayClock(one.at)}`,
  }));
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
  readonly unknown: boolean;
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

function running(facts: AgentFacts): boolean {
  return facts.open || facts.unknown;
}

export function agentFacts(
  agents: readonly IssueAgent[],
  events: readonly DispatchEvent[],
  until: number,
  issueKey: string
): AgentFacts[] {
  const names = agentNames(agents);
  const recording = new Set([issueKey]);
  return agents
    .map((agent): AgentFacts => {
      const ended = endedOf(agent);
      const checks = checkResults(events, agent.session_id, until, recording);
      return {
        agent,
        failed: checks.failed.length > 0,
        last: timeOf(agent.last_step?.at),
        name: names.get(agent.session_id) ?? roleName(agent.role),
        open: agent.alive === true,
        results: resultDots(checks.results),
        start: timeOf(agent.started_at) ?? timeOf(agent.claimed_at),
        stop: ended === null ? null : timeOf(ended.at),
        unknown: agent.alive === null,
      };
    })
    .sort(
      (a, b) =>
        Number(running(b)) - Number(running(a)) ||
        (b.last ?? Number.NEGATIVE_INFINITY) - (a.last ?? Number.NEGATIVE_INFINITY)
    );
}

export function atWork(facts: AgentFacts, now: number): boolean {
  return running(facts) && facts.last !== null && now - facts.last < AT_WORK_MS;
}

export function noStepWords(figures: { readonly time_by_part: SpanTime | null }): string {
  return figures.time_by_part === null ? "no agent data" : "no step in these days";
}

export function agentState(facts: AgentFacts, now: number): ChartState {
  const title = facts.last === null ? undefined : `last step ${utcDayClock(facts.last)}`;
  if (running(facts)) {
    if (facts.last === null) {
      return facts.open
        ? { text: `open · ${noStepWords(facts.agent)}`, tone: "still" }
        : { text: noStepWords(facts.agent), tone: "muted" };
    }
    const quiet = now - facts.last;
    if (quiet < AT_WORK_MS)
      return { text: `last step ${agoWords(quiet)} ago`, title, tone: "work" };
    return facts.open
      ? { text: `open · last step ${agoWords(quiet)} ago`, title, tone: "still" }
      : { text: `last step ${agoWords(quiet)} ago · no record of its end`, title, tone: "plain" };
  }
  const words = [
    facts.stop === null ? "stopped" : `stopped ${agoWords(now - facts.stop)} ago`,
    facts.last === null ? noStepWords(facts.agent) : `last step ${whenWords(facts.last, now)}`,
  ];
  return facts.failed
    ? { lead: "failed", text: words.join(" · "), title, tone: "bad" }
    : { text: words.join(" · "), title, tone: "plain" };
}

export function workBuckets(activity: readonly SpanBucket[], bucketMs: number): WorkBucket[] {
  const part = (ms: number) => Math.max(0, Math.min(bucketMs, ms));
  return activity.map((bucket) => ({
    ms: bucketMs,
    start: Date.parse(bucket.at),
    unknownMs: part(bucket.unknown_ms),
    waitMs: part(bucket.waiting_ms + bucket.stalled_ms),
    workMs: part(bucket.work_ms),
  }));
}

export function countBuckets(activity: readonly SubagentBucket[], bucketMs: number): CountBucket[] {
  return activity
    .filter((bucket) => bucket.active > 0)
    .map((bucket) => ({ count: bucket.active, ms: bucketMs, start: Date.parse(bucket.at) }));
}

export function subagentCounts(
  subagents: readonly { readonly active_buckets: readonly number[] }[],
  from: number,
  bucketMs: number
): CountBucket[] {
  const counts = new Map<number, number>();
  for (const subagent of subagents) {
    for (const bucket of new Set(subagent.active_buckets)) {
      counts.set(bucket, (counts.get(bucket) ?? 0) + 1);
    }
  }
  return [...counts]
    .map(([bucket, count]) => ({ count, ms: bucketMs, start: from + bucket * bucketMs }))
    .sort((a, b) => a.start - b.start);
}

function bucketWords(ms: number): string {
  return ms >= HOUR ? "hour" : `${Math.round(ms / MINUTE)} min`;
}

export function subagentState(counts: readonly CountBucket[], now: number): ChartState {
  const newest = counts.at(-1);
  if (newest === undefined) return { text: "no agent data", tone: "muted" };
  const peak = Math.max(0, ...counts.map((bucket) => bucket.count));
  const unit = bucketWords(newest.ms);
  if (newest.start <= now && now < newest.start + newest.ms) {
    return {
      text: `${newest.count} at work this ${unit} · peak ${peak} per ${unit}`,
      tone: "muted",
    };
  }
  return {
    text: `peak ${peak} per ${unit} · last ${whenWords(newest.start, now)}`,
    tone: "muted",
  };
}

export function subagentsLastAt(counts: readonly CountBucket[], now: number): number | null {
  const newest = counts.at(-1);
  return newest === undefined ? null : Math.min(now, newest.start + newest.ms);
}

export function lastSubagentStep(sums: readonly SubagentSum[]): number | null {
  const steps = sums
    .map((sum) => timeOf(sum.last_step_at))
    .filter((at): at is number => at !== null);
  return steps.length === 0 ? null : Math.max(...steps);
}

export interface WorkSplit {
  readonly idle: number;
  readonly model: number;
  readonly tools: number;
  readonly unknown: number;
  readonly waiting: number;
  readonly work: number;
}

export function workSplit(time: SpanTime): WorkSplit {
  const work = Math.max(0, time.work_ms);
  const model = Math.min(Math.max(0, time.model_ms), work);
  return {
    idle: Math.max(0, time.span_ms - time.active_ms),
    model,
    tools: work - model,
    unknown: Math.max(0, time.unknown_ms),
    waiting: Math.max(0, time.waiting_ms + time.stalled_ms),
    work,
  };
}

export function splitMs(split: WorkSplit): number {
  return split.work + split.waiting + split.unknown;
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
    stalled_ms: add((time) => time.stalled_ms),
    tool_ms: add((time) => time.tool_ms),
    unknown_ms: add((time) => time.unknown_ms),
    waiting_ms: add((time) => time.waiting_ms),
    work_ms: add((time) => time.work_ms),
  };
}

export function shownMs(time: SpanTime | null): number {
  return time === null ? 0 : splitMs(workSplit(time));
}

export function compactionTimes(compactions: readonly SessionCompaction[]): number[] {
  return compactions.map((compaction) => Date.parse(compaction.at));
}

export function knownSums(sums: readonly (SubagentSum | null)[]): SubagentSum[] {
  return sums.filter((sum): sum is SubagentSum => sum !== null);
}

export function subagentSums(sessions: IssueSessions): readonly SubagentSum[] {
  return knownSums([
    ...sessions.items.map((agent) => agent.subagents),
    sessions.subagents_parent_unknown,
  ]);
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
    const started = timeOf(one.agent.started_at);
    if (started !== null) starts.push(started);
    const end = running(one) ? (one.last ?? one.start) : (one.stop ?? one.last);
    if (end !== null) ends.push(end);
  }
  for (const sum of sums) {
    const counts = countBuckets(sum.activity, sessions.bucket_ms);
    const first = counts[0];
    if (first !== undefined) starts.push(first.start);
    const last = subagentsLastAt(counts, now);
    if (last !== null) ends.push(last);
  }
  if (starts.length === 0) {
    const claims = facts.flatMap((one) => (one.start === null ? [] : [one.start]));
    return {
      first: claims.length === 0 ? now - 8 * HOUR : Math.max(windowStart, Math.min(...claims)),
      last: now,
    };
  }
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
