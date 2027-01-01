import {
  type CSSProperties,
  type ReactNode,
  type RefCallback,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import type { OpenAskOwner } from "../../api/types";
import { putTheBoxAt } from "../../features/doc/readers-place";
import { AskOwnerLink, InboxOwnerLink, ThreadOwnerLine } from "../../features/inbox/AskOwnerLink";
import { keepAnswerVisible, theAnswerKeeperMovedIt } from "../../features/inbox/answer-place";
import { type InboxListRow, rowId } from "../../features/inbox/list-row";
import { takeSectionPlacement } from "../../features/inbox/pane-placement";
import { PhoneBackButton, PhoneShape, phoneControl } from "../../features/inbox/phone-controls";
import { ReadingViewSlotsContext, StripMarkHost } from "../../features/inbox/reading-view-slots";
import { type KeyboardWrites, useKeyboardFrame } from "../../features/shell/useKeyboardFit";
import { canvasText } from "../../theme/shell-classes";
import { usePaintMark } from "../list/paint-mark";
import { PANE_SCROLLER_SELECTOR } from "./ReadingView";

interface ReadingViewSteps {
  readonly next: ((event: Event) => void) | undefined;
  readonly previous: ((event: Event) => void) | undefined;
}

export interface ReadingItem {
  readonly id: string;
  readonly kind: "item";
  readonly owner: OpenAskOwner;
}

function ReadingViewTitle({ row }: { row: InboxListRow | ReadingItem }): ReactNode {
  const mark = usePaintMark("inbox-content");
  return (
    <div
      className={`flex items-center text-sm ${row.kind === "thread" ? "flex-1 min-w-0" : "flex-auto"}`}
      data-inbox-reading-title=""
    >
      {row.kind === "ask" ? (
        <InboxOwnerLink ask={row.ask} cardTitle elementTiming={mark} fitStrip rowOwner={false} />
      ) : row.kind === "answered" || row.kind === "item" ? (
        <AskOwnerLink
          cardTitle
          elementTiming={mark}
          fitStrip
          owner={row.kind === "item" ? row.owner : row.answered.entries[0].owner}
        />
      ) : (
        <ThreadOwnerLine
          cardTitle
          className="min-w-0 truncate text-sm font-semibold"
          elementTiming={mark}
          thread={row.thread}
        />
      )}
    </div>
  );
}

function keepTypingInView(): KeyboardWrites {
  let frame = 0;
  return {
    clear: () => cancelAnimationFrame(frame),
    write: (typing) => {
      if (!typing) return;
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(() => {
        const box = document.activeElement;
        if (box instanceof HTMLTextAreaElement) keepAnswerVisible(box);
      });
    },
  };
}

const STRIP_HEIGHT = 44;
const SCROLL_SLACK = 4;

interface ScreenBleed {
  readonly left: number;
  readonly right: number;
}

function useScreenBleed(view: HTMLElement | null): ScreenBleed | undefined {
  const [bleed, setBleed] = useState<ScreenBleed>();
  useLayoutEffect(() => {
    const frame = view?.parentElement;
    if (frame === null || frame === undefined) {
      setBleed(undefined);
      return;
    }
    const measure = () => {
      const box = frame.getBoundingClientRect();
      const left = Math.max(0, Math.round(box.left));
      const right = Math.max(0, Math.round(document.documentElement.clientWidth - box.right));
      setBleed((was) => (was?.left === left && was.right === right ? was : { left, right }));
    };
    measure();
    const resized = new ResizeObserver(measure);
    resized.observe(frame);
    window.addEventListener("resize", measure);
    return () => {
      resized.disconnect();
      window.removeEventListener("resize", measure);
    };
  }, [view]);
  return bleed;
}

export function PhoneReadingView({
  backLabel,
  children,
  itemControlsHost,
  onBack,
  row,
  selectionShown,
  strip = true,
  steps,
  viewRef,
}: {
  backLabel?: string;
  children: ReactNode;
  itemControlsHost: HTMLSpanElement | null;
  onBack?: () => void;
  row: InboxListRow | ReadingItem;
  selectionShown: boolean;
  strip?: boolean;
  steps: ReadingViewSteps;
  viewRef?: RefCallback<HTMLDivElement>;
}): ReactNode {
  const id = row.kind === "item" ? row.id : rowId(row);
  const [mark, setMark] = useState<HTMLElement | null>(null);
  const [stripHiddenFor, setStripHiddenFor] = useState<string | undefined>(undefined);
  const stripHidden = stripHiddenFor === id;
  useLayoutEffect(() => {
    if (!strip || selectionShown) setStripHiddenFor(undefined);
  }, [selectionShown, strip]);
  const body = useRef<HTMLDivElement>(null);
  const [view, setView] = useState<HTMLDivElement | null>(null);
  const bleed = useScreenBleed(strip ? view : null);
  const holdView = useCallback(
    (element: HTMLDivElement | null) => {
      setView(element);
      viewRef?.(element);
    },
    [viewRef]
  );
  const bledView: CSSProperties | undefined =
    strip && bleed !== undefined
      ? { marginLeft: -bleed.left, marginRight: -bleed.right }
      : undefined;
  const bledStrip: CSSProperties | undefined =
    bleed === undefined ? undefined : { paddingLeft: bleed.left, paddingRight: bleed.right };
  useKeyboardFrame(body, strip, keepTypingInView);
  useEffect(() => {
    if (!strip || selectionShown) return;
    const element = body.current;
    if (element === null) return;
    let last = element.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR)?.scrollTop ?? 0;
    const onScroll = (event: Event) => {
      const scroller = event.target;
      if (!(scroller instanceof HTMLElement) || !scroller.matches(PANE_SCROLLER_SELECTOR)) return;
      const top = scroller.scrollTop;
      const moved = top - last;
      last = top;
      if (theAnswerKeeperMovedIt(scroller) || takeSectionPlacement(scroller)) return;
      if (top <= STRIP_HEIGHT || moved < -SCROLL_SLACK) {
        setStripHiddenFor(undefined);
      } else if (moved > SCROLL_SLACK) {
        setStripHiddenFor(id);
      }
    };
    const onFocus = (event: FocusEvent) => {
      if (event.target instanceof HTMLTextAreaElement) setStripHiddenFor(undefined);
    };
    element.addEventListener("scroll", onScroll, { capture: true, passive: true });
    element.addEventListener("focusin", onFocus);
    return () => {
      element.removeEventListener("scroll", onScroll, { capture: true });
      element.removeEventListener("focusin", onFocus);
    };
  }, [id, selectionShown, strip]);
  const step = (go: ((event: Event) => void) | undefined) =>
    go === undefined
      ? undefined
      : (event: { nativeEvent: Event }) => {
          const scroller = body.current?.querySelector<HTMLElement>(PANE_SCROLLER_SELECTOR);
          if (scroller !== null && scroller !== undefined) putTheBoxAt(scroller, 0);
          go(event.nativeEvent);
        };
  const previous = step(steps.previous);
  const next = step(steps.next);
  const itemControls = (
    <>
      {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's Previous item button, moved unchanged from features/inbox; the design check reads a moved file as new */}
      <button
        aria-disabled={previous === undefined || undefined}
        aria-label="Previous item"
        className={phoneControl}
        data-inbox-previous=""
        onClick={previous}
        type="button"
      >
        <PhoneShape shape="previous" />
      </button>
      {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's Next item button, moved unchanged from features/inbox; the design check reads a moved file as new */}
      <button
        aria-disabled={next === undefined || undefined}
        aria-label="Next item"
        className={phoneControl}
        data-inbox-next=""
        onClick={next}
        type="button"
      >
        <PhoneShape shape="next" />
      </button>
    </>
  );
  return (
    <div
      className={
        strip
          ? // biome-ignore lint/plugin/literal-style: cancels main's 20 px phone page gutter (app.tsx px-5) so the reading strip spans the screen
            "relative -mx-5 grid min-h-0 min-w-0 flex-1 grid-cols-[minmax(0,1fr)] grid-rows-[minmax(0,1fr)] overflow-hidden"
          : "contents"
      }
      data-inbox-reading-row={strip ? id : undefined}
      data-testid={onBack === undefined ? undefined : "inbox-reading-view"}
      ref={holdView}
      style={bledView}
    >
      {!strip || selectionShown ? null : (
        <div
          // biome-ignore lint/plugin/literal-style: the strip's 20 px inset is main's phone page gutter (app.tsx px-5), so Back stands where the page's text starts; z-10 is main's strip layer
          className={`pointer-events-none absolute inset-x-0 top-0 z-10 flex h-11 min-w-0 items-center gap-2 px-5 transition-transform duration-200 [&>*]:pointer-events-auto ${canvasText} ${stripHidden ? "-translate-y-full focus-within:translate-y-0" : ""}`}
          data-inbox-reading-bar=""
          data-inbox-strip-hidden={stripHidden ? "" : undefined}
          style={bledStrip}
        >
          {onBack === undefined ? null : <PhoneBackButton label={backLabel} onBack={onBack} />}
          <ReadingViewTitle row={row} />
          <span className="flex shrink-0 items-center gap-1 empty:hidden" ref={setMark} />
          {itemControls}
        </div>
      )}
      {(!strip || selectionShown) && itemControlsHost !== null
        ? createPortal(itemControls, itemControlsHost)
        : null}
      <div
        className={
          !strip
            ? "contents"
            : selectionShown
              ? "min-h-0 min-w-0"
              : "min-h-0 min-w-0 [--inbox-strip-height:--spacing(11)] [&_[data-testid=inbox-pane-scroller]]:scroll-pt-(--inbox-strip-height) [&_[data-testid=inbox-pane-scroller]]:pt-(--inbox-strip-height)"
        }
        ref={body}
      >
        {strip ? (
          <ReadingViewSlotsContext value={true}>
            <StripMarkHost value={mark}>{children}</StripMarkHost>
          </ReadingViewSlotsContext>
        ) : (
          children
        )}
      </div>
    </div>
  );
}
