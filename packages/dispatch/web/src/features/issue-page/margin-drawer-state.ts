import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { dpProbe } from "../../dp-probe";
import { READER_ACTS } from "../../components/reader-acts";
import { useMediaQuery } from "../../hooks/useDialog";
import { useUserPreference } from "../../hooks/userPreference";
import { MODIFIER_KEYS } from "../../lib/modifier-keys";
import {
  DETAILS_CONTROL,
  DOCKED_DRAWER_QUERY,
  type MarginDrawer,
  type MarginDrawerCause,
  type MarginDrawerPage,
  OPEN_UNSEEN_MS,
} from "./margin-slot";
import { useFollowing } from "./slots/following";

interface HeldOpen {
  readonly arrival: number;
  readonly open: boolean;
  readonly openedUnseen?: symbol;
}

function watchUnseenOpen(): AbortController {
  const unseen = new AbortController();
  const seen = () => unseen.abort();
  const acted = (event: Event) => {
    if (event instanceof KeyboardEvent && MODIFIER_KEYS[event.key] === true) return;
    if (event.target instanceof Element && event.target.closest(DETAILS_CONTROL) !== null) return;
    window.setTimeout(seen);
  };
  for (const type of READER_ACTS) {
    window.addEventListener(type, acted, { capture: true, signal: unseen.signal });
  }
  const timer = window.setTimeout(seen, OPEN_UNSEEN_MS);
  unseen.signal.addEventListener("abort", () => window.clearTimeout(timer), { once: true });
  return unseen;
}

const SHUT = "shut";

export function useDetailsShutBeside() {
  return useUserPreference(
    "issue.drawer",
    (stored) => stored === SHUT,
    (shut) => (shut ? SHUT : "open")
  );
}

export function useMarginDrawerState(owner: string | undefined): MarginDrawer {
  const following = useFollowing();
  const wide = useMediaQuery(DOCKED_DRAWER_QUERY);
  const [shutWhenWide, setShutWhenWide] = useDetailsShutBeside();
  const [held, setHeld] = useState<HeldOpen | undefined>(undefined);
  const [page, setPage] = useState<MarginDrawerPage | undefined>(undefined);
  const readerClose = useRef<{
    arrival: number;
    closed: boolean;
    following: string;
    owner: string | undefined;
  } | null>(null);
  if (readerClose.current === null) {
    readerClose.current = { arrival: 0, closed: false, following, owner };
  }
  const visit = readerClose.current;
  if (visit.following !== following) {
    visit.following = following;
    visit.closed = false;
  }
  if (visit.owner !== owner) {
    visit.owner = owner;
    visit.arrival += 1;
  }
  const arrival = visit.arrival;
  const current = held?.arrival === arrival ? held : undefined;
  const openedUnseen = current?.openedUnseen;
  const unseen = useRef<AbortController | undefined>(undefined);
  useLayoutEffect(() => {
    if (openedUnseen === undefined) return;
    const watching = watchUnseenOpen();
    unseen.current = watching;
    return () => watching.abort();
  }, [openedUnseen]);
  const open =
    owner !== undefined &&
    (current?.open ?? (wide && !shutWhenWide && page?.dock !== undefined && page.dock !== null));
  const docks = owner !== undefined && wide && (current?.open ?? !shutWhenWide);
  useEffect(() => {
    dpProbe(
      `drawer open=${open} docks=${docks} owner=${owner} held=${String(current?.open)} wide=${wide} shutWhenWide=${shutWhenWide} dock=${page?.dock === undefined ? "undefined" : page.dock === null ? "null" : "set"} arrival=${arrival}`
    );
  }, [open, docks, owner, current?.open, wide, shutWhenWide, page?.dock, arrival]);
  return useMemo(
    () => ({
      closedByReader: () => visit.following === following && visit.closed,
      docks,
      open,
      openUnseen: () =>
        open && openedUnseen !== undefined && unseen.current?.signal.aborted === false,
      openedByCall: current?.open === true,
      page,
      setOpen: (next: boolean, cause: MarginDrawerCause) => {
        dpProbe(
          `setOpen next=${next} cause=${cause} stale=${visit.following !== following || visit.arrival !== arrival} closedBefore=${visit.closed} open=${open} wide=${wide} from=${(new Error().stack ?? "").split("\n").slice(2, 5).map((line) => line.trim()).join(" < ")}`
        );
        if (visit.following !== following || visit.arrival !== arrival) return;
        if (cause === "automatic" && next && visit.closed) return;
        if (cause === "reader") visit.closed = !next;
        if (cause === "reader" && wide) setShutWhenWide(!next);
        setHeld((before) => {
          const kept = before?.arrival === arrival ? before : undefined;
          const wasOpen = kept?.open ?? open;
          const openedUnseen =
            cause !== "automatic" || !next
              ? undefined
              : wasOpen
                ? kept?.openedUnseen
                : Symbol(owner);
          return { arrival, open: next, openedUnseen };
        });
      },
      setPage,
    }),
    [
      arrival,
      current,
      docks,
      following,
      open,
      openedUnseen,
      owner,
      page,
      setShutWhenWide,
      visit,
      wide,
    ]
  );
}
