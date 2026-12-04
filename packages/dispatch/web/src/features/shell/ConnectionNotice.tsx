import { type ReactNode, useLayoutEffect, useState } from "react";

import {
  formatLocalHourMinute,
  isBrowserOnline,
  subscribeBrowserOnline,
  useBrowserOnline,
} from "../../api/browser-online";
import { ApiError } from "../../api/client";
import { useLiveSocketPill } from "../../api/live-socket";
import {
  badgeBlocking,
  borderDefault,
  calloutDangerBg,
  calloutDangerBorder,
  calloutWarningBorder,
  card,
  statusConnecting,
} from "../../theme/shell-classes";
import { refusedByDispatch, SEND_DEADLINE_MS } from "../writes/keyed-write";
import { useWrites, type WriteOutcome } from "../writes/write-store";
import {
  backOnlineNoticeText,
  offlineNoticeText,
  RECONNECTING_TEXT,
  RELOAD_TEXT,
  STUCK_LIVE_TEXT,
} from "./shell-words";

export const BACK_ONLINE_DISMISS_MS = 60_000;

type Outcome = "sent" | "notSaved" | "notConfirmed";

/** Records outcomes directly from the store so an offline transition and a write ending in the
 * same React render cannot hide the write. Another outage before the summary keeps the same set
 * of writes and starts the wait anew on reconnect. */
function useBackOnlineSummary(): string | null {
  const writes = useWrites();
  const [summary, setSummary] = useState<string | null>(null);
  useLayoutEffect(() => {
    let online = true;
    let tracked: Map<number, Outcome | null> | null = null;
    let lastId = 0;
    let waiting = 0;
    let timer: number | undefined;

    function clearSummary(): void {
      window.clearTimeout(timer);
      setSummary(null);
      stopDismissal();
    }

    function stopDismissal(): void {
      window.removeEventListener("keydown", clearSummary, true);
      window.removeEventListener("pointerdown", clearSummary, true);
    }

    function publish(): void {
      if (tracked === null) return;
      window.clearTimeout(timer);
      let sent = 0;
      let notSaved = 0;
      let notConfirmed = 0;
      for (const outcome of tracked.values()) {
        if (outcome === "sent") sent++;
        else if (outcome === "notSaved") notSaved++;
        else notConfirmed++;
      }
      tracked = null;
      waiting = 0;
      if (sent + notSaved + notConfirmed === 0) return;
      setSummary(backOnlineNoticeText(sent, notSaved, notConfirmed));
      window.addEventListener("keydown", clearSummary, true);
      window.addEventListener("pointerdown", clearSummary, true);
      timer = window.setTimeout(clearSummary, BACK_ONLINE_DISMISS_MS);
    }

    function record(outcome: WriteOutcome): void {
      const { id } = outcome.write;
      const before = tracked?.get(id);
      if (tracked === null || before === undefined) return;
      // A Retry can settle the same write ID again.
      if (before !== null && outcome.kind !== "discarded") return;
      if (outcome.kind === "discarded") tracked.delete(id);
      else if (outcome.kind === "landed") tracked.set(id, "sent");
      else {
        const { refusal } = outcome;
        const definitive =
          refusal instanceof ApiError &&
          refusal.status >= 400 &&
          refusal.status < 500 &&
          refusedByDispatch(refusal);
        tracked.set(id, definitive ? "notSaved" : "notConfirmed");
      }
      if (before === null) waiting--;
      if (online && waiting === 0) publish();
    }

    function trackWrites(seed: boolean): void {
      if (online || tracked === null) return;
      const rows = writes.rows();
      const newest = rows.at(-1)?.id ?? 0;
      if (!seed && newest <= lastId) return;
      for (const row of rows) {
        if (!seed && row.id <= lastId) continue;
        if (
          !tracked.has(row.id) &&
          (row.status === "queued" || row.status === "sending" || row.status === "late")
        ) {
          tracked.set(row.id, null);
          waiting++;
        }
      }
      lastId = Math.max(lastId, newest);
    }

    function connectionChanged(): void {
      const nowOnline = isBrowserOnline();
      if (online === nowOnline) return;
      online = nowOnline;
      if (online) {
        if (waiting === 0) publish();
        else timer = window.setTimeout(publish, SEND_DEADLINE_MS);
        return;
      }
      clearSummary();
      tracked ??= new Map();
      trackWrites(true);
    }

    const unsubscribe = subscribeBrowserOnline(connectionChanged);
    const stopTracking = writes.subscribe(() => trackWrites(false));
    const stopRecording = writes.onOutcome(record);
    connectionChanged();
    return () => {
      unsubscribe();
      stopTracking();
      stopRecording();
      stopDismissal();
      window.clearTimeout(timer);
    };
  }, [writes]);
  return summary;
}

/** The status corner keeps this region mounted even when no notice takes up space. */
export function ConnectionNotice(): ReactNode {
  const browser = useBrowserOnline();
  const pill = useLiveSocketPill();
  const summary = useBackOnlineSummary();
  let message: string | null = null;
  let tone = "";
  let stuck = false;
  if (!browser.online) {
    message = offlineNoticeText(formatLocalHourMinute(browser.offlineSince));
    tone = `rounded-xl ${calloutWarningBorder} ${statusConnecting.bg} ${statusConnecting.text}`;
  } else if (summary !== null) {
    message = summary;
    tone = `rounded-xl ${borderDefault} ${card}`;
  } else if (pill === "stuck") {
    stuck = true;
    message = STUCK_LIVE_TEXT;
    tone = `flex items-center gap-2 rounded-full ${calloutDangerBorder} ${calloutDangerBg} ${badgeBlocking.text}`;
  } else if (pill === "reconnecting") {
    message = RECONNECTING_TEXT;
    tone = `rounded-full ${calloutWarningBorder} ${statusConnecting.bg} ${statusConnecting.text}`;
  }
  return (
    <p
      aria-live="polite"
      className={
        message === null
          ? "sr-only"
          : `max-w-full border px-3 py-1 text-xs font-medium shadow-lg ${tone}`
      }
      data-sr="sr-shell-connection"
      data-testid="connection-pill"
      role="status"
    >
      {message}
      {stuck ? (
        <button className="underline" onClick={() => window.location.reload()} type="button">
          {RELOAD_TEXT}
        </button>
      ) : null}
    </p>
  );
}
