import { appendFileSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type {
  HandleOutcome,
  NativeCopy,
  NativeGapReport,
  NativeHost,
  NativeNewerFormatCopy,
  NativeRefusalMarker,
} from "../../src/native/host";

/**
 * A host for the native library's tests: a `NativeHost` whose durable record is a file in a
 * directory the test gives it, outside NATS and its restores, so a host made again on the same
 * directory, as a client restarted, reads what the one before it recorded. The record keeps
 * handled messages, keyed by receiving session and publication digest, apart from reported gaps,
 * keyed by receiving session and gap identity, and each entry's time on the host's clock. A
 * session's record is made at its first copy or gap, and a marker kept apart from the record says
 * it was made, so a record lost while its marker stays answers `wait` rather than starting again.
 *
 * Each copy or gap goes through the order of a host with no effect/record transaction: show it
 * (the effect), then record it, then answer `applied`; one the record holds answers
 * `already-applied` and shows nothing; an unavailable authority or a lost record answers `wait`
 * and shows nothing. An entry stays at least 72 hours after it was recorded plus the host's clock
 * margin and is pruned only after that, on the host's clock, never for a count. Every step is an
 * event, appended in order to a file beside the record, so the events of every host made on the
 * directory read as one history. A test can hold each copy's and refusal marker's call open until
 * it answers it, as a host whose record is slow to become durable, and a wait it gives one answers
 * every later held call of the session too, as a host's wait to one copy answers every later call
 * of the context still open; and it can have refusal marker notices answered `wait`,
 * `already-applied` or thrown, a wait or throw answering every copy call `wait` until the marker
 * is called again.
 */

/** Where a host stops when a test crashes it: before it shows the item, after it showed it and
 *  before it recorded it, or after it recorded it and before the answer that lets the library
 *  write its receipt. */
const HOST_CRASH_POINTS = [
  "before-effect",
  "after-effect-before-record",
  "after-record-before-receipt",
] as const;
export type HostCrashPoint = (typeof HOST_CRASH_POINTS)[number];

/** The error a crashed host gives the library, at the crash and at every later call: the process
 *  it stands for is gone. */
export class HostCrash extends Error {
  constructor(readonly point: HostCrashPoint) {
    super(`the host crashed ${point}`);
    this.name = "HostCrash";
  }
}

/** The duplicate window of a session copy, from its first store: `Nats-TTL: 72h`. */
const HOST_RETENTION_BASE_MS = 72 * 60 * 60 * 1000;

/** How a test has the host answer one refusal marker notice: `wait`, `already-applied`, or a
 *  throw, as a host whose record cannot be written. */
export type RefusalAnswer = "wait" | "already-applied" | "throw";

/** One step of the host, in the order it took them. */
export interface HostEvent {
  readonly step:
    | "called"
    | "effect"
    | "recorded"
    | "answered"
    | "threw"
    | "crashed"
    | "pruned"
    | "waits_for_newer_reader"
    | "told";
  /** A copy, a gap, a refusal marker's notice (`refusedCopies`), or the count of a catch-up
   *  request's withheld copies (`withheldCopies`). */
  readonly item: "copy" | "gap" | "refusal" | "withheld";
  readonly session: string;
  /** A copy's publication digest, a gap's key ({@link gapKey}), a refusal marker's id, or the
   *  context a count of withheld copies is told for. */
  readonly key: string;
  /** The host's clock at the step. */
  readonly at: number;
  /** A copy given as a replay. */
  readonly replay?: boolean;
  readonly outcome?: HandleOutcome;
  readonly point?: HostCrashPoint;
  /** The newer envelope format a copy that waits for a newer reader names. */
  readonly format?: number;
  /** The number of withheld copies a catch-up request's frames held. */
  readonly count?: number;
  /** What a refusal marker's notice names, each number in decimal. */
  readonly refusal?: {
    readonly subject: string;
    readonly count: string;
    readonly firstMs: string;
    readonly lastMs: string;
    readonly limit: string;
  };
}

/** A refusal marker's notice the record holds: its count and its latest refusal time, in decimal,
 *  and the time it was recorded. */
export interface RecordedRefusal {
  readonly count: string;
  readonly lastMs: string;
  readonly at: number;
}

/** The durable record: for each session, its handled copies and its reported gaps, each with the
 *  time it was recorded, and its refusal markers' notices, by mailbox subject and first refusal
 *  time. */
export interface HostRecord {
  readonly sessions: Record<
    string,
    {
      readonly copies: Record<string, number>;
      readonly gaps: Record<string, number>;
      refusals?: Record<string, RecordedRefusal>;
    }
  >;
}

export interface HostStandInOptions {
  /** The directory the record, the markers and the events live in, which outlives the host. */
  readonly directory: string;
  /** The host's clock, milliseconds since the Unix epoch. `Date.now` unless given. */
  readonly now?: () => number;
  /** The margin the host declares between its clock and NATS's, which each entry is kept for
   *  beyond the 72 hours: five minutes unless given. */
  readonly clockMarginMs?: number;
  /** The topics the host follows, which `follows` answers: none unless given. */
  readonly follows?: readonly string[];
}

export interface HostStandIn extends NativeHost {
  /** How long an entry is kept after it was recorded: 72 hours and the clock margin. */
  readonly retentionMs: number;
  /** Every event of every host made on the directory, in order. */
  events(): HostEvent[];
  /** The durable record as the file holds it now. */
  record(): HostRecord;
  /** Whether the authority that answers is away: while it is, every copy and gap answers
   *  `wait`. */
  authorityUnavailable(away: boolean): void;
  /** Deletes the session's record and keeps its marker, as a lost initialized-session record. */
  loseRecord(session: string): void;
  /** Crashes the host at `point` of the next copy or gap that reaches it. */
  crashAt(point: HostCrashPoint): void;
  /** Sets the topics `follows` answers. */
  setFollows(follows: readonly string[]): void;
  /** Holds each copy's and refusal marker's call open from the call on, until
   *  {@link answerHeld} answers it: every one for `true`, those of the keys given, none for
   *  `false`; a call not held goes on at once. */
  holdCalls(which: boolean | readonly string[]): void;
  /** Answers the next refusal marker notices as `answers` name them, in order, and each after
   *  them by the host's own handling. After a `wait` or a throw every copy call of the session
   *  answers `wait` until the marker's next call, as a host's wait to one item answers every later
   *  call of the context. */
  answerRefusals(answers: readonly RefusalAnswer[]): void;
  /** The keys of the calls held open now, a copy's digest or a refusal marker's id, in the order
   *  they were made. */
  heldCalls(): string[];
  /** Answers the held call of `key`: by the host's own handling, or with `wait`, which answers
   *  every later held call of its session `wait` too. */
  answerHeld(key: string, outcome?: "wait"): void;
}

const RECORD_FILE = "host-record.json";
const MARKERS_FILE = "host-markers.json";
const EVENTS_FILE = "host-events.jsonl";

/** The text of `file`, or `fallback` where there is no such file. */
function readOr(file: string, fallback: string): string {
  try {
    return readFileSync(file, "utf-8");
  } catch (error) {
    if (error instanceof Error && "code" in error && error.code === "ENOENT") return fallback;
    throw error;
  }
}

/**
 * The key a gap is recorded under: a role gap's gap identity (its scalar or range digest, which
 * names no kind, so one message reported under two kinds is one entry); a session mailbox's gap by
 * its mailbox, stream identity, kind and first sequence; a replaced stream by the mailbox and the
 * new identity; a context's gap by its kind and retirement record. Only a role gap has a contracts
 * digest.
 */
export function gapKey(gap: NativeGapReport): string {
  switch (gap.mailbox) {
    case "role":
      return gap.identity.digest;
    case "session":
      return `session ${gap.subject} ${gap.mailboxStreamId} ${gap.kind} ${gap.firstSeq}`;
    case "stream":
      return `stream ${gap.subject} ${gap.mailboxStreamId} ${gap.kind}`;
    case "context":
      return gap.kind === "context_retired"
        ? `context ${gap.kind} ${gap.retirementSeq}`
        : `context ${gap.kind}`;
  }
}

/** A host on `options.directory`, reading whatever an earlier host there recorded. */
export function hostStandIn(options: HostStandInOptions): HostStandIn {
  const { directory } = options;
  const now = options.now ?? Date.now;
  const retentionMs = HOST_RETENTION_BASE_MS + (options.clockMarginMs ?? 5 * 60 * 1000);
  const recordFile = join(directory, RECORD_FILE);
  const markersFile = join(directory, MARKERS_FILE);
  const eventsFile = join(directory, EVENTS_FILE);
  let follows = [...(options.follows ?? [])];
  let away = false;
  let crashPoint: HostCrashPoint | undefined;
  let crashed: HostCrash | undefined;
  /** Which calls of copies and refusal markers are held: every one, none, or those of the keys. */
  let holding: boolean | readonly string[] = false;
  /** The copy and refusal marker calls held open, in the order they were made. */
  let held: {
    readonly session: string;
    readonly key: string;
    readonly go: (outcome: "go" | "wait") => void;
  }[] = [];
  /** How the next refusal marker notices are answered, in order, before the host's own handling. */
  let refusalAnswers: RefusalAnswer[] = [];
  /** The sessions whose refusal marker was last answered `wait` or threw: their copies answer
   *  `wait` until its next call. */
  const waitingOnMarker = new Set<string>();

  const readRecord = (): HostRecord => JSON.parse(readOr(recordFile, '{"sessions":{}}'));
  const readMarkers = (): string[] => JSON.parse(readOr(markersFile, "[]"));

  function event(entry: Omit<HostEvent, "at">): void {
    appendFileSync(eventsFile, `${JSON.stringify({ ...entry, at: now() })}\n`);
  }

  /** Crashes the host when the test set `point`. */
  function crashIf(point: HostCrashPoint, base: Omit<HostEvent, "at" | "step">): void {
    if (crashPoint !== point) return;
    crashPoint = undefined;
    crashed = new HostCrash(point);
    event({ ...base, step: "crashed", point });
    throw crashed;
  }

  /** The handling of one copy, gap or refusal marker under `key`, in the order of a host with no
   *  effect/record transaction. A refusal marker's record is its mailbox's and its first time's,
   *  and holds it when it holds a count at least as large and a last time at least as late. */
  async function apply(
    item: "copy" | "gap" | "refusal",
    session: string,
    key: string,
    replay: boolean | undefined,
    refusal?: NativeRefusalMarker
  ): Promise<HandleOutcome> {
    if (crashed !== undefined) throw crashed;
    const base = {
      item,
      session,
      key,
      ...(replay === undefined ? {} : { replay }),
      ...(refusal === undefined
        ? {}
        : {
            refusal: {
              subject: refusal.subject,
              count: `${refusal.count}`,
              firstMs: `${refusal.firstMs}`,
              lastMs: `${refusal.lastMs}`,
              limit: refusal.limit,
            },
          }),
    };
    event({ ...base, step: "called" });
    const answer = (outcome: HandleOutcome) => {
      event({ ...base, step: "answered", outcome });
      return outcome;
    };
    if (holding === true ? item !== "gap" : holding !== false && holding.includes(key)) {
      const gate = Promise.withResolvers<"go" | "wait">();
      held.push({ session, key, go: gate.resolve });
      if ((await gate.promise) === "wait") return answer("wait");
    }
    if (item === "copy" && waitingOnMarker.has(session)) return answer("wait");
    if (item === "refusal") {
      waitingOnMarker.delete(session);
      const scripted = refusalAnswers.shift();
      if (scripted === "wait" || scripted === "throw") waitingOnMarker.add(session);
      if (scripted === "throw") {
        event({ ...base, step: "threw" });
        throw new Error("the host's record could not be written");
      }
      if (scripted !== undefined) return answer(scripted);
    }
    if (away) return answer("wait");
    const record = readRecord();
    const at = now();
    for (const [pruned, entries] of Object.entries(record.sessions)) {
      for (const [kind, map] of [
        ["copy", entries.copies],
        ["gap", entries.gaps],
      ] as const) {
        for (const [entry, recordedAt] of Object.entries(map)) {
          if (at - recordedAt <= retentionMs) continue;
          delete map[entry];
          event({ item: kind, session: pruned, key: entry, step: "pruned" });
        }
      }
    }
    let entries = record.sessions[session];
    if (entries === undefined) {
      const markers = readMarkers();
      if (markers.includes(session)) {
        writeFileSync(recordFile, JSON.stringify(record));
        return answer("wait");
      }
      entries = { copies: {}, gaps: {} };
      record.sessions[session] = entries;
      writeFileSync(markersFile, JSON.stringify([...markers, session]));
    }
    let holds: boolean;
    let keep: () => void;
    if (refusal === undefined) {
      const kept = item === "copy" ? entries.copies : entries.gaps;
      holds = kept[key] !== undefined;
      keep = () => {
        kept[key] = now();
      };
    } else {
      entries.refusals ??= {};
      const refusals = entries.refusals;
      const recordKey = `${refusal.subject} ${refusal.firstMs}`;
      const recorded = refusals[recordKey];
      holds =
        recorded !== undefined &&
        BigInt(recorded.count) >= refusal.count &&
        BigInt(recorded.lastMs) >= refusal.lastMs;
      keep = () => {
        refusals[recordKey] = { count: `${refusal.count}`, lastMs: `${refusal.lastMs}`, at: now() };
      };
    }
    if (holds) {
      writeFileSync(recordFile, JSON.stringify(record));
      return answer("already-applied");
    }
    crashIf("before-effect", base);
    event({ ...base, step: "effect" });
    crashIf("after-effect-before-record", base);
    keep();
    writeFileSync(recordFile, JSON.stringify(record));
    event({ ...base, step: "recorded" });
    crashIf("after-record-before-receipt", base);
    return answer("applied");
  }

  return {
    retentionMs,
    handle: (copy: NativeCopy) => apply("copy", copy.session, copy.publicationDigest, copy.replay),
    reportGap: (gap: NativeGapReport) => apply("gap", gap.session, gapKey(gap), undefined),
    refusedCopies: (session: string, _ctx: string, marker: NativeRefusalMarker) =>
      apply("refusal", session, marker.id, undefined, marker),
    waitsForNewerReader: (copy: NativeNewerFormatCopy) =>
      event({
        item: "copy",
        session: copy.session,
        key: copy.publicationDigest,
        step: "waits_for_newer_reader",
        format: copy.format,
        replay: copy.replay,
      }),
    withheldCopies: (session: string, ctx: string, count: number) =>
      event({ item: "withheld", session, key: ctx, step: "told", count }),
    follows: async () => [...follows],
    events: () =>
      readOr(eventsFile, "")
        .split("\n")
        .filter((line) => line !== "")
        .map((line) => JSON.parse(line) as HostEvent),
    record: readRecord,
    authorityUnavailable(next) {
      away = next;
    },
    loseRecord(session) {
      const record = readRecord();
      delete record.sessions[session];
      writeFileSync(recordFile, JSON.stringify(record));
    },
    crashAt(point) {
      crashPoint = point;
    },
    setFollows(next) {
      follows = [...next];
    },
    holdCalls(which) {
      holding = which;
    },
    answerRefusals(answers) {
      refusalAnswers = [...answers];
    },
    heldCalls: () => held.map((call) => call.key),
    answerHeld(key, outcome) {
      const at = held.findIndex((call) => call.key === key);
      const call = held[at];
      if (call === undefined) throw new Error(`no call of ${key} is held`);
      const answered =
        outcome === "wait"
          ? held.filter((other, index) => index >= at && other.session === call.session)
          : [call];
      held = held.filter((other) => !answered.includes(other));
      for (const each of answered) each.go(outcome ?? "go");
    },
  };
}

/** The publication digests `host` showed for session `sid`, in the order it showed them. */
export function shown(host: HostStandIn, sid: string): string[] {
  return host
    .events()
    .filter((event) => event.session === sid && event.item === "copy" && event.step === "effect")
    .map((event) => event.key);
}

/** The copies `host` was called for in session `sid`, by digest, from its `from`th event on. */
export function called(host: HostStandIn, sid: string, from = 0): string[] {
  return host
    .events()
    .slice(from)
    .filter((event) => event.session === sid && event.item === "copy" && event.step === "called")
    .map((event) => event.key);
}

/** What `host` answered for `key` in session `sid`, in order. */
export function answered(host: HostStandIn, sid: string, key: string): string[] {
  return host
    .events()
    .filter((event) => event.session === sid && event.key === key && event.step === "answered")
    .map((event) => event.outcome ?? "");
}
