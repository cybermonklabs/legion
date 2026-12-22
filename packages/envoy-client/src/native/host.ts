import type {
  CATCHUP_GAP_KINDS,
  NativeOrigin,
  ROLE_GAP_KINDS,
  SESSION_GAP_KINDS,
} from "@legion/contracts/envoy-native";
import type { AcceptedGap } from "./frame-acceptance";

/**
 * What the native library asks of its host, the agent host that shows messages to the agent: it
 * handles each copy, and reports each gap, through the host's durable record, and it names the
 * topics the host follows when the context first registers. The library selects no transport and
 * holds no host behavior; these types are the whole contract.
 */

/**
 * The host's answer to a copy or a gap. `applied`: its durable record now holds it, after it was
 * shown. `already-applied`: the record held it already, so nothing is shown again. `wait`: the
 * authority that answers cannot (it is away, or the initialized-session record is lost), so the
 * handling and the position wait and the library asks again.
 */
export const HANDLE_OUTCOMES = ["applied", "already-applied", "wait"] as const;
export type HandleOutcome = (typeof HANDLE_OUTCOMES)[number];

/** Where a copy is stored: its mailbox, its sequence there and the stream identity it was read
 *  under. */
export interface NativeMailboxPlace {
  readonly subject: string;
  readonly sequence: bigint;
  readonly mailboxStreamId: string;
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
  readonly replay: boolean;
}

export type RoleGapKind = (typeof ROLE_GAP_KINDS)[number];
/** A session mailbox's gap: a stored gap marker's kind, or a catch-up answer's. */
export type SessionMailboxGapKind =
  | (typeof SESSION_GAP_KINDS)[number]
  | (typeof CATCHUP_GAP_KINDS)[number];
/** A context's own gap, which a tail check answering `retired` or `unknown` reports. */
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
 * What the host can read again from Dispatch for what a gap covers: a gap means history the bus
 * lost, and Dispatch holds the state that history carried, so the bus history is only a cache of
 * it. `session_mail`: the receiving session's direct mail and the topics its host follows;
 * `role_mail`: the role mailbox's mail.
 */
export type NativeReloadState = NativeGapReport["reload"];

/** One gap for the host to show and record, never as a handled message. */
export type NativeGapReport =
  | {
      readonly session: string;
      readonly mailbox: "role";
      readonly subject: string;
      readonly mailboxStreamId: string;
      readonly kind: RoleGapKind;
      readonly identity: RoleGapIdentity;
      readonly reload: "role_mail";
    }
  | {
      readonly session: string;
      readonly mailbox: "session";
      readonly subject: string;
      readonly mailboxStreamId: string;
      readonly kind: SessionMailboxGapKind;
      /** The first mailbox sequence the gap covers: a catch-up answer's `first_seq`, or a stored
       *  gap marker's own sequence. */
      readonly firstSeq: bigint;
      readonly reload: "session_mail";
    }
  /** The mailbox stream was replaced under the context: a tail answer named a new identity. It
   *  names the new identity alone, since nothing gives the replacement a first sequence. */
  | {
      readonly session: string;
      readonly mailbox: "stream";
      readonly subject: string;
      readonly kind: "stream_replaced";
      /** The new mailbox stream identity. */
      readonly mailboxStreamId: string;
      readonly reload: "session_mail";
    }
  | {
      readonly session: string;
      readonly mailbox: "context";
      readonly kind: "context_retired";
      /** The sequence of the retirement record in force. */
      readonly retirementSeq: bigint;
      readonly reload: "session_mail";
    }
  | {
      readonly session: string;
      readonly mailbox: "context";
      readonly kind: "context_unknown";
      readonly reload: "session_mail";
    };

/** A copy whose envelope names a format newer than this library reads. It waits for a newer
 *  reader: no receipt, no dead letter, and no position moves past it. */
export interface NativeNewerFormatCopy {
  readonly session: string;
  readonly publicationDigest: string;
  /** The envelope's `format`. */
  readonly format: number;
  readonly mailbox: NativeCopy["mailbox"];
}

/** The host's side of the native library. */
export interface NativeHost {
  /** Shows and records one copy, keyed by `copy.session` and `copy.publicationDigest`. */
  handle(copy: NativeCopy): Promise<HandleOutcome>;
  /** Shows and records one gap, a role gap keyed by the session and its gap identity. */
  reportGap(gap: NativeGapReport): Promise<HandleOutcome>;
  /** Tells the host, once for each such copy, that the copy waits for a newer reader and that
   *  nothing after it in the context's order reaches the host until one reads it. */
  waitsForNewerReader(copy: NativeNewerFormatCopy): void;
  /** The topics the host follows, which the context's first registration takes as the follow set
   *  the library holds from then on: `follow` and `unfollow` change it, and every later
   *  registration sends it. */
  follows(): Promise<readonly string[]>;
}

/** The report of an accepted gap frame: a role gap under its gap identity, or a session mailbox's
 *  gap marker from its own sequence. */
export function frameGapReport(accepted: AcceptedGap): NativeGapReport {
  const { session, frame } = accepted;
  const { gap } = frame.item;
  const place = { session, subject: frame.subject, mailboxStreamId: frame.mailbox_stream_id };
  if (frame.mailbox === "session") {
    return {
      ...place,
      mailbox: "session",
      kind: gap.kind as SessionMailboxGapKind,
      firstSeq: frame.sequence,
      reload: "session_mail",
    };
  }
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
    ...place,
    mailbox: "role",
    kind: gap.kind as RoleGapKind,
    identity,
    reload: "role_mail",
  };
}
