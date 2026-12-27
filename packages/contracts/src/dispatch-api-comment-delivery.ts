import { z } from "zod";
import { DELIVERY_CAPABILITIES } from "./dispatch-api-constants";
import { lazySchema } from "./lazy-schema";

/** Opens the event id of a marked comment send, before the base64url of its JSON tuple. */
export const DISPATCH_COMMENT_EVENT_ID_PREFIX = "dispatch-comment:v1:";

/** Opens the `retry_key` of a person's Retry, before the base64url of its JSON tuple. */
export const DISPATCH_COMMENT_RETRY_KEY_PREFIX = "dispatch-retry:v1:";

export const DispatchTargetedResourceIDSchema = /* @__PURE__ */ lazySchema(
  "DispatchTargetedResourceIDSchema",
  () => z.uuid()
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
      event_key: z.string().optional(),
      event_id: z.string().optional(),
      retry: z.boolean().optional(),
      retry_key: z.string().optional(),
      retry_number: z.number().int().positive().optional(),
    })
);

/** One send that a comment's copy names. It has no `event_id`, since a Retry that resumes the
 *  attempt can give the send another one. */
export const DispatchCommentSendSchema = /* @__PURE__ */ lazySchema(
  "DispatchCommentSendSchema",
  () => DispatchTargetedCommentDeliverySchema.omit({ event_id: true })
);

export type DispatchCommentSend = z.output<typeof DispatchCommentSendSchema>;
