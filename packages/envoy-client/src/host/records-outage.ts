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
  refused(answer: Unavailable, place: string): void;
  openRefused(answer: Unavailable, place: string): void;
  answered(): void;
}

const RESTORED = envoyNoticeText({
  notice: "Envoy inbound restored",
  detail:
    "Envoy can use this session's message records again, and each message that waited arrives now.",
});

function outageText({ reason, lost }: Unavailable, place: string): string {
  const end =
    lost === true
      ? " The record is gone while the session runs. A restart of the session makes it again from the conversation."
      : "";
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
  let isTold = false;
  const note = (answer: Unavailable, place: string, heldSince: number | undefined): void => {
    const at = now();
    began ??= at;
    if (isTold || heldSince === undefined || stopping()) return;
    if (at - Math.max(began, heldSince) <= TOLD_AFTER_MS) return;
    isTold = true;
    show(outageText(answer, place));
  };
  return {
    waits(handled) {
      const message = { since: now() };
      waiting.add(message);
      const end = (): void => {
        waiting.delete(message);
      };
      handled.then(end, end);
    },
    refused(answer, place) {
      const [oldest] = waiting;
      note(answer, place, oldest?.since);
    },
    openRefused: (answer, place) => note(answer, place, Number.NEGATIVE_INFINITY),
    answered() {
      began = undefined;
      if (!isTold) return;
      isTold = false;
      if (!stopping()) show(RESTORED);
    },
  };
}
