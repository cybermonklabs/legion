import type { IssueReloadHint } from "@legion/contracts";
import type {
  CATCHUP_GAP_KINDS,
  NativeOrigin,
  ROLE_GAP_KINDS,
  SESSION_GAP_KINDS,
} from "@legion/contracts/envoy-native";
import type { AcceptedGap } from "./frame-acceptance";
import type { NativeSession } from "./session";

/**
 * What the native library asks of its host, the agent host that shows messages to the agent: it
 * handles each copy, and reports each gap, through the host's durable record, and it names the
 * topics the host follows when the context first registers. The library selects no transport and
 * holds no host behavior; these types are the whole contract.
 */

/**
 * The host's answer to a gap. `applied`: its durable record now holds it, after it was shown.
 * `already-applied`: the record held it already, so nothing is shown again. `wait`: the authority
 * that answers cannot (it is away, or the initialized-session record is lost), so the position waits
 * and the library asks again. Any other answer is an error.
 */
export const GAP_OUTCOMES = ["applied", "already-applied", "wait"] as const;
export type GapOutcome = (typeof GAP_OUTCOMES)[number];

/**
 * The host's answer to a copy: a gap's three, `wait` also while a copy that may already have run
 * waits for the agent to open it, and `unopened`, which ends that wait: the agent did not open it,
 * and whether it acted on it is not known. The host alone decides when a wait ends; the library
 * ends none at any age and takes no other reason.
 */
export const HANDLE_OUTCOMES = [...GAP_OUTCOMES, "unopened"] as const;
export type HandleOutcome = (typeof HANDLE_OUTCOMES)[number];

/** The host's answer to `contextIsNew`: `new`, a context its session never began, which the host
 *  recorded as begun before it answered; `known`, any other, or one the host cannot record. */
export const CONTEXT_IS_NEW_ANSWERS = ["new", "known"] as const;
export type ContextIsNewAnswer = (typeof CONTEXT_IS_NEW_ANSWERS)[number];

/** Where a copy is stored: its mailbox, its sequence there and the stream identity it was read
 *  under. */
export interface NativeMailboxPlace {
  readonly subject: string;
  readonly sequence: bigint;
  readonly mailboxStreamId: string;
}

/** A session copy's place in the stream it was published to: that stream's identity and the
 *  copy's sequence there. */
export interface NativeSourcePlace {
  readonly streamId: string;
  readonly sequence: bigint;
}

/**
 * One copy for the host to handle, keyed by the receiving session and the publication digest. The
 * original destination subject is `origin.subject`, the verified `Envoy-Origin-Subject` of an
 * accepted frame. A replay is given as one, and its handling moves no position.
 */
export interface NativeCopy {
  readonly session: string;
  readonly publicationDigest: string;
  readonly origin: NativeOrigin;
  /** The copy's body, as stored: an envelope the contracts' `EnvelopeSchema` takes, since a copy
   *  whose body is none is refused before any host sees it. */
  readonly envelope: Uint8Array;
  readonly mailbox: NativeMailboxPlace;
  /** The place a copy of session mail was published at, which the host saves with its record of
   *  the message, and again when it answers `already-applied`, since a message sent again has a
   *  new one. A role copy names none, which proves no loss. */
  readonly source?: NativeSourcePlace;
  /** When the mailbox stream stored the copy, in nanoseconds since the Unix epoch, from which the
   *  host counts the message's 72 hours. */
  readonly storedAtNs: bigint;
  readonly replay: boolean;
}

export type RoleGapKind = (typeof ROLE_GAP_KINDS)[number];
/** A session mailbox's gap: a stored gap marker's kind, or a catch-up answer's. */
export type SessionMailboxGapKind =
  | (typeof SESSION_GAP_KINDS)[number]
  | (typeof CATCHUP_GAP_KINDS)[number];
/** A context's own gap: a challenge's report before the context registers again, or a
 *  `context_unknown` gap marker's. */
export type ContextGapKind = Extract<NativeGapReport, { readonly mailbox: "context" }>["kind"];

/** The gap identity the host keys a role gap's record on: the contracts' scalar gap digest of one
 *  covered message, or the range digest of a retention descriptor (`from`, `through`]. The kind
 *  is no part of it, so one message reported under two kinds is one record. */
export type RoleGapIdentity =
  | { readonly form: "scalar"; readonly digest: string; readonly coveredSeq: bigint }
  | {
      readonly form: "range";
      readonly digest: string;
      readonly from: bigint;
      readonly through: bigint;
    };

/**
 * What the host can read again from Dispatch for what a gap covers: the issue state that the
 * context's applied follows name, as the contracts' `issueReloadHints` classifies them, never a
 * follow change still pending. The list is a hint and never a recovery: the gap still loses every
 * copy it covers. Direct mail, role mail and a follow of any other family name nothing, so a role
 * mailbox's gap names none.
 */
export type NativeReloadState = readonly IssueReloadHint[];

/** One gap for the host to show and record, never as a handled message. */
export type NativeGapReport = {
  readonly session: string;
  /** The name of the gap's record within the session, which the library makes and the host only
   *  saves and compares: two gaps never share one, and a gap told again, after a `wait` or a
   *  restart, has the one it had. A challenge is a gap of its own each time catch-up makes one,
   *  as for a library that restarts before its context registered. */
  readonly recordKey: string;
  readonly reload: NativeReloadState;
} & (
  | {
      readonly mailbox: "role";
      readonly subject: string;
      readonly mailboxStreamId: string;
      readonly kind: RoleGapKind;
      readonly identity: RoleGapIdentity;
    }
  /** A gap of a session mailbox the context reads, or of a same-principal predecessor's mailbox
   *  whose retention gap item an inherited read brought, which the library tells once a run. */
  | {
      readonly mailbox: "session";
      readonly subject: string;
      readonly mailboxStreamId: string;
      readonly kind: SessionMailboxGapKind;
      /** The first mailbox sequence the gap covers: a catch-up answer's `first_seq`, or a stored
       *  gap marker's or a predecessor's gap item's own sequence. */
      readonly firstSeq: bigint;
    }
  /** The mailbox stream was replaced under the context: a tail answer named a new identity. It
   *  names the new identity alone, since nothing gives the replacement a first sequence. */
  | {
      readonly mailbox: "stream";
      readonly subject: string;
      readonly kind: "stream_replaced";
      /** The new mailbox stream identity. */
      readonly mailboxStreamId: string;
    }
  /** A context whose head in force is a retirement: a challenge of reason `retired`. `ctx` is the
   *  context the gap is of. */
  | {
      readonly mailbox: "context";
      readonly kind: "context_retired";
      readonly ctx: string;
      /** The retirement record in force: its sequence and the stream it is in. */
      readonly retirementSeq: bigint;
      readonly retirementStream: string;
    }
  /** A context whose state can never be resolved, with no position: a challenge of reason
   *  `unknown`, or a `context_unknown` gap marker. `ctx` is the context the gap is of: a marker's
   *  `Envoy-Gap-Context`. */
  | {
      readonly mailbox: "context";
      readonly kind: "context_unknown";
      readonly ctx: string;
    }
);

/** A copy whose envelope names a format newer than this library reads. It waits for a newer
 *  reader: no receipt, no dead letter, and no position moves past it. */
export interface NativeNewerFormatCopy {
  readonly session: string;
  readonly publicationDigest: string;
  /** The envelope's `format`. */
  readonly format: number;
  readonly mailbox: NativeCopy["mailbox"];
  /** A replay frame's copy, which moves no position, so nothing waits behind it. */
  readonly replay: boolean;
}

/** The host's side of the native library. */
export interface NativeHost {
  /** Tells the host, once for each start of context `ctx` and before its first `handle` call, the
   *  highest source the context's saved position says the host handled, undefined where it handled
   *  none. The host's record is durable before that position is, so a host whose record holds no
   *  message of that place runs an older conversation than the one that handled it. The library
   *  waits on nothing the host does with it. */
  savedSourcePlace(session: string, ctx: string, place: NativeSourcePlace | undefined): void;
  /** Shows and records one copy, keyed by `copy.session` and `copy.publicationDigest`. A copy can
   *  come again, answered `already-applied` once the record holds it or `unopened` once it ended so,
   *  and while an earlier call of it is still out. */
  handle(copy: NativeCopy): Promise<HandleOutcome>;
  /** Shows and records one gap, keyed by its session and its `recordKey`. A challenge's report is
   *  asked again after `hostRetryMs` while it answers `wait`, throws or is not answered within
   *  `hostAnswerWaitMs`, and the context registers again only once it answered `applied` or
   *  `already-applied`. */
  reportGap(gap: NativeGapReport): Promise<GapOutcome>;
  /** Whether context `ctx` of `session` is one the session never began, asked over a challenge
   *  over a missing head, before any report: `generationSeen` is the challenge's
   *  `generation_seen`, absent where the challenge carries none. On `new` the context registers
   *  with no report and shows nothing; on `known` it reports `context_unknown`. A call that throws
   *  or is not answered within `hostAnswerWaitMs` leaves the context in its challenge and is asked
   *  again after `hostRetryMs`. */
  contextIsNew(
    session: string,
    ctx: string,
    generationSeen: string | undefined
  ): Promise<ContextIsNewAnswer>;
  /** Tells the host, once for each such copy, that the copy waits for a newer reader and that
   *  nothing after it in its own order, its role mailbox's for a role copy and else the context's,
   *  reaches the host until one reads it; a replay holds up nothing. */
  waitsForNewerReader(copy: NativeNewerFormatCopy): void;
  /** Tells the host, once for each catch-up request whose frames held any, how many `withheld`
   *  gap items stood in the place of copies of context `ctx`'s own mailbox that catch-up withheld,
   *  since the context's token no longer lists their project. It is no gap report and names no
   *  record key: the library writes each item's receipt itself and waits on nothing the host
   *  does with the count. */
  withheldCopies(session: string, ctx: string, count: number): void;
  /** Has the host claim each role it holds in `context`, the new context of a change of scope, and
   *  hand each claim's answer to `context.holdRole`. It is called once the context is registered,
   *  before the one it replaces stops, and answers once every claim has its answer. The replaced
   *  context is retired only after that answer, a failure counted as one, or two heartbeats after
   *  the change started; the session's mail waits for neither. A role claimed later is held then,
   *  and the new context works its mailbox once the replaced one settled the receipts it owes. */
  claimRoles(context: NativeSession): Promise<void>;
  /** The topics the host follows, which the context's first registration takes as the follow set
   *  the library holds from then on: `follow` and `unfollow` change it, and every later
   *  registration sends it. */
  follows(): Promise<readonly string[]>;
}

type SessionGapReport = Extract<NativeGapReport, { readonly mailbox: "session" }>;

/** The report of session mailbox `gap.subject`'s gap: its mailbox, stream identity, kind and first
 *  sequence name it. */
export function sessionGapReport(
  gap: Omit<SessionGapReport, "mailbox" | "recordKey">
): SessionGapReport {
  const { subject, mailboxStreamId, kind, firstSeq } = gap;
  const recordKey = `session ${subject} ${mailboxStreamId} ${kind} ${firstSeq}`;
  return { ...gap, mailbox: "session", recordKey };
}

/** The report that mailbox `subject`'s stream was replaced by `mailboxStreamId`, which names it. */
export function streamReplacedReport(gap: {
  readonly session: string;
  readonly subject: string;
  readonly mailboxStreamId: string;
  readonly reload: NativeReloadState;
}): NativeGapReport {
  const recordKey = `stream ${gap.subject} ${gap.mailboxStreamId} stream_replaced`;
  return { ...gap, mailbox: "stream", kind: "stream_replaced", recordKey };
}

/** The `recordKey` of a gap of context `ctx` that the contracts key `record`: a challenge's by
 *  `gapChallengeRecordKey` of its binding as decoded, a `context_unknown` marker's by
 *  `gapLossRecordKey` of its loss identity, so every mailbox's marker of one loss is one record. */
export function contextGapRecordKey(ctx: string, record: string): string {
  return `context ${ctx} ${record}`;
}

/** The report of an accepted gap marker of a session mailbox, from its own sequence, naming
 *  `reload`. */
export function sessionFrameGapReport(
  accepted: AcceptedGap,
  reload: NativeReloadState
): SessionGapReport {
  const { session, frame } = accepted;
  if (frame.mailbox !== "session") throw new TypeError("a session gap marker is a session frame");
  return sessionGapReport({
    session,
    subject: frame.subject,
    mailboxStreamId: frame.mailbox_stream_id,
    kind: frame.item.gap.kind as SessionMailboxGapKind,
    firstSeq: frame.sequence,
    reload,
  });
}

/** The report of an accepted role gap frame, which its gap digest names and which names nothing
 *  to reload. */
export function roleFrameGapReport(
  accepted: AcceptedGap
): Extract<NativeGapReport, { readonly mailbox: "role" }> {
  const { session, frame } = accepted;
  if (frame.mailbox !== "role") throw new TypeError("a role gap is a role frame's");
  const { gap } = frame.item;
  const { form, digest, covered_seq: coveredSeq, from, through } = gap;
  let identity: RoleGapIdentity;
  if (form === "range" && digest !== undefined && from !== undefined && through !== undefined) {
    identity = { form, digest, from, through };
  } else if (form === "scalar" && digest !== undefined && coveredSeq !== undefined) {
    identity = { form, digest, coveredSeq };
  } else {
    throw new TypeError("a role gap names its form and gap digest");
  }
  return {
    session,
    mailbox: "role",
    subject: frame.subject,
    mailboxStreamId: frame.mailbox_stream_id,
    kind: gap.kind as RoleGapKind,
    identity,
    recordKey: identity.digest,
    reload: [],
  };
}
