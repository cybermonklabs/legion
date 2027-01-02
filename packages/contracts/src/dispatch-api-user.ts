import { z } from "zod";
import type { WhoamiAgent, WhoamiUser } from "./dispatch-api.generated";
import { lazySchema } from "./lazy-schema";

export interface AuthenticatedUser {
  readonly kind: "user";
  readonly conversation_tree_off?: true;
  readonly former?: true;
  readonly login: string;
  readonly member_kind?: "full" | "restricted";
  readonly origins?: readonly string[];
  readonly principal_key?: string;
  readonly event_head: string;
}

export type WhoamiResponse = WhoamiUser | WhoamiAgent;

export const UserIssueStateSchema = /* @__PURE__ */ lazySchema("UserIssueStateSchema", () =>
  z
    .strictObject({
      pinned: z.boolean(),
      last_read_seq: z.number().int(),
      dismissed: z.array(z.string()),
      seq: z.number().int(),
    })
    .readonly()
);

export const UserStateUpdatedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "UserStateUpdatedEventPayloadSchema",
  () =>
    z
      .strictObject({
        login: z.string(),
        state: UserIssueStateSchema.optional(),
        changed: z.array(z.string()).optional(),
      })
      .readonly()
);

export type UserStateUpdatedEventPayload = z.output<typeof UserStateUpdatedEventPayloadSchema>;

export const UserAgentStateUpdatedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "UserAgentStateUpdatedEventPayloadSchema",
  () => z.strictObject({ login: z.string(), session_id: z.string() }).readonly()
);

export type UserAgentStateUpdatedEventPayload = z.output<
  typeof UserAgentStateUpdatedEventPayloadSchema
>;

export const UserThreadStateUpdatedEventPayloadSchema = /* @__PURE__ */ lazySchema(
  "UserThreadStateUpdatedEventPayloadSchema",
  () => z.strictObject({ login: z.string(), thread_id: z.string().optional() }).readonly()
);

export type UserThreadStateUpdatedEventPayload = z.output<
  typeof UserThreadStateUpdatedEventPayloadSchema
>;
