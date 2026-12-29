import { type Standstill, watch } from "./standstill";

export interface TopicWait {
  readonly topic: string;
  readonly since: number;
}

export interface SessionWatch {
  readonly mail: Standstill | undefined;
  readonly changes: ReadonlyMap<string, Standstill>;
}

export type WatchNotice =
  | { readonly kind: "mail-silent"; readonly since: number }
  | { readonly kind: "mail-answers" }
  | { readonly kind: "changes-silent"; readonly since: number; readonly topics: readonly string[] }
  | { readonly kind: "changes-answered"; readonly topics: readonly string[] };

export function observe(
  before: SessionWatch,
  mail: readonly Standstill[],
  topics: readonly TopicWait[],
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
  const watched = watch(before.mail, mail, now);
  if (watched.at !== undefined) due.push(watched.at);
  if (watched.news !== undefined) {
    const { kind, of } = watched.news;
    if (kind === "stands") notices.push({ kind: "mail-silent", since: of.since });
    else if (kind === "moves") notices.push({ kind: "mail-answers" });
    lines.push({ ...of, moves: kind === "moves" });
  }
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
    state: { mail: watched.still, changes },
    notices,
    lines,
    ...(due.length === 0 ? {} : { at: Math.min(...due) }),
  };
}
