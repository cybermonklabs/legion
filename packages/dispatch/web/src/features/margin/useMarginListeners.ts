import { type RefObject, useEffect, useMemo, useRef } from "react";

import type { Artifact } from "../../api/types";
import { COMPACT_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import type { MarginComposer } from "./CommentsTab";
import { keepColumnAtMarks, scrollMarginTo, useCardHold } from "./useCardHold";
import type { MarginTab } from "./useMarginItems";

interface UseMarginListenersOptions {
  /** The composer on the open document, if the margin shows one: each one published - a new one,
   *  the open one brought back for a selection-bar action that had to wait (`turnedAway`), or a
   *  held one the reader came back to - is shown. */
  composer: MarginComposer | undefined;
  /** Whether the margin is the new issue page's Details drawer rather than a column or a sheet. */
  drawer: boolean;
  focus: { itemId: string; seq: number } | undefined;
  margin: RefObject<HTMLElement | null>;
  onSelectCard: (id: string, blockID?: string) => void;
  /** Whether the open document has reported where its blocks and marks sit. */
  placementsPublished: boolean;
  /** Whether the item the address names is the margin's to land on: an item the document the
   *  page opens is opened at, rather than a node of the new issue page's outline
   *  (`useMarginSheet.ts`). True wherever the margin is no drawer. */
  routeItemBesideDocument: boolean;
  routeItemId: string | undefined;
  /** The link's request: a new navigation to the same item is a new one. */
  routeItemKey: string | undefined;
  setHoveredItemId: (id: string | undefined) => void;
  setTab: (tab: MarginTab) => void;
  sheetExpanded: boolean;
  tab: MarginTab;
  visibleArtifact: Artifact | undefined;
}

export function useMarginListeners({
  composer,
  drawer,
  focus,
  margin,
  onSelectCard,
  placementsPublished,
  routeItemBesideDocument,
  routeItemId,
  routeItemKey,
  setHoveredItemId,
  setTab,
  sheetExpanded,
  tab,
  visibleArtifact,
}: UseMarginListenersOptions): void {
  const isCompactViewport = useMediaQuery(COMPACT_VIEWPORT_QUERY);
  const composerOpen = composer !== undefined;
  // Read when the reader presses, not when a hold is armed, so a hold is not torn down and
  // rebuilt every time the open document republishes its offsets.
  const placed = useRef(placementsPublished);
  useEffect(() => {
    placed.current = placementsPublished;
  }, [placementsPublished]);

  // Margin.tsx applies the route's selection once the item exists; this only has to make sure
  // the comments tab is the one showing.
  useEffect(() => {
    if (routeItemId !== undefined) {
      setTab("comments");
    }
  }, [routeItemId, setTab]);

  // The link's card and a mark focus are held by the same rule, each keyed on the request that
  // named it: a navigation for the link, even one to the URL the reader is already on, and a
  // sequence for a focus, so focusing the same mark again is a new request too.
  const routeCard = useMemo(
    () =>
      routeItemId === undefined || routeItemKey === undefined
        ? undefined
        : { itemId: routeItemId, key: routeItemKey },
    [routeItemId, routeItemKey]
  );
  const focusItemId = focus?.itemId;
  const focusSeq = focus?.seq;
  const focusCard = useMemo(
    () =>
      focusItemId === undefined || focusSeq === undefined
        ? undefined
        : { itemId: focusItemId, key: focusSeq },
    [focusItemId, focusSeq]
  );
  // A hold scrolls the margin's scrollport, and in the new issue page's Details that is the one
  // scrollport the whole panel has. So the link's card is held only where the margin is the
  // landing for it: an item an issue's address names as a node of the outline is focused there
  // by the page, and a hold here would scroll the reader off that entry onto the margin's copy.
  useCardHold({
    card: routeItemBesideDocument ? routeCard : undefined,
    composerOpen,
    margin,
    placed,
    sheetExpanded,
    tab,
  });
  useCardHold({ card: focusCard, composerOpen, margin, placed, sheetExpanded, tab });

  // Opening a composer is the reader taking part, so the corrections above stand down - and the
  // composer itself has to be shown. It renders at the top of the margin's scroll content, and
  // the reader who opened it from the document never touched the margin, so a margin parked on
  // a linked card would keep the form off screen entirely. A collapsed compact sheet has no
  // scrollport and no composer laid out yet; opening one expands the sheet, and that expansion
  // is what brings the reader here.
  useEffect(() => {
    const container = margin.current;
    if (composer === undefined || container === null || tab !== "comments") {
      return;
    }
    if (isCompactViewport && !sheetExpanded) {
      return;
    }
    // The shown one: a composer held for another document's send is in the margin too, hidden.
    const slot = container.querySelector<HTMLElement>("[data-margin-composer]:not([hidden])");
    if (slot !== null) {
      scrollMarginTo(container, slot.getBoundingClientRect(), container.getBoundingClientRect());
    }
  }, [composer, isCompactViewport, margin, sheetExpanded, tab]);

  // A compose ends - its Send, its Close - with the margin where the scroll above left it, as far
  // as the margin's content then let it go. Beside the document the margin places each card
  // against its mark from the top of its own scrollport, and today's issue page draws the
  // sidebar's groups over the cards in that same scroll (the design's 11.2), so the cards stand
  // at their marks only once that room is scrolled out of the way (`card-stack.ts`): left where
  // the compose put it, the thread the reader had just written stood off its words by whatever
  // of the room the margin had not scrolled. So once the compose on the open document ends, the
  // margin holds its cards' column at their marks, as a landing holds a linked card, until the
  // reader takes over, and each thread stands beside its node (R83). The sheet below `xl` and
  // Details stand no sidebar groups over the cards, and are left where they are.
  const shownComposer = useRef(composer);
  const visibleArtifactId = visibleArtifact?.id;
  useEffect(() => {
    const ended = shownComposer.current;
    shownComposer.current = composer;
    if (
      composer !== undefined ||
      ended === undefined ||
      drawer ||
      isCompactViewport ||
      tab !== "comments" ||
      ended.anchor.artifact !== visibleArtifactId
    ) {
      return;
    }
    return keepColumnAtMarks(margin, placed);
  }, [composer, drawer, isCompactViewport, margin, tab, visibleArtifactId]);

  // The margin sheet stays mounted while comments change, so listeners must re-attach when the
  // tab or artifact changes; the ref itself is not reactive.
  // biome-ignore lint/correctness/useExhaustiveDependencies: tab and artifact gate the cards' existence
  useEffect(() => {
    const container = margin.current;
    if (container === null) {
      return;
    }
    const cardForTarget = (target: EventTarget | null) =>
      target instanceof Element ? target.closest<HTMLElement>("[data-margin-item]") : null;
    const selectCard = (event: MouseEvent) => {
      if (
        event.target instanceof Element &&
        event.target.closest("a, button, input, label, select, textarea") !== null
      ) {
        return;
      }
      const card = cardForTarget(event.target);
      if (card?.dataset.marginItem !== undefined) {
        onSelectCard(card.dataset.marginItem);
      }
    };
    const hoverCard = (event: MouseEvent) => {
      const card = cardForTarget(event.target);
      if (card?.dataset.marginItem !== undefined) {
        setHoveredItemId(card.dataset.marginItem);
      }
    };
    const leaveCard = (event: MouseEvent) => {
      if (cardForTarget(event.target) !== cardForTarget(event.relatedTarget)) {
        setHoveredItemId(undefined);
      }
    };
    container.addEventListener("click", selectCard);
    container.addEventListener("mouseover", hoverCard);
    container.addEventListener("mouseout", leaveCard);
    return () => {
      container.removeEventListener("click", selectCard);
      container.removeEventListener("mouseover", hoverCard);
      container.removeEventListener("mouseout", leaveCard);
    };
  }, [onSelectCard, setHoveredItemId, tab, visibleArtifact?.id]);
}
