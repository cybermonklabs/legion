import { QUIET_AFTER_MS, type StripBucket, type StripSpan } from "../activity-strip/strip-axis";
import { clockWords, durationWords } from "../activity-strip/time-words";
import type { SessionEnd, SpanBucket, SpanTime } from "./activity-contract";

export type TimeTone = "work" | "wait" | "alert" | "quiet";

export interface TimePart {
  readonly key: string;
  readonly label: string;
  readonly ms: number;
  readonly tone: TimeTone;
}

const TONE_ORDER: readonly TimeTone[] = ["work", "wait", "alert", "quiet"];

export function sentenceCase(words: string): string {
  const spaced = words.replaceAll("_", " ").trim();
  return spaced === "" ? spaced : spaced[0]?.toUpperCase() + spaced.slice(1);
}

export function timeParts(time: SpanTime): TimePart[] {
  const parts: TimePart[] = [
    { key: "model", label: "Model", ms: time.model_ms, tone: "work" },
    { key: "tools", label: "Tools", ms: time.tool_ms - time.waiting_ms, tone: "work" },
    { key: "waiting", label: "Waiting on a tool", ms: time.waiting_ms, tone: "wait" },
    { key: "between", label: "Between steps", ms: time.span_ms - time.active_ms, tone: "quiet" },
  ];
  return parts
    .filter((part) => part.ms > 0)
    .sort((a, b) => TONE_ORDER.indexOf(a.tone) - TONE_ORDER.indexOf(b.tone) || b.ms - a.ms);
}

export function addTimes(times: readonly (SpanTime | null)[]): SpanTime | null {
  const known = times.filter((time): time is SpanTime => time !== null);
  if (known.length === 0) return null;
  const sum = (pick: (time: SpanTime) => number) =>
    known.reduce((total, time) => total + pick(time), 0);
  return {
    active_ms: sum((time) => time.active_ms),
    by_tool: {},
    model_ms: sum((time) => time.model_ms),
    span_ms: sum((time) => time.span_ms),
    tool_ms: sum((time) => time.tool_ms),
    waiting_ms: sum((time) => time.waiting_ms),
  };
}

export function roleWords(role: string | null | undefined): string {
  return role === null || role === undefined || role === "" ? "Agent" : sentenceCase(role);
}

export function endWords(ended: SessionEnd): string {
  return `ended ${clockWords(ended.at)}`;
}

export function agentNowWords({
  ended,
  lastEventAt,
  observedAt,
}: {
  readonly ended: SessionEnd | null;
  readonly lastEventAt: string | null;
  readonly observedAt: string;
}): string {
  if (ended !== null) return endWords(ended);
  if (lastEventAt === null) return "no agent data";
  const quiet = Date.parse(observedAt) - Date.parse(lastEventAt);
  const step = `last step at ${clockWords(lastEventAt)}`;
  return quiet >= QUIET_AFTER_MS ? `${step}, ${durationWords(quiet)} ago` : step;
}

function worked(bucket: SpanBucket): boolean {
  return bucket.model_ms + bucket.tool_ms > 0 || bucket.model_calls + bucket.tool_starts > 0;
}

interface ActiveBucket {
  readonly active: number;
  readonly bucket: number;
  readonly compactions: number;
}

export function laneBuckets(
  own: readonly SpanBucket[],
  others: readonly ActiveBucket[] = []
): StripBucket[] {
  const rows = new Map<number, StripBucket>();
  const add = (bucket: number, units: number, compactions: number) => {
    const held = rows.get(bucket);
    rows.set(bucket, {
      bucket,
      compactions: (held?.compactions ?? 0) + compactions,
      units: (held?.units ?? 0) + units,
    });
  };
  for (const one of own) add(one.bucket, worked(one) ? 1 : 0, one.compactions);
  for (const one of others) add(one.bucket, one.active, one.compactions);
  return [...rows.values()].sort((a, b) => a.bucket - b.bucket);
}

export function activeBuckets(
  sessions: readonly { readonly activity: readonly SpanBucket[] }[]
): ActiveBucket[] {
  const counts = new Map<number, number>();
  for (const session of sessions) {
    for (const one of session.activity) {
      if (worked(one)) counts.set(one.bucket, (counts.get(one.bucket) ?? 0) + 1);
    }
  }
  return [...counts].map(([bucket, active]) => ({ active, bucket, compactions: 0 }));
}

export function endedOf(figures: {
  readonly alive: boolean | null;
  readonly ended: SessionEnd | null;
}): SessionEnd | null {
  return figures.alive === false ? figures.ended : null;
}

export function atOnceWords(span: StripSpan): string {
  return span.units === 1 ? "1 agent" : `${span.units} agents at once`;
}

export function subagentWords(count: number): string {
  return countWords(count, "subagent", "subagents");
}

export function subagentNames(byName: Readonly<Record<string, number>>): string {
  return Object.entries(byName)
    .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
    .map(([name, count]) => `${count} ${name}`)
    .join(", ");
}

export function countWords(count: number, one: string, many: string): string {
  return `${count} ${count === 1 ? one : many}`;
}
