import { useEffect, useState } from "react";

/**
 * The moment a check-in's pane measures from: the Inbox's read mark of the thread (`read_through`)
 * as it stood before this visit. "Mark all read" moves that mark too, as everywhere in the Inbox.
 *
 * Opening the thread moves the mark to the newest message it shows, so a visit keeps the mark it
 * began with in this tab (`sessionStorage`), with the mark it set itself and the time it was last
 * on screen. A reopen or a reload within `VISIT_GAP` of that time is the same visit while the
 * row's mark is the one it began with or the one it set. A mark set anywhere else (another
 * device, "Mark all read") begins a new visit from it at the next opening, within the gap too.
 */
export const VISIT_GAP = 30 * 60 * 1000;

export interface KeptLook {
  readonly mark: string | null;
  /** The read mark this visit set: the newest message it showed. */
  readonly own: string | null;
  /** When the visit was last on screen, in ms. */
  readonly seen: number;
  readonly thread: string;
}

export function lookAt(
  kept: KeptLook | undefined,
  thread: string,
  readThrough: string | undefined,
  now: number
): KeptLook {
  const row = readThrough ?? null;
  const away = kept === undefined ? undefined : now - kept.seen;
  const sameVisit =
    kept !== undefined &&
    kept.thread === thread &&
    away !== undefined &&
    away >= 0 &&
    away < VISIT_GAP &&
    (row === kept.mark || row === kept.own);
  return sameVisit ? { ...kept, seen: now } : { mark: row, own: null, seen: now, thread };
}

const KEPT_KEY = "dispatch.check-in.last-look.";

function readKept(thread: string): KeptLook | undefined {
  try {
    const held = sessionStorage.getItem(KEPT_KEY + thread);
    if (held === null) return undefined;
    const parsed: unknown = JSON.parse(held);
    if (typeof parsed !== "object" || parsed === null) return undefined;
    const { mark, own, seen } = parsed as Record<string, unknown>;
    return (typeof mark === "string" || mark === null) &&
      (typeof own === "string" || own === null) &&
      typeof seen === "number"
      ? { mark, own, seen, thread }
      : undefined;
  } catch {
    return undefined;
  }
}

function keep(look: KeptLook): void {
  try {
    sessionStorage.setItem(
      KEPT_KEY + look.thread,
      JSON.stringify({ mark: look.mark, own: look.own, seen: look.seen })
    );
  } catch {
    // A browser that keeps nothing for the tab starts each visit from the row's mark.
  }
}

/**
 * The instant this visit to `thread` measures from, in ms, or undefined for a thread never read.
 * `newest` is the time of the newest message the visit shows, which its read mark takes.
 */
export function useLastCheck(
  thread: string,
  readThrough: string | undefined,
  newest: string | undefined
): number | undefined {
  const [look] = useState(() => {
    const begun = lookAt(readKept(thread), thread, readThrough, Date.now());
    keep(begun);
    return begun;
  });
  useEffect(() => {
    const own = newest ?? look.own;
    const stillSeen = () => keep({ ...look, own, seen: Date.now() });
    stillSeen();
    window.addEventListener("pagehide", stillSeen);
    return () => {
      window.removeEventListener("pagehide", stillSeen);
      stillSeen();
    };
  }, [look, newest]);
  if (look.mark === null) return undefined;
  const at = Date.parse(look.mark);
  return Number.isNaN(at) ? undefined : at;
}
