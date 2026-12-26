import { agentSubject, roleSubject } from "@legion/contracts";
import {
  buildFanoutCopyHeader,
  buildFanoutMarkerHeader,
  buildRoleCopyHeader,
  buildServiceFrame,
  CATCHUP_REPLAY_HEADER,
  type CatchupTailRegistration,
  type CatchupTailResult,
  contextId,
  ENVOY_MAILBOXES_STREAM,
  type FrameResult,
  formatNatsTimeStamp,
  formatSequence,
  GAP_FROM_HEADER,
  GAP_KIND_HEADER,
  GAP_SEQ_HEADER,
  GAP_THROUGH_HEADER,
  MAILBOX_STREAM_ID_HEADER,
  MARKER_HEADER,
  msgIdPublicationId,
  NATS_LAST_SEQUENCE_HEADER,
  NATS_SEQUENCE_HEADER,
  NATS_STREAM_HEADER,
  NATS_SUBJECT_HEADER,
  NATS_TIME_STAMP_HEADER,
  type NativeHeaders,
  parseSessionMailboxSubject,
  ROLE_PREDECESSOR_HEADER,
  registrationStream,
  roleMailboxSubject,
  type SESSION_GAP_KINDS,
  sessionLiveSubject,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import {
  FrameAcceptance,
  type FrameDecision,
  type LiveMessage,
} from "../../src/native/frame-acceptance";
import type { RoleGapKind } from "../../src/native/host";

/**
 * Frames for the native library's unit tests, each built by the contracts' own builders
 * (`buildFanoutCopyHeader`, `buildRoleCopyHeader`, `buildServiceFrame`) and named by the
 * contracts' header constants, so a frame here is one a writer of the contract would send. A role
 * gap marker has no builder of its own: its stored headers are the marker's contract headers, and
 * `buildServiceFrame` refuses any that `decodeFrame` would. It also holds the tail answers and the
 * activated frame-acceptance machine the unit rows start from.
 */

export const SID = "sess-native-a";
export const CTX = contextId(SID, "session", false, ["INFRA"]);
export const OWN_MAILBOX = sessionMailboxSubject(SID, CTX);
export const LIVE_SUBJECT = sessionLiveSubject(SID, CTX);
/** Another context of the same session, which a replacement context reads. */
export const SIBLING_MAILBOX = sessionMailboxSubject(SID, contextId(SID, "session", true, []));
export const OTHER_SID = "sess-native-b";
export const OTHER_CTX = contextId(OTHER_SID, "session", false, ["INFRA"]);
/** Another session's mailbox: a predecessor's, which only an inherited read that covers its
 *  session brings. */
export const OTHER_MAILBOX = sessionMailboxSubject(OTHER_SID, OTHER_CTX);
export const ROLE_PROJECT = "INFRA";
export const ROLE = "reviewer";
export const ROLE_MAILBOX = roleMailboxSubject(ROLE_PROJECT, ROLE);
export const IDENTITY_I = "1".repeat(32);
export const IDENTITY_N = "2".repeat(32);
/** The deployment's context cap the test copies keep: two, the least a deployment may set. */
export const CONTEXT_CAP = 2;

/** The context a session mailbox subject names, the one context a test copy is copied to. */
function mailboxContexts(mailbox: string): string[] {
  const parsed = parseSessionMailboxSubject(mailbox);
  if (parsed === undefined) throw new Error(`not a session mailbox: ${mailbox}`);
  return [parsed.ctx];
}
export const IDENTITY_Y = "3".repeat(32);
export const REQUEST_A = "a".repeat(32);
export const REQUEST_B = "b".repeat(32);
const OPERATOR_REQUEST = "c".repeat(32);
const STORED_AT_NS = 1_800_000_000_000_000_000n;

/** The envelope bytes a frame carries. */
export function envelope(seq: bigint): Uint8Array {
  return new TextEncoder().encode(`{"seq":${seq}}`);
}

export interface CopyOptions {
  readonly mailbox?: string;
  readonly identity?: string;
  readonly originSubject?: string;
  readonly originProject?: string;
}

/** The headers fan-out stores on a session copy at `seq`. */
export function sessionCopyHeaders(seq: bigint, options: CopyOptions = {}): NativeHeaders {
  return buildFanoutCopyHeader({
    sourceSubject: options.originSubject ?? agentSubject("INFRA", SID),
    sourceStreamId: "f".repeat(32),
    sourceSeq: 1000n + seq,
    sessionContexts: mailboxContexts(options.mailbox ?? OWN_MAILBOX),
    contextCap: CONTEXT_CAP,
    sender: "sender-session",
    publicationId: msgIdPublicationId(`p${seq}`.padEnd(32, "0")),
    originProject: options.originProject ?? "INFRA",
    mailboxSubject: options.mailbox ?? OWN_MAILBOX,
    mailboxStreamId: options.identity ?? IDENTITY_I,
    fencePartition: 0n,
    fenceSeq: seq,
  });
}

/** The headers the role service stores on a role copy at `seq` after `predecessor`. */
export function roleCopyHeaders(predecessor: bigint, options: CopyOptions = {}): NativeHeaders {
  return buildRoleCopyHeader({
    originSubject: options.originSubject ?? roleSubject(ROLE_PROJECT, ROLE),
    sender: "sender-session",
    publicationId: msgIdPublicationId(`r${predecessor}`.padEnd(32, "0")),
    originProject: options.originProject ?? "INFRA",
    mailboxSubject: options.mailbox ?? ROLE_MAILBOX,
    mailboxStreamId: options.identity ?? IDENTITY_I,
    predecessor,
  });
}

export type RoleGapMarker =
  | { readonly kind: RoleGapKind; readonly covered?: bigint }
  | { readonly kind: "retention"; readonly from: bigint; readonly through: bigint };

/** The headers of a role gap marker after `predecessor`: a scalar gap covering `covered` (a lost
 *  gap covers its own marker), or a retention descriptor (`from`, `through`]. */
export function roleGapHeaders(predecessor: bigint, marker: RoleGapMarker): NativeHeaders {
  const headers: [string, string][] = [
    [MARKER_HEADER, "gap"],
    [GAP_KIND_HEADER, marker.kind],
    [ROLE_PREDECESSOR_HEADER, formatSequence(predecessor)],
  ];
  if ("from" in marker) {
    headers.push([GAP_FROM_HEADER, formatSequence(marker.from)]);
    headers.push([GAP_THROUGH_HEADER, formatSequence(marker.through)]);
  } else if (marker.covered !== undefined) {
    headers.push([GAP_SEQ_HEADER, formatSequence(marker.covered)]);
  }
  return headers;
}

/** The headers fan-out stores on a session mailbox's gap marker of `kind` under `identity`. */
export function sessionGapHeaders(
  kind: (typeof SESSION_GAP_KINDS)[number],
  identity = IDENTITY_I
): NativeHeaders {
  return [
    [MARKER_HEADER, "gap"],
    [GAP_KIND_HEADER, kind],
    [MAILBOX_STREAM_ID_HEADER, identity],
  ];
}

/** A frame NATS republishes from ENVOY_MAILBOXES: the stored copy's own headers, its `Nats-TTL`
 *  among them, and the five NATS adds. */
export function republished(
  stored: NativeHeaders,
  seq: bigint,
  last: bigint,
  options: { readonly mailbox?: string; readonly stream?: string } = {}
): NativeHeaders {
  return [
    ...stored,
    [NATS_STREAM_HEADER, options.stream ?? ENVOY_MAILBOXES_STREAM],
    [NATS_SUBJECT_HEADER, options.mailbox ?? OWN_MAILBOX],
    [NATS_SEQUENCE_HEADER, formatSequence(seq)],
    [NATS_TIME_STAMP_HEADER, formatNatsTimeStamp(STORED_AT_NS + seq)],
    [NATS_LAST_SEQUENCE_HEADER, formatSequence(last)],
  ];
}

function built(result: FrameResult<NativeHeaders>): NativeHeaders {
  if (!result.ok) {
    throw new Error(`the contracts refused the frame: ${JSON.stringify(result.refusal)}`);
  }
  return result.value;
}

/** A catch-up frame of request `requestId` whose chain predecessor is `last`. */
export function catchupFrame(
  stored: NativeHeaders,
  seq: bigint,
  last: bigint,
  options: {
    readonly mailbox?: string;
    readonly identity?: string;
    readonly requestId?: string;
    readonly retentionGap?: boolean;
  } = {}
): NativeHeaders {
  return built(
    buildServiceFrame({
      kind: "catchup",
      stored: {
        subject: options.mailbox ?? OWN_MAILBOX,
        sequence: seq,
        storedAtNs: STORED_AT_NS + seq,
        headers: stored,
      },
      readStreamId: options.identity ?? IDENTITY_I,
      requestId: options.requestId ?? REQUEST_A,
      lastSequence: last,
      retentionGap: options.retentionGap === true,
    })
  );
}

/** A replay frame of the operator's request: a catch-up frame with `Envoy-Replay`, of the own
 *  mailbox unless given another. */
export function replayFrame(
  stored: NativeHeaders,
  seq: bigint,
  last: bigint,
  options: { readonly mailbox?: string } = {}
): NativeHeaders {
  return [
    ...catchupFrame(stored, seq, last, { ...options, requestId: OPERATOR_REQUEST }),
    [CATCHUP_REPLAY_HEADER, "operator-1"],
  ];
}

/** A live role frame of the role copy or marker stored at `seq`, from this session's lease. */
export function roleFrame(
  stored: NativeHeaders,
  seq: bigint,
  options: { readonly identity?: string } = {}
): NativeHeaders {
  return built(
    buildServiceFrame({
      kind: "role",
      stored: {
        subject: ROLE_MAILBOX,
        sequence: seq,
        storedAtNs: STORED_AT_NS + seq,
        headers: stored,
      },
      readStreamId: options.identity ?? IDENTITY_I,
      holder: SID,
      holderGeneration: 1n,
      holderEpoch: 1n,
    })
  );
}

/** A live message of the context's live subject carrying `headers`. */
export function live(headers: NativeHeaders | undefined, payload = envelope(0n)): LiveMessage {
  return headers === undefined
    ? { subject: LIVE_SUBJECT, payload }
    : { subject: LIVE_SUBJECT, headers, payload };
}

export const REGISTRATION_STREAM_ID = "n7Kd2pQwZr9xLmTa";
export const REGISTRATION_STREAM = registrationStream(REGISTRATION_STREAM_ID);
/** The identity of the context-records bucket whose head records the rig's registrations stand
 *  for: the origin of each registration identity a marker names. A restore of
 *  ENVOY_NOTIFICATIONS keeps that bucket, so the identity stays one across the rig's
 *  notifications incarnations. */
const CONTEXT_RECORDS_STREAM_ID = "r4Cd9tLmXq2wNb7K";

/** The registration the frames' context is registered under, which its marker names. */
export const REGISTRATION = {
  registration_seq: 1,
  registration_stream: REGISTRATION_STREAM,
} as const;
/** REGISTRATION's change id. */
const REGISTRATION_CHANGE = "7".repeat(32);
/** The catch-up request that reads the context's marker in `activate`. */
const ACTIVATION_REQUEST = "8".repeat(32);

/** The registration in force a tail answer of the frames' context names: REGISTRATION, whose
 *  captured triple and first watermark are `identity` at `tailSeq` and `tailAt`. */
export function tailRegistration(
  identity: string,
  tailSeq: number,
  tailAt: string
): CatchupTailRegistration {
  return {
    change: REGISTRATION_CHANGE,
    seq: REGISTRATION.registration_seq,
    stream: REGISTRATION.registration_stream,
    watermark: { mailbox_stream_id: identity, seq: tailSeq, at: tailAt },
    accounted_seq: tailSeq,
    accounted_at: tailAt,
  };
}

/**
 * The inputs of a registration marker whose resolved pair is (`sourceStreamId`, `sourceSeq`), a
 * position in ENVOY_NOTIFICATIONS under that identity, as `buildFanoutMarkerHeader` reads them.
 * Its registration identity is the head record the pair copies: origin CONTEXT_RECORDS_STREAM_ID,
 * and as revision the pair's sequence, since the rig keeps no bucket and writes one record for
 * each registration at that sequence. Fan-out resolved the pair under the identity it names.
 */
export function registrationMarkerSource(sourceStreamId: string, sourceSeq: bigint) {
  return {
    sourceStreamId,
    sourceSeq,
    registrationOrigin: CONTEXT_RECORDS_STREAM_ID,
    registrationRevision: sourceSeq,
    notificationsStreamId: sourceStreamId,
  };
}

/** The headers fan-out stores on the own mailbox's marker of registration `registrationSeq`. */
export function registrationMarkerHeaders(
  registrationSeq: bigint,
  identity = IDENTITY_I,
  sourceStreamId = REGISTRATION_STREAM_ID
): NativeHeaders {
  return buildFanoutMarkerHeader({
    kind: "registration",
    mailboxSubject: OWN_MAILBOX,
    mailboxStreamId: identity,
    ...registrationMarkerSource(sourceStreamId, registrationSeq),
    fencePartition: 0n,
    fenceSeq: 0n,
  });
}

/**
 * Brings `m`, which holds `identity`, to its activation point: registration REGISTRATION is
 * answered under `identity`, and a merged read from `at` - 1 returns that registration's marker at
 * `at`, the own mailbox's release position. From there `m` takes its own live copies by their
 * predecessor.
 */
export function activate(m: FrameAcceptance, at: bigint, identity = IDENTITY_I): void {
  m.registered(REGISTRATION, identity);
  m.catchupSent(ACTIVATION_REQUEST, at - 1n);
  const marker = registrationMarkerHeaders(BigInt(REGISTRATION.registration_seq), identity);
  m.receive(live(catchupFrame(marker, at, at - 1n, { identity, requestId: ACTIVATION_REQUEST })));
  m.catchupAnswered(ACTIVATION_REQUEST, {
    mailbox_stream_id: identity,
    tail_seq: Number(at),
    tail_at: "2026-12-12T00:00:00Z",
    last_frame_seq: Number(at),
    gap: null,
    bound_ended: false,
  });
  if (!m.activated()) throw new Error("the marker did not activate the machine");
}

/** The tail requests a unit row's machine sends first and next. */
export const TAIL_0 = "d".repeat(32);
export const TAIL_1 = "e".repeat(32);

/** A tail answer naming `identity`, at tail `tailSeq`, that names no `restored_through`. */
export function tail(identity: string, tailSeq = 100): CatchupTailResult {
  const tailAt = "2026-12-12T00:00:00Z";
  return {
    mailbox_stream_id: identity,
    tail_seq: tailSeq,
    tail_at: tailAt,
    predecessor_mail: false,
    registration: tailRegistration(identity, tailSeq, tailAt),
  };
}

/** A machine of the frames' context that holds identity I from a tail answer at tail 50 and the
 *  role of ROLE_MAILBOX, and that reached its activation point at the own mailbox's position 10. */
export function activatedMachine(): FrameAcceptance {
  const m = new FrameAcceptance({
    session: SID,
    context: CTX,
    position: { mailboxStreamId: IDENTITY_I, seq: 10n },
    bound: { frames: 64, bytes: 1 << 20 },
    heldRole: (mailbox) => mailbox === ROLE_MAILBOX,
  });
  m.connected();
  m.tailSent(TAIL_0);
  m.tailAnswered(TAIL_0, tail(IDENTITY_I, 50));
  activate(m, 10n);
  return m;
}

/** Reads `stored`, the copy at `seq` of OTHER_SID's mailbox, through `m`'s inherited read
 *  `requestId`: the read sent, its one frame, and its answer, which covers OTHER_SID through `seq`.
 *  Returns the decisions of the answer. */
export function inheritedRead(
  m: FrameAcceptance,
  stored: NativeHeaders,
  seq: bigint,
  requestId = REQUEST_A
): FrameDecision[] {
  m.inheritedSent(requestId);
  m.receive(live(catchupFrame(stored, seq, 0n, { mailbox: OTHER_MAILBOX, requestId })));
  return m.inheritedAnswered(requestId, {
    request: requestId,
    covered: [{ session: OTHER_SID, last_seq: seq }],
    next: null,
  });
}
