import { envoyNoticeText } from "./delivery-ledger";
import { UNREACHED_RETRY_MAX_MS } from "./envoy-settings";
import { messageFor } from "./errors";
import { EnvoyApiError, EnvoyUnreachedError, isBusUnanswered } from "./transport";

export type InboundOutageKind =
  | "unrecorded"
  | "github_withheld"
  | "refused"
  | "unreached"
  | "no_relay";

export interface InboundOutage {
  readonly kind: InboundOutageKind;
  readonly why: string;
}

const REPOSITORIES_UNKNOWN = "repositories_unknown";

export function refusalKind(error: unknown): InboundOutageKind {
  if (isBusUnanswered(error)) return "unrecorded";
  if (error instanceof EnvoyApiError && error.reason === REPOSITORIES_UNKNOWN) {
    return "github_withheld";
  }
  if (error instanceof EnvoyUnreachedError) return "unreached";
  return "refused";
}

const OUTAGE_DEPTH: Record<InboundOutageKind, number> = {
  unrecorded: 0,
  github_withheld: 1,
  refused: 2,
  unreached: 2,
  no_relay: 2,
};

export const UNREACHED_RETRY_TEXT = `the session registers again within ${UNREACHED_RETRY_MAX_MS / 1000} s until a registration is accepted`;

const NO_CONSUMER_NOTICE = {
  notice: "Envoy inbound unavailable",
  detail:
    "The listener gave this session no durable consumer, which is the only path an Envoy message reaches it by, so it receives none. Everything else works, and the session registers again at every heartbeat; what the stream stored meanwhile arrives once a registration is accepted.",
} as const;

const UNAVAILABLE_NOTICES: Record<
  InboundOutageKind,
  { readonly notice: string; readonly detail: string }
> = {
  unrecorded: {
    notice: "Envoy inbound unavailable",
    detail:
      "This session's registration is not recorded for certain: the listener's message bus did not answer in time, so the listener may or may not have recorded it. Envoy messages may still reach the session, but nothing confirms it until a registration is accepted. Everything else works, and the session registers again at every heartbeat.",
  },
  github_withheld: {
    notice: "Envoy GitHub topics withheld",
    detail:
      "The listener could not read the repositories of this session's projects. Some GitHub messages may be missing. Check GitHub for updates to the repositories you follow. It refused this registration. If the listener already held a registration of this session, it kept that registration and the session's consumer, so the session receives the messages of every other topic the listener follows for it; a topic the session began to follow after its last accepted registration is followed only once a registration is accepted. If the listener held no registration of this session, the session receives nothing until a registration is accepted. The session registers again at every heartbeat.",
  },
  refused: NO_CONSUMER_NOTICE,
  unreached: NO_CONSUMER_NOTICE,
  no_relay: NO_CONSUMER_NOTICE,
};

const RECEIVES_AGAIN_NOTICE = {
  notice: "Envoy inbound restored",
  detail:
    "The listener accepted a registration of this session, so the session receives Envoy messages again. What the stream stored while it received nothing arrives now.",
} as const;

const RESTORED_NOTICES: Record<
  InboundOutageKind,
  { readonly notice: string; readonly detail: string }
> = {
  unrecorded: {
    notice: "Envoy inbound restored",
    detail:
      "The listener recorded a registration of this session. A message the stream stored that has not reached the session arrives now.",
  },
  github_withheld: {
    notice: "Envoy GitHub topics followed again",
    detail:
      "The listener accepted a registration of this session, so it follows this session's GitHub topics again, and their messages reach the session again. A GitHub message the listener withheld meanwhile may be missing.",
  },
  refused: RECEIVES_AGAIN_NOTICE,
  unreached: RECEIVES_AGAIN_NOTICE,
  no_relay: RECEIVES_AGAIN_NOTICE,
};

const unreachedDetail = (retrying: string) =>
  `The listener gave this session no durable consumer, which is the only path an Envoy message reaches it by, so it receives none. Everything else works; ${retrying}; what the stream stored meanwhile arrives once a registration is accepted.`;

export function inboundUnavailableNoticeText(
  { kind, why }: InboundOutage,
  retrying = UNREACHED_RETRY_TEXT
): string {
  const { notice, detail } = UNAVAILABLE_NOTICES[kind];
  return envoyNoticeText({
    notice,
    error: why,
    detail: kind === "unreached" ? unreachedDetail(retrying) : detail,
  });
}

export function inboundRestoredNoticeText(kind: InboundOutageKind): string {
  const { notice, detail } = RESTORED_NOTICES[kind];
  return envoyNoticeText({ notice, detail });
}

export const INBOUND_FIRST_OPEN_BOUND_MS = 120_000;

export interface InboundOutageTelling {
  readonly rearm: () => void;
}

export interface InboundUnavailable {
  noRelay(error: unknown, relayMissing?: string): void;
  refused(error: unknown): void;
  accepted(): void;
  sessionChanged(): void;
}

export interface InboundUnavailableOptions {
  readonly now?: () => number;
  readonly firstOpenBoundMs?: number;
  readonly restored?: (told: InboundOutage) => void;
  readonly held?: (relayMissing: string | undefined) => void;
  readonly stopping?: () => boolean;
}

export function inboundUnavailable(
  tell: (outage: InboundOutage, telling: InboundOutageTelling) => void,
  {
    now = () => Date.now(),
    firstOpenBoundMs = INBOUND_FIRST_OPEN_BOUND_MS,
    restored,
    held,
    stopping = () => false,
  }: InboundUnavailableOptions = {}
): InboundUnavailable {
  let current: InboundOutage | undefined;
  let retryDisplay = false;
  let everAccepted = false;
  let heldSince: number | undefined;
  let unansweredSince: number | undefined;
  const say = (kind: InboundOutageKind, error: unknown) => {
    if (stopping()) return;
    if (current && OUTAGE_DEPTH[kind] <= OUTAGE_DEPTH[current.kind]) {
      if (!retryDisplay || current.kind !== kind) return;
    }
    const outage = { kind, why: messageFor(error) };
    current = outage;
    retryDisplay = false;
    tell(outage, {
      rearm: () => {
        if (current === outage) retryDisplay = true;
      },
    });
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
      const last = current;
      if (last === undefined || stopping()) return;
      current = undefined;
      restored?.(last);
    },
    sessionChanged() {
      current = undefined;
      unansweredSince = undefined;
    },
  };
}

export function inboundUnavailableWithTopics(
  tell: (outage: InboundOutage, telling: InboundOutageTelling) => void,
  options: InboundUnavailableOptions = {}
): InboundUnavailable {
  const inbound = inboundUnavailable(tell, options);
  const github = inboundUnavailable(tell, options);
  return {
    noRelay: inbound.noRelay,
    refused(error) {
      const tracker = refusalKind(error) === "github_withheld" ? github : inbound;
      tracker.refused(error);
    },
    accepted() {
      inbound.accepted();
      github.accepted();
    },
    sessionChanged() {
      inbound.sessionChanged();
      github.sessionChanged();
    },
  };
}
