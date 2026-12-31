import { z } from "zod";
import {
  CommentEventDeliverySchema,
  CommentEventPayloadSchema,
  CommentMentionSchema,
} from "./dispatch-api-comments";
import { DELIVERY_CAPABILITIES } from "./dispatch-api-constants";
import { InboundActorSchema } from "./dispatch-api-core";
import { DispatchEventSchema } from "./dispatch-api-events";
import { MessageEventPayloadSchema } from "./dispatch-api-messages";
import { lazySchema } from "./lazy-schema";

export const DispatchTargetedResourceIDSchema = /* @__PURE__ */ lazySchema(
  "DispatchTargetedResourceIDSchema",
  () => z.uuid()
);

export const DispatchTargetedMessagePayloadSchema = /* @__PURE__ */ lazySchema(
  "DispatchTargetedMessagePayloadSchema",
  () =>
    MessageEventPayloadSchema.extend({
      id: DispatchTargetedResourceIDSchema,
      issue_key: z.string().nullable(),
      author: InboundActorSchema,
      body: z.string(),
      target: z.string(),
      in_reply_to: z.string().nullable(),
      broadcast_id: z.string().nullish(),
      deliveries: z.array(z.unknown()),
      created_at: z.string(),
    })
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
      deliveries: z.array(CommentEventDeliverySchema),
      created_at: z.string(),
      artifact_name: z.string(),
    })
);

export const DispatchTargetedMessageDeliverySchema = /* @__PURE__ */ lazySchema(
  "DispatchTargetedMessageDeliverySchema",
  () =>
    z.object({
      attempt: z.number().int().positive(),
      mode: z.enum(DELIVERY_CAPABILITIES),
    })
);

export const DispatchTargetedCommentDeliverySchema = /* @__PURE__ */ lazySchema(
  "DispatchTargetedCommentDeliverySchema",
  () =>
    DispatchTargetedMessageDeliverySchema.extend({
      comment_id: DispatchTargetedResourceIDSchema,
      target: z.string(),
    })
);

export const DispatchTargetedDeliverySchema = /* @__PURE__ */ lazySchema(
  "DispatchTargetedDeliverySchema",
  () => z.union([DispatchTargetedCommentDeliverySchema, DispatchTargetedMessageDeliverySchema])
);

export function isCommentTargetedDelivery(
  delivery: z.infer<typeof DispatchTargetedDeliverySchema>
): delivery is z.infer<typeof DispatchTargetedCommentDeliverySchema> {
  return "comment_id" in delivery;
}

export const DispatchTargetedFrameSchema = /* @__PURE__ */ lazySchema(
  "DispatchTargetedFrameSchema",
  () =>
    z
      .object({
        event: DispatchEventSchema,
        delivery: DispatchTargetedDeliverySchema,
      })
      .superRefine(({ event, delivery }, context) => {
        if (
          event.type === "message.created" &&
          !isCommentTargetedDelivery(delivery) &&
          DispatchTargetedMessagePayloadSchema.safeParse(event.payload).success
        ) {
          return;
        }
        if (
          event.type === "comment.created" &&
          isCommentTargetedDelivery(delivery) &&
          DispatchTargetedCommentPayloadSchema.safeParse(event.payload).success
        ) {
          return;
        }
        context.addIssue({
          code: "custom",
          message:
            event.type === "comment.created"
              ? "targeted delivery requires a complete comment.created event"
              : "targeted delivery requires a complete message.created event",
        });
      })
);

export const RecoverableDispatchDeliveryFailureSchema = /* @__PURE__ */ lazySchema(
  "RecoverableDispatchDeliveryFailureSchema",
  () =>
    z
      .object({
        event: z
          .object({
            type: z.enum(["message.created", "comment.created"]),
            issue_key: z.string().nullable(),
            payload: z.object({ id: z.string(), body: z.string().optional() }).passthrough(),
          })
          .passthrough(),
        delivery: DispatchTargetedDeliverySchema,
      })
      .refine(
        ({ event, delivery }) =>
          event.type === "comment.created"
            ? isCommentTargetedDelivery(delivery)
            : !isCommentTargetedDelivery(delivery) &&
              DispatchTargetedResourceIDSchema.safeParse(event.payload.id).success,
        { message: "delivery resource must match its event type" }
      )
);

export type DispatchPayloadReading =
  | {
      readonly kind: "event";
      readonly event: z.infer<typeof DispatchEventSchema>;
      readonly wireEvent: Readonly<Record<string, unknown>>;
      readonly delivery?: z.infer<typeof DispatchTargetedDeliverySchema>;
    }
  | {
      readonly kind: "recovered";
      readonly failure: z.infer<typeof RecoverableDispatchDeliveryFailureSchema>;
    }
  | { readonly kind: "raw"; readonly targeted: boolean };

export function readDispatchPayload(value: unknown): DispatchPayloadReading {
  if (typeof value === "object" && value !== null && "delivery" in value) {
    const targeted = DispatchTargetedFrameSchema.safeParse(value);
    if (targeted.success) {
      const { event: wireEvent } = value as {
        readonly delivery: unknown;
        readonly event: Readonly<Record<string, unknown>>;
      };
      return {
        kind: "event",
        event: targeted.data.event,
        wireEvent,
        delivery: targeted.data.delivery,
      };
    }
    const recovered = RecoverableDispatchDeliveryFailureSchema.safeParse(value);
    if (recovered.success) return { kind: "recovered", failure: recovered.data };
    return { kind: "raw", targeted: true };
  }
  const parsed = DispatchEventSchema.safeParse(value);
  return parsed.success
    ? { kind: "event", event: parsed.data, wireEvent: value as Readonly<Record<string, unknown>> }
    : { kind: "raw", targeted: false };
}
