import { appKeymap, DIALOG_SCOPE } from "@legion/design/shell/keymap";
import { useEffect, useLayoutEffect, useRef } from "react";
import {
  type AskCardActions,
  askCardLeadKeys,
  registerAskCard,
  useAskCardKeys,
} from "../inbox/ask-card-keys";

/**
 * The card's keys for the ask body whose root is `root` (`inbox/ask-card-keys.ts`): the root
 * keeps the card's `actions` while the body draws an ask the reader can answer or change
 * (`registerAskCard`), and none while `actions` is null; and the card in hand pushes the `ask`
 * scope above the page's. Answers the card the keys act in: the `AskCard` around the body where
 * one stands, else the root itself (Dashboard's bodies).
 *
 * Inside a modal dialog - the phone's Details sheet over a document - only the dialog's scope is
 * consulted, so the card's keys go on that scope there, and act while the focus is in the card and
 * in that dialog, not in one drawn inside the card (its Decline to answer). An Inbox binds the keys
 * of the cards it holds itself, its drawer's among them (`heldByInbox`), so a card of an Inbox
 * binds none in a dialog: one key never has two bindings acting at once.
 */
export function useAskCardScope(
  root: HTMLElement | null,
  actions: AskCardActions | null,
  heldByInbox: boolean
): HTMLElement | null {
  // Registered again on every commit, so the keys always reach this render's state.
  useLayoutEffect(() => {
    if (root === null || actions === null) return undefined;
    return registerAskCard(root, actions);
  });
  // The card in hand is the one holding the focus: its keys act while it does, under the `ask`
  // scope it pushes above the page's, read from the focus itself as well as the record of it,
  // since a focused control the card stops drawing leaves without a blur. The card is the
  // `AskCard` around the body where one stands, whose thread and copy handles are the card's
  // too, else the body itself (Dashboard's). The record is the scope's release, kept in a ref and
  // pushed by the card's own focus events: the focus entering or leaving the card changes nothing
  // it draws, so it renders nothing.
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
