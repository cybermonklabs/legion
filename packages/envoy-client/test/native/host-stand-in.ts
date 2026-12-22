import { appendFileSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type {
  HandleOutcome,
  NativeCopy,
  NativeGapReport,
  NativeHost,
  NativeNewerFormatCopy,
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
 * directory read as one history.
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

/** One step of the host, in the order it took them. */
export interface HostEvent {
  readonly step:
    | "called"
    | "effect"
    | "recorded"
    | "answered"
    | "crashed"
    | "pruned"
    | "waits_for_newer_reader";
  readonly item: "copy" | "gap";
  readonly session: string;
  /** A copy's publication digest, or a gap's key ({@link gapKey}). */
  readonly key: string;
  /** The host's clock at the step. */
  readonly at: number;
  /** A copy given as a replay. */
  readonly replay?: boolean;
  readonly outcome?: HandleOutcome;
  readonly point?: HostCrashPoint;
  /** The newer envelope format a copy that waits for a newer reader names. */
  readonly format?: number;
}

/** The durable record: for each session, its handled copies and its reported gaps, each with the
 *  time it was recorded. */
export interface HostRecord {
  readonly sessions: Record<
    string,
    { readonly copies: Record<string, number>; readonly gaps: Record<string, number> }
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

  /** The handling of one copy or gap under `key`, in the order of a host with no effect/record
   *  transaction. */
  async function apply(
    item: "copy" | "gap",
    session: string,
    key: string,
    replay: boolean | undefined
  ): Promise<HandleOutcome> {
    if (crashed !== undefined) throw crashed;
    const base = { item, session, key, ...(replay === undefined ? {} : { replay }) };
    event({ ...base, step: "called" });
    const answer = (outcome: HandleOutcome) => {
      event({ ...base, step: "answered", outcome });
      return outcome;
    };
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
    const kept = item === "copy" ? entries.copies : entries.gaps;
    if (kept[key] !== undefined) {
      writeFileSync(recordFile, JSON.stringify(record));
      return answer("already-applied");
    }
    crashIf("before-effect", base);
    event({ ...base, step: "effect" });
    crashIf("after-effect-before-record", base);
    kept[key] = now();
    writeFileSync(recordFile, JSON.stringify(record));
    event({ ...base, step: "recorded" });
    crashIf("after-record-before-receipt", base);
    return answer("applied");
  }

  return {
    retentionMs,
    handle: (copy: NativeCopy) => apply("copy", copy.session, copy.publicationDigest, copy.replay),
    reportGap: (gap: NativeGapReport) => apply("gap", gap.session, gapKey(gap), undefined),
    waitsForNewerReader: (copy: NativeNewerFormatCopy) =>
      event({
        item: "copy",
        session: copy.session,
        key: copy.publicationDigest,
        step: "waits_for_newer_reader",
        format: copy.format,
        replay: copy.replay,
      }),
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
