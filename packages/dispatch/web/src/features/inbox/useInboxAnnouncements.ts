import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useState } from "react";

import { api } from "../../api/client";
import type { EventPages } from "../../api/event-feed";
import type { AskRead, InboxRow } from "../../api/types";
import type { InboxGroup } from "./grouping";
import {
  INBOX_ARRIVAL_WORDS,
  INBOX_HELD_ANSWERED_ELSEWHERE,
  INBOX_HELD_LEFT,
  inboxHeldMovedText,
} from "./inbox-words";
import { type InboxListRow, rowId } from "./list-row";

export const INBOX_ARRIVAL_DEBOUNCE_MS = 1500;
export const INBOX_ARRIVAL_MAX_WAIT_MS = 5000;

interface InboxAnnouncementRead {
  /** Logical bands, before the viewport hold draws a row in its old place. */
  bands: readonly InboxGroup[];
  drawnIds: ReadonlySet<string>;
  filterSignature: string;
  inInbox: (id: string) => boolean;
  listed: ReadonlyMap<string, InboxListRow>;
}

interface InboxAnnouncementOptions extends InboxAnnouncementRead {
  /** Read during render, before a commit can unmount the focused row. */
  focusedId: () => string | undefined;
  leftByReader: (id: string) => boolean;
  openedId: string | undefined;
  rowsReady: boolean;
}

interface Announcement {
  /** Replace the text node even when two successive announcements use the same words. */
  revision: number;
  text: string;
}

type HeldChange = { movedTo: string } | { left: InboxListRow };

function heldChange(
  previous: InboxAnnouncementRead,
  read: InboxAnnouncementRead,
  id: string
): HeldChange | undefined {
  const row = previous.listed.get(id);
  if (row === undefined) return undefined;
  if (!read.inInbox(id)) return { left: row };
  if (!read.listed.has(id)) return undefined;
  const from = previous.bands.find((band) => band.rows.includes(row));
  const to = read.bands.find((band) => band.rows.some((row) => rowId(row) === id));
  if (from !== undefined && to?.label !== undefined && from.key !== to.key) {
    return { movedTo: to.label };
  }
}

/** Look above the subject in logical list order, but count only arrivals the list shows. */
function arrivalsAbove(
  previous: InboxAnnouncementRead,
  read: InboxAnnouncementRead,
  subject: string
): readonly InboxListRow[] {
  if (!previous.listed.has(subject) || !read.listed.has(subject)) return [];
  const arrivals: InboxListRow[] = [];
  for (const band of read.bands) {
    for (const row of band.rows) {
      const id = rowId(row);
      if (id === subject) return arrivals;
      if (read.drawnIds.has(id) && !previous.listed.has(id) && !previous.inInbox(id)) {
        arrivals.push(row);
      }
    }
  }
  return arrivals;
}

/** Read what this page knows first. The live feed prepends to an issue's log when it is cached. */
function knownAskDeparture(client: QueryClient, ask: InboxRow): string | undefined {
  const state = client.getQueryData<AskRead>(["ask-thread", ask.id])?.ask.state;
  const events =
    ask.issue_key === null ? undefined : client.getQueryData<EventPages>(["events", ask.issue_key]);
  for (const page of events?.pages ?? []) {
    for (const event of page) {
      if (
        (event.type !== "ask.answered" &&
          event.type !== "ask.resolved" &&
          event.type !== "ask.opened") ||
        event.payload.id !== ask.id ||
        event.id <= (ask.opened_event_id ?? 0)
      ) {
        continue;
      }
      if (event.type === "ask.opened") return undefined;
      return event.type === "ask.answered" ? INBOX_HELD_ANSWERED_ELSEWHERE : INBOX_HELD_LEFT;
    }
  }
  if (state === "answered") return INBOX_HELD_ANSWERED_ELSEWHERE;
  if (state !== undefined && state !== "open") return INBOX_HELD_LEFT;
}

function wordsForHeldChange(client: QueryClient, change: HeldChange): string | Promise<string> {
  if ("movedTo" in change) return inboxHeldMovedText(change.movedTo);
  if (change.left.kind === "thread") return INBOX_HELD_LEFT;
  const ask = change.left.ask;
  const known = knownAskDeparture(client, ask);
  if (known !== undefined) return known;
  // Share a thread read already in flight instead of asking a second time.
  return client
    .fetchQuery({
      networkMode: "always",
      queryFn: () => api.getAsk(ask.id),
      queryKey: ["ask-thread", ask.id],
      retry: false,
      staleTime: 0,
    })
    .then(
      ({ ask }) => (ask.state === "answered" ? INBOX_HELD_ANSWERED_ELSEWHERE : INBOX_HELD_LEFT),
      () => INBOX_HELD_LEFT
    );
}

interface ArrivalBatch {
  allAsks: boolean;
  ids: Set<string>;
  startedAt: number;
  subject: string;
  timer: number;
}

export function useInboxAnnouncements(options: InboxAnnouncementOptions) {
  const client = useQueryClient();
  const { focusedId, leftByReader, openedId, rowsReady } = options;
  const subject = openedId ?? focusedId();
  const previousRead = useRef<InboxAnnouncementRead | undefined>(undefined);
  const batch = useRef<ArrivalBatch | undefined>(undefined);
  const heldGeneration = useRef(0);
  const heldShown = useRef(false);
  const [held, setHeld] = useState<Announcement>();
  const [arrivals, setArrivals] = useState<Announcement>();

  const clearHeld = useCallback(() => {
    heldGeneration.current += 1;
    if (heldShown.current) {
      heldShown.current = false;
      setHeld(undefined);
    }
  }, []);

  useEffect(() => {
    document.addEventListener("keydown", clearHeld, true);
    document.addEventListener("pointerdown", clearHeld, true);
    return () => {
      document.removeEventListener("keydown", clearHeld, true);
      document.removeEventListener("pointerdown", clearHeld, true);
      heldGeneration.current += 1;
      window.clearTimeout(batch.current?.timer);
      batch.current = undefined;
      previousRead.current = undefined;
    };
  }, [clearHeld]);

  useEffect(() => {
    const previous = previousRead.current;
    const sameView = previous?.filterSignature === options.filterSignature;
    if (
      batch.current !== undefined &&
      (!rowsReady || !sameView || batch.current.subject !== subject)
    ) {
      window.clearTimeout(batch.current.timer);
      batch.current = undefined;
    }
    if (!rowsReady) return;
    previousRead.current = options;
    if (previous === undefined || !sameView || subject === undefined) return;

    const change = leftByReader(subject) ? undefined : heldChange(previous, options, subject);
    if (change !== undefined) {
      const revision = ++heldGeneration.current;
      const speak = (text: string) => {
        if (heldGeneration.current !== revision) return;
        heldShown.current = true;
        setHeld({ revision, text });
      };
      const words = wordsForHeldChange(client, change);
      if (typeof words === "string") speak(words);
      else void words.then(speak);
    }

    const added = arrivalsAbove(previous, options, subject);
    if (added.length === 0) return;
    const now = Date.now();
    const pending = batch.current;
    const ids = pending?.ids ?? new Set<string>();
    const startedAt = pending?.startedAt ?? now;
    let allAsks = pending?.allAsks ?? true;
    const before = ids.size;
    for (const row of added) {
      ids.add(rowId(row));
      allAsks &&= row.kind === "ask";
    }
    if (ids.size === before) return;
    window.clearTimeout(pending?.timer);
    const timer = window.setTimeout(
      () => {
        batch.current = undefined;
        if ((openedId ?? focusedId()) !== subject) return;
        const text = (allAsks ? INBOX_ARRIVAL_WORDS.asks : INBOX_ARRIVAL_WORDS.items)(ids.size);
        setArrivals((last) => ({ revision: (last?.revision ?? 0) + 1, text }));
      },
      Math.min(INBOX_ARRIVAL_DEBOUNCE_MS, startedAt + INBOX_ARRIVAL_MAX_WAIT_MS - now)
    );
    batch.current = { allAsks, ids, startedAt, subject, timer };
  });

  return { arrivals, clearHeld, held };
}
