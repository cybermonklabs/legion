import { type RefObject, useEffect, useRef } from "react";
import { useNavigationType } from "react-router-dom";
import type { ViewportAnchor } from "../../components/ViewportAnchor";
import { placeInView } from "../../lib/readers-place";
import { scrollElementToTop } from "../doc/scroll-block";
import { HISTORY_ENTRY_ATTRIBUTE } from "../margin/details-focus-keeper";
import type { HistoryInput } from "./history-model";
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
  const tall = box !== null && target.getBoundingClientRect().height > box.clientHeight;
  placeInView(target, { block: tall ? "start" : "center" });
  anchor?.keepRow(entry, target === entry ? undefined : target);
}

function landHeading(element: HTMLElement): void {
  const box = scrollingAncestor(element);
  if (box === null) return;
  scrollElementToTop(element, box);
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
}: {
  activityFollowing: string | undefined;
  addressed: AddressedHistory | undefined;
  addressedEntry: string | undefined;
  anchor: RefObject<ViewportAnchor | null>;
  heading: RefObject<HTMLHeadingElement | null>;
  item: AddressedTurn | undefined;
  listDrawn: boolean;
}): () => boolean {
  const turnLanding = useLanding(item?.following);
  const headingLanding = useLanding(activityFollowing);
  const entryLanding = useLanding(addressed?.following);
  useEffect(() => {
    if (item === undefined || turnLanding.settled()) return;
    const turn = drawnTurn(document, item.id);
    if (turn === undefined) return;
    turnLanding.note();
    landEntry(anchor.current, turn, turn.closest<HTMLElement>(`[${HISTORY_ENTRY_ATTRIBUTE}]`));
  });
  useEffect(() => {
    const element = drawnHeading(heading.current, listDrawn);
    if (element === null || headingLanding.settled()) return;
    if (!headingLanding.note()) landHeading(element);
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
    if (entryLanding.note()) return;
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
