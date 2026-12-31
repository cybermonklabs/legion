import {
  decodeSessionLiveCopy,
  NATS_SEQUENCE_HEADER,
  NATS_SUBJECT_HEADER,
  parseSequence,
  SESSION_LIVE_HEADERS,
  SESSION_STORE_ID_PATTERN,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import type { Msg } from "@nats-io/nats-core";
import type { SessionEvent } from "./session";

/** A live message is owned by its stored subject, not by its other headers. */
export function liveEvent(
  session: string,
  context: string,
  message: Msg
): Extract<SessionEvent, { kind: "live" | "live-unreadable" }> {
  const fields = [...(message.headers ?? [])].flatMap(([key, values]) =>
    values.map((value) => [key, value] as const)
  );
  const subjects = message.headers?.values(NATS_SUBJECT_HEADER) ?? [];
  const own = subjects.length === 1 && subjects[0] === sessionMailboxSubject(session, context);
  try {
    return { kind: "live", own, live: decodeSessionLiveCopy(session, fields, message.data) };
  } catch {
    const ids = message.headers?.values(SESSION_LIVE_HEADERS.mailbox_id) ?? [];
    const numbers = message.headers?.values(NATS_SEQUENCE_HEADER) ?? [];
    const seq = numbers.length === 1 ? parseSequence(numbers[0] ?? "") : undefined;
    const id = ids.length === 1 ? ids[0] : undefined;
    return {
      kind: "live-unreadable",
      own,
      ...(id !== undefined &&
      SESSION_STORE_ID_PATTERN.test(id) &&
      seq !== undefined &&
      seq > 0n &&
      seq <= BigInt(Number.MAX_SAFE_INTEGER)
        ? { mailbox: { id, seq } }
        : {}),
    };
  }
}
