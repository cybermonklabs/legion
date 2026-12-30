import { type RefObject, useLayoutEffect, useRef, useState } from "react";

import { RENDERED_DOCUMENT_VERSION } from "../../api/artifact-version";
import { focusLost } from "../../components/focus-place";
import { PRIORITY_TRIGGER_SELECTOR } from "../../components/list/priority";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { COPY_REF_SELECTOR } from "../refs/CopyRefButton";
import { closestMatching } from "../shell/roving";
import { ROW_SELECTOR } from "./inbox-row";
import { askOptionForKey } from "./option-digits";
import { openSnooze, ROW_SNOOZE_SELECTOR, type SnoozeFocus } from "./SnoozeControl";

export const PANE_SCROLLER_SELECTOR = '[data-testid="inbox-pane-scroller"]';

export const PANE_CONTENT_SELECTOR = "[data-inbox-pane-content]";
export const INBOX_REPLY_FIELD_SELECTOR =
  '[data-inbox-thread-body] textarea[aria-label="Reply"], [data-inbox-agent-composer] textarea';

export type ApprovalKeyAction = "approve" | "request-changes";
export const PANE_APPROVAL_VERSION = "data-inbox-approval-version";
export const PANE_APPROVAL_REVISION = "data-inbox-approval-revision";
const PANE_APPROVAL_VERSION_SELECTOR = `[${PANE_APPROVAL_VERSION}]`;

export function renderedApprovalVersion(view: Element | null): string | undefined {
  const request = view?.querySelector(PANE_APPROVAL_VERSION_SELECTOR);
  const version = request?.getAttribute(PANE_APPROVAL_VERSION);
  if (version == null) return undefined;
  const rendered = request
    ?.querySelector(`[${RENDERED_DOCUMENT_VERSION}]`)
    ?.getAttribute(RENDERED_DOCUMENT_VERSION);
  return version === rendered ? version : undefined;
}

export function approvalButtonSelector(action: ApprovalKeyAction): string {
  const button = `[data-approval-action="${action}"]:not([aria-disabled="true"], :disabled)`;
  return action === "approve"
    ? `${button}, [data-approval-request-approve]:not([aria-disabled="true"], :disabled)`
    : button;
}

export type ReadingViewTarget =
  | { readonly kind: "answer" }
  | { readonly kind: "copy-ref" }
  | { readonly kind: "option"; readonly key: string }
  | { readonly kind: "priority" }
  | { readonly kind: "reply" }
  | {
      readonly kind: ApprovalKeyAction;
      readonly revision: string | null;
      readonly version: number;
    }
  | { readonly kind: "scroller" }
  | { readonly kind: "snooze"; readonly origin?: SnoozeFocus };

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
    case "scroller":
      return scroller();
    case "snooze": {
      const element = view.querySelector<HTMLElement>(ROW_SNOOZE_SELECTOR);
      return element === null ? null : { press: element };
    }
    case "reply": {
      const field = view.querySelector<HTMLElement>(INBOX_REPLY_FIELD_SELECTOR);
      return field === null ? null : { focus: field };
    }
    case "priority": {
      const element = view.querySelector<HTMLElement>(PRIORITY_TRIGGER_SELECTOR);
      return element === null ? null : { press: element };
    }
    case "approve":
    case "request-changes": {
      const version = renderedApprovalVersion(view);
      if (version === undefined) return null;
      if (version !== String(target.version)) return scroller();
      const revision = view
        .querySelector(PANE_APPROVAL_VERSION_SELECTOR)
        ?.getAttribute(PANE_APPROVAL_REVISION);
      if (revision !== target.revision) return scroller();
      const button = view.querySelector<HTMLElement>(approvalButtonSelector(target.kind));
      return button === null ? null : { press: button };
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
          ? `[data-ask-card="${CSS.escape(card)}"] [data-ask-answer]`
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
      if ("press" in landing) {
        reach(landing.press, (control) => {
          if (want.target.kind === "snooze" && want.target.origin !== undefined) {
            openSnooze(control, want.target.origin);
          } else {
            control.click();
          }
        });
      } else {
        reach(landing.focus, (stop) => stop.focus({ preventScroll: true }));
      }
      return true;
    };
    if (land()) return;
    const observer = new MutationObserver(() => {
      if (land()) observer.disconnect();
    });
    observer.observe(view, {
      attributeFilter: [
        "aria-disabled",
        "disabled",
        PANE_APPROVAL_REVISION,
        PANE_APPROVAL_VERSION,
        RENDERED_DOCUMENT_VERSION,
      ],
      childList: true,
      subtree: true,
    });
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
