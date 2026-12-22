import { CLOCK_SKEW_BOUND_MS } from "./dispatch-api-constants";
import type {
  CatchupContextHead,
  CatchupResolutionAgain,
  CatchupResolutionEvidence,
  CatchupResolutionResult,
  CatchupResolutionVector,
} from "./envoy-catchup-codec";
import type { EnvoyContextRetirementPair } from "./envoy-native-context-records";
import { registrationStream } from "./envoy-native-records";

/**
 * The resolver's shared vectors, which scripts/gen-go-envoy-catchup.ts writes to
 * packages/envoy/listenerwire/testdata/catchup/CatchupResolutionVector.json for both languages'
 * tests. No production module imports this file.
 */

// The identities the resolver's vectors name: ENVOY_NOTIFICATIONS before and after one recorded
// restore that kept its sequences through 33, an archive no recorded restore reaches, and the
// context bucket's generation, which is the registration identity's origin.
const NOTIFICATIONS_BEFORE = "notifications-before";
const NOTIFICATIONS_NOW = "notifications-now";
const NOTIFICATIONS_ARCHIVE = "notifications-archive";
const CONTEXT_RECORDS = "context-records-1";
const REGISTRATION_CHANGE = "5f1d0c3a9b8e47d2a6c4e0f1b2d3c4a5";
const FOLLOW_CHANGE = "0a1b2c3d4e5f60718293a4b5c6d7e8f9";

function notificationPair(seq: number, identity: string): EnvoyContextRetirementPair {
  return { seq, stream: registrationStream(identity) };
}

const KEPT = notificationPair(30, NOTIFICATIONS_BEFORE);
const DROPPED = notificationPair(35, NOTIFICATIONS_BEFORE);
const ARCHIVED = notificationPair(35, NOTIFICATIONS_ARCHIVE);

// The service's clock in every vector, and stored times of the record at the first sequence, which
// the fourth row reads: an hour before the clock, and one second either side of 72 hours less S
// (CLOCK_SKEW_BOUND_MS) before it.
const CLOCK = "2026-12-22T12:00:00Z";
const FIRST_RECORD = "2026-12-22T11:00:00Z";
const WITHIN_THE_BOUND = "2026-12-19T12:05:01Z";
const PAST_THE_BOUND = "2026-12-19T12:04:59Z";

/** One case of the resolver: the descriptor's identity revision, null while the head key still
 *  holds the registration's commit; its birth pair and witness, absent until a reader writes
 *  them; whether a follow committed over the registration; and the evidence beside the head. */
interface ResolutionCase {
  readonly revision?: number | null;
  readonly birth?: EnvoyContextRetirementPair;
  readonly witness?: EnvoyContextRetirementPair;
  readonly witnessRevision?: number;
  readonly followed?: true;
  readonly records?: (head: CatchupContextHead) => CatchupResolutionEvidence["records"];
  readonly evidence?: Partial<Omit<CatchupResolutionEvidence, "records" | "again">>;
  readonly again?: Partial<CatchupResolutionAgain>;
}

function resolutionVector(
  name: string,
  want: CatchupResolutionResult,
  c: ResolutionCase
): CatchupResolutionVector {
  const revision = c.revision === undefined ? 12 : c.revision;
  const identity = { origin: CONTEXT_RECORDS, revision };
  const headRevision = c.followed ? 20 : revision === null ? 12 : 14;
  const witness =
    c.witness === undefined
      ? null
      : { identity: { origin: CONTEXT_RECORDS, revision: c.witnessRevision ?? 12 }, ...c.witness };
  const head: CatchupContextHead = {
    status: "registered",
    status_before: "unknown",
    registration: {
      seq: c.birth?.seq ?? null,
      stream: c.birth?.stream ?? null,
      id: REGISTRATION_CHANGE,
      identity,
      witness,
      accepted: [],
      watermark: { mailbox_stream_id: "mailboxes-1", seq: 1186, at: "2026-12-19T09:30:00.5Z" },
    },
    follows: [],
    change: c.followed
      ? {
          id: FOLLOW_CHANGE,
          identity: { origin: CONTEXT_RECORDS, revision: null },
          kind: "follow",
          topics: [],
        }
      : { id: REGISTRATION_CHANGE, identity, kind: "registration", topics: [] },
    parts: 1,
  };
  return {
    name,
    descriptor: head.registration,
    identity,
    evidence: {
      head,
      head_revision: headRevision,
      generation: CONTEXT_RECORDS,
      landed: true,
      history: {
        identity: NOTIFICATIONS_NOW,
        restores: [
          {
            recovery_id: "restore-1",
            previous_stream_id: NOTIFICATIONS_BEFORE,
            stream_id: NOTIFICATIONS_NOW,
            restored_through: 33,
          },
        ],
      },
      history_read: true,
      records: c.records?.(head) ?? [],
      records_read: true,
      first_seq: 50,
      first_record_time: FIRST_RECORD,
      clock: CLOCK,
      skew_ms: CLOCK_SKEW_BOUND_MS,
      source_first_revision: 0,
      ...c.evidence,
      again: {
        head_revision: headRevision,
        notifications: NOTIFICATIONS_NOW,
        generation: CONTEXT_RECORDS,
        ...c.again,
      },
    },
    want,
  };
}

const UNAVAILABLE_BEFORE_ROWS: CatchupResolutionResult = { outcome: "unavailable", row: 0 };
const UNKNOWN: CatchupResolutionResult = { outcome: "unknown", row: 5 };
const UNAVAILABLE: CatchupResolutionResult = { outcome: "unavailable", row: 6 };

/**
 * The shared vectors of `ResolveRegistration`, test-written from its rows: each input that gives
 * `unavailable` before the rows and that a valid encoding holds, each of rows 1 to 6, and each of
 * the fifth row's four ways. The resolver reads only the records that the rows it reaches need,
 * so a corrupt or unread record gives `unavailable` only where a scan reaches it; a corrupt record
 * just past the end of each scan pins where that scan ends. In every vector one recorded restore
 * kept ENVOY_NOTIFICATIONS's sequences through 33, so a pair at 30 under the identity before it is
 * included, one at 35 excluded with B = 33, and a pair under the archive's identity unreached. An
 * accepted identity whose origin is missing or no stream identity has no valid encoding: those are
 * refused encodings (CATCHUP_RESOLUTION_REFUSALS), and the resolver's own test builds them
 * directly.
 */
export const CATCHUP_RESOLUTION_VECTORS: readonly CatchupResolutionVector[] = [
  resolutionVector("row 0: a witness for another registration identity", UNAVAILABLE_BEFORE_ROWS, {
    birth: KEPT,
    witness: KEPT,
    witnessRevision: 13,
  }),
  resolutionVector(
    "row 0: an included witness and an included birth pair that differ",
    UNAVAILABLE_BEFORE_ROWS,
    { birth: KEPT, witness: notificationPair(31, NOTIFICATIONS_BEFORE) }
  ),
  resolutionVector(
    "row 0: a null accepted revision under a later change",
    UNAVAILABLE_BEFORE_ROWS,
    { revision: null, followed: true }
  ),
  resolutionVector("row 0: a corrupt record that row 3's scan reads", UNAVAILABLE_BEFORE_ROWS, {
    revision: null,
    records: () => [{ seq: 51, revision: 12, head: null, corrupt: true }],
  }),
  resolutionVector("row 0: the recovery records not read whole", UNAVAILABLE_BEFORE_ROWS, {
    birth: KEPT,
    witness: KEPT,
    evidence: { history_read: false },
  }),
  resolutionVector("row 0: the head subject not read whole under row 3", UNAVAILABLE_BEFORE_ROWS, {
    revision: null,
    evidence: { records_read: false },
  }),
  resolutionVector(
    "row 1: an included witness, every record expired",
    { outcome: "pair", row: 1, pair: KEPT },
    { birth: KEPT, witness: KEPT }
  ),
  resolutionVector(
    "row 1: a confirmed registration reads no record, so a corrupt one decides nothing",
    { outcome: "pair", row: 1, pair: KEPT },
    {
      birth: KEPT,
      witness: KEPT,
      records: () => [{ seq: 51, revision: 14, head: null, corrupt: true }],
    }
  ),
  resolutionVector(
    "row 1: a witness under the current identity over an excluded birth pair",
    { outcome: "pair", row: 1, pair: notificationPair(40, NOTIFICATIONS_NOW) },
    { birth: DROPPED, witness: notificationPair(40, NOTIFICATIONS_NOW) }
  ),
  resolutionVector(
    "row 1: witness kept by rt36 (24e2)",
    { outcome: "pair", row: 1, pair: DROPPED },
    {
      birth: DROPPED,
      witness: DROPPED,
      evidence: {
        history: {
          identity: NOTIFICATIONS_NOW,
          restores: [
            {
              recovery_id: "restore-36",
              previous_stream_id: NOTIFICATIONS_BEFORE,
              stream_id: NOTIFICATIONS_NOW,
              restored_through: 36,
            },
          ],
        },
      },
    }
  ),
  resolutionVector(
    "row 2: an included birth pair with no witness",
    { outcome: "pair", row: 2, pair: KEPT },
    { birth: KEPT }
  ),
  resolutionVector(
    "row 3: the own record the restore kept, under the identity that first stored it",
    { outcome: "pair", row: 3, pair: KEPT },
    {
      revision: null,
      records: (head) => [{ seq: 30, revision: 12, head, corrupt: false }],
      evidence: { first_seq: 30 },
    }
  ),
  resolutionVector(
    "row 3: the scan ends at the own record, before a corrupt record",
    { outcome: "pair", row: 3, pair: notificationPair(51, NOTIFICATIONS_NOW) },
    {
      revision: null,
      records: (head) => [
        { seq: 51, revision: 12, head, corrupt: false },
        { seq: 52, revision: 13, head: null, corrupt: true },
      ],
    }
  ),
  resolutionVector(
    "row 3: the own record landed again under the current identity",
    { outcome: "pair", row: 3, pair: notificationPair(40, NOTIFICATIONS_NOW) },
    {
      revision: null,
      records: (head) => [{ seq: 40, revision: 12, head, corrupt: false }],
      evidence: { first_seq: 34 },
    }
  ),
  resolutionVector(
    "row 3: an excluded birth pair does not hide a retained own record above B",
    { outcome: "pair", row: 3, pair: notificationPair(40, NOTIFICATIONS_NOW) },
    {
      birth: DROPPED,
      records: (head) => [
        {
          seq: 40,
          revision: 12,
          corrupt: false,
          head: {
            ...head,
            registration: {
              ...head.registration,
              seq: null,
              stream: null,
              identity: { origin: CONTEXT_RECORDS, revision: null },
            },
            change: { ...head.change, identity: { origin: CONTEXT_RECORDS, revision: null } },
          },
        },
      ],
      evidence: { first_seq: 35 },
    }
  ),
  resolutionVector(
    "row 4: the first record above B after a restore excluded the witness",
    { outcome: "pair", row: 4, pair: notificationPair(40, NOTIFICATIONS_NOW) },
    {
      birth: DROPPED,
      witness: DROPPED,
      records: (head) => [{ seq: 40, revision: 14, head, corrupt: false }],
      evidence: { first_seq: 34 },
    }
  ),
  resolutionVector(
    "row 4: an unreached witness with an excluded birth pair",
    { outcome: "pair", row: 4, pair: notificationPair(40, NOTIFICATIONS_NOW) },
    {
      birth: DROPPED,
      witness: ARCHIVED,
      records: (head) => [{ seq: 40, revision: 14, head, corrupt: false }],
      evidence: { first_seq: 34 },
    }
  ),
  resolutionVector(
    "row 4: the scan ends at the first carrying record above B, before a corrupt record",
    { outcome: "pair", row: 4, pair: notificationPair(40, NOTIFICATIONS_NOW) },
    {
      birth: DROPPED,
      witness: DROPPED,
      records: (head) => [
        { seq: 40, revision: 14, head, corrupt: false },
        { seq: 41, revision: 15, head: null, corrupt: true },
      ],
      evidence: { first_seq: 34 },
    }
  ),
  resolutionVector(
    "row 4: a record at the first sequence stored 72 hours less S less a second before the clock",
    { outcome: "pair", row: 4, pair: notificationPair(40, NOTIFICATIONS_NOW) },
    {
      birth: DROPPED,
      witness: DROPPED,
      records: (head) => [{ seq: 40, revision: 14, head, corrupt: false }],
      evidence: { first_seq: 34, first_record_time: WITHIN_THE_BOUND },
    }
  ),
  resolutionVector("row 5 way 1: the first sequence is past B + 1", UNKNOWN, {
    birth: DROPPED,
    witness: DROPPED,
    evidence: { first_seq: 35 },
  }),
  resolutionVector(
    "row 5 way 1: the first sequence is past B + 1 over a carrying record",
    UNKNOWN,
    {
      birth: DROPPED,
      witness: DROPPED,
      records: (head) => [{ seq: 40, revision: 14, head, corrupt: false }],
      evidence: { first_seq: 35 },
    }
  ),
  resolutionVector("row 5 way 2: an excluded birth pair, no witness and no own record", UNKNOWN, {
    birth: DROPPED,
    evidence: { first_seq: 34 },
  }),
  resolutionVector(
    "row 5 way 2: a later record ends row 3's scan, before a corrupt record",
    UNKNOWN,
    {
      birth: DROPPED,
      records: (head) => [
        { seq: 40, revision: 14, head, corrupt: false },
        { seq: 41, revision: 15, head: null, corrupt: true },
      ],
      evidence: { first_seq: 34 },
    }
  ),
  resolutionVector("row 5 way 2: an unreached birth pair, no witness and no own record", UNKNOWN, {
    birth: ARCHIVED,
  }),
  resolutionVector("row 5 way 3: a witness and a birth pair of an unreached archive", UNKNOWN, {
    birth: ARCHIVED,
    witness: ARCHIVED,
  }),
  resolutionVector(
    "row 5 way 4: the source's first current record is above the registration's own revision",
    UNKNOWN,
    { revision: null, evidence: { source_first_revision: 13 } }
  ),
  resolutionVector(
    "row 6: a record at the first sequence stored 72 hours less S plus a second before the clock",
    UNAVAILABLE,
    {
      birth: DROPPED,
      witness: DROPPED,
      records: (head) => [{ seq: 40, revision: 14, head, corrupt: false }],
      evidence: { first_seq: 34, first_record_time: PAST_THE_BOUND },
    }
  ),
  resolutionVector("row 6: no record at the first sequence", UNAVAILABLE, {
    birth: DROPPED,
    witness: DROPPED,
    records: (head) => [{ seq: 40, revision: 14, head, corrupt: false }],
    evidence: { first_seq: 34, first_record_time: null },
  }),
  resolutionVector("row 6: an excluded witness with no record above B yet", UNAVAILABLE, {
    birth: DROPPED,
    witness: DROPPED,
    evidence: { landed: false, first_seq: 34 },
  }),
  resolutionVector(
    "row 6: neither a witness nor a birth pair, and a source with no current record",
    UNAVAILABLE,
    { revision: null }
  ),
  resolutionVector(
    "row 6: neither a witness nor a birth pair, and the source's first current record at the registration's own revision",
    UNAVAILABLE,
    { revision: null, evidence: { source_first_revision: 12 } }
  ),
  resolutionVector("row 6: the head key's revision read again differs", UNAVAILABLE, {
    revision: null,
    again: { head_revision: 13 },
  }),
  resolutionVector("row 6: ENVOY_NOTIFICATIONS's identity read again differs", UNAVAILABLE, {
    birth: DROPPED,
    witness: DROPPED,
    evidence: { first_seq: 35 },
    again: { notifications: "notifications-later" },
  }),
];

/** The JSON object of a vector's canonical encoding, which a refused encoding changes. */
export type CatchupResolutionJson = Record<string, unknown> & {
  identity: Record<string, unknown>;
  want: Record<string, unknown>;
};

/**
 * The refused encodings of the resolver's form: each changes the JSON of the first of
 * CATCHUP_RESOLUTION_VECTORS' canonical encodings. An accepted identity with an empty, missing or
 * malformed origin is refused by the wire decoder, as a production head is, so it is no shared
 * vector; and a result whose outcome is outside `resolution_outcome`, whose pair is held by
 * another outcome or missing from a pair, or whose pair names no landed record as the commit
 * answer reads one (a seq of 0, or a stream that is not 64 lowercase hexadecimal characters), is
 * refused.
 */
export const CATCHUP_RESOLUTION_REFUSALS: readonly {
  readonly name: string;
  readonly change: (vector: CatchupResolutionJson) => void;
}[] = [
  {
    name: "an empty accepted origin",
    change: (vector) => {
      vector.identity["origin"] = "";
    },
  },
  {
    name: "an accepted origin that is no stream identity",
    change: (vector) => {
      vector.identity["origin"] = "context records";
    },
  },
  {
    name: "no accepted origin",
    change: (vector) => {
      Reflect.deleteProperty(vector.identity, "origin");
    },
  },
  {
    name: "no accepted identity",
    change: (vector) => {
      Reflect.deleteProperty(vector, "identity");
    },
  },
  {
    name: "an outcome outside resolution_outcome",
    change: (vector) => {
      vector.want = { outcome: "resolved", row: 1, pair: KEPT };
    },
  },
  {
    name: "a pair with outcome unknown",
    change: (vector) => {
      vector.want = { outcome: "unknown", row: 5, pair: KEPT };
    },
  },
  {
    name: "outcome pair with no pair",
    change: (vector) => {
      vector.want = { outcome: "pair", row: 1 };
    },
  },
  {
    name: "a resolved pair of seq 0",
    change: (vector) => {
      vector.want = { outcome: "pair", row: 1, pair: { ...KEPT, seq: 0 } };
    },
  },
  {
    name: "a resolved pair whose stream is a stream identity, not its SHA-256",
    change: (vector) => {
      vector.want = { outcome: "pair", row: 1, pair: { ...KEPT, stream: NOTIFICATIONS_NOW } };
    },
  },
  {
    name: "a resolved pair whose stream is 63 lowercase hexadecimal characters",
    change: (vector) => {
      vector.want = { outcome: "pair", row: 1, pair: { ...KEPT, stream: KEPT.stream.slice(1) } };
    },
  },
  {
    name: "a resolved pair whose stream is 64 lowercase letters, not all hexadecimal",
    change: (vector) => {
      vector.want = { outcome: "pair", row: 1, pair: { ...KEPT, stream: "z".repeat(64) } };
    },
  },
  {
    name: "a resolved pair whose stream is its SHA-256 in upper-case hexadecimal",
    change: (vector) => {
      vector.want = {
        outcome: "pair",
        row: 1,
        pair: { ...KEPT, stream: KEPT.stream.toUpperCase() },
      };
    },
  },
  {
    name: "a row past 6",
    change: (vector) => {
      vector.want = { outcome: "unavailable", row: 7 };
    },
  },
  {
    name: "a field the vector does not know",
    change: (vector) => {
      vector["later"] = 1;
    },
  },
];
