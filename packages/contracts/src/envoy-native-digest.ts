import { sha256Hex } from "./sha256";

/**
 * The digests of Envoy's native delivery: the publication digest every mailbox copy carries, the
 * copy id fan-out stores a copy under, and the gap digest that names a role gap, in its scalar form
 * and in the range form of a retention descriptor. The Go twins are in
 * packages/envoy/listenerwire/native (digest.go and gap.go), and fixtures/envoy-native/digest.json
 * and fixtures/envoy-native/frames.json are the vectors both run.
 *
 * Every digest is SHA-256 over one byte string, written as 64 lowercase hexadecimal characters.
 * The string starts with the digest's domain tag, then holds each input in order: a text input as
 * its UTF-8 byte length (an unsigned 64-bit big-endian integer) followed by its UTF-8 bytes, and
 * a sequence as an unsigned 64-bit big-endian integer. The tag is length-prefixed like any text,
 * so no input of one digest can be read as an input of another, and the length prefixes keep two
 * tuples whose plain concatenations are equal apart.
 */

/** The domain tag of `publicationDigest`. */
export const PUBLICATION_DIGEST_TAG = "envoy-publication-digest-v1";
/** The domain tag of `copyId`. */
export const COPY_ID_TAG = "envoy-copy-id-v1";
/** The domain tag of the scalar `gapDigest`. */
export const GAP_DIGEST_TAG = "envoy-gap-digest-v1";
/** The domain tag of `gapRangeDigest`, the range form of a retention descriptor. */
export const GAP_RANGE_DIGEST_TAG = "envoy-gap-range-digest-v1";

/** The copy header that carries a copy's publication digest as 64 lowercase hexadecimal
 *  characters. */
export const PUBLICATION_DIGEST_HEADER = "Envoy-Publication-Digest";

/** The largest sequence: JetStream's sequences are unsigned 64-bit integers. */
export const SEQUENCE_MAX = 2n ** 64n - 1n;

/** The words a covered message's copy can be in, for `currentHistorySeq`: still stored, deleted
 *  by the role service after it was settled, or lost by a recovery. */
export const COVERED_COPY_STATES = ["present", "deleted", "lost"] as const;
export type CoveredCopyState = (typeof COVERED_COPY_STATES)[number];

const DIGEST_HEX = /^[0-9a-f]{64}$/;
// A lone surrogate has no UTF-8 encoding: an encoder would write U+FFFD for it, a different text
// than the caller named, so a text holding one is refused rather than hashed.
const LONE_SURROGATE = /[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/;

type DigestInput =
  | { readonly text: string }
  | { readonly seq: bigint }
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

// The UTF-8 bytes of text, written code point by code point rather than by TextEncoder: Bun 1.3's
// encoder writes a non-ASCII Latin-1 character of a long string as one byte (utf8Bytes in
// dispatch-text-rules.ts), and a digest over those bytes would differ from Go's.
function textBytes(text: string): Uint8Array {
  if (LONE_SURROGATE.test(text)) {
    throw new TypeError("a digest input holds a lone surrogate, which has no UTF-8 encoding");
  }
  const bytes: number[] = [];
  for (const character of text) {
    const code = character.codePointAt(0) as number;
    if (code < 0x80) {
      bytes.push(code);
    } else if (code < 0x800) {
      bytes.push(0xc0 | (code >> 6), 0x80 | (code & 0x3f));
    } else if (code < 0x10000) {
      bytes.push(0xe0 | (code >> 12), 0x80 | ((code >> 6) & 0x3f), 0x80 | (code & 0x3f));
    } else {
      bytes.push(
        0xf0 | (code >> 18),
        0x80 | ((code >> 12) & 0x3f),
        0x80 | ((code >> 6) & 0x3f),
        0x80 | (code & 0x3f)
      );
    }
  }
  return Uint8Array.from(bytes);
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
 * The publication digest of one logical publish: its stated sender, its publication id and its
 * original destination subject. A retry at a new stream sequence, a context change or a reused
 * source sequence leaves it unchanged, and it is independent of the copy id and of the origin
 * event id.
 */
export function publicationDigest(
  sender: string,
  publicationId: string,
  destinationSubject: string
): string {
  return domainDigest(PUBLICATION_DIGEST_TAG, [
    { text: sender },
    { text: publicationId },
    { text: destinationSubject },
  ]);
}

/** Whether `value` is an `Envoy-Publication-Digest` header value: exactly 64 lowercase
 *  hexadecimal characters. */
export function isPublicationDigestHeader(value: string): boolean {
  return DIGEST_HEX.test(value);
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
