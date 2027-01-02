import { QUIET_AFTER_MS } from "../activity-strip/strip-axis";
import { clockWords, durationWords } from "../activity-strip/time-words";
import type { SessionNow, TimeByState } from "./activity-contract";

export type TimeTone = "work" | "wait" | "alert" | "quiet";

export interface TimePart {
  readonly key: string;
  readonly label: string;
  readonly ms: number;
  readonly tone: TimeTone;
}

const STATES: Readonly<Record<string, { readonly label: string; readonly tone: TimeTone }>> = {
  interrupted: { label: "Interrupted", tone: "alert" },
  message_wait: { label: "Waiting for a message", tone: "wait" },
  model: { label: "Model", tone: "work" },
  outside_classifier: { label: "Not classified", tone: "quiet" },
  parked: { label: "Between turns", tone: "wait" },
  poll_loop: { label: "Waiting on a tool", tone: "wait" },
  residual_gap: { label: "Gaps", tone: "quiet" },
  stalled: { label: "Stalled", tone: "alert" },
  tool_wait: { label: "Waiting on a tool", tone: "wait" },
  tool_work: { label: "Tools", tone: "work" },
};

const TONE_ORDER: readonly TimeTone[] = ["work", "wait", "alert", "quiet"];

export function sentenceCase(words: string): string {
  const spaced = words.replaceAll("_", " ").trim();
  return spaced === "" ? spaced : spaced[0]?.toUpperCase() + spaced.slice(1);
}

export function timeParts(byState: TimeByState): TimePart[] {
  const merged = new Map<string, TimePart>();
  for (const [key, ms] of Object.entries(byState)) {
    if (ms <= 0) continue;
    const known = STATES[key] ?? { label: sentenceCase(key), tone: "quiet" as const };
    const held = merged.get(known.label);
    merged.set(known.label, {
      key: held?.key ?? key,
      label: known.label,
      ms: (held?.ms ?? 0) + ms,
      tone: known.tone,
    });
  }
  return [...merged.values()].sort(
    (a, b) => TONE_ORDER.indexOf(a.tone) - TONE_ORDER.indexOf(b.tone) || b.ms - a.ms
  );
}

export function roleWords(role: string | null | undefined): string {
  return role === null || role === undefined || role === "" ? "Agent" : sentenceCase(role);
}

const NOW_STATES: Readonly<Record<string, string>> = {
  message_wait: "waiting for a message",
  model: "thinking",
  parked: "between turns",
  poll_loop: "waiting on a tool",
};

export function agentNowWords({
  endedAt,
  lastEventAt,
  now,
  observedAt,
}: {
  readonly endedAt: string | null;
  readonly lastEventAt: string | null;
  readonly now: SessionNow | null;
  readonly observedAt: string;
}): string {
  const seen = Date.parse(observedAt);
  if (endedAt !== null && Date.parse(endedAt) <= seen) return `ended ${clockWords(endedAt)}`;
  if (now !== null) {
    const doing =
      now.state === "tool_work"
        ? `running ${now.tool ?? "a tool"}`
        : (NOW_STATES[now.state] ?? sentenceCase(now.state).toLowerCase());
    return `${doing} for ${durationWords(seen - Date.parse(now.since))}`;
  }
  if (lastEventAt === null) return "last step not known";
  const quiet = seen - Date.parse(lastEventAt);
  const step = `last step at ${clockWords(lastEventAt)}`;
  return quiet >= QUIET_AFTER_MS ? `${step}, ${durationWords(quiet)} ago` : step;
}

export function countWords(count: number, one: string, many: string): string {
  return `${count} ${count === 1 ? one : many}`;
}
