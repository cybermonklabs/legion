import { envoyNoticeText } from "../delivery-ledger";
import type { Unavailable } from "./records";

const TOLD_AFTER_MS = 60_000;

export interface RecordsOutageOptions {
  readonly show: (text: string) => void;
  readonly stopping: () => boolean;
  readonly now?: () => number;
}

export interface RecordsOutage {
  waits(handled: Promise<unknown>): void;
  refused(answer: Unavailable, place: string, askedAt?: number): void;
  openRefused(answer: Unavailable, place: string, askedAt?: number): void;
  answered(): void;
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

function outageText({ reason, lost, damaged }: Unavailable, place: string): string {
  const end = lost === true ? LOST : damaged === true ? DAMAGED : "";
  return envoyNoticeText({
    notice: "Envoy inbound unavailable",
    error: reason,
    detail: `Envoy cannot use this session's message records (${place}). Messages wait until it can, and none is lost. Everything else works.${end}`,
  });
}

export function recordsOutage({
  show,
  stopping,
  now = Date.now,
}: RecordsOutageOptions): RecordsOutage {
  const waiting = new Set<{ readonly since: number }>();
  let began: number | undefined;
  let endedAt = Number.NEGATIVE_INFINITY;
  let isTold = false;
  let closed = false;
  let opening = false;
  let last: { readonly answer: Unavailable; readonly place: string } | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  const cancel = (): void => {
    clearTimeout(timer);
    timer = undefined;
  };
  const check = (): void => {
    cancel();
    const [oldest] = waiting;
    const heldSince = opening ? Number.NEGATIVE_INFINITY : oldest?.since;
    if (
      closed ||
      isTold ||
      began === undefined ||
      last === undefined ||
      heldSince === undefined ||
      stopping()
    )
      return;
    const remaining = TOLD_AFTER_MS + 1 - (now() - Math.max(began, heldSince));
    if (remaining > 0) {
      timer = setTimeout(check, remaining);
      timer.unref?.();
      return;
    }
    isTold = true;
    show(outageText(last.answer, last.place));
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
      if (!isTold || stopping()) return;
      isTold = false;
      show(RESTORED);
    },
    close() {
      waiting.clear();
      if (opening && !stopping()) return;
      closed = true;
      cancel();
    },
  };
}
