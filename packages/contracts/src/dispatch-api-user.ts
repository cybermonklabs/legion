import { z } from "zod";
import type { WhoamiAgent, WhoamiUser } from "./dispatch-api.generated";
import { lazySchema } from "./lazy-schema";

export interface AuthenticatedUser {
  readonly kind: "user";
  readonly conversation_tree_off?: true;
  readonly former?: true;
  readonly login: string;
  readonly origins?: readonly string[];
  readonly principal_key?: string;
  readonly event_head: string;
}

export interface PasskeyEnrollmentStart {
  readonly token: string;
}

export interface PasskeyCredentialDescriptor {
  readonly type: "public-key";
  readonly id: string;
  readonly transports?: readonly string[];
}

export interface PasskeyCreationOptions {
  readonly publicKey: {
    readonly rp: { readonly id?: string; readonly name: string };
    readonly user: { readonly id: string; readonly name: string; readonly displayName: string };
    readonly challenge: string;
    readonly pubKeyCredParams: readonly { readonly type: "public-key"; readonly alg: number }[];
    readonly timeout?: number;
    readonly excludeCredentials?: readonly PasskeyCredentialDescriptor[];
    readonly authenticatorSelection?: {
      readonly authenticatorAttachment?: string;
      readonly requireResidentKey?: boolean;
      readonly residentKey?: string;
      readonly userVerification?: string;
    };
    readonly hints?: readonly string[];
    readonly attestation?: string;
    readonly extensions?: Readonly<Record<string, unknown>>;
  };
}

export interface PasskeyEnrollmentOptions extends PasskeyCreationOptions {
  readonly email: string;
}

export interface PasskeyRequestOptions {
  readonly publicKey: {
    readonly challenge: string;
    readonly timeout?: number;
    readonly rpId?: string;
    readonly allowCredentials?: readonly PasskeyCredentialDescriptor[];
    readonly userVerification?: string;
    readonly hints?: readonly string[];
    readonly extensions?: Readonly<Record<string, unknown>>;
  };
}

interface PasskeyCredentialJSON {
  readonly id: string;
  readonly rawId: string;
  readonly type: "public-key";
  readonly authenticatorAttachment?: string;
  readonly clientExtensionResults: Readonly<Record<string, unknown>>;
}

export interface PasskeyRegistration extends PasskeyCredentialJSON {
  readonly response: {
    readonly clientDataJSON: string;
    readonly attestationObject: string;
    readonly authenticatorData?: string;
    readonly publicKey?: string;
    readonly publicKeyAlgorithm?: number;
    readonly transports?: readonly string[];
  };
}

export interface PasskeyAssertion extends PasskeyCredentialJSON {
  readonly response: {
    readonly clientDataJSON: string;
    readonly authenticatorData: string;
    readonly signature: string;
    readonly userHandle?: string;
  };
}

export interface PasskeySignedIn {
  readonly login: string;
}

export const PASSKEY_REFUSALS = [
  "SIGNIN_UNCONFIGURED",
  "ORIGIN_REFUSED",
  "INVITATION_UNKNOWN",
  "INVITATION_USED",
  "INVITATION_EXPIRED",
  "INVITATION_NOT_LISTED",
  "NOT_LISTED",
  "WORKSPACE_ADDRESS",
  "MEMBERSHIP_UNREADABLE",
  "PASSKEY_UNKNOWN",
  "PASSKEY_SIGN_COUNT",
  "CEREMONY_EXPIRED",
  "PASSKEY_REFUSED",
  "SIGNIN_SUPERSEDED",
  "PASSKEY_MEMBER_OWNS",
  "RESTRICTED_MEMBER_UNAVAILABLE",
  "PASSKEY_RATE_LIMITED",
  "FORWARDED_FOR_INVALID",
  "PASSKEY_ERROR",
  "SESSION_FAILED",
] as const;

export type PasskeyRefusal = (typeof PASSKEY_REFUSALS)[number];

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
