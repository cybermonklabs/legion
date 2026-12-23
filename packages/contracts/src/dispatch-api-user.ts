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
  /** Whether this signed-in person currently holds the explicit force-start grant.
   *  Always true or false on a server that supports the field. Older servers omit it.
   *  A missing field hides the dashboard control without another request.
   *  This describes the browser sign-in only. Tokens read their own scopes from
   *  `/api/v1/whoami`, and the Force start POST checks its credential's scope again. */
  readonly force_start?: boolean;
  /** The server's origins: the canonical one (`DISPATCH_SERVER_URL`) first, then each served
   *  address (`DISPATCH_SERVED_ORIGINS`) and each former address (`DISPATCH_FORMER_ORIGINS`).
   *  Absent where the server is configured with neither list. */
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
 *  `scopes` names the current resolved credential's OAuth permissions (`DISPATCH_SCOPES`), not
 *  its historical `act.scopes`, which decide the routes it may call and whether it may make work
 *  P0, create an issue or force start a run. A browser holds `person`, `approve`, `p0` and
 *  `issue-create`, plus `force-start` only through its person's explicit grant, resolved on every
 *  cookie request. A personal token holds its stored scopes plus explicit token grants. A
 *  broker-issued token acting for its person holds `["person"]`, plus `approve` for a confirmed
 *  box sign-in, and a Dispatch sign-in's token holds the approved `DISPATCH_SIGN_IN_SCOPES`,
 *  sorted. Sign-ins and personal tokens may hold `issue-create` alone or beside `person`; default
 *  personal-token mints omit `p0`, `issue-create` and `force-start`. Both `p0` and `force-start`
 *  require explicit consent. Force start is an independent capacity override, requires neither
 *  `person` nor `p0`, and enters no browser, broker or token default set. The configured
 *  `DISPATCH_FORCE_START_OWNER` seeds one person's explicit grant at boot. Minting, widening and
 *  consent delegate it only from a current holder, never from browser kind alone. A Legion
 *  daemon's own broker token answers `["legion-status"]`, the scope that proves it for its step
 *  records, its plans and its role-holder publications. The broker token of the pod the broker's
 *  `BROKER_EXCHANGE_ISSUE_CREATE_PODS` names for its account, such as a project's controller pod,
 *  answers `["issue-create"]` when the trade proves its registered key and does not ask for `read`.
 *  Where Dispatch runs with `DISPATCH_ISSUE_CREATE_SCOPE` on, that scope lets it create issues only
 *  in the one project it names. The shared token, a verified service token and every other
 *  broker-issued token hold `[]`.
 *  A read-only credential, a broker's or a person's, is answered
 *  `read` after the scopes it holds, never beside `approve`, `p0`, `issue-create` or `force-start`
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
