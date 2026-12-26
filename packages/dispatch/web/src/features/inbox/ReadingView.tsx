import { type RefObject, useLayoutEffect, useState } from "react";

import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { COPY_REF_SELECTOR } from "../refs/CopyRefButton";
import { closestMatching } from "../shell/roving";
import { ROW_SELECTOR } from "./inbox-row";
import { askOptionForKey } from "./option-digits";
import { ROW_SNOOZE_SELECTOR } from "./SnoozeControl";

export const PANE_SCROLLER_SELECTOR = '[data-testid="inbox-pane-scroller"]';

export const PANE_CONTENT_SELECTOR = "[data-inbox-pane-content]";

export type ReadingViewTarget =
  | { readonly kind: "answer" }
  | { readonly kind: "copy-ref" }
  | { readonly kind: "option"; readonly key: string }
  | { readonly kind: "reply" }
  | { readonly kind: "scroller" }
  | { readonly kind: "snooze" };

export const READING_VIEW_SCROLLER: ReadingViewTarget = { kind: "scroller" };

export const INBOX_REPLY_BOX = "[data-inbox-thread-body] textarea";

type Landing = { readonly focus: HTMLElement } | { readonly press: HTMLElement };

function landingIn(view: HTMLElement, askId: string, target: ReadingViewTarget): Landing | null {
  const scroller = (): Landing | null => {
    const element = view.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR);
    return element === null ? null : { focus: element };
  };
  switch (target.kind) {
    case "answer": {
      const field = view.querySelector<HTMLElement>(
        `[data-ask-card="${CSS.escape(askId)}"] [data-ask-answer]`
      );
      return field === null ? null : { focus: field };
    }
    case "reply": {
      const field = view.querySelector<HTMLElement>(INBOX_REPLY_BOX);
      return field === null ? null : { focus: field };
    }
    case "scroller":
      return scroller();
    case "snooze": {
      const element = view.querySelector<HTMLElement>(ROW_SNOOZE_SELECTOR);
      return element === null ? null : { focus: element };
    }
    case "copy-ref": {
      const element = view.querySelector<HTMLElement>(COPY_REF_SELECTOR);
      return element === null ? null : { press: element };
    }
    case "option": {
      const card = view.querySelector(`[data-ask-card="${CSS.escape(askId)}"]`);
      if (card === null) return null;
      const option = askOptionForKey(card, target.key);
      return option === null ? scroller() : { press: option };
    }
  }
}

export function useReadingViewLanding({
  columns,
  open,
  openId,
  reach,
  viewRef,
}: {
  columns: boolean;
  open: (id: string) => void;
  openId: string | undefined;
  reach: (element: HTMLElement, act: (element: HTMLElement) => void) => void;
  viewRef: RefObject<HTMLElement | null>;
}): (id: string, target?: ReadingViewTarget) => void {
  const pending = useLeavingWatch<{
    id: string;
    target: ReadingViewTarget;
    scroller?: HTMLElement;
  }>();
  const [, requestLanding] = useState(0);
  useLayoutEffect(() => {
    const want = pending.held();
    const view = viewRef.current;
    if (want === undefined) return;
    if (want.id !== openId) {
      pending.take();
      return;
    }
    if (view === null) return;
    const land = (): boolean => {
      if (pending.held() !== want) return true;
      const active = document.activeElement;
      if (
        active !== null &&
        active !== document.body &&
        active !== want.scroller &&
        closestMatching(active, ROW_SELECTOR) === null
      ) {
        pending.take();
        return true;
      }
      const landing = landingIn(view, want.id, want.target);
      if (landing === null) return false;
      pending.take();
      if ("press" in landing) reach(landing.press, (control) => control.click());
      else reach(landing.focus, (stop) => stop.focus({ preventScroll: true }));
      return true;
    };
    if (land()) return;
    const observer = new MutationObserver(() => {
      if (land()) observer.disconnect();
    });
    observer.observe(view, { childList: true, subtree: true });
    return () => observer.disconnect();
  });
  return (id, target = READING_VIEW_SCROLLER) => {
    if (!columns || target.kind === "option") {
      const active = document.activeElement;
      const scroller =
        id === openId &&
        target.kind === "option" &&
        active instanceof HTMLElement &&
        active.matches(PANE_SCROLLER_SELECTOR) &&
        viewRef.current?.contains(active)
          ? active
          : undefined;
      pending.start({ id, target, scroller }, (node) => {
        if (node === scroller) return true;
        const row = node instanceof Element ? closestMatching(node, ROW_SELECTOR) : null;
        return row !== null && (!columns || row.getAttribute("data-inbox-row") === id);
      });
    }
    if (target.kind === "option" && id === openId) {
      requestLanding((revision) => revision + 1);
      return;
    }
    open(id);
  };
}
