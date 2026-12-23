import { type ReactNode, type RefCallback, type RefObject, useLayoutEffect } from "react";

import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { focusVisibleRing, linkHoverText, linkText } from "../../theme/shell-classes";
import { COPY_REF_SELECTOR } from "../refs/CopyRefButton";
import { closestMatching } from "../shell/roving";
import { ROW_SELECTOR } from "./inbox-row";
import { type InboxListRow, rowId } from "./list-row";
import { ROW_SNOOZE_SELECTOR } from "./SnoozeControl";

export const PANE_SCROLLER_SELECTOR = '[data-testid="inbox-pane-scroller"]';

export const PANE_CONTENT_SELECTOR = "[data-inbox-pane-content]";

export type ReadingViewTarget =
  | { readonly kind: "copy-ref" }
  | { readonly kind: "option"; readonly index: number }
  | { readonly kind: "scroller" }
  | { readonly kind: "snooze" };

export const READING_VIEW_SCROLLER: ReadingViewTarget = { kind: "scroller" };

type Landing = { readonly focus: HTMLElement } | { readonly press: HTMLElement };

function landingIn(view: HTMLElement, askId: string, target: ReadingViewTarget): Landing | null {
  const scroller = (): Landing | null => {
    const element = view.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR);
    return element === null ? null : { focus: element };
  };
  switch (target.kind) {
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
      const option = card.querySelectorAll<HTMLElement>("[data-ask-option]")[target.index];
      return option === undefined ? scroller() : { press: option };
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
  const pending = useLeavingWatch<{ id: string; target: ReadingViewTarget }>();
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
    if (!columns) {
      pending.start(
        { id, target },
        (node) => node instanceof Element && closestMatching(node, ROW_SELECTOR) !== null
      );
    }
    open(id);
  };
}

export function ReadingView({
  children,
  onBack,
  row,
  viewRef,
}: {
  children: ReactNode;
  onBack: () => void;
  row: InboxListRow;
  viewRef: RefCallback<HTMLDivElement>;
}): ReactNode {
  return (
    <div
      className="grid min-h-0 min-w-0 flex-1 grid-rows-[auto_minmax(0,1fr)] gap-2"
      data-inbox-reading-row={rowId(row)}
      data-testid="inbox-reading-view"
      ref={viewRef}
    >
      <div className="flex items-center">
        <button
          aria-label="Back to the Inbox list"
          className={`inline-flex min-h-11 items-center gap-1 rounded text-sm font-medium outline-none focus-visible:ring-2 ${focusVisibleRing} ${linkText} ${linkHoverText}`}
          data-inbox-back=""
          onClick={onBack}
          type="button"
        >
          <span aria-hidden="true">←</span>
          Inbox
        </button>
      </div>
      <div className="min-h-0 min-w-0">{children}</div>
    </div>
  );
}
