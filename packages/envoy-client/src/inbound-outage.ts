import { envoyNoticeText } from "./delivery-ledger";
import { messageFor } from "./errors";
import { EnvoyApiError, isBusUnanswered } from "./transport";

/**
 * The kind of failure an outage report (`inboundUnavailable`) tells a session of, sorted once,
 * where the failure is first seen: `refused` reads it from the typed error, and `noRelay` is its
 * own kind. Each host looks up the words of its own texts by it (a `Record` of every kind), and so
 * do `inboundUnavailableNoticeText` and `inboundRestoredNoticeText` for the session's notices, so
 * no host reads a message or a reason to tell the kinds apart.
 *
 * - `unrecorded`: the listener answered the registration with the bus-outage 503
 *   (`isBusUnanswered`). Its message bus did not answer in time, so the listener may or may not
 *   have recorded the registration. The client cannot tell which of the registration's calls
 *   failed. A retry that got no answer after that 503 may have landed (`busUnansweredStands`),
 *   and the session's consumer may well exist and deliver. So the session is told that its
 *   registration is not recorded for certain, and not that it has no consumer. The accepted
 *   registration after it is told as one the listener recorded, and not as a session that
 *   receives again. An accepted registration is answered only once the listener wrote its
 *   record, so that is true, except on a listener whose known-session store is not open, which
 *   records nothing and answers 200 all the same (the listener's `knownRecordWriteTimeout`).
 * - `deferred`: the listener put the registration off and changed nothing of the session
 *   (`DEFERRALS`, read from the typed error's status and its reason or code): an edge listener's
 *   429 `agent_token_rate_limited` (the session's agent token spent its bucket of requests) or 503
 *   `agent_tokens_at_bound` (the edge counts the requests of as many tokens as it holds), a shared
 *   listener's 503 `first_registration_in_flight` (the session's first registration with the same
 *   token is not answered yet), or the 503 `agent_token_unanswered` of either (Dispatch gave no
 *   answer about the session's agent token), each with `Retry-After`. A session that already has
 *   a consumer keeps it, and it goes on delivering what the last accepted registration follows; a
 *   session that has none yet gets one with its first accepted registration. So the session is
 *   told that its registration was put off, and never that it has no consumer. It is told at once,
 *   as a refusal is, with the wait the listener's `Retry-After` names (`InboundOutage.why`), and
 *   the session registers again at its heartbeat, as after any failed registration, which waits
 *   out no `Retry-After`. The accepted registration after it is told as one that gives the
 *   session a consumer of every topic it follows, and not as a session that receives again.
 * - `refused`: the listener refused the registration by any other reason `ErrorWireSchema.reason`
 *   lists (`transport.ts`), or the registration failed. The listener gave the session no consumer,
 *   which is the only path an Envoy message reaches it by, so it receives nothing until a
 *   registration is accepted.
 * - `no_relay`: no registration was sent, because the session holds no relay subject
 *   (`InboundUnavailable.noRelay`): its relay never opened, or one that was open was lost. It
 *   receives nothing until a registration is accepted, as after `refused`.
 *
 * The kinds say how little reaches the session (`OUTAGE_DEPTH`): everything may still reach it
 * after `unrecorded`; after `deferred`, what the last accepted registration follows reaches a
 * session that has a consumer, a topic followed since then reaches it only once a registration is
 * accepted, and nothing reaches a session that has no consumer yet; and nothing reaches it after
 * `refused` or `no_relay`. An outage is told once, and a later failure is told once more only
 * where it lets less reach the session than the told one. So a deferral after a told `unrecorded`
 * is told, a refusal or a lost relay subject after a told deferral is told, and a deferral after a
 * told refusal or lost relay subject is not, since it changed nothing of a session that already
 * receives nothing.
 */
export type InboundOutageKind = "unrecorded" | "deferred" | "refused" | "no_relay";

/**
 * One failure an outage report told a session of (`inboundUnavailable`): its kind, and `why`, the
 * error's message (`messageFor`). For a refusal, `why` is the listener's own message, which
 * carries its machine-readable reason. For a registration put off (`deferred`), it names the wait
 * the listener gave too, where it gave one (`EnvoyApiError.retryAfterSeconds`): the listener's
 * message does not say it.
 */
export interface InboundOutage {
  readonly kind: InboundOutageKind;
  readonly why: string;
}

/**
 * The refusals by which a listener puts a registration off and changes nothing of the session
 * (`deferred`), each by its status and the word its body names it by (`EnvoyApiError`). By its
 * reason (`ErrorWireSchema.reason`): an edge listener's 429 `agent_token_rate_limited` and 503
 * `agent_tokens_at_bound` (`listenerwire.EdgeReasonAgentTokenRateLimited` and
 * `EdgeReasonAgentTokensAtBound`), which its gate answers before it asks Dispatch about the token
 * or forwards the request, and a shared listener's 503 `first_registration_in_flight`
 * (`listenerwire.EdgeReasonFirstRegistrationInFlight`), which it answers before it changes
 * anything of the session. By its code (`EnvoyApiError.code`): the 503 `agent_token_unanswered`
 * (`listenerwire.CodeAgentTokenUnanswered`), which an edge listener's gate and a shared listener
 * each answer when Dispatch gives no answer about the request's agent token, before the one
 * forwards the request or the other admits it.
 */
const DEFERRALS: readonly ({ readonly status: number } & (
  | { readonly reason: string }
  | { readonly code: string }
))[] = [
  { status: 429, reason: "agent_token_rate_limited" },
  { status: 503, reason: "agent_tokens_at_bound" },
  { status: 503, reason: "first_registration_in_flight" },
  { status: 503, code: "agent_token_unanswered" },
];

/** The kind of a registration the listener refused or that failed (`InboundOutageKind`). */
function refusalKind(error: unknown): InboundOutageKind {
  if (isBusUnanswered(error)) return "unrecorded";
  if (
    error instanceof EnvoyApiError &&
    DEFERRALS.some(
      (deferral) =>
        error.details.status === deferral.status &&
        ("reason" in deferral ? error.reason === deferral.reason : error.code === deferral.code)
    )
  ) {
    return "deferred";
  }
  return "refused";
}

/**
 * `InboundOutage.why` of `error`, told as an outage of `kind`: the error's message, and for a
 * registration put off, the wait the listener gave, where it gave one.
 */
function outageWhy(kind: InboundOutageKind, error: unknown): string {
  const message = messageFor(error);
  if (kind !== "deferred" || !(error instanceof EnvoyApiError)) return message;
  const wait = error.retryAfterSeconds;
  return wait === undefined ? message : `${message} (the listener names a wait of ${wait} s)`;
}

/** How much each kind of outage keeps from the session (`InboundOutageKind`): more at 2 than 0. */
const OUTAGE_DEPTH: Record<InboundOutageKind, number> = {
  unrecorded: 0,
  deferred: 1,
  refused: 2,
  no_relay: 2,
};

/** The words of a session that has no consumer: a refusal's, and a missing relay subject's. */
const NO_CONSUMER_NOTICE = {
  notice: "Envoy inbound unavailable",
  detail:
    "The listener gave this session no durable consumer, which is the only path an Envoy message reaches it by, so it receives none. Everything else works, and the session registers again at every heartbeat; what the stream stored meanwhile arrives once a registration is accepted.",
} as const;

/** The `notice:` and `detail:` of what a session is told of each kind of outage. */
const UNAVAILABLE_NOTICES: Record<
  InboundOutageKind,
  { readonly notice: string; readonly detail: string }
> = {
  unrecorded: {
    notice: "Envoy inbound unavailable",
    detail:
      "This session's registration is not recorded for certain: the listener's message bus did not answer in time, so the listener may or may not have recorded it. Envoy messages may still reach the session, but nothing confirms it until a registration is accepted. Everything else works, and the session registers again at every heartbeat.",
  },
  deferred: {
    notice: "Envoy registration deferred",
    detail:
      "The listener put this session's registration off and changed nothing of the session. A durable consumer the session already has keeps delivering what its last accepted registration follows, and a topic the session followed since then is followed once a registration is accepted. A session that has no consumer yet gets one with its first accepted registration. Everything else works, and the session registers again at every heartbeat.",
  },
  refused: NO_CONSUMER_NOTICE,
  no_relay: NO_CONSUMER_NOTICE,
};

/** The words of a session that receives again after it received nothing. */
const RECEIVES_AGAIN_NOTICE = {
  notice: "Envoy inbound restored",
  detail:
    "The listener accepted a registration of this session, so the session receives Envoy messages again. What the stream stored while it received nothing arrives now.",
} as const;

/** The `notice:` and `detail:` of what a session is told once an outage of each kind ends. */
const RESTORED_NOTICES: Record<
  InboundOutageKind,
  { readonly notice: string; readonly detail: string }
> = {
  unrecorded: {
    notice: "Envoy inbound restored",
    detail:
      "The listener recorded a registration of this session. A message the stream stored that has not reached the session arrives now.",
  },
  deferred: {
    notice: "Envoy registration accepted",
    detail:
      "The listener accepted a registration of this session after it put one off. The session has a durable consumer now, and it follows every topic the session follows.",
  },
  refused: RECEIVES_AGAIN_NOTICE,
  no_relay: RECEIVES_AGAIN_NOTICE,
};

/**
 * What a session is told of an outage (`inboundUnavailable`'s `tell`), worded once for every host
 * by its kind (`InboundOutageKind`), with `why`, the failure's own message. Each host shows it where
 * it shows a gap notice.
 */
export function inboundUnavailableNoticeText({ kind, why }: InboundOutage): string {
  const { notice, detail } = UNAVAILABLE_NOTICES[kind];
  return envoyNoticeText({ notice, error: why, detail });
}

/**
 * What a session is told when a registration is accepted after an outage it was told of
 * (`inboundUnavailable`'s `restored`), worded once for every host by the kind of that outage
 * (`InboundOutageKind`), and shown where that outage's notice was shown.
 */
export function inboundRestoredNoticeText(kind: InboundOutageKind): string {
  const { notice, detail } = RESTORED_NOTICES[kind];
  return envoyNoticeText({ notice, detail });
}

/**
 * How long a session that has had no accepted registration yet may hold no relay subject before
 * it is told that it receives nothing (`inboundUnavailable`). At a pod's start the first NATS
 * dial can fail, and the relay opens on a later try. That race closes within about a minute
 * (dispatch://INFRA-3589, R24): on 2026-11-16 an Oh My Pi session whose NATS was held closed
 * for its first pass took 67 s from its start to its first accepted registration. The bound
 * starts at the first registration that found no relay subject, not at the start.
 *
 * A pass's dial dials again after a failure, for at most 25 s (`connectNats`, `NATS_DIAL_PLAN`),
 * so a pass whose dials all fail registers up to 25 s after it began. pi-envoy starts the next
 * pass at the first 15 s tick after the last one ended (`NATS_RETRY_INTERVAL_MS`). So a real
 * outage is told within about three minutes of the start, inside the listener's 300 s live
 * window. A session whose NATS connection presents its broker token (`NATS_AUTH=broker`) waits up
 * to 20 s for the token before each dial (`TRADE_DEADLINE_MS`), so each of its passes takes up to
 * 20 s more, and its outage is told within about four minutes of the start, still inside that
 * window.
 */
export const INBOUND_FIRST_OPEN_BOUND_MS = 120_000;

/** One session's outage report (`inboundUnavailable`). */
export interface InboundUnavailable {
  /**
   * No registration was sent, because the session holds no relay subject (`no_relay`). Before
   * the session's first accepted registration this is the start race, held until the bound
   * passes; after it, a relay that was open was lost, which tells the session at once. Either
   * way it is told once per outage, and once more after a told outage that let more reach the
   * session (`InboundOutageKind`). The first call of the start race goes to the host's `held` at
   * once, with `relayMissing`, so the host can log it while the session's notice waits.
   * `relayMissing` is why the relay subject could not be opened, as the host said it
   * (`RelayRegistration.relayMissing`), undefined when the host named no reason.
   */
  noRelay(error: unknown, relayMissing?: string): void;
  /**
   * A registration was refused or failed: its kind is read from `error` (`InboundOutageKind`),
   * and the session is told at once, through the host's `tell`, unless this outage already told
   * it. A registration the listener put off (`deferred`) is told at once too, as one put off. A
   * registration the listener answered with the bus-outage 503 (`unrecorded`) is held instead, as
   * the start race is: the first such refusal since the last accepted registration starts the
   * bound, and only one at or after its end tells the session. A refusal that lets less reach the
   * session than the told outage is told once more.
   */
  refused(error: unknown): void;
  /**
   * A registration was accepted: an outage the session was told of ends with `restored`, which
   * takes the last outage that was told, and the next outage tells the session again. An outage
   * held and never told ends with nothing said.
   */
  accepted(): void;
}

/** What `inboundUnavailable` takes besides `tell`. */
export interface InboundUnavailableOptions {
  /** The clock the bound is read on; `Date.now` unless a test passes its own. */
  readonly now?: () => number;
  /**
   * How long the start race, and a run of registrations the bus-outage 503 answers, is held
   * (`INBOUND_FIRST_OPEN_BOUND_MS` unless a test passes one).
   */
  readonly firstOpenBoundMs?: number;
  /**
   * Tells the session once that an outage it was told of has ended, because a registration was
   * accepted. `told` is the last outage `tell` took.
   */
  readonly restored?: (told: InboundOutage) => void;
  /**
   * Called once, at once, when the start race's hold begins: the first registration before the
   * session's first accepted one that found no relay subject. `relayMissing` is why the relay
   * subject could not be opened (`noRelay`'s `relayMissing`), undefined when the host
   * named no reason. The session is told nothing yet, so a host logs it here: its log then shows
   * at once that a registration found no relay subject, while the notice waits for the bound.
   * It is not called for a call the bound does not hold, or once `stopping` answers true.
   */
  readonly held?: (relayMissing: string | undefined) => void;
  /**
   * Whether the session has begun to stop; once it answers true, the report tells nothing, neither
   * `tell` nor `restored`, and calls no `held`. A stopping session closes its own relay on
   * purpose, and a registration refused, answered or skipped during the stop says nothing about
   * what the session receives, since its record is deleted next.
   */
  readonly stopping?: () => boolean;
}

/**
 * Tells the session once per outage that it has no accepted registration, and once that a
 * registration was accepted after that. The listener refuses a registration it can give no
 * consumer, and the host registers again at every heartbeat, so a host that told the session each
 * time would tell it every tick for as long as the outage lasts; one that never told it again
 * would leave a second outage silent. `tell` takes the outage, its kind and the failure's own
 * message (`InboundOutage`). Each host words it with `inboundUnavailableNoticeText` and shows that
 * where it shows a gap notice. `restored` takes that same outage, and the host words its kind
 * with `inboundRestoredNoticeText` in the same place.
 *
 * A session whose first relay open is still being tried holds no relay subject for a while at
 * its start, and it receives once the relay opens. So until the session's first accepted
 * registration, an outage with no relay subject is held: the first such call starts the bound,
 * and only a call at or after its end tells the session. That first call goes to `held` at once,
 * so the host's log says that a registration found no relay subject while the notice waits. A
 * registration the listener answered with the bus-outage 503 is held the same way, at any time:
 * it is not recorded for certain, the session's consumer may still deliver, and the next
 * heartbeat's registration is usually accepted, so the first such refusal since the last
 * accepted registration starts the bound and an accepted registration inside it ends the hold
 * with nothing said. A registration the listener put off is told at once, as one that changed
 * nothing of the session, so a consumer it already has goes on delivering. Any other refusal is
 * told at once, as is an outage with no relay subject after the first accepted registration.
 *
 * Each outage is told once, with one exception: a failure that lets less reach the session than
 * the told one is told once more (`InboundOutageKind`), and `restored` takes that later outage. A
 * session that has begun to stop (`stopping`) is told nothing at all.
 */
export function inboundUnavailable(
  tell: (outage: InboundOutage) => void,
  {
    now = () => Date.now(),
    firstOpenBoundMs = INBOUND_FIRST_OPEN_BOUND_MS,
    restored,
    held,
    stopping = () => false,
  }: InboundUnavailableOptions = {}
): InboundUnavailable {
  // The outage this report told the session last, until a registration is accepted.
  let told: InboundOutage | undefined;
  let everAccepted = false;
  let heldSince: number | undefined;
  let unansweredSince: number | undefined;
  // A failure that lets less reach the session than the told one is told once more.
  const say = (kind: InboundOutageKind, error: unknown) => {
    if (stopping()) return;
    if (told !== undefined && OUTAGE_DEPTH[kind] <= OUTAGE_DEPTH[told.kind]) return;
    told = { kind, why: outageWhy(kind, error) };
    tell(told);
  };
  return {
    noRelay(error, relayMissing) {
      if (!everAccepted) {
        const at = now();
        const begins = heldSince === undefined;
        heldSince ??= at;
        if (at < heldSince + firstOpenBoundMs) {
          if (begins && !stopping()) held?.(relayMissing);
          return;
        }
      }
      say("no_relay", error);
    },
    refused(error) {
      const kind = refusalKind(error);
      if (kind === "unrecorded") {
        const at = now();
        unansweredSince ??= at;
        if (at < unansweredSince + firstOpenBoundMs) return;
      }
      say(kind, error);
    },
    accepted() {
      everAccepted = true;
      unansweredSince = undefined;
      const last = told;
      if (last === undefined || stopping()) return;
      told = undefined;
      restored?.(last);
    },
  };
}
