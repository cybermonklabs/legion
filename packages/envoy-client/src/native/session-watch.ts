import { type Standstill, type Watched, watch } from "./standstill";

export interface TopicWait {
  readonly topic: string;
  readonly since: number;
}

/**
 * `progress`: how far the mail had come when it last stood still for another reason than the host. Until it has come
 * further, the end of that reason is no answer: a new connection alone brings no mail.
 */
export interface SessionWatch {
  readonly mail: Standstill | undefined;
  readonly progress?: number;
  readonly receipts?: Standstill;
  readonly changes: ReadonlyMap<string, Standstill>;
}

export type WatchNotice =
  | { readonly kind: "mail-silent"; readonly since: number }
  | { readonly kind: "mail-answers" }
  | { readonly kind: "receipts-silent"; readonly since: number }
  | { readonly kind: "receipts-answered" }
  | { readonly kind: "changes-silent"; readonly since: number; readonly topics: readonly string[] }
  | { readonly kind: "changes-answered"; readonly topics: readonly string[] };

/** `progress` counts the pages that have come and the heartbeats that have shown nothing new. */
export interface Observed {
  readonly mail: readonly Standstill[];
  readonly progress: number;
  readonly receipts: readonly Standstill[];
  readonly topics: readonly TopicWait[];
}

export function observe(
  before: SessionWatch,
  { mail, progress, receipts, topics }: Observed,
  now: number
): {
  readonly state: SessionWatch;
  readonly notices: readonly WatchNotice[];
  readonly lines: readonly {
    readonly what: string;
    readonly since: number;
    readonly moves: boolean;
  }[];
  readonly at?: number;
} {
  const notices: WatchNotice[] = [];
  const lines: { what: string; since: number; moves: boolean }[] = [];
  const due: number[] = [];
  const take = (
    { at, news }: Watched<Standstill>,
    silent: "mail-silent" | "receipts-silent",
    answers: "mail-answers" | "receipts-answered"
  ): void => {
    if (at !== undefined) due.push(at);
    if (news === undefined) return;
    const { kind, of } = news;
    if (kind === "stands") notices.push({ kind: silent, since: of.since });
    else if (kind === "moves") notices.push({ kind: answers });
    lines.push({ ...of, moves: kind === "moves" });
  };
  const found = watch(before.mail, mail, now);
  const isHeld = found.still === undefined && progress <= (before.progress ?? -Infinity);
  const watched = isHeld ? { still: before.mail, at: found.at } : found;
  const stands = !isHeld && watched.still !== undefined && watched.still.what !== "host";
  const reached = stands ? progress : watched.still && before.progress;
  take(watched, "mail-silent", "mail-answers");
  const confirming = watch(before.receipts, receipts, now);
  take(confirming, "receipts-silent", "receipts-answered");
  const changes = new Map<string, Standstill>();
  const silent: TopicWait[] = [];
  const answered: string[] = [];
  const current = new Map(topics.map((entry) => [entry.topic, entry]));
  const names = new Set([...before.changes.keys(), ...current.keys()]);
  for (const topic of names) {
    const entry = current.get(topic);
    const result = watch(
      before.changes.get(topic),
      entry === undefined ? [] : [{ what: topic, since: entry.since }],
      now
    );
    if (result.at !== undefined) due.push(result.at);
    if (result.still !== undefined) changes.set(topic, result.still);
    if (result.news?.kind === "stands" && entry !== undefined) silent.push(entry);
    if (result.news?.kind === "moves") answered.push(topic);
  }
  if (silent.length > 0)
    notices.push({
      kind: "changes-silent",
      since: Math.min(...silent.map(({ since }) => since)),
      topics: silent.map(({ topic }) => topic),
    });
  if (answered.length > 0) notices.push({ kind: "changes-answered", topics: answered });
  return {
    state: {
      mail: watched.still,
      changes,
      ...(reached === undefined ? {} : { progress: reached }),
      ...(confirming.still === undefined ? {} : { receipts: confirming.still }),
    },
    notices,
    lines,
    ...(due.length === 0 ? {} : { at: Math.min(...due) }),
  };
}
