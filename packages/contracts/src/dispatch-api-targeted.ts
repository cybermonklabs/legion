import { z } from "zod";
import {
  CommentDeliverySchema,
  CommentEventPayloadSchema,
  CommentMentionSchema,
} from "./dispatch-api-comments";
import { DELIVERY_CAPABILITIES } from "./dispatch-api-constants";
import { InboundActorSchema } from "./dispatch-api-core";
import { DispatchEventSchema } from "./dispatch-api-events";
import { lazySchema } from "./lazy-schema";

export const DispatchTargetedResourceIDSchema = /* @__PURE__ */ lazySchema(
  "DispatchTargetedResourceIDSchema",
  () => z.uuid()
);

export const DispatchTargetedCommentPayloadSchema = /* @__PURE__ */ lazySchema(
  "DispatchTargetedCommentPayloadSchema",
  () =>
    CommentEventPayloadSchema.extend({
      id: DispatchTargetedResourceIDSchema,
      issue_key: z.string().nullable(),
      artifact_id: z.string().nullable(),
      author: InboundActorSchema,
      body: z.string(),
      reply_to: z.string().nullable(),
      ask_id: z.string().nullable(),
      mentions: z.array(CommentMentionSchema),
      deliveries: z.array(CommentDeliverySchema),
      created_at: z.string(),
      artifact_name: z.string(),
    })
);

export const DispatchTargetedCommentDeliverySchema = /* @__PURE__ */ lazySchema(
  "DispatchTargetedCommentDeliverySchema",
  () =>
    z.object({
      attempt: z.number().int().positive(),
      mode: z.enum(DELIVERY_CAPABILITIES),
      comment_id: DispatchTargetedResourceIDSchema,
      target: z.string(),
    })
);

export const DispatchTargetedFrameSchema = /* @__PURE__ */ lazySchema(
  "DispatchTargetedFrameSchema",
  () =>
    z
      .object({
        event: DispatchEventSchema,
        delivery: DispatchTargetedCommentDeliverySchema,
      })
      .refine(
        ({ event }) =>
          event.type === "comment.created" &&
          DispatchTargetedCommentPayloadSchema.safeParse(event.payload).success,
        { message: "targeted delivery requires a complete comment.created event" }
      )
);

export const RecoverableDispatchDeliveryFailureSchema = /* @__PURE__ */ lazySchema(
  "RecoverableDispatchDeliveryFailureSchema",
  () =>
    z.object({
      event: z
        .object({
          type: z.literal("comment.created"),
          issue_key: z.string().nullable(),
          payload: z.object({ id: z.string(), body: z.string().optional() }).passthrough(),
        })
        .passthrough(),
      delivery: DispatchTargetedCommentDeliverySchema,
    })
);

export type DispatchPayloadReading =
  | {
      readonly kind: "event";
      readonly event: z.infer<typeof DispatchEventSchema>;
      readonly wireEvent: Readonly<Record<string, unknown>>;
      readonly delivery?: z.infer<typeof DispatchTargetedCommentDeliverySchema>;
    }
  | {
      readonly kind: "recovered";
      readonly failure: z.infer<typeof RecoverableDispatchDeliveryFailureSchema>;
    }
  | { readonly kind: "raw"; readonly targeted: boolean };

export function readDispatchPayload(value: unknown): DispatchPayloadReading {
  if (typeof value !== "object" || value === null || !("delivery" in value)) {
    const parsed = DispatchEventSchema.safeParse(value);
    return parsed.success
      ? { kind: "event", event: parsed.data, wireEvent: value as Readonly<Record<string, unknown>> }
      : { kind: "raw", targeted: false };
  }
  const { event: wireEvent } = value as {
    readonly delivery: unknown;
    readonly event: Readonly<Record<string, unknown>>;
  };
  const event = DispatchEventSchema.safeParse(wireEvent);
  if (event.success && event.data.type !== "comment.created") {
    return { kind: "event", event: event.data, wireEvent };
  }
  const targeted = DispatchTargetedFrameSchema.safeParse(value);
  if (targeted.success) {
    const { event, delivery } = targeted.data;
    return { kind: "event", event, wireEvent, delivery };
  }
  const recovered = RecoverableDispatchDeliveryFailureSchema.safeParse(value);
  return recovered.success
    ? { kind: "recovered", failure: recovered.data }
    : { kind: "raw", targeted: true };
}
