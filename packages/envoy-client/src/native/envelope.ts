import {
  CATCHUP_LIMITS,
  type Envelope,
  EnvelopeSchema,
  hasControlCharacter,
  type RoleReceiptRequestRefusal,
  utf8Bytes,
} from "@legion/contracts";
import { wireText } from "./wire-text";

/**
 * The reason of the permanent refusal of a copy whose body holds no envelope: the word Go's native
 * client sends for it, so a dead letter and a refusal receipt read alike whichever library refused
 * the copy. No contract declares it, since a dead letter's reason is a free word.
 */
export const ENVELOPE_REFUSED = "envelope_refused";

/**
 * The envelope `body` holds, or what the body is not: a short explanation for the sender and the
 * reader's error for a received copy's dead letter. It reads strict UTF-8 (`wireText`), then JSON,
 * then the contracts' `EnvelopeSchema`, whose blank-field checks match Go's
 * `listenerwire.Envelope.Validate`. A send's body is read before it is published, and a copy's
 * before the host is handed it.
 */
export function readEnvelope(
  body: Uint8Array
): { readonly envelope: Envelope } | { readonly not: string; readonly error: unknown } {
  let text: string;
  try {
    text = wireText(body);
  } catch (error) {
    return { not: "the body is no UTF-8", error };
  }
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch (error) {
    return { not: "the body is no JSON", error };
  }
  const parsed = EnvelopeSchema.safeParse(value);
  if (parsed.success) return { envelope: parsed.data };
  const [issue] = parsed.error.issues;
  const where = issue === undefined || issue.path.length === 0 ? "" : ` at ${issue.path.join(".")}`;
  return { not: `the body is no envelope${where}`, error: parsed.error };
}

/**
 * The permanent refusal of a copy whose body `readEnvelope` refused: ENVELOPE_REFUSED, with the
 * reader's error text made well-formed, controls removed, and cut to CATCHUP_LIMITS.detail_bytes
 * UTF-8 bytes. Neither catch-up's intake nor the role service then refuses it for its detail.
 */
export function envelopeRefusal(error: unknown): RoleReceiptRequestRefusal {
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
