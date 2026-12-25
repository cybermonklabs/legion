import { decodeEnvelope } from "./envelope.generated";
import {
  isDigestHex,
  isWellFormedText,
  nestsPastGoDepth,
  textBytes,
  wireText,
} from "./envoy-native-text";
import { sha256Hex } from "./sha256";

export const PUBLICATION_DIGEST_TAG = "envoy-publication-digest-v1";
export const COPY_ID_TAG = "envoy-copy-id-v1";
export const GAP_DIGEST_TAG = "envoy-gap-digest-v1";
export const GAP_RANGE_DIGEST_TAG = "envoy-gap-range-digest-v1";
export const FANOUT_MARKER_ID_TAG = "envoy-fanout-marker-id-v1";
export const GAP_LOSS_RECORD_KEY_TAG = "envoy-gap-loss-record-key-v1";
export const GAP_CHALLENGE_RECORD_KEY_TAG = "envoy-gap-challenge-record-key-v1";
export const REGISTRATION_MARKER_ID_TAG = "envoy-registration-marker-id-v1";
export const END_PHASE_MARKER_ID_TAG = "envoy-registration-marker-rebuild-end-id-v1";
export const OWN_PLACE_MARKER_ID_TAG = "envoy-registration-marker-rebuilt-id-v1";

export const PUBLICATION_DIGEST_HEADER = "Envoy-Publication-Digest";

export const SEQUENCE_MAX = 2n ** 64n - 1n;

export const COVERED_COPY_STATES = ["present", "deleted", "lost"] as const;
export type CoveredCopyState = (typeof COVERED_COPY_STATES)[number];

export const PUBLICATION_ID_KINDS = { msg_id: 0x01, position: 0x02 } as const;
export type PublicationIdKind = keyof typeof PUBLICATION_ID_KINDS;
export const PUBLICATION_POSITION_SEPARATOR = ":";

export interface PublicationId {
  readonly kind: PublicationIdKind;
  readonly text: string;
}

export function msgIdPublicationId(msgId: string): PublicationId {
  return { kind: "msg_id", text: msgId };
}

export function positionPublicationId(sourceStreamId: string, sourceSeq: bigint): PublicationId {
  checkSeq(sourceSeq, "source_seq");
  return {
    kind: "position",
    text: `${sourceStreamId}${PUBLICATION_POSITION_SEPARATOR}${sourceSeq}`,
  };
}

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

export function textDigest(tag: string, texts: readonly string[]): string {
  return domainDigest(
    tag,
    texts.map((text) => ({ text }))
  );
}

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

export function isPublicationDigestHeader(value: string): boolean {
  return isDigestHex(value);
}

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

export function copyId(digest: string, mailboxSubject: string): string {
  return domainDigest(COPY_ID_TAG, [
    { raw: digestBytes(decodePublicationDigestHeader(digest)) },
    { text: mailboxSubject },
  ]);
}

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

/** Where a rebuild stores a registration marker: at its end before each rebuild_complete, or at the
 *  registration's own place in a rebuild after a restore of ENVOY_MAILBOXES. */
export const REBUILD_MARKER_PLACES = ["end", "rebuilt"] as const;
export type RebuildMarkerPlace = (typeof REBUILD_MARKER_PLACES)[number];

/** The id of a registration marker a rebuild stores at place: the registration marker's inputs,
 *  the recovery id of each rebuild_complete the rebuild stores, in its order, and the mailbox, under
 *  the place's own tag, so it differs from the registration's own marker, from the same rebuild's
 *  marker at the other place and in another mailbox, and from each earlier rebuild's. */
export function rebuildRegistrationMarkerDigest(
  place: RebuildMarkerPlace,
  origin: string,
  revision: bigint,
  pairStream: string,
  pairSeq: bigint,
  notificationsStreamId: string,
  recoveryIds: readonly string[],
  mailboxSubject: string
): string {
  return domainDigest(place === "end" ? END_PHASE_MARKER_ID_TAG : OWN_PLACE_MARKER_ID_TAG, [
    { text: origin },
    { seq: revision },
    { text: pairStream },
    { seq: pairSeq },
    { text: notificationsStreamId },
    { seq: BigInt(recoveryIds.length) },
    ...recoveryIds.map((id) => ({ text: id })),
    { text: mailboxSubject },
  ]);
}

export function gapLossRecordKey(loss: string): string {
  if (!isDigestHex(loss)) {
    throw new TypeError("a loss identity is not 64 lowercase hex characters");
  }
  return domainDigest(GAP_LOSS_RECORD_KEY_TAG, [{ raw: digestBytes(loss) }]);
}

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

export interface CoveredMessage {
  readonly seq: bigint;
  readonly copy: CoveredCopyState;
  readonly recoveredThrough?: bigint;
  readonly lostMarkerSeq?: bigint;
}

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
