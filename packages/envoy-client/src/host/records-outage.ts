import { envoyNoticeText } from "../delivery-ledger";
import { type NativeClock, wallClock } from "../native/clock";
import type { Unavailable } from "./records";

const TOLD_AFTER_MS = 60_000;

export interface StatusLine {
  readonly of: "listener" | "places" | "records";
  readonly session: string;
  readonly outage: number;
  readonly isOver: boolean;
}

export interface RecordsOutageOptions {
  readonly show: (text: string, isOver: boolean, outage: number) => void;
  readonly stopping: () => boolean;
  readonly removalLoses?: string;
  readonly now?: () => number;
  readonly clock?: NativeClock;
  readonly owner?: string;
}

export interface RecordsOutage {
  waits(handled: Promise<unknown>): void;
  refused(answer: Unavailable, place: string, askedAt?: number): void;
  openRefused(answer: Unavailable, place: string, askedAt?: number): void;
  answered(): void;
  sessionChanged(): void;
  close(): void;
}

const RESTORED = envoyNoticeText({
  notice: "Envoy inbound restored",
  detail:
    "Envoy can use this session's message records again, and each message that waited arrives now.",
});

const LOST =
  " The record is gone while the session runs. A restart of the session makes it again from the conversation.";

const DAMAGED =
  " The file is damaged. Repair it, or remove it and restart the session, which makes it again from the conversation. A removal loses what the conversation does not hold: each answer that Dispatch did not get yet, and the note of each handled message that left no line there, so a copy of it shows again.";

function adviceFor({ lost, damaged }: Unavailable, removalLoses: string | undefined): string {
  if (lost === true) return LOST;
  if (damaged !== true) return "";
  return removalLoses === undefined ? DAMAGED : `${DAMAGED} It also loses ${removalLoses}.`;
}

function outageText({ reason }: Unavailable, place: string, advice: string): string {
  return envoyNoticeText({
    notice: "Envoy inbound unavailable",
    error: reason,
    detail: `Envoy cannot use this session's message records (${place}). Messages wait until it can, and none is lost. Everything else works.${advice}`,
  });
}

export function recordsOutage({
  show,
  stopping,
  removalLoses,
  clock = wallClock,
  now = () => clock.now(),
  owner = "outage",
}: RecordsOutageOptions): RecordsOutage {
  const waiting = new Set<{ readonly since: number }>();
  let began: number | undefined;
  let endedAt = Number.NEGATIVE_INFINITY;
  let told: string | undefined;
  let outage: number | undefined;
  let closed = false;
  let opening = false;
  let last: { readonly answer: Unavailable; readonly place: string } | undefined;
  let cancelTimer: (() => void) | undefined;
  const cancel = (): void => {
    cancelTimer?.();
    cancelTimer = undefined;
  };
  const check = (): void => {
    cancel();
    const [oldest] = waiting;
    const heldSince = opening ? Number.NEGATIVE_INFINITY : oldest?.since;
    if (
      closed ||
      began === undefined ||
      last === undefined ||
      heldSince === undefined ||
      stopping()
    )
      return;
    const advice = adviceFor(last.answer, removalLoses);
    if (told !== undefined && (advice === "" || advice === told)) return;
    const remaining = TOLD_AFTER_MS + 1 - (now() - Math.max(began, heldSince));
    if (remaining > 0) {
      cancelTimer = clock.setTimer(remaining, check, {
        keepsAlive: false,
        name: "records outage",
        owner,
      });
      return;
    }
    told = advice;
    outage ??= began;
    show(outageText(last.answer, last.place, advice), false, outage);
  };
  const note = (answer: Unavailable, place: string, askedAt = now()): void => {
    const since = Math.max(askedAt, endedAt);
    began = Math.min(began ?? since, since);
    last = { answer, place };
    check();
  };
  return {
    waits(handled) {
      closed = false;
      const message = { since: now() };
      waiting.add(message);
      check();
      const end = (): void => {
        waiting.delete(message);
        check();
      };
      handled.then(end, end);
    },
    refused: note,
    openRefused(answer, place, askedAt) {
      closed = false;
      opening = true;
      note(answer, place, askedAt);
    },
    answered() {
      closed = false;
      cancel();
      endedAt = now();
      began = undefined;
      last = undefined;
      opening = false;
      const over = outage;
      if (over === undefined || stopping()) return;
      told = undefined;
      outage = undefined;
      show(RESTORED, true, over);
    },
    sessionChanged() {
      told = undefined;
    },
    close() {
      waiting.clear();
      if (opening && !stopping()) return;
      closed = true;
      cancel();
    },
  };
}
