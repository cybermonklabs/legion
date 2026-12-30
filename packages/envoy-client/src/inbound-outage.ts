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
      "The listener could not read the repositories of this session's projects. So it follows none of this session's GitHub topics now, and it withholds their messages. It refused this registration. If the listener already held a registration of this session, it kept that registration and the session's consumer, so the session receives the messages of every other topic the listener follows for it; a topic the session began to follow after its last accepted registration is followed only once a registration is accepted. If the listener held no registration of this session, the session receives nothing until a registration is accepted. The session registers again at every heartbeat.",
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

type OutageFamily = "inbound" | "github";

const OUTAGE_FAMILY: Record<InboundOutageKind, OutageFamily> = {
  unrecorded: "inbound",
  github_withheld: "github",
  refused: "inbound",
  unreached: "inbound",
  no_relay: "inbound",
};

const COUNTED: Record<OutageFamily, string> = {
  inbound: "Inbound was unavailable",
  github: "The listener withheld this session's GitHub topics",
};

export function inboundUnavailableNoticeText(
  { kind, why }: InboundOutage,
  retrying = UNREACHED_RETRY_TEXT,
  telling?: InboundOutageTelling
): string {
  const { notice, detail } = UNAVAILABLE_NOTICES[kind];
  const kindDetail = kind === "unreached" ? unreachedDetail(retrying) : detail;
  return envoyNoticeText({
    notice,
    error: why,
    detail:
      telling === undefined || telling.count < 2
        ? kindDetail
        : `${kindDetail} ${COUNTED[OUTAGE_FAMILY[kind]]} ${telling.count} times since ${new Date(telling.since).toISOString().slice(0, 16)}Z; each one is logged, and a later card comes only where none came in the hour before or the outage worsened.`,
  });
}

export function inboundRestoredNoticeText(kind: InboundOutageKind): string {
  const { notice, detail } = RESTORED_NOTICES[kind];
  return envoyNoticeText({ notice, detail });
}

export const INBOUND_FIRST_OPEN_BOUND_MS = 120_000;

export const INBOUND_CARD_AGAIN_MS = 60 * 60_000;

export interface InboundOutageTelling {
  readonly count: number;
  readonly since: number;
  readonly writes: boolean;
  /** Call when a display attempt that `writes` counted failed; the tracker
   *  clears the written flag so the next same-depth refusal triggers `tell`
   *  again.  Safe to call after recovery or from a stale episode. */
  readonly rearm: () => void;
}

export interface InboundUnavailable {
  noRelay(error: unknown, relayMissing?: string): void;
  refused(error: unknown): void;
  accepted(): void;
  newSession(): void;
}

export interface InboundUnavailableOptions {
  readonly now?: () => number;
  readonly firstOpenBoundMs?: number;
  readonly restored?: (told: InboundOutage, telling: InboundOutageTelling) => void;
  readonly held?: (relayMissing: string | undefined) => void;
  readonly stopping?: () => boolean;
}

interface FamilyTellings {
  count: number;
  since: number;
  written: number | undefined;
}

interface CurrentOutage {
  told: InboundOutage;
  written: boolean;
  counted: Set<OutageFamily>;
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
  let current: CurrentOutage | undefined;
  let everAccepted = false;
  let heldSince: number | undefined;
  let unansweredSince: number | undefined;
  const fresh = (): FamilyTellings => ({
    count: 0,
    since: 0,
    written: undefined,
  });
  const families: Record<OutageFamily, FamilyTellings> = {
    inbound: fresh(),
    github: fresh(),
  };
  const telling = (outage: CurrentOutage, writes: boolean): InboundOutageTelling => {
    const told = outage.told;
    const family = OUTAGE_FAMILY[told.kind];
    const { count, since } = families[family];
    return {
      count,
      since,
      writes,
      rearm: () => {
        if (current === outage && outage.told === told) {
          outage.written = false;
          families[family].written = undefined;
        }
      },
    };
  };
  const due = (kind: InboundOutageKind, at: number): boolean => {
    const { written } = families[OUTAGE_FAMILY[kind]];
    return written === undefined || at - written >= INBOUND_CARD_AGAIN_MS;
  };
  const write = (outage: CurrentOutage, writes: boolean, at: number) => {
    if (writes) {
      families[OUTAGE_FAMILY[outage.told.kind]].written = at;
      outage.written = true;
    }
    tell(outage.told, telling(outage, writes));
  };
  const say = (kind: InboundOutageKind, error: unknown) => {
    if (stopping()) return;
    const at = now();
    if (current !== undefined && OUTAGE_DEPTH[kind] <= OUTAGE_DEPTH[current.told.kind]) {
      if (!current.written && due(current.told.kind, at)) write(current, true, at);
      return;
    }
    const writtenBefore = current?.written === true;
    const told = { kind, why: messageFor(error) };
    current ??= { told, written: false, counted: new Set() };
    current.told = told;
    const family = OUTAGE_FAMILY[kind];
    if (!current.counted.has(family)) {
      current.counted.add(family);
      families[family].count += 1;
      if (families[family].count === 1) families[family].since = at;
    }
    write(current, writtenBefore || due(kind, at), at);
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
      restored?.(last.told, telling(last, last.written));
    },
    newSession() {
      families.inbound = fresh();
      families.github = fresh();
      if (current === undefined) return;
      const family = OUTAGE_FAMILY[current.told.kind];
      current = {
        told: current.told,
        written: false,
        counted: new Set([family]),
      };
      families[family] = { count: 1, since: now(), written: undefined };
    },
  };
}

export function inboundUnavailableWithTopics(
  tell: (outage: InboundOutage, telling: InboundOutageTelling) => void,
  options: InboundUnavailableOptions = {}
): InboundUnavailable {
  let withheld: InboundOutage | undefined;
  let ended: { outage: InboundOutage; telling: InboundOutageTelling }[] = [];
  const tracker = inboundUnavailable(tell, {
    ...options,
    restored: (outage, telling) => {
      ended.push({ outage, telling });
    },
  });
  return {
    noRelay: tracker.noRelay,
    newSession() {
      withheld = undefined;
      ended = [];
      tracker.newSession();
    },
    refused(error) {
      if (refusalKind(error) === "github_withheld") {
        withheld = { kind: "github_withheld", why: messageFor(error) };
      }
      tracker.refused(error);
    },
    accepted() {
      ended = [];
      tracker.accepted();
      const github = withheld;
      withheld = undefined;
      const lastTelling = ended.at(-1)?.telling;
      if (
        github !== undefined &&
        ended.length > 0 &&
        !ended.some(({ outage }) => outage.kind === github.kind)
      ) {
        ended.push({ outage: github, telling: lastTelling! });
      }
      for (const { outage, telling } of ended) options.restored?.(outage, telling);
    },
  };
}
