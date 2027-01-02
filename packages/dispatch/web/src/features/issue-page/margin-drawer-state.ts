import { useMemo, useRef, useState } from "react";
import { useMediaQuery } from "../../hooks/useDialog";
import { useUserPreference } from "../../hooks/userPreference";
import {
  DOCKED_DRAWER_QUERY,
  type MarginDrawer,
  type MarginDrawerCause,
  type MarginDrawerPage,
} from "./margin-slot";
import { useFollowing } from "./slots/following";

interface HeldOpen {
  readonly arrival: number;
  readonly open: boolean;
}

const SHUT = "shut";

export function useMarginDrawerState(owner: string | undefined): MarginDrawer {
  const following = useFollowing();
  const wide = useMediaQuery(DOCKED_DRAWER_QUERY);
  const [shutWhenWide, setShutWhenWide] = useUserPreference(
    "issue.drawer",
    (stored) => stored === SHUT,
    (shut) => (shut ? SHUT : "open")
  );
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
  const open =
    owner !== undefined &&
    (current?.open ?? (wide && !shutWhenWide && page?.dock !== undefined && page.dock !== null));
  const docks = owner !== undefined && wide && (current?.open ?? !shutWhenWide);
  return useMemo(
    () => ({
      closedByReader: () => visit.following === following && visit.closed,
      docks,
      open,
      openedByCall: current?.open === true,
      page,
      setOpen: (next: boolean, cause: MarginDrawerCause) => {
        if (visit.following !== following || visit.arrival !== arrival) return;
        if (cause === "automatic" && next && visit.closed) return;
        if (cause === "reader") visit.closed = !next;
        if (cause === "reader" && wide) setShutWhenWide(!next);
        setHeld({ arrival, open: next });
      },
      setPage,
    }),
    [arrival, current, docks, following, open, page, setShutWhenWide, visit, wide]
  );
}
