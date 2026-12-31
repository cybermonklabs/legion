import { type RefObject, useLayoutEffect, useRef, useState } from "react";

import { focusLost } from "../../components/focus-place";
import {
  holdingText,
  holdText,
  landText,
  pressForText,
  releaseText,
  settleTextIn,
} from "../../components/text-hold";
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

export const INBOX_REPLY_BOX = ":is([data-inbox-thread-body], [data-held-foot]) textarea";

type Landing = { readonly focus: HTMLElement } | { readonly press: HTMLElement };

export function arrive(landing: Landing): void {
  if ("press" in landing) pressForText(landing.press);
  else landText(landing.focus);
}

export function landingIn(
  view: HTMLElement,
  askId: string,
  target: ReadingViewTarget
): Landing | null {
  const scroller = (): Landing | null => {
    const element = view.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR);
    return element === null ? null : { focus: element };
  };
  switch (target.kind) {
    case "answer": {
      const field = view.querySelector<HTMLElement>(
        `[data-ask-answer-form="${CSS.escape(askId)}"] [data-ask-answer]`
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
      if (
        card === null ||
        card.hasAttribute("data-ask-options-pending") ||
        card.querySelector(`${PANE_CONTENT_SELECTOR}:empty`) !== null
      ) {
        return null;
      }
      const option = askOptionForKey(card, target.key);
      return option === null ? scroller() : { press: option };
    }
  }
}

export function useAnswerFocusAcrossInboxSplit(
  columns: boolean,
  openId: string | undefined,
  viewRef: RefObject<HTMLElement | null>
): void {
  const lastColumns = useRef(columns);
  const pending = useRef<
    | {
        readonly openId: string;
        readonly source: HTMLTextAreaElement;
        readonly selector: string;
        readonly start: number;
        readonly end: number;
        readonly direction: "backward" | "forward" | "none";
      }
    | undefined
  >(undefined);

  if (lastColumns.current !== columns) {
    lastColumns.current = columns;
    const source = document.activeElement;
    pending.current = undefined;
    if (
      source instanceof HTMLTextAreaElement &&
      viewRef.current?.contains(source) === true &&
      openId !== undefined
    ) {
      const card = source.closest("[data-ask-card]")?.getAttribute("data-ask-card");
      const selector =
        card !== undefined && card !== null && source.matches("[data-ask-answer]")
          ? `[data-ask-answer-form="${CSS.escape(card)}"] [data-ask-answer]`
          : source.matches(INBOX_REPLY_BOX)
            ? INBOX_REPLY_BOX
            : undefined;
      if (selector !== undefined) {
        pending.current = {
          direction: source.selectionDirection,
          end: source.selectionEnd,
          openId,
          selector,
          source,
          start: source.selectionStart,
        };
      }
    }
  }

  useLayoutEffect(() => {
    const held = pending.current;
    if (held === undefined) return;
    if (held.openId !== openId || held.source.isConnected) {
      pending.current = undefined;
      return;
    }
    const view = viewRef.current;
    if (view === null) return;
    const land = () => {
      if (!focusLost() && !document.activeElement?.matches(PANE_SCROLLER_SELECTOR)) {
        pending.current = undefined;
        return true;
      }
      const answer = view.querySelector<HTMLTextAreaElement>(held.selector);
      if (answer === null) return false;
      pending.current = undefined;
      answer.focus({ preventScroll: true });
      answer.setSelectionRange(held.start, held.end, held.direction);
      return true;
    };
    if (land()) return;
    const observer = new MutationObserver(() => {
      if (land()) observer.disconnect();
    });
    observer.observe(view, { childList: true, subtree: true });
    return () => observer.disconnect();
  });
}

interface Wanted {
  holding: boolean;
  readonly id: string;
  readonly origin: Element | null;
  readonly target: ReadingViewTarget;
  readonly waitsAt: (at: Node | null) => boolean;
}

export interface PaneLanding {
  readonly hold: () => void;
  readonly start: (
    id: string,
    target: ReadingViewTarget,
    waitsAt: (at: Node | null) => boolean
  ) => void;
}

export function usePaneLanding({
  openId,
  prepare,
  shown = true,
  view,
}: {
  openId: string | undefined;
  prepare?: (view: HTMLElement) => void;
  shown?: boolean;
  view: () => HTMLElement | null;
}): PaneLanding {
  const pending = useLeavingWatch<Wanted>();
  const [asked, ask] = useState<Wanted | undefined>(undefined);
  const page = useRef({ prepare, view });
  const left = useRef(openId);
  useLayoutEffect(() => {
    page.current = { prepare, view };
  });
  useLayoutEffect(() => {
    const was = left.current;
    left.current = openId;
    if (was !== openId && pending.held()?.id !== openId && pending.take()?.holding === true) {
      releaseText();
    }
  }, [openId, pending]);
  useLayoutEffect(() => {
    const want = pending.held();
    if (want === undefined || want !== asked || want.id !== openId || !shown) return;
    const land = (): boolean => {
      if (pending.held() !== want) return true;
      const into = page.current.view();
      if (into === null) return false;
      if (holdingText(document.activeElement)) want.holding = true;
      else if (want.holding) {
        pending.take();
        return true;
      }
      page.current.prepare?.(into);
      if (!want.holding && !focusLost() && !want.waitsAt(document.activeElement)) {
        pending.take();
        return true;
      }
      const landing = landingIn(into, want.id, want.target);
      if (landing === null) {
        if (!want.holding || !settleTextIn(into)) return false;
        pending.take();
        return true;
      }
      pending.take();
      arrive(landing);
      return true;
    };
    if (land()) return;
    const observer = new MutationObserver(() => {
      if (land()) observer.disconnect();
    });
    observer.observe(document.body, { childList: true, subtree: true });
    return () => observer.disconnect();
  }, [asked, openId, pending, shown]);
  return {
    hold: () => {
      const want = pending.held();
      if (want === undefined || document.activeElement !== want.origin) return;
      want.holding = true;
      const answer = want.target.kind !== "reply";
      holdText({
        box: answer ? "answer" : "reply",
        id: answer ? want.id : undefined,
        label: answer ? "Your answer" : "Reply",
        origin: want.origin,
        place: null,
      });
    },
    start: (id, target, waitsAt) => {
      const stays = (at: Node | null) => holdingText(at) || waitsAt(at);
      const want: Wanted = {
        holding: false,
        id,
        origin: document.activeElement,
        target,
        waitsAt: stays,
      };
      pending.start(want, stays);
      ask(want);
    },
  };
}

export function useReadingViewLanding({
  columns,
  open,
  openId,
  viewRef,
}: {
  columns: boolean;
  open: (id: string) => void;
  openId: string | undefined;
  viewRef: RefObject<HTMLElement | null>;
}): (id: string, target?: ReadingViewTarget, holds?: boolean) => void {
  const landing = usePaneLanding({ openId, view: () => viewRef.current });
  return (id, target = READING_VIEW_SCROLLER, holds = false) => {
    if (holds || !columns || target.kind === "option") {
      const active = document.activeElement;
      const scroller =
        id === openId &&
        target.kind === "option" &&
        active instanceof HTMLElement &&
        active.matches(PANE_SCROLLER_SELECTOR) &&
        viewRef.current?.contains(active)
          ? active
          : undefined;
      landing.start(id, target, (node) => {
        if (node === scroller) return true;
        const row = node instanceof Element ? closestMatching(node, ROW_SELECTOR) : null;
        return row !== null && (!columns || row.getAttribute("data-inbox-row") === id);
      });
    }
    if (id !== openId || (target.kind !== "option" && !holds)) open(id);
    if (holds) landing.hold();
  };
}
