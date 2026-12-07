import { deliverSubject } from "../src/consumer-delivery";
import type { DeliveryAnswer } from "../src/transport";

/** The stream id a stand-in listener names when the test has no reason to pick one. */
export const TEST_STREAM_ID = "stream-1";

/**
 * The `delivery` a listener answers a registration it can give a consumer: the session's own
 * relay subject, which is the one path a message reaches it by (INFRA-771). Every stand-in
 * listener in this repository answers a registration with this, so none of them drifts from what
 * the client accepts: a registration answered anything else — no `delivery` at all, the `core`
 * mode this release dropped, or a field the client cannot read — fails in `parseSubscribeAnswer`,
 * and a stand-in that answered one of those would leave its session deaf rather than test
 * anything. The client's own tests of that parse build their answers by hand, since what they
 * drive is a listener answering something this never builds.
 *
 * `streamID` names the stream for a test whose assertions read it, and `gap` is set by a test
 * driving the gap notice; the defaults are what a test that cares about neither wants.
 */
export function consumerDelivery(
  sessionID: string,
  options: { readonly streamID?: string; readonly gap?: boolean } = {}
): DeliveryAnswer {
  return {
    mode: "consumer",
    subject: deliverSubject(sessionID),
    stream_id: options.streamID ?? TEST_STREAM_ID,
    gap: options.gap ?? false,
  };
}

/** The reasons a listener refuses a registration for topics it serves the session no message of
 *  (`TOPIC_REFUSALS` in `../src/relay-registration.ts`), and the words it gives each. */
const PROJECT_REFUSAL_ERRORS = {
  topic_not_in_project: "no project",
  github_not_served: "no session at the edge follows a GitHub topic",
} as const;

/**
 * The body of a listener's 403 for a registration that names topics it serves the session no
 * message of: `reason`, and each topic it refused as the registration carried it
 * (`EnvoyApiError.refused`), which the client drops (`registerWithRelay`).
 */
export function projectRefusal(
  refused: readonly string[],
  reason: keyof typeof PROJECT_REFUSAL_ERRORS = "topic_not_in_project"
): { readonly error: string; readonly reason: string; readonly refused: readonly string[] } {
  return { error: PROJECT_REFUSAL_ERRORS[reason], reason, refused };
}

/**
 * A refusal by which a listener puts a registration off (`DEFERRED_REGISTRATIONS`): its status,
 * the word its body names it by, its message, and the seconds its Retry-After names. The word is
 * the body's `reason` where the listener writes the refusal as `listenerwire.EdgeRefusal`, and its
 * `code` where it writes it as `listenerwire.APIError`.
 */
export type DeferredRegistration = {
  readonly status: number;
  readonly error: string;
  readonly retryAfter: number;
} & (
  | { readonly reason: string; readonly code?: undefined }
  | { readonly code: string; readonly reason?: undefined }
);

/** The refusals by which a listener puts a registration off, each with the seconds its Retry-After
 *  names (`edgeGate` in `packages/envoy/cmd/listener/edge.go`, `writeEdgeRegistrationInFlight` in
 *  `edge_bound.go`, and `writeAgentTokenUnanswered` in `edge_hop.go`, which the edge's gate and a
 *  shared listener both answer). */
export const DEFERRED_REGISTRATIONS: readonly DeferredRegistration[] = [
  {
    status: 429,
    reason: "agent_token_rate_limited",
    error: "too many requests with this agent token; try again after the wait Retry-After names",
    retryAfter: 2,
  },
  {
    status: 503,
    reason: "agent_tokens_at_bound",
    error:
      "the edge is counting the requests of as many agent tokens as it holds; try again after the wait Retry-After names",
    retryAfter: 7,
  },
  {
    status: 503,
    reason: "first_registration_in_flight",
    error:
      "this session's first registration with this agent token has not been answered yet; register again once it has",
    retryAfter: 1,
  },
  {
    status: 503,
    code: "agent_token_unanswered",
    error: "Dispatch gave no answer about the agent token; try again shortly",
    retryAfter: 5,
  },
];

/** The word `deferral`'s body names it by: its reason, or its code. */
export function deferralName(deferral: DeferredRegistration): string {
  return deferral.reason === undefined ? deferral.code : deferral.reason;
}

/** The body of the listener's answer to `deferral`. */
export function deferralBody(
  deferral: DeferredRegistration
):
  | { readonly error: string; readonly reason: string }
  | { readonly error: string; readonly code: string } {
  return deferral.reason === undefined
    ? { error: deferral.error, code: deferral.code }
    : { error: deferral.error, reason: deferral.reason };
}

/** The message of the `EnvoyApiError` the client throws for `deferral`: the listener's own, with
 *  its reason where the body names one. A code is not part of it. */
export function deferralMessage(deferral: DeferredRegistration): string {
  return deferral.reason === undefined
    ? deferral.error
    : `${deferral.error} (reason: ${deferral.reason})`;
}

/** The listener's message in its 429 `edge_sessions_at_bound`, which leaves a session no consumer
 *  (`writeEdgeSessionsAtBound` in `packages/envoy/cmd/listener/edge_bound.go`). */
export const EDGE_SESSIONS_AT_BOUND_ERROR =
  "this agent token's person holds 16 live sessions at the edge, the most one person holds; end one, or wait for one to stop registering, and register again";
