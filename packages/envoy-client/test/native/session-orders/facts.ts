import type { SessionHandled, SessionList } from "@legion/contracts/envoy-native";
import type { SessionRequest } from "../../../src/native/session";

export const PUT_OFF_MS = 5_000;
export const UNANSWERED_MS = 5_000;

export interface Hearing {
  readonly store: string;
  readonly seq: bigint;
  readonly link: number;
  readonly rights: number;
  readonly call: number | undefined;
  readonly behind: readonly string[];
}

export interface Confirmed {
  readonly reads: readonly number[];
}

/** @internal The number under which the host got a message, and the reads that were open when a receipt for it had its
 * answer. */
export interface Taken {
  readonly store: string;
  readonly seq: bigint;
  readonly log?: Pick<SessionHandled, "log_id" | "log_seq">;
  readonly confirmed?: Confirmed;
}

/** @internal The highest number that the library got since it last read from the place, by the read `since` or later. The
 * page of an older read than `last`, the newest that has its page, does not have to count, and neither does one of a read
 * from before the service answered that it has no list, or an older one. A live copy that the host got always counts. */
export interface Had {
  readonly store: string;
  readonly seq: bigint;
  readonly since: number;
  readonly last: number;
}

/** @internal The service had lost the list, until it says `stored` again: to the whole list, or to a sign-in on what it has
 * where the answer to the whole one was lost. The first page of a read that goes out after that tells the host that its
 * follows slept. */
export interface Slept {
  readonly isLost: boolean;
  /** @internal The newest call when the list was stored, as long as no page of a later one has come. */
  readonly after: number | undefined;
  /** @internal The gaps of that page. Each may tell the host. One that no earlier page brought has to, until the host heard
   * it with another one. */
  readonly gaps: ReadonlyMap<string, "may" | "has to" | "told">;
}

export interface Sent {
  readonly request: SessionRequest["request"];
  readonly text: string;
  readonly at: number;
  readonly causes: number;
  readonly progress: number;
}

/** @internal The judge knows the calls, the answers, the host's words, what was stored and the clock, and nothing of the
 * library's own state. Each field is a value that is never changed in place, so a copy of the judge shares them. */
export interface Facts {
  readonly heard: ReadonlyMap<string, Hearing>;
  readonly taken: ReadonlyMap<string, Taken>;
  readonly passed: ReadonlySet<string>;
  readonly settled: ReadonlySet<string>;
  readonly hasPage: boolean;
  readonly had: Had;
  readonly listed: number;
  readonly putOff: ReadonlyMap<string, number>;
  readonly gaps: ReadonlyMap<string, Confirmed | undefined>;
  readonly sent: ReadonlyMap<string, Sent>;
  readonly newest: number;
  readonly slept: Slept;
  readonly refusedTopics: ReadonlySet<string>;
  readonly broughtGaps: ReadonlySet<string>;
  /** @internal The newest `list` that has its answer. The answer to an older one changes nothing. */
  readonly listAnswered: number;
  readonly ownList: Pick<SessionList, "log_id" | "list_seq" | "topics"> | null;
  readonly mayAsk: boolean;
  /** @internal The host could not name its whole list, so it is asked again whatever the service says meanwhile. */
  readonly hasToAsk: boolean;
  readonly place: { readonly store: string; readonly seq: bigint };
  readonly link: number;
  readonly rights: number;
  readonly causes: number;
  readonly progress: number;
  readonly isSilent: boolean;
}

export const NONE: Had = { store: "", seq: 0n, since: 0, last: 0 };

export const NOTHING: Facts = {
  heard: new Map(),
  taken: new Map(),
  passed: new Set(),
  settled: new Set(),
  hasPage: false,
  had: NONE,
  listed: 0,
  putOff: new Map(),
  gaps: new Map(),
  sent: new Map(),
  newest: 0,
  slept: { isLost: false, after: undefined, gaps: new Map() },
  refusedTopics: new Set(),
  broughtGaps: new Set(),
  listAnswered: 0,
  ownList: null,
  mayAsk: false,
  hasToAsk: false,
  place: { store: "", seq: 0n },
  link: 0,
  rights: 0,
  causes: 0,
  progress: 0,
  isSilent: false,
};

/** @internal What the judge knows, less what no later event can tell apart. For the number of a call stand the open calls
 * that are newer. */
export function textOf(
  facts: Facts,
  now: number,
  calls: ReadonlyMap<number, string>,
  matters: (id: string) => boolean,
  isGapOpen: (name: string) => boolean
): unknown {
  const { heard, taken, passed, settled, hasPage, had, listed } = facts;
  const { putOff, gaps, sent, slept, refusedTopics, place, isSilent } = facts;
  const { broughtGaps, listAnswered, ownList, mayAsk, hasToAsk } = facts;
  const { link, rights, causes, progress } = facts;
  const still = (confirmed: Confirmed | undefined) =>
    confirmed?.reads.flatMap((call) => calls.get(call) ?? []);
  const newerThan = (than: number) =>
    [...calls].flatMap(([call, name]) => (call > than ? [name] : []));
  const byName = ([a]: readonly [string, unknown], [b]: readonly [string, unknown]) =>
    a < b ? -1 : 1;
  return {
    heard: [...heard]
      .filter(([id]) => matters(id) && !passed.has(id))
      .sort(byName)
      .map(([id, at]) => ({
        id,
        store: at.store,
        seq: at.seq,
        isPresent: [at.link === link, at.rights === rights],
        behind: at.behind.filter(isGapOpen),
        by: at.call === undefined ? "live" : calls.get(at.call),
      })),
    taken: [...taken]
      .filter(([id]) => matters(id))
      .sort(byName)
      .map(([id, { store, seq, log, confirmed }]) => ({
        id,
        store,
        seq,
        log_id: log?.log_id,
        log_seq: log?.log_seq,
        reads: still(confirmed),
      })),
    passed: [...passed].filter(matters).sort(),
    settled: [...settled].filter(matters).sort(),
    hasPage,
    had: {
      store: had.store,
      seq: had.seq,
      by: [...calls].flatMap(([call, name]) =>
        call >= had.since && call > had.last ? [name] : []
      ),
    },
    isListed: listed === rights,
    putOff: [...putOff].filter(([, at]) => now - at < PUT_OFF_MS),
    gaps: [...gaps]
      .filter(([name]) => isGapOpen(name))
      .map(([name, confirmed]) => [name, still(confirmed)]),
    sent: [...sent]
      .filter(
        ([, last]) =>
          last.causes === causes && last.progress === progress && now - last.at < UNANSWERED_MS
      )
      .map(([name, { request, at }]) => ({ verb: name.split("/")[0], request, at })),
    slept: {
      isLost: slept.isLost,
      after: slept.after !== undefined && newerThan(slept.after),
      gaps: [...slept.gaps].filter(([name, word]) => word === "has to" || isGapOpen(name)),
    },
    refusedTopics: [...refusedTopics].sort(),
    broughtGaps: [...broughtGaps].filter(isGapOpen).sort(),
    listAnswered: newerThan(listAnswered),
    ownList,
    mayAsk,
    hasToAsk,
    place,
    isSilent,
  };
}
