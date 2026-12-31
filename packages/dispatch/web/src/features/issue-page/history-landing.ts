import { useQuery } from "@tanstack/react-query";
import { type RefObject, useEffect, useLayoutEffect, useRef } from "react";
import { useNavigationType } from "react-router-dom";

import { whoAmIQuery } from "../../api/queries";
import { placeInView, scrollportHeight } from "../doc/readers-place";
import { scrollElementToTop } from "../doc/scroll-block";
import { HISTORY_ENTRY_ATTRIBUTE } from "../margin/details-focus-keeper";
import { EVENT_FRESH } from "../refs/reference-target";
import { ENTRY_CONTROLS } from "../shell/roving";
import type { ViewportAnchor } from "../shell/ViewportAnchor";
import { type HistoryDay, type HistoryInput, type HistoryTurn, threadOf } from "./history-model";
import { type HeldLanding, LANDING_WAIT_MS, type LandingSight, newOwnNode } from "./outline-writer";
import { scrollingAncestor } from "./scroll-box";

export const HISTORY_HEADING_LANDED_EVENT = "history-heading-landed";

export interface AddressedTurn {
  readonly following: string;
  readonly id: string;
}

export type AddressedHistory = NonNullable<HistoryInput["addressed"]> & {
  readonly following: string;
};

export function drawnTurn(root: ParentNode | null, id: string): HTMLElement | undefined {
  const turn = root?.querySelector<HTMLElement>(`[data-history-item="${CSS.escape(id)}"]`);
  return turn == null || turn.getClientRects().length === 0 ? undefined : turn;
}

function landEntry(
  anchor: ViewportAnchor | null,
  target: HTMLElement,
  entry: HTMLElement | null
): void {
  const box = scrollingAncestor(target);
  const tall = target.getBoundingClientRect().height > scrollportHeight(box);
  placeInView(target, { block: tall ? "start" : "center" });
  anchor?.keepRow(entry, target === entry ? undefined : target);
}

function landHeading(element: HTMLElement): void {
  const box = scrollingAncestor(element);
  if (box === null) placeInView(element, { block: "start" });
  else scrollElementToTop(element, box);
  element.dispatchEvent(new CustomEvent(HISTORY_HEADING_LANDED_EVENT, { bubbles: true }));
}

function drawnHeading(heading: HTMLElement | null, listDrawn: boolean): HTMLElement | null {
  return heading !== null && heading.getClientRects().length > 0 && listDrawn ? heading : null;
}

interface Landing {
  readonly note: () => boolean;
  readonly settled: () => boolean;
}

function useLanding(following: string | undefined): Landing {
  const navigation = useNavigationType();
  const landed = useRef<string | undefined>(undefined);
  return {
    note: () => {
      const comingBack = navigation === "POP" && landed.current !== undefined;
      landed.current = following;
      return comingBack;
    },
    settled: () => following === undefined || landed.current === following,
  };
}

export function useHistoryLandings({
  activityFollowing,
  addressed,
  addressedEntry,
  anchor,
  heading,
  item,
  listDrawn,
  mayLand,
}: {
  activityFollowing: string | undefined;
  addressed: AddressedHistory | undefined;
  addressedEntry: string | undefined;
  anchor: RefObject<ViewportAnchor | null>;
  heading: RefObject<HTMLHeadingElement | null>;
  item: AddressedTurn | undefined;
  listDrawn: boolean;
  mayLand?: () => boolean;
}): () => boolean {
  const turnLanding = useLanding(item?.following);
  const headingLanding = useLanding(activityFollowing);
  const entryLanding = useLanding(addressed?.following);
  useEffect(() => {
    if (item === undefined || turnLanding.settled()) return;
    const turn = drawnTurn(document, item.id);
    if (turn === undefined) return;
    turnLanding.note();
    if (mayLand?.() === false) return;
    landEntry(anchor.current, turn, turn.closest<HTMLElement>(`[${HISTORY_ENTRY_ATTRIBUTE}]`));
  });
  useEffect(() => {
    const element = drawnHeading(heading.current, listDrawn);
    if (element === null || headingLanding.settled()) return;
    if (!headingLanding.note() && mayLand?.() !== false) landHeading(element);
  });
  useEffect(() => {
    const element = drawnHeading(heading.current, listDrawn);
    if (element === null || addressed === undefined || entryLanding.settled()) return;
    const entry =
      addressedEntry === undefined
        ? null
        : (element.parentElement?.querySelector<HTMLElement>(
            `[${HISTORY_ENTRY_ATTRIBUTE}="${CSS.escape(addressedEntry)}"]`
          ) ?? null);
    if (addressedEntry !== undefined && (entry === null || entry.getClientRects().length === 0)) {
      return;
    }
    if (entryLanding.note() || mayLand?.() === false) return;
    if (entry === null) {
      landHeading(element);
      return;
    }
    const line =
      addressed.kind === "handoff"
        ? entry.querySelector(`[data-handoff-line="${CSS.escape(addressed.id)}"]`)?.parentElement
        : undefined;
    landEntry(anchor.current, line ?? entry, entry);
  });
  return () => turnLanding.settled() && headingLanding.settled() && entryLanding.settled();
}

export function useHistoryLanding({
  bringIntoBox,
  days,
  endLanding,
  handTo,
  landing,
  list,
  open,
  readsOnForThread,
}: {
  readonly bringIntoBox: (element: HTMLElement) => void;
  readonly days: readonly HistoryDay[];
  readonly endLanding: (() => void) | undefined;
  readonly handTo: (element: HTMLElement) => void;
  readonly landing: HeldLanding | undefined;
  readonly list: RefObject<HTMLElement | null>;
  readonly open: boolean;
  readonly readsOnForThread: boolean;
}): void {
  const landingAtMount = useRef(landing);
  const endsAtMount = landing === landingAtMount.current && landing?.opensDetails !== true;
  const landingFrom = useRef<LandingSight | undefined>(undefined);
  const signedIn = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH, enabled: landing !== undefined });
  const reader = signedIn.data?.login;
  useLayoutEffect(() => {
    if (landing === undefined || endLanding === undefined) return;
    if (endsAtMount || !open) {
      endLanding();
      return;
    }
    const answered = landing.under?.id;
    const thread = answered === undefined ? undefined : threadOf(days, answered);
    if (thread === undefined) {
      if (!readsOnForThread) endLanding();
      return;
    }
    const turns = [thread.root, ...thread.replies];
    let to: HistoryTurn | undefined;
    if (landing.to === "self") {
      to = turns.find((turn) => turn.id === answered);
    } else {
      const look = newOwnNode(landing, landingFrom.current, turns, reader);
      if ("sight" in look) {
        landingFrom.current = look.sight;
        return;
      }
      to = look.made;
    }
    const landedOn = to === undefined ? undefined : drawnTurn(list.current, to.id);
    if (landedOn === undefined) return;
    endLanding();
    bringIntoBox(landedOn);
    const control = landedOn.querySelector<HTMLElement>(ENTRY_CONTROLS);
    if (control !== null) handTo(control);
  });
  const onPage = useRef(false);
  useEffect(() => {
    onPage.current = true;
    return () => {
      onPage.current = false;
    };
  }, []);
  useEffect(() => {
    if (landing === undefined || endsAtMount || endLanding === undefined) return;
    const late = window.setTimeout(endLanding, LANDING_WAIT_MS);
    return () => {
      window.clearTimeout(late);
      queueMicrotask(() => {
        if (!onPage.current) endLanding();
      });
    };
  }, [endLanding, endsAtMount, landing]);
}
