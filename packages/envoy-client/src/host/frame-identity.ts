import { randomUUID } from "node:crypto";
import type { ConsumerFrame } from "../consumer-delivery";
import {
  type DispatchDelivery,
  type RenderInboundResult,
  senderName,
  senderSession,
} from "../delivery";
import { readInboundCard } from "../inbound-card";
import {
  digestOfWords,
  type HandledIdentity,
  type PersonIdentity,
  PersonIdentitySchema,
} from "./identity";

export function deliveryTarget(sessionId: string, delivery: DispatchDelivery): string {
  const { target } = delivery.replyFields;
  return target ?? `session:${sessionId}`;
}

const field = (holder: unknown, key: string): unknown =>
  typeof holder === "object" && holder !== null ? Reflect.get(holder, key) : undefined;

function editedAt(payload: string | undefined): string | undefined {
  if (payload === undefined) return undefined;
  let value: unknown;
  try {
    value = JSON.parse(payload);
  } catch {
    return undefined;
  }
  const edited = field(field(field(value, "event") ?? value, "payload"), "edited_at");
  const parsed = PersonIdentitySchema.shape.edited_at.safeParse(edited);
  return parsed.success ? parsed.data : undefined;
}

const named = (value: string | undefined): string | undefined => (value === "" ? undefined : value);

const TOO_LARGE_NOTICE_KEY = "envoy.too_large.";

export function frameIdentity(
  sessionId: string,
  rendered: RenderInboundResult,
  frame?: Pick<ConsumerFrame, "streamID" | "streamSeq">
): HandledIdentity {
  const { envelope, delivery, lateDelivery } = rendered;
  const source = named(envelope?.source) ?? "envoy";
  const session = senderSession({
    source_session: named(envelope?.source_session),
    sender: envelope?.sender,
  });
  const sourceEventId = named(envelope?.source_event_id);
  const dedupeKey = named(envelope?.dedupe_key);
  const replaced =
    source === "envoy" && dedupeKey?.startsWith(TOO_LARGE_NOTICE_KEY) === true
      ? sourceEventId
      : undefined;
  const attemptOf = (
    { resource, id, attempt, mode, direct }: DispatchDelivery,
    target: string
  ): PersonIdentity | undefined => {
    if (source !== "dispatch") return undefined;
    const edited = editedAt(envelope?.payload);
    return PersonIdentitySchema.safeParse({
      resource,
      id,
      target,
      attempt,
      mode,
      ...(edited === undefined ? {} : { edited_at: edited }),
      ...(direct === true ? { direct } : {}),
    }).data;
  };
  const person = delivery && attemptOf(delivery, deliveryTarget(sessionId, delivery));
  const lateMessage =
    lateDelivery && attemptOf({ ...lateDelivery, direct: true }, `session:${sessionId}`);
  return {
    sessionId,
    source,
    ...(rendered.skip ? { silent: true } : {}),
    ...(source === "agent" || source === "envoy" || (source !== "dispatch" && session !== undefined)
      ? {
          sessionMail: true,
          sender:
            envelope === undefined
              ? source
              : senderName({ source: envelope.source, source_session: session }),
          wordsDigest: digestOfWords(
            replaced ??
              readInboundCard(rendered.content)?.said ??
              JSON.stringify([null, rendered.content])
          ),
        }
      : {}),
    eventId:
      named(envelope?.event_id) ??
      (frame === undefined
        ? `delivery:${randomUUID()}`
        : `relay:${frame.streamID}:${frame.streamSeq}`),
    ...(sourceEventId === undefined ? {} : { sourceEventId }),
    ...(dedupeKey === undefined ? {} : { dedupeKey }),
    ...(replaced === undefined ? {} : { publicationDigest: digestOfWords(replaced) }),
    ...(person === undefined ? {} : { person }),
    ...(lateMessage === undefined ? {} : { lateMessage }),
  };
}
