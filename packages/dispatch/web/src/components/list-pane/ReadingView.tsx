import {
  Component,
  type ReactNode,
  type RefObject,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { ROW_SELECTOR } from "../../features/inbox/inbox-row";
import { askOptionForKey } from "../../features/inbox/option-digits";
import { ROW_SNOOZE_SELECTOR } from "../../features/inbox/SnoozeControl";
import { COPY_REF_SELECTOR } from "../../features/refs/CopyRefButton";
import { closestMatching } from "../../features/shell/roving";
import { useLeavingWatch } from "../../hooks/useFocusHandOff";
import { focusLost } from "../focus-place";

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

interface AnswerFocus {
  readonly source: HTMLTextAreaElement;
  readonly selector: string;
  readonly start: number;
  readonly end: number;
  readonly direction: "backward" | "forward" | "none";
}

interface SplitFlip {
  readonly answer: AnswerFocus | undefined;
}

function focusedAnswerIn(view: HTMLElement | null): AnswerFocus | undefined {
  const source = document.activeElement;
  if (!(source instanceof HTMLTextAreaElement) || view?.contains(source) !== true) return undefined;
  const card = source.closest("[data-ask-card]")?.getAttribute("data-ask-card");
  const selector =
    card !== undefined && card !== null && source.matches("[data-ask-answer]")
      ? `[data-ask-answer-form="${CSS.escape(card)}"] [data-ask-answer]`
      : source.matches(INBOX_REPLY_BOX)
        ? INBOX_REPLY_BOX
        : undefined;
  if (selector === undefined) return undefined;
  return {
    direction: source.selectionDirection,
    end: source.selectionEnd,
    selector,
    source,
    start: source.selectionStart,
  };
}

interface AnswerFocusBeforeSplitProps {
  readonly columns: boolean;
  readonly flip: RefObject<SplitFlip | null>;
  readonly viewRef: RefObject<HTMLElement | null>;
}

class AnswerFocusBeforeSplit extends Component<
  AnswerFocusBeforeSplitProps,
  object,
  SplitFlip | null
> {
  getSnapshotBeforeUpdate({ columns }: Readonly<AnswerFocusBeforeSplitProps>): SplitFlip | null {
    if (columns === this.props.columns) return null;
    return { answer: focusedAnswerIn(this.props.viewRef.current) };
  }

  componentDidUpdate(
    _before: Readonly<AnswerFocusBeforeSplitProps>,
    _state: Readonly<object>,
    flip: SplitFlip | null
  ): void {
    if (flip !== null) this.props.flip.current = flip;
  }

  render(): ReactNode {
    return null;
  }
}

/** The focused answer box and its selection, read while the old layout is still drawn
 *  (`AnswerFocusBeforeSplit`, which this returns for the caller to draw), go to the same box in
 *  the layout the split flips to. */
export function useAnswerFocusAcrossInboxSplit(
  columns: boolean,
  openId: string | undefined,
  viewRef: RefObject<HTMLElement | null>
): ReactNode {
  const flip = useRef<SplitFlip | null>(null);
  const pending = useRef<(AnswerFocus & { readonly openId: string }) | undefined>(undefined);

  useLayoutEffect(() => {
    const flipped = flip.current;
    if (flipped !== null) {
      flip.current = null;
      pending.current =
        flipped.answer === undefined || openId === undefined
          ? undefined
          : { ...flipped.answer, openId };
    }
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
  return <AnswerFocusBeforeSplit columns={columns} flip={flip} viewRef={viewRef} />;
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
      if ("press" in landing) landing.press.click();
      else landing.focus.focus({ preventScroll: true });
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
