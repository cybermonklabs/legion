import { decodeEnvelope } from "./envelope.generated";
import {
  isDigestHex,
  isWellFormedText,
  nestsPastGoDepth,
  textBytes,
  wireText,
} from "./envoy-native-text";
import { sha256Hex } from "./sha256";

/**
 * The digests of Envoy's native delivery: the publication digest every mailbox copy carries, the
 * copy id fan-out stores a copy under, the id of a marker fan-out writes, the gap digest that
 * names a role gap, in its scalar form and in the range form of a retention descriptor, the record
 * key a session's gap report is kept under, in its loss form here and its challenge form beside
 * the binding (`gapChallengeRecordKey` in envoy-native-context-records.ts), and the digest a key
 * names its texts by (`textDigest`, which the native position key and the predecessor-progress key
 * of envoy-native-records.ts take). The Go twins are in packages/envoy/listenerwire/native
 * (digest.go, gap.go and header.go), and fixtures/envoy-native/digest.json and
 * fixtures/envoy-native/frames.json are the vectors both run.
 *
 * Every digest is SHA-256 over one byte string, written as 64 lowercase hexadecimal characters.
 * The string starts with the digest's domain tag, then holds each input in order: a text input as
 * its UTF-8 byte length (an unsigned 64-bit big-endian integer) followed by its UTF-8 bytes, a
 * sequence as an unsigned 64-bit big-endian integer, and a kind as its one byte. The tag is
 * length-prefixed like any text, so no input of one digest can be read as an input of another, and
 * the length prefixes keep two tuples whose plain concatenations are equal apart.
 */

/** The domain tag of `publicationDigest`. */
export const PUBLICATION_DIGEST_TAG = "envoy-publication-digest-v1";
/** The domain tag of `copyId`. */
export const COPY_ID_TAG = "envoy-copy-id-v1";
/** The domain tag of the scalar `gapDigest`. */
export const GAP_DIGEST_TAG = "envoy-gap-digest-v1";
/** The domain tag of `gapRangeDigest`, the range form of a retention descriptor. */
export const GAP_RANGE_DIGEST_TAG = "envoy-gap-range-digest-v1";
/** The domain tag of a fan-out marker's id (`fanoutMarkerId` in envoy-native-frames.ts). */
export const FANOUT_MARKER_ID_TAG = "envoy-fanout-marker-id-v1";
/** The domain tag of `gapLossRecordKey`, the record key of a `context_unknown` marker's report. */
export const GAP_LOSS_RECORD_KEY_TAG = "envoy-gap-loss-record-key-v1";
/** The domain tag of `gapChallengeRecordKey` (envoy-native-context-records.ts), the record key of
 *  a challenge's report. */
export const GAP_CHALLENGE_RECORD_KEY_TAG = "envoy-gap-challenge-record-key-v1";
/** The domain tag of `registrationMarkerDigest`, a registration marker's id. */
export const REGISTRATION_MARKER_ID_TAG = "envoy-registration-marker-id-v1";

/** The copy header that carries a copy's publication digest as 64 lowercase hexadecimal
 *  characters. */
export const PUBLICATION_DIGEST_HEADER = "Envoy-Publication-Digest";

/** The largest sequence: JetStream's sequences are unsigned 64-bit integers. */
export const SEQUENCE_MAX = 2n ** 64n - 1n;

/** The words a covered message's copy can be in, for `currentHistorySeq`: still stored, deleted
 *  by the role service after it was settled, or lost by a recovery. */
export const COVERED_COPY_STATES = ["present", "deleted", "lost"] as const;
export type CoveredCopyState = (typeof COVERED_COPY_STATES)[number];

/**
 * The kind byte of a publication id, which `publicationDigest` hashes before the id's text: a
 * source's `Nats-Msg-Id`, or, for a source that carries none, its stream position
 * (`positionPublicationId`). A message id and a position whose texts are equal name two
 * publications, and the byte keeps their digests apart.
 */
export const PUBLICATION_ID_KINDS = { msg_id: 0x01, position: 0x02 } as const;
export type PublicationIdKind = keyof typeof PUBLICATION_ID_KINDS;
/** What stands between a position's stream identity and its sequence: no stream identity holds
 *  it (`STREAM_ID_PATTERN`). */
export const PUBLICATION_POSITION_SEPARATOR = ":";

/** A publication's id as its digest takes it: its kind and its text. */
export interface PublicationId {
  readonly kind: PublicationIdKind;
  readonly text: string;
}

/** The publication id of a source that carries a `Nats-Msg-Id`: that id. */
export function msgIdPublicationId(msgId: string): PublicationId {
  return { kind: "msg_id", text: msgId };
}

/** The publication id of a source that carries no `Nats-Msg-Id`: its stream position,
 *  `<source_stream_id>:<source_seq>` with the sequence in decimal and no leading zero. */
export function positionPublicationId(sourceStreamId: string, sourceSeq: bigint): PublicationId {
  checkSeq(sourceSeq, "source_seq");
  return {
    kind: "position",
    text: `${sourceStreamId}${PUBLICATION_POSITION_SEPARATOR}${sourceSeq}`,
  };
}

/** Selects a source's id, falling back to its position when its message id has no UTF-8 text. */
export function sourcePublicationId(
  msgId: string | Uint8Array | undefined,
  sourceStreamId: string,
  sourceSeq: bigint
): { publicationId: PublicationId; msgIdRefused: boolean } {
  if (msgId === undefined || msgId.length === 0) {
    return { publicationId: positionPublicationId(sourceStreamId, sourceSeq), msgIdRefused: false };
  }
  try {
    return {
      publicationId: msgIdPublicationId(wireText(msgId, "message id")),
      msgIdRefused: false,
    };
  } catch {
    return { publicationId: positionPublicationId(sourceStreamId, sourceSeq), msgIdRefused: true };
  }
}

/**
 * The stated sender `publicationDigest` takes: `sender.session_id`, unchanged, of a body that is a
 * supported envelope as `EnvelopeSchema` reads it (`decodeEnvelope`), and the empty sender for any
 * other body or an envelope that names no sender. Fan-out and the role service hash it, so its Go
 * twin, `native.StatedSender`, reads by the same rule, and three more readings keep the two alike:
 * a body with no UTF-8 text is no envelope, as is one nested deeper than Go's encoding/json reads
 * (`nestsPastGoDepth`), and a sender with no UTF-8 encoding gives the empty sender rather than a
 * replaced text.
 */
export function statedSender(body: string | Uint8Array): string {
  try {
    const text = wireText(body, "an envelope body");
    if (nestsPastGoDepth(text)) return "";
    const sender = decodeEnvelope(text).sender?.session_id ?? "";
    return isWellFormedText(sender) ? sender : "";
  } catch {
    return "";
  }
}

type DigestInput =
  | { readonly text: string }
  | { readonly seq: bigint }
  | { readonly kind: number }
  | { readonly raw: Uint8Array };

function checkSeq(seq: bigint, what: string): void {
  if (seq < 0n || seq > SEQUENCE_MAX) {
    throw new RangeError(`${what} ${seq} is not an unsigned 64-bit sequence`);
  }
}

function u64(value: bigint): Uint8Array {
  const bytes = new Uint8Array(8);
  new DataView(bytes.buffer).setBigUint64(0, value);
  return bytes;
}

/** SHA-256 over the tag and the inputs as the module's header says, in lowercase hex. */
function domainDigest(tag: string, inputs: readonly DigestInput[]): string {
  const parts: Uint8Array[] = [];
  for (const input of [{ text: tag }, ...inputs]) {
    if ("seq" in input) {
      checkSeq(input.seq, "sequence");
      parts.push(u64(input.seq));
      continue;
    }
    if ("kind" in input) {
      parts.push(Uint8Array.of(input.kind));
      continue;
    }
    const bytes = "text" in input ? textBytes(input.text) : input.raw;
    parts.push(u64(BigInt(bytes.length)), bytes);
  }
  const all = new Uint8Array(parts.reduce((sum, part) => sum + part.length, 0));
  let at = 0;
  for (const part of parts) {
    all.set(part, at);
    at += part.length;
  }
  return sha256Hex(all);
}

/**
 * SHA-256 over `tag` and `texts`, each a text input as the module's header says, in lowercase hex:
 * the digest a key names its inputs by, so that the key's length is the same whatever the inputs'
 * lengths, and two tuples whose plain concatenations are equal get two keys.
 */
export function textDigest(tag: string, texts: readonly string[]): string {
  return domainDigest(
    tag,
    texts.map((text) => ({ text }))
  );
}

/**
 * The publication digest of one logical publish: its stated sender, its publication id with its
 * kind, and its original destination subject. The stated sender is the envelope's
 * `sender.session_id`, empty where the envelope names no sender or the body is no envelope; the
 * caller reads it. A retry at a new stream sequence, a context change or a reused source sequence
 * leaves it unchanged, and it is independent of the copy id and of the origin event id.
 */
export function publicationDigest(
  sender: string,
  publicationId: PublicationId | { readonly kind: "msg_id"; readonly text: Uint8Array },
  destinationSubject: string
): string {
  if (!Object.hasOwn(PUBLICATION_ID_KINDS, publicationId.kind)) {
    throw new TypeError(`${publicationId.kind} is no publication id kind`);
  }
  const kind = PUBLICATION_ID_KINDS[publicationId.kind];
  return domainDigest(PUBLICATION_DIGEST_TAG, [
    { text: sender },
    { kind },
    { text: wireText(publicationId.text, "message id") },
    { text: destinationSubject },
  ]);
}

/** Whether `value` is an `Envoy-Publication-Digest` header value: exactly 64 lowercase
 *  hexadecimal characters. */
export function isPublicationDigestHeader(value: string): boolean {
  return isDigestHex(value);
}

/** The digest an `Envoy-Publication-Digest` header carries, refusing every value that is not 64
 *  lowercase hexadecimal characters (upper case, a prefix, spaces or another length). */
export function decodePublicationDigestHeader(value: string): string {
  if (!isPublicationDigestHeader(value)) {
    throw new TypeError(`${PUBLICATION_DIGEST_HEADER} is not 64 lowercase hex characters`);
  }
  return value;
}

function digestBytes(digest: string): Uint8Array {
  const bytes = new Uint8Array(32);
  for (let i = 0; i < 32; i++) {
    bytes[i] = Number.parseInt(digest.slice(i * 2, i * 2 + 2), 16);
  }
  return bytes;
}

/**
 * The copy id of a publication's copy in one mailbox: SHA-256 over `COPY_ID_TAG`, the publication
 * digest's 32 bytes as one length-prefixed field, and the mailbox subject. Fan-out stores the copy
 * under `Nats-Msg-Id: envoy-fanout:<copy id>`.
 */
export function copyId(digest: string, mailboxSubject: string): string {
  return domainDigest(COPY_ID_TAG, [
    { raw: digestBytes(decodePublicationDigestHeader(digest)) },
    { text: mailboxSubject },
  ]);
}

/**
 * SHA-256 over `FANOUT_MARKER_ID_TAG`, a fan-out marker's kind, the inputs of its kind in order (a
 * text as a text input, a bigint as a sequence, and a `{ digest }` as the digest's 32 bytes in one
 * length-prefixed field, as `copyId` takes a publication digest) and its mailbox subject. It checks
 * nothing of the marker: `fanoutMarkerId` (envoy-native-frames.ts) refuses a marker its kind does
 * not take, and hands this only the inputs its kind reads.
 */
export function fanoutMarkerDigest(
  kind: string,
  kindInputs: readonly (string | bigint | { readonly digest: string })[],
  mailboxSubject: string
): string {
  return domainDigest(FANOUT_MARKER_ID_TAG, [
    { text: kind },
    ...kindInputs.map((input) =>
      typeof input === "bigint"
        ? { seq: input }
        : typeof input === "string"
          ? { text: input }
          : { raw: digestBytes(input.digest) }
    ),
    { text: mailboxSubject },
  ]);
}

/**
 * A registration marker's id: SHA-256 over `REGISTRATION_MARKER_ID_TAG`, the registration
 * identity's origin and revision, the resolved pair's stream and sequence, the identity of
 * ENVOY_NOTIFICATIONS under which fan-out resolved that pair, and the mailbox subject, framed as
 * every native digest is. So a retry of one accepted registration writes one marker for each
 * change of its pair, and a return to an earlier pair under a later identity of ENVOY_NOTIFICATIONS
 * writes a new one. A revision is the positive one the registration identity names, never null.
 * It checks nothing of the marker: `fanoutMarkerId` (envoy-native-frames.ts) refuses a
 * registration marker whose inputs are not these.
 */
export function registrationMarkerDigest(
  origin: string,
  revision: bigint,
  pairStream: string,
  pairSeq: bigint,
  notificationsStreamId: string,
  mailboxSubject: string
): string {
  return domainDigest(REGISTRATION_MARKER_ID_TAG, [
    { text: origin },
    { seq: revision },
    { text: pairStream },
    { seq: pairSeq },
    { text: notificationsStreamId },
    { text: mailboxSubject },
  ]);
}

/**
 * The record key of the report of a `context_unknown` marker: SHA-256 over
 * `GAP_LOSS_RECORD_KEY_TAG` and the marker's loss identity, its `Envoy-Gap-Loss`, as the
 * identity's 32 bytes in one length-prefixed field. Every mailbox's copy of one loss, and a marker
 * a rebuild stores again, carry that identity, so the host keeps one record of the loss. It refuses
 * a loss identity that is not 64 lowercase hexadecimal characters. The challenge form is
 * `gapChallengeRecordKey` (envoy-native-context-records.ts), under a tag of its own, so no
 * challenge's key equals a loss's.
 */
export function gapLossRecordKey(loss: string): string {
  if (!isDigestHex(loss)) {
    throw new TypeError("a loss identity is not 64 lowercase hex characters");
  }
  return domainDigest(GAP_LOSS_RECORD_KEY_TAG, [{ raw: digestBytes(loss) }]);
}

/**
 * The scalar gap digest of a role gap: SHA-256 over `GAP_DIGEST_TAG`, the role mailbox subject,
 * the current `mailbox_stream_id` and the covered message's current-history sequence
 * (`currentHistorySeq`). The gap kind is no input, so one message reported under two kinds has one
 * digest, and the receiver records it once.
 */
export function gapDigest(
  roleMailboxSubject: string,
  mailboxStreamId: string,
  coveredSeq: bigint
): string {
  return domainDigest(GAP_DIGEST_TAG, [
    { text: roleMailboxSubject },
    { text: mailboxStreamId },
    { seq: coveredSeq },
  ]);
}

/**
 * The range form of the gap digest, which names a retention descriptor's interval (`from`,
 * `through`]: SHA-256 over `GAP_RANGE_DIGEST_TAG`, the role mailbox subject, the current
 * `mailbox_stream_id`, `from` and `through`, each sequence in the scalar form's encoding. It
 * requires 0 <= from < through, so an empty or reversed interval is refused, and a wider interval
 * has another digest. The gap kind is no input.
 */
export function gapRangeDigest(
  roleMailboxSubject: string,
  mailboxStreamId: string,
  from: bigint,
  through: bigint
): string {
  checkSeq(from, "from");
  checkSeq(through, "through");
  if (from >= through) {
    throw new RangeError(`the interval (${from}, ${through}] is empty: from must be below through`);
  }
  return domainDigest(GAP_RANGE_DIGEST_TAG, [
    { text: roleMailboxSubject },
    { text: mailboxStreamId },
    { seq: from },
    { seq: through },
  ]);
}

/** What the role service knows of a message a role gap covers, for `currentHistorySeq`. */
export interface CoveredMessage {
  /** The sequence the message was stored at. */
  readonly seq: bigint;
  /** Its copy: still stored, deleted after it was settled, or lost by a recovery. */
  readonly copy: CoveredCopyState;
  /** The recovered stream's last sequence (`restored_through`), when a recovery happened after the
   *  message was stored. */
  readonly recoveredThrough?: bigint;
  /** The sequence of the `lost` marker that stands for the message in the current history. */
  readonly lostMarkerSeq?: bigint;
}

/**
 * The sequence a role gap's scalar digest covers: the message's own sequence while the message is
 * in the current stream history, otherwise the sequence of the `lost` marker that stands for it.
 * Current history is membership, not storage: a settled copy the role service deleted keeps its
 * sequence. Only a recovery that left the message outside the current history, so above the
 * recovered stream's tail, gives the lost marker's sequence, which lies above that tail. An old
 * sequence past a recovered stream's tail never names a gap: a present or deleted copy above it,
 * and a lost copy with no marker above it, are refused.
 */
export function currentHistorySeq(message: CoveredMessage): bigint {
  const { seq, copy, recoveredThrough, lostMarkerSeq } = message;
  checkSeq(seq, "seq");
  if (seq === 0n) throw new RangeError("a covered message is stored at a sequence above 0");
  if (!COVERED_COPY_STATES.includes(copy)) throw new TypeError(`unknown copy state ${copy}`);
  if (recoveredThrough !== undefined) checkSeq(recoveredThrough, "recovered_through");
  const pastTail = recoveredThrough !== undefined && seq > recoveredThrough;
  if (copy !== "lost") {
    if (lostMarkerSeq !== undefined) {
      throw new RangeError("a lost marker stands only for a message outside the current history");
    }
    if (pastTail) {
      throw new RangeError(
        `sequence ${seq} is past the recovered stream's tail ${recoveredThrough}`
      );
    }
    return seq;
  }
  if (!pastTail) {
    throw new RangeError("a lost message lies above the tail of the recovery that lost it");
  }
  if (lostMarkerSeq === undefined) {
    throw new RangeError(
      `sequence ${seq} is past the recovered tail and no lost marker stands for it`
    );
  }
  checkSeq(lostMarkerSeq, "lost_marker_seq");
  if (lostMarkerSeq <= (recoveredThrough as bigint)) {
    throw new RangeError(
      "a lost marker is stored in the current history, above the recovered tail"
    );
  }
  return lostMarkerSeq;
}
