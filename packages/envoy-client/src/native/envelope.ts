import {
  decodeEnvelope,
  type Envelope,
  hasControlCharacter,
  UnsupportedEnvelopeFormatError,
  utf8Bytes,
} from "@legion/contracts";
import { CATCHUP_LIMITS, type CatchupDeadLetterRequest } from "@legion/contracts/envoy-native";
import { goBlankPattern } from "@legion/contracts/go-blank";
import { wireText } from "./wire-text";

/**
 * The reason of the permanent refusal of a copy whose body holds no envelope: the word Go's native
 * client sends for it, so a dead letter reads alike whichever library refused the copy. No contract
 * declares it, since a dead letter's reason is a free word.
 */
export const ENVELOPE_REFUSED = "envelope_refused";

/** Why a copy is refused for good, as its dead letter names it. */
export type CopyRefusal = Pick<CatchupDeadLetterRequest, "reason" | "detail">;

/** What `readEnvelope` found in a body. */
export type EnvelopeRead =
  | { readonly envelope: Envelope }
  /** The body names a format newer than this library reads: it waits for a newer reader. */
  | { readonly newerFormat: number }
  | { readonly not: string; readonly error: unknown };

/**
 * The envelope `body` holds, the newer format it names, or what the body is not: a short
 * explanation for the sender and the reader's error for a received copy's dead letter. It reads
 * strict UTF-8 (`wireText`), then the contracts' format-first `decodeEnvelope`, then the text
 * fields Go's `listenerwire.Envelope.Validate` refuses when `strings.TrimSpace` empties them,
 * which `EnvelopeSchema` takes: Go's native client decodes a copy through that `Validate`, so both
 * libraries refuse the same copies. A send's body is read before it is published, and a copy's
 * before the host is handed it.
 */
export function readEnvelope(body: Uint8Array): EnvelopeRead {
  let text: string;
  try {
    text = wireText(body);
  } catch (error) {
    return { not: "the body is no UTF-8", error };
  }
  let envelope: Envelope;
  try {
    envelope = decodeEnvelope(text);
  } catch (error) {
    if (error instanceof UnsupportedEnvelopeFormatError) return { newerFormat: error.format };
    if (error instanceof SyntaxError) return { not: "the body is no JSON", error };
    return { not: `the body is no envelope${issuePath(error)}`, error };
  }
  const blank = blankField(envelope);
  if (blank === undefined) return { envelope };
  return {
    not: `the body is no envelope at ${blank}`,
    error: new Error(`${blank} is empty or only white space`),
  };
}

/** ` at <path>` of the first issue of a schema error, or nothing. */
function issuePath(error: unknown): string {
  if (typeof error !== "object" || error === null || !("issues" in error)) return "";
  const { issues } = error as { readonly issues: readonly { readonly path: PropertyKey[] }[] };
  const [issue] = issues;
  return issue === undefined || issue.path.length === 0 ? "" : ` at ${issue.path.join(".")}`;
}

/** The first text field `listenerwire.Envelope.Validate` refuses as blank, or undefined. */
function blankField(envelope: Envelope): string | undefined {
  const fields: readonly [string, string | undefined][] = [
    ["event_id", envelope.event_id],
    ["source_event_id", envelope.source_event_id],
    ["topic", envelope.topic],
    ["dedupe_key", envelope.dedupe_key],
    ["payload_summary", envelope.payload_summary],
    ["trace_id", envelope.trace_id],
    ["sender.session_id", envelope.sender?.session_id],
    ["role", envelope.role],
    ["in_reply_to", envelope.in_reply_to],
    ["supersedes", envelope.supersedes],
  ];
  return fields.find(([, value]) => value !== undefined && goBlankPattern.test(value))?.[0];
}

/**
 * The permanent refusal of a copy whose body `readEnvelope` refused: ENVELOPE_REFUSED, with the
 * reader's error text made well-formed, controls removed, and cut to CATCHUP_LIMITS.detail_bytes
 * UTF-8 bytes, so catch-up's intake never refuses it for its detail.
 */
export function envelopeRefusal(error: unknown): CopyRefusal {
  let detail = "";
  let bytes = 0;
  for (const character of error instanceof Error ? error.message : String(error)) {
    const code = character.codePointAt(0) as number;
    const written = code >= 0xd800 && code <= 0xdfff ? "\uFFFD" : character;
    if (hasControlCharacter(written)) continue;
    bytes += utf8Bytes(written);
    if (bytes > CATCHUP_LIMITS.detail_bytes) break;
    detail += written;
  }
  return { reason: ENVELOPE_REFUSED, ...(detail === "" ? {} : { detail }) };
}
