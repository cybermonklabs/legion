import { z } from "zod";
import type { WhoamiAgent, WhoamiUser } from "./dispatch-api.generated";

/**
 * The signed-in viewer: who Dispatch resolves a request to, and the per-viewer state the
 * dashboard keeps for an issue, an agent's conversation and a thread, with the events that say
 * one of them moved.
 */

/** `GET /auth/whoami`'s answer for a person signed in to the dashboard. */
export interface AuthenticatedUser {
  readonly kind: "user";
  readonly login: string;
  /** The server's origins: the canonical one (`DISPATCH_SERVER_URL`) first, then each served
   *  address (`DISPATCH_SERVED_ORIGINS`) and each former address (`DISPATCH_FORMER_ORIGINS`).
   *  Absent where the server is configured with neither list, so the answer of a server at one
   *  address is the one it always was. */
  readonly origins?: readonly string[];
  /** Opaque key of the verified browser principal. Absent without one, including older servers.
   * A signing-key rotation changes this key, which only discards answers the browser kept.
   * It reveals neither issuer nor subject and grants no authority. */
  readonly principal_key?: string;
  /** The decimal id at or below which every event is final (committed or rolled back for good)
   *  when Dispatch answered. Every read the page makes after this answer holds every event at or
   *  below it, so the event feed resumes from it on its first
   *  subscription and replays exactly what committed since. Always answered: a server that cannot
   *  answer the head answers a 503 rather than a whoami without one (`EVENT_HEAD_UNAVAILABLE` while
   *  no event id is proven final yet, which ends on its own; `EVENT_HEAD_READ_FAILED` when its
   *  database does not answer), and a
   *  server older than the field serves no `/ws/live` either, so no page of this release ever
   *  reads one of its answers. */
  readonly event_head: string;
}

/**
 * The four unauthenticated, plain JSON passkey ceremonies under `/auth/passkey/`, outside the
 * API route table and its keyed writes. Buffers use unpadded base64url, as WebAuthn's
 * `PublicKeyCredential.toJSON()` writes them. Begins set a signed ceremony cookie; finishes
 * consume it and answer the signed-in person with the ordinary session cookie.
 */
export interface PasskeyEnrollmentStart {
  /** The single-use link's fragment: 32 random bytes in unpadded base64url. */
  readonly token: string;
}

/** One credential an options list names, by its id. */
export interface PasskeyCredentialDescriptor {
  readonly type: "public-key";
  readonly id: string;
  readonly transports?: readonly string[];
}

/** go-webauthn's `protocol.CredentialCreation`, before the browser decodes its buffers. */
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

/** `POST /auth/passkey/register/begin`: creation options and the invited email. */
export interface PasskeyEnrollmentOptions extends PasskeyCreationOptions {
  readonly email: string;
}

/** `POST /auth/passkey/login/begin`: discoverable request options, naming no credential. */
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

/** The common fields of a browser's `PublicKeyCredential.toJSON()`. */
interface PasskeyCredentialJSON {
  readonly id: string;
  readonly rawId: string;
  readonly type: "public-key";
  readonly authenticatorAttachment?: string;
  readonly clientExtensionResults: Readonly<Record<string, unknown>>;
}

/** `POST /auth/passkey/register/finish`: what `navigator.credentials.create` made. */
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

/** `POST /auth/passkey/login/finish`: what `navigator.credentials.get` made. */
export interface PasskeyAssertion extends PasskeyCredentialJSON {
  readonly response: {
    readonly clientDataJSON: string;
    readonly authenticatorData: string;
    readonly signature: string;
    readonly userHandle?: string;
  };
}

/** Either finish's answer, with the person's ordinary session cookie beside it. */
export interface PasskeySignedIn {
  readonly login: string;
}

/**
 * The ceremonies' `{code, error}` refusals:
 * - `SIGNIN_UNCONFIGURED` (503): this deployment's request identity is not CookieIdentity.
 * - `ORIGIN_REFUSED` (403): the request did not come from a page of its own origin.
 * - `INVITATION_UNKNOWN` (404): the token is malformed, unknown or ended by a newer link.
 * - `INVITATION_USED` (410): the link already enrolled a passkey.
 * - `INVITATION_EXPIRED` (410): seven days have passed since the link was made.
 * - `INVITATION_NOT_LISTED` (403): nothing invites the enrollment's email any more.
 * - `NOT_LISTED` (403): nothing invites the passkey's email; its passkey sign-in is ended.
 * - `WORKSPACE_ADDRESS` (403): this address signs in through Workspace Google alone.
 * - `MEMBERSHIP_UNREADABLE` (503): the invitation could not be read; nothing is ended.
 * - `PASSKEY_UNKNOWN` (401): Dispatch holds no such credential, or an admin deleted it.
 * - `PASSKEY_SIGN_COUNT` (401): the authenticator's nonzero counter did not advance.
 * - `CEREMONY_EXPIRED` (400): the cookie is absent, invalid, lapsed or used, or another
 *   enrollment established a different user handle first.
 * - `PASSKEY_REFUSED` (400): the credential or its answer did not verify.
 * - `SIGNIN_SUPERSEDED` (409): the finish's captured session no longer stands; no cookie is set.
 * - `PASSKEY_MEMBER_OWNS` (409): transfer the projects or access groups this person owns before their first enrollment.
 * - `PASSKEY_RATE_LIMITED` (429): the caller exceeded its address's limit, in one server process, for starting or finishing passkey requests.
 * - `FORWARDED_FOR_INVALID` (400): a trusted proxy's header names no trustworthy caller address.
 * - `PASSKEY_ERROR` or `SESSION_FAILED` (500): the ceremony or its session could not be recorded.
 */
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
  "PASSKEY_RATE_LIMITED",
  "FORWARDED_FOR_INVALID",
  "PASSKEY_ERROR",
  "SESSION_FAILED",
] as const;

export type PasskeyRefusal = (typeof PASSKEY_REFUSALS)[number];

/** GET /api/v1/whoami: a person by lowercase email (`login`), or an agent with its personal
 *  token's owner (a lowercase email) — null under the shared token or a verified service token —
 *  and that service token's subject (`service`), or for a broker-issued token naming no person the
 *  fleet its machine belongs to, the Kubernetes account an exchange entry lists or a job's identity
 *  as its job entry lists it, null otherwise.
 *  `session` is the session the credential itself proved, which only an access token the secrets
 *  broker issued does, and `project` the project key that credential's token names, null where
 *  it names none. Such a token writes other projects' objects as a credential that names none
 *  does, a private project it does not name excepted. `sign_in_required` is whether Dispatch
 *  refuses every write of the credential until a person signs in on its machine
 *  (`SIGN_IN_REQUIRED`), the decision its write check makes, and false for a read-only
 *  credential, which no sign-in lets write. A client reads an absent `service`, `session`,
 *  `project` or `sign_in_required` as a Dispatch older than that field, not as null or false:
 *  `service` is absent from one older than verified service tokens, `session` and `project` from
 *  one older than broker-issued tokens, and `sign_in_required` from one older than the field,
 *  whose rule the client then reads from the owner, the service and the session.
 *
 *  `project_scope` is a broker-issued token's project scope, absent for every other credential:
 *  `named` for a token an operator's or a job's entry mapped to its project, and for an exchange
 *  account entry's token naming no person and no project, `public` for a job's token, and `person`
 *  for a person's own token and for a machine's. Of the tokens that name a service and no person,
 *  a job's (`named` or `public`) and an exchange account entry's (`named`) write as that service,
 *  and Dispatch refuses a machine's (`person`) every write with `SIGN_IN_REQUIRED`. A Dispatch
 *  older than the field leaves it out for every credential, and refuses a job's token outright.
 *
 *  `scopes` is the OAuth scopes the caller's own credential holds, which decide the routes it may
 *  call and whether it may make work P0 or create an issue, as `DISPATCH_SCOPES` says. All of them
 *  for a person at a browser, the set its row names for a personal token, `["person"]` for a
 *  broker-issued token acting for its person, and the approved set, sorted, for a Dispatch
 *  sign-in's token. Sign-ins and personal tokens may hold `issue-create` alone or beside `person`;
 *  default personal-token mints omit both `p0` and `issue-create`. A Legion daemon's own broker
 *  token answers `["legion-status"]`, the scope that proves it for its step records, its plans and
 *  its role-holder publications. The broker token of the pod the broker's
 *  `BROKER_EXCHANGE_ISSUE_CREATE_PODS` names for its account, such as a project's controller pod,
 *  answers `["issue-create"]` when the trade proves its registered key and does not ask for `read`.
 *  Where Dispatch runs with `DISPATCH_ISSUE_CREATE_SCOPE` on, that scope lets it create issues only
 *  in the one project it names. The shared token, a verified service token and every other
 *  broker-issued token hold `[]`.
 *  A read-only credential, a broker's or a person's, is answered
 *  `read` after the scopes it holds, never beside `approve`, `p0` or `issue-create`
 *  (`DISPATCH_TOKEN_SCOPES`), and `cut` names the past time it reads at, null for none and for
 *  every credential that writes. A Dispatch older than read-only tokens names neither.
 *  The kind stays `agent` for a personal token holding `person`, because the kind names the
 *  credential and not the act; the person it acts for is `owner`.
 *
 *  `member_kind`, on both forms, is the member kind of the person the caller acts for: `full`,
 *  who sees every public project and the private projects whose lists name them, or `restricted`,
 *  who sees only the projects whose lists name them. It is absent for a credential that acts for no
 *  person, and from a Dispatch older than the field.
 *
 *  `origins`, on both forms, is the server's origins as `GET /auth/whoami` names them (the
 *  canonical origin, the served addresses, the former addresses), absent where neither list is
 *  configured. */
export type WhoamiResponse = WhoamiUser | WhoamiAgent;

export const UserIssueStateSchema = z
  .strictObject({
    pinned: z.boolean(),
    last_read_seq: z.number().int(),
    dismissed: z.array(z.string()),
    seq: z.number().int(),
  })
  .readonly();

export const UserStateUpdatedEventPayloadSchema = z
  .strictObject({
    login: z.string(),
    /** The viewer's row for one issue as the write left it. Absent from a snooze's event, which
     *  every signed-in feed carries and so names no issue of the writer's. */
    state: UserIssueStateSchema.optional(),
    /** Which of `pinned`, `last_read_seq`, `dismissed` and `snoozed` the write moved (`[]` when it
     *  moved none), so another tab refreshes its pinned list for a pin, its whole Inbox for a snooze
     *  or an un-snooze (`PUT`/`DELETE /api/v1/me/asks/{id}/snooze`, whose event carries only `login`
     *  and `["snoozed"]`), and neither for a read mark. Absent from an event written before the
     *  field existed, which a reader takes as "any of pinned, last_read_seq and dismissed may have
     *  moved". */
    changed: z.array(z.string()).optional(),
  })
  .readonly();

export type UserStateUpdatedEventPayload = z.output<typeof UserStateUpdatedEventPayloadSchema>;

/** `user_agent_state.updated`: one viewer's Clear or read mark on one session's conversation
 *  changed. It carries no state; the viewer's other tabs and devices refetch theirs. */
export const UserAgentStateUpdatedEventPayloadSchema = z
  .strictObject({ login: z.string(), session_id: z.string() })
  .readonly();

export type UserAgentStateUpdatedEventPayload = z.output<
  typeof UserAgentStateUpdatedEventPayloadSchema
>;

/** `user_thread_state.updated`: one viewer's read of the Inbox's threads moved. It carries no
 *  state; the viewer's other tabs and devices refetch theirs. `thread_id` names the thread when
 *  one thread was marked (`PUT /api/v1/me/threads/{id}/read`); a mark-all
 *  (`POST /api/v1/me/inbox/read`) names no thread, since one event stands for every thread it
 *  marked in that project. */
export const UserThreadStateUpdatedEventPayloadSchema = z
  .strictObject({ login: z.string(), thread_id: z.string().optional() })
  .readonly();

export type UserThreadStateUpdatedEventPayload = z.output<
  typeof UserThreadStateUpdatedEventPayloadSchema
>;
