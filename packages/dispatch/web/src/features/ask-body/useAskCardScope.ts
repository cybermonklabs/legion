import { useEffect, useLayoutEffect, useRef } from "react";
import { appKeymap, DIALOG_SCOPE } from "../../hooks/keymap";
import { askCardHolds, nearestAskCard, registerAskCardPart } from "../inbox/ask-card";
import {
  type AskCardActions,
  askCardLeadKeys,
  registerAskCard,
  useAskCardKeys,
} from "../inbox/ask-card-keys";

/** The card's keys, for focus in the card or in `part`, a place outside it that draws the card's
 *  own controls (AnswerActionsSlot). */
export function useAskCardScope(
  root: HTMLElement | null,
  actions: AskCardActions | null,
  heldByInbox: boolean,
  part: HTMLElement | null = null
): HTMLElement | null {
  useLayoutEffect(() => {
    if (root === null || actions === null) return undefined;
    return registerAskCard(root, actions);
  });
  const askScope = useRef<(() => void) | null>(null);
  const keyRoot = root?.closest<HTMLElement>("[data-ask-card]") ?? root;
  useLayoutEffect(() => {
    if (keyRoot === null || part === null) return undefined;
    return registerAskCardPart(keyRoot, part);
  }, [keyRoot, part]);
  useEffect(() => {
    if (keyRoot === null) return undefined;
    const places = part === null ? [keyRoot] : [keyRoot, part];
    const enter = () => {
      askScope.current ??= appKeymap.pushScope("ask");
    };
    const leave = (event: FocusEvent) => {
      if (event.relatedTarget instanceof Node && askCardHolds(keyRoot, event.relatedTarget)) return;
      askScope.current?.();
      askScope.current = null;
    };
    for (const place of places) {
      place.addEventListener("focusin", enter);
      place.addEventListener("focusout", leave);
    }
    if (document.activeElement !== null && askCardHolds(keyRoot, document.activeElement)) enter();
    return () => {
      for (const place of places) {
        place.removeEventListener("focusin", enter);
        place.removeEventListener("focusout", leave);
      }
      askScope.current?.();
      askScope.current = null;
    };
  }, [keyRoot, part]);
  const modal = heldByInbox ? null : (keyRoot?.closest<HTMLElement>('[aria-modal="true"]') ?? null);
  const cardInHand = () => {
    const focus = document.activeElement;
    if (askScope.current === null || keyRoot === null || focus === null) return null;
    if (!askCardHolds(keyRoot, focus)) return null;
    if (modal !== null && focus.closest('[aria-modal="true"]') !== modal) return null;
    const nearest = nearestAskCard(focus);
    return nearest === null || nearest.contains(keyRoot) ? keyRoot : null;
  };
  useAskCardKeys(cardInHand, askCardLeadKeys(cardInHand), modal === null ? "ask" : DIALOG_SCOPE);
  return keyRoot;
}
