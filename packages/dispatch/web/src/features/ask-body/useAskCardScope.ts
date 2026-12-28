import { useEffect, useLayoutEffect, useRef } from "react";

import {
  type AskCardActions,
  askCardLeadKeys,
  registerAskCard,
  useAskCardKeys,
} from "../inbox/ask-card-keys";
import { appKeymap, DIALOG_SCOPE } from "../shell/keymap";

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
    return () => {
      keyRoot.removeEventListener("focusin", enter);
      keyRoot.removeEventListener("focusout", leave);
      askScope.current?.();
      askScope.current = null;
    };
  }, [keyRoot]);
  const modal = heldByInbox ? null : (keyRoot?.closest<HTMLElement>('[aria-modal="true"]') ?? null);
  const cardInHand = () =>
    askScope.current !== null &&
    keyRoot?.contains(document.activeElement) === true &&
    (modal === null || document.activeElement?.closest('[aria-modal="true"]') === modal)
      ? keyRoot
      : null;
  useAskCardKeys(cardInHand, askCardLeadKeys(cardInHand), modal === null ? "ask" : DIALOG_SCOPE);
  return keyRoot;
}
