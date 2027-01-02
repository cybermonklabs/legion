import { useEffect, useLayoutEffect, useRef } from "react";
import { appKeymap, DIALOG_SCOPE } from "../../hooks/keymap";
import {
  type AskCardActions,
  askCardLeadKeys,
  registerAskCard,
  useAskCardKeys,
} from "../inbox/ask-card-keys";

export function useAskCardScope(
  root: HTMLElement | null,
  actions: AskCardActions | null,
  heldByInbox: boolean
): HTMLElement | null {
  useLayoutEffect(() => {
    if (root === null || actions === null) return undefined;
    return registerAskCard(root, actions);
  });
  const askScope = useRef<(() => void) | null>(null);
  const keyRoot = root?.closest<HTMLElement>("[data-ask-card]") ?? root;
  useEffect(() => {
    if (keyRoot === null) return undefined;
    const enter = () => {
      askScope.current ??= appKeymap.pushScope("ask");
    };
    const leave = (event: FocusEvent) => {
      if (event.relatedTarget instanceof Node && keyRoot.contains(event.relatedTarget)) return;
      askScope.current?.();
      askScope.current = null;
    };
    keyRoot.addEventListener("focusin", enter);
    keyRoot.addEventListener("focusout", leave);
    if (keyRoot.contains(document.activeElement)) enter();
    return () => {
      keyRoot.removeEventListener("focusin", enter);
      keyRoot.removeEventListener("focusout", leave);
      askScope.current?.();
      askScope.current = null;
    };
  }, [keyRoot]);
  const modal = heldByInbox ? null : (keyRoot?.closest<HTMLElement>('[aria-modal="true"]') ?? null);
  const cardInHand = () => {
    const focus = document.activeElement;
    if (askScope.current === null || keyRoot?.contains(focus) !== true) return null;
    if (modal !== null && focus?.closest('[aria-modal="true"]') !== modal) return null;
    const nearest = focus?.closest("[data-ask-card]") ?? null;
    return nearest === null || nearest.contains(keyRoot) ? keyRoot : null;
  };
  useAskCardKeys(cardInHand, askCardLeadKeys(cardInHand), modal === null ? "ask" : DIALOG_SCOPE);
  return keyRoot;
}
