import { useEffect, useLayoutEffect } from "react";
import { appKeymap, DIALOG_SCOPE } from "../../hooks/keymap";
import {
  type AskCardActions,
  askCardLeadKeys,
  registerAskCard,
  useAskCardKeys,
} from "../inbox/ask-card-keys";

const heldScopes = new WeakMap<Element, () => void>();

export function useAskCardScope(
  root: HTMLElement | null,
  actions: AskCardActions | null,
  heldByInbox: boolean
): HTMLElement | null {
  useLayoutEffect(() => {
    if (root === null || actions === null) return undefined;
    return registerAskCard(root, actions);
  });
  const keyRoot = root?.closest<HTMLElement>("[data-ask-card]") ?? root;
  useEffect(() => {
    if (root === null || keyRoot === null) return undefined;
    const enter = () => {
      if (!heldScopes.has(root)) heldScopes.set(root, appKeymap.pushScope("ask"));
    };
    const release = () => {
      heldScopes.get(root)?.();
      heldScopes.delete(root);
    };
    const leave = (event: FocusEvent) => {
      if (event.relatedTarget instanceof Node && keyRoot.contains(event.relatedTarget)) return;
      release();
    };
    keyRoot.addEventListener("focusin", enter);
    keyRoot.addEventListener("focusout", leave);
    if (keyRoot.contains(document.activeElement)) enter();
    return () => {
      keyRoot.removeEventListener("focusin", enter);
      keyRoot.removeEventListener("focusout", leave);
      release();
    };
  }, [keyRoot, root]);
  const modal = heldByInbox ? null : (keyRoot?.closest<HTMLElement>('[aria-modal="true"]') ?? null);
  const cardInHand = () => {
    const focus = document.activeElement;
    if (root === null || !heldScopes.has(root) || keyRoot?.contains(focus) !== true) return null;
    if (modal !== null && focus?.closest('[aria-modal="true"]') !== modal) return null;
    const nearest = focus?.closest("[data-ask-card]") ?? null;
    return nearest === null || nearest.contains(keyRoot) ? keyRoot : null;
  };
  useAskCardKeys(cardInHand, askCardLeadKeys(cardInHand), modal === null ? "ask" : DIALOG_SCOPE);
  return keyRoot;
}
