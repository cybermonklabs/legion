import {
  NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER,
  NATS_SEQUENCE_HEADER,
  parseSequence,
} from "@legion/contracts/envoy-native";
import { JetStreamApiCodes } from "@nats-io/jetstream";
import { type MsgHdrs, headers as natsHeaders } from "@nats-io/nats-core";
import type { ContextInbox, InboxRead } from "./inbox";
import { wireText } from "./wire-text";

/**
 * One KV key of the session account's grant, written and read as plain NATS requests on the
 * context inbox, with no bucket handle: the session account has JetStream disabled and imports
 * only the service subjects of its own keys. A write publishes the value on the key's `$KV`
 * subject and maps the JetStream acknowledgement to the entry's revision; a conditional write
 * carries `Nats-Expected-Last-Subject-Sequence`, and an acknowledgement refusing it for a wrong
 * last sequence is a conflict, never an outage. A read is the direct get of the key's last entry.
 * The acknowledgement's reader (`pubAckAnswer`) is a session send's too (`./publish`).
 */

/** What became of one write. */
export type KvWriteOutcome =
  | { readonly type: "stored"; readonly revision: number }
  /** The key's last sequence was not the one the write expected. */
  | { readonly type: "conflict" }
  | { readonly type: "failed"; readonly reason: string };

/** What one read found: the entry's bytes, which its reader decodes. */
export type KvReadOutcome =
  | { readonly type: "value"; readonly revision: number; readonly data: Uint8Array }
  | { readonly type: "absent" }
  | { readonly type: "failed"; readonly reason: string };

/** A JetStream acknowledgement: the stream and sequence that hold the message, and whether the
 *  stream answered it as a duplicate of an earlier message under its `Nats-Msg-Id`; or the
 *  stream's refusal, by nats-server's error code and its description. */
export type PubAck =
  | { readonly stream: string; readonly seq: number; readonly duplicate: boolean }
  | { readonly errCode: number; readonly description: string };

/** The JetStream refusals of a write whose expected last subject sequence is not the key's. */
const WRONG_LAST_SEQUENCE: readonly number[] = [
  JetStreamApiCodes.StreamWrongLastSequence,
  JetStreamApiCodes.StreamWrongLastSequenceUnknown,
];

/** The status of a direct get that found no entry. */
const NOT_FOUND_STATUS = 404;

/** The JetStream acknowledgement `bytes` hold, or undefined for any other message: bytes that are
 *  no UTF-8 (`wireText`) or no JSON among them. */
export function readPubAck(bytes: Uint8Array): PubAck | undefined {
  let value: unknown;
  try {
    value = JSON.parse(wireText(bytes));
  } catch {
    return undefined;
  }
  if (typeof value !== "object" || value === null) return undefined;
  const { stream, seq, duplicate, error } = value as Record<string, unknown>;
  if (typeof error === "object" && error !== null) {
    const { err_code: errCode, description } = error as Record<string, unknown>;
    if (typeof errCode !== "number") return undefined;
    return { errCode, description: typeof description === "string" ? description : "" };
  }
  if (typeof stream !== "string" || typeof seq !== "number" || !Number.isSafeInteger(seq)) {
    return undefined;
  }
  if (duplicate !== undefined && typeof duplicate !== "boolean") return undefined;
  return { stream, seq, duplicate: duplicate === true };
}

/** A request's reader of a JetStream acknowledgement: the one `readPubAck` reads, or a drop of
 *  any other message on the reply subject. A KV write's and a session send's. */
export function pubAckAnswer(message: { readonly data: Uint8Array }): InboxRead<PubAck> {
  const ack = readPubAck(message.data);
  return ack === undefined ? { drop: "undecodable_answer" } : { value: ack };
}

/**
 * Writes `value` on KV subject `subject`, conditioned on the key's last sequence being
 * `expectedLastSequence` (0 for a key that holds nothing) when one is given, and waits `waitMs`
 * of the inbox's clock for the acknowledgement.
 */
export async function writeKvKey(
  inbox: ContextInbox,
  subject: string,
  value: string,
  waitMs: number,
  expectedLastSequence?: number
): Promise<KvWriteOutcome> {
  let block: MsgHdrs | undefined;
  if (expectedLastSequence !== undefined) {
    block = natsHeaders();
    block.set(NATS_EXPECTED_LAST_SUBJECT_SEQUENCE_HEADER, String(expectedLastSequence));
  }
  const outcome = await inbox.request<PubAck>(subject, value, waitMs, pubAckAnswer, block);
  switch (outcome.type) {
    case "answer": {
      const ack = outcome.value;
      if ("seq" in ack) return { type: "stored", revision: ack.seq };
      if (WRONG_LAST_SEQUENCE.includes(ack.errCode)) return { type: "conflict" };
      return { type: "failed", reason: `JetStream refused the write: ${ack.description}` };
    }
    case "lost":
      return { type: "failed", reason: `no acknowledgement within ${waitMs} ms` };
    case "no_responders":
      return { type: "failed", reason: "no stream answered the write" };
    case "closed":
      return { type: "failed", reason: "the session closed" };
  }
}

/** Reads the last entry of the key whose direct get subject is `subject`, waiting `waitMs`. */
export async function readKvKey(
  inbox: ContextInbox,
  subject: string,
  waitMs: number
): Promise<KvReadOutcome> {
  const outcome = await inbox.request<KvReadOutcome>(subject, "", waitMs, (message) => {
    const status = message.headers?.code ?? 0;
    if (status === NOT_FOUND_STATUS) return { value: { type: "absent" } };
    if (status !== 0) {
      return {
        value: {
          type: "failed",
          reason: `the read answered ${status} ${message.headers?.description ?? ""}`,
        },
      };
    }
    const seq = parseSequence(message.headers?.get(NATS_SEQUENCE_HEADER) ?? "");
    if (seq === undefined) return { drop: "undecodable_answer" };
    return { value: { type: "value", revision: Number(seq), data: message.data } };
  });
  switch (outcome.type) {
    case "answer":
      return outcome.value;
    case "lost":
      return { type: "failed", reason: `no answer within ${waitMs} ms` };
    case "no_responders":
      return { type: "failed", reason: "no stream answered the read" };
    case "closed":
      return { type: "failed", reason: "the session closed" };
  }
}
