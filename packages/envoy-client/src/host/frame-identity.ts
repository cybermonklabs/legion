import { randomUUID } from "node:crypto";
import type { ConsumerFrame } from "../consumer-delivery";
import {
  type DispatchDelivery,
  type RenderInboundResult,
  senderName,
  senderSession,
} from "../delivery";
import { readInboundCard } from "../inbound-card";
import { digestOfWords, type HandledIdentity, PersonIdentitySchema } from "./identity";

export function deliveryTarget(sessionId: string, delivery: DispatchDelivery): string {
  const { target } = delivery.replyFields;
  return target ?? `session:${sessionId}`;
}

const field = (holder: unknown, key: string): unknown =>
  typeof holder === "object" && holder !== null ? Reflect.get(holder, key) : undefined;

function parsed(payload: string | undefined): unknown {
  if (payload === undefined) return undefined;
  try {
    return JSON.parse(payload);
  } catch {
    return undefined;
  }
}

function editedAt(value: unknown): string | undefined {
  const edited = field(field(field(value, "event") ?? value, "payload"), "edited_at");
  const parsedTime = PersonIdentitySchema.shape.edited_at.safeParse(edited);
  return parsedTime.success ? parsedTime.data : undefined;
}

function onceOf(value: unknown): string | undefined {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return undefined;
  const once = field(value, "once");
  return typeof once === "string" && once !== "" ? once : undefined;
}

const named = (value: string | undefined): string | undefined => (value === "" ? undefined : value);

const TOO_LARGE_NOTICE_KEY = "envoy.too_large.";

export function frameIdentity(
  sessionId: string,
  rendered: RenderInboundResult,
  frame?: Pick<ConsumerFrame, "streamID" | "streamSeq">
): HandledIdentity {
  const { envelope, delivery } = rendered;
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
  const payload = parsed(envelope?.payload);
  const edited = delivery === undefined ? undefined : editedAt(payload);
  const once = onceOf(payload);
  const person =
    delivery === undefined || source !== "dispatch"
      ? undefined
      : PersonIdentitySchema.safeParse({
          resource: delivery.resource,
          id: delivery.id,
          target: deliveryTarget(sessionId, delivery),
          attempt: delivery.attempt,
          mode: delivery.mode,
          ...(edited === undefined ? {} : { edited_at: edited }),
          ...(delivery.direct === true ? { direct: true } : {}),
        }).data;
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
    ...(once === undefined ? {} : { once }),
    ...(person === undefined ? {} : { person }),
  };
}
