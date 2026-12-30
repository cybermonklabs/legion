import type { SessionNews } from "../client";
import type { Report } from "./dues";
import type { Facts } from "./facts";
import type { Known } from "./known";
import type { SaveState, TakenIn } from "./save-state";

const ELSEWHERE = "changed_elsewhere";

interface TellRules {
  readonly facts: Facts;
  readonly state: SaveState;
  readonly report: Report;
}

export function same(a: unknown, b: unknown): boolean {
  return Bun.deepEquals(a, b);
}

export function byTopic<T extends { readonly topic: string }>(all: readonly T[]): T[] {
  return [...all].sort((a, b) => (a.topic < b.topic ? -1 : 1));
}

/** Holds what one save tells the agent against the list before, the list after, and the answers between them. */
export function checkTold(
  { facts, state, report }: TellRules,
  known: Known,
  news: SessionNews,
  taken: TakenIn | undefined
): void {
  const [off, on] = [news.takenOff, news.takenOn].map((all) => all.map(({ topic }) => topic));
  const both = off?.find((topic) => on?.includes(topic));
  if (both !== undefined) report("told", "must not", `${both} is taken off and on in one save`);
  const isRepeat = state.failed !== undefined && same(state.failed.news, news);
  for (const { topic, reason } of news.takenOff) {
    if (reason === ELSEWHERE || isRepeat) continue;
    if (state.told.has(topic)) report("told", "must not", `${topic} is taken off a second time`);
    else if (!state.owedRemovals.has(topic) && !state.earlyRemovals.has(topic)) {
      report("told", "must not", `${topic} is told as taken off, and no answer says so`);
    }
  }
  if (news.list === undefined || taken === undefined) return;
  const before = facts.truth.host.savedList?.topics ?? [];
  const now = news.list.topics;
  const { wishes } = known.list;
  const isExplained = (topic: string) =>
    news.answered.some((id) =>
      wishes.some(({ change }) => change.id === id && change.topic === topic)
    ) ||
    wishes.some(({ change }) => change.topic === topic) ||
    news.refused.some((one) => one.topic === topic) ||
    (news.changes ?? []).some((one) => one.topic === topic);
  for (const topic of now) {
    const isTold = on?.includes(topic) ?? false;
    if (before.includes(topic) === isTold && (isTold || !isExplained(topic))) {
      if (before.includes(topic))
        report("told", "must not", `${topic} is told as new, and it is not`);
    } else if (!before.includes(topic) && !isTold && !isExplained(topic)) {
      report("told", "has to", `the host does not hear that ${topic} is new`);
    }
  }
  for (const topic of before) {
    if (now.includes(topic) || off?.includes(topic) || isExplained(topic)) continue;
    report("told", "has to", `the host does not hear that ${topic} is gone`);
  }
  for (const { topic, reason } of news.takenOff) {
    const isGone = before.includes(topic) && !now.includes(topic);
    if (reason === ELSEWHERE && !isGone) {
      report("told", "must not", `${topic} is told as ended elsewhere, and it is not`);
    }
  }
  for (const topic of on ?? []) {
    if (now.includes(topic) || state.restored.includes(topic)) continue;
    report("add back", "must not", `${topic} comes back, and no rule adds it`);
  }
  const missing = state.restored.find((topic) => !on?.includes(topic));
  if (missing !== undefined) {
    report("add back", "has to", `${missing} is missing in the list and does not come back`);
  }
  const isRefusedRight = same(byTopic(taken.refused), byTopic(news.refused));
  if (!isRefusedRight) report("told", "has to", "the host does not hear what was refused, and why");
}
