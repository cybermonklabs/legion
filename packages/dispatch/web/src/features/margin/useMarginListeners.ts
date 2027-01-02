import { type RefObject, useEffect, useMemo, useRef } from "react";
import type { ShownArtifact } from "../../api/read-shapes";
import { COMPACT_VIEWPORT_QUERY, useMediaQuery } from "../../hooks/useDialog";
import type { MarginComposer } from "./CommentsTab";
import { scrollMarginTo, useCardHold } from "./useCardHold";
import type { MarginTab } from "./useMarginItems";

interface UseMarginListenersOptions {
  composer: MarginComposer | undefined;
  focus: { itemId: string; seq: number } | undefined;
  margin: RefObject<HTMLElement | null>;
  onSelectCard: (id: string, blockID?: string) => void;
  placementsPublished: boolean;
  routeItemBesideDocument: boolean;
  routeItemId: string | undefined;
  routeItemKey: string | undefined;
  setHoveredItemId: (id: string | undefined) => void;
  setTab: (tab: MarginTab) => void;
  sheetExpanded: boolean;
  tab: MarginTab;
  visibleArtifact: ShownArtifact | undefined;
}

export function useMarginListeners({
  composer,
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
  const placed = useRef(placementsPublished);
  useEffect(() => {
    placed.current = placementsPublished;
  }, [placementsPublished]);

  useEffect(() => {
    if (routeItemId !== undefined) {
      setTab("comments");
    }
  }, [routeItemId, setTab]);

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
  useCardHold({
    card: routeItemBesideDocument ? routeCard : undefined,
    composerOpen,
    margin,
    placed,
    sheetExpanded,
    tab,
  });
  useCardHold({ card: focusCard, composerOpen, margin, placed, sheetExpanded, tab });

  useEffect(() => {
    const container = margin.current;
    if (composer === undefined || container === null || tab !== "comments") {
      return;
    }
    if (isCompactViewport && !sheetExpanded) {
      return;
    }
    const slot = container.querySelector<HTMLElement>("[data-margin-composer]:not([hidden])");
    if (slot !== null) {
      scrollMarginTo(container, slot.getBoundingClientRect(), container.getBoundingClientRect());
    }
  }, [composer, isCompactViewport, margin, sheetExpanded, tab]);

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
