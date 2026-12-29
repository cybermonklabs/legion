import {
  type CSSProperties,
  type ReactNode,
  type RefCallback,
  type RefObject,
  useCallback,
  useEffect,
  useId,
  useImperativeHandle,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import type { OpenAskOwner } from "../../api/types";
import { usePanelDismiss } from "../../components/usePanelDismiss";
import { canvasText, card } from "../../theme/shell-classes";
import { putTheBoxAt } from "../doc/readers-place";
import { type KeyboardWrites, useKeyboardFrame } from "../shell/useKeyboardFit";
import { AskOwnerLink, InboxOwnerLink, ThreadOwnerLine } from "./AskOwnerLink";
import { keepAnswerVisible, theAnswerKeeperMovedIt } from "./answer-place";
import { type InboxListRow, rowId } from "./list-row";
import { thePlacementLeftItThere } from "./pane-placement";
import { PhoneBackButton, PhoneShape, phoneControl } from "./phone-controls";
import { PANE_SCROLLER_SELECTOR } from "./ReadingView";
import { ReadingViewSlotsContext } from "./reading-view-slots";

interface ReadingViewSteps {
  readonly next: ((event: Event) => void) | undefined;
  readonly previous: ((event: Event) => void) | undefined;
}

export interface PhoneMore {
  readonly reach: (element: HTMLElement, act: (element: HTMLElement) => void) => void;
}

export interface ReadingItem {
  readonly id: string;
  readonly kind: "item";
  readonly owner: OpenAskOwner;
}

function ReadingViewTitle({ row }: { row: InboxListRow | ReadingItem }): ReactNode {
  return (
    <div
      className={`flex items-center text-sm ${row.kind === "thread" ? "flex-1 min-w-0" : "flex-auto"}`}
      data-inbox-reading-title=""
    >
      {row.kind === "ask" ? (
        <InboxOwnerLink ask={row.ask} elementTiming="inbox-content" fitStrip rowOwner={false} />
      ) : row.kind === "answered" || row.kind === "item" ? (
        <AskOwnerLink
          elementTiming="inbox-content"
          fitStrip
          owner={row.kind === "item" ? row.owner : row.answered.entries[0].owner}
        />
      ) : (
        <ThreadOwnerLine
          className="min-w-0 truncate text-sm font-semibold"
          elementTiming="inbox-content"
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

export function PhoneReadingView({
  backLabel,
  children,
  itemControlsHost,
  more,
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
  more: RefObject<PhoneMore | null>;
  onBack?: () => void;
  row: InboxListRow | ReadingItem;
  selectionShown: boolean;
  strip?: boolean;
  steps: ReadingViewSteps;
  viewRef?: RefCallback<HTMLDivElement>;
}): ReactNode {
  const id = row.kind === "item" ? row.id : rowId(row);
  const menuId = useId();
  const [mark, setMark] = useState<HTMLElement | null>(null);
  const [menu, setMenu] = useState<HTMLElement | null>(null);
  const [menuFor, setMenuFor] = useState<string | undefined>(undefined);
  const menuOpen = strip && menuFor === id;
  const [stripHiddenFor, setStripHiddenFor] = useState<string | undefined>(undefined);
  const stripHidden = stripHiddenFor === id && !menuOpen;
  const openMenu = useCallback(() => {
    setMenuFor(id);
    setStripHiddenFor(undefined);
  }, [id]);
  const closeMenu = useCallback(() => setMenuFor(undefined), []);
  useLayoutEffect(() => {
    if (!strip || selectionShown) {
      closeMenu();
      setStripHiddenFor(undefined);
    }
  }, [closeMenu, selectionShown, strip]);
  useLayoutEffect(() => {
    setStripHiddenFor(undefined);
  }, [id]);
  const panelRef = useRef<HTMLElement | null>(null);
  const menuRef = useCallback((node: HTMLDivElement | null) => {
    panelRef.current = node;
    setMenu(node);
  }, []);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const onMenuOpenChange = useCallback(
    (open: boolean) => (open ? openMenu() : closeMenu()),
    [closeMenu, openMenu]
  );
  const holdPanels = usePanelDismiss({
    onOpenChange: onMenuOpenChange,
    open: menuOpen,
    panelRef,
    triggerRef,
  });
  const slots = useMemo(
    () => ({ closeMenu, holdPanels, mark, menu }),
    [closeMenu, holdPanels, mark, menu]
  );
  const afterShown = useRef<(() => void) | null>(null);
  useImperativeHandle(
    more,
    () => ({
      reach: (element, act) => {
        if (menuOpen || panelRef.current?.contains(element) !== true) {
          act(element);
          return;
        }
        afterShown.current = () => act(element);
        openMenu();
      },
    }),
    [menuOpen, openMenu]
  );
  useLayoutEffect(() => {
    const then = afterShown.current;
    if (!menuOpen || then === null) return;
    afterShown.current = null;
    then();
  }, [menuOpen]);
  const body = useRef<HTMLDivElement>(null);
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
      if (theAnswerKeeperMovedIt(scroller)) return;
      const placed = thePlacementLeftItThere(scroller);
      if (top <= STRIP_HEIGHT || moved < -SCROLL_SLACK) {
        setStripHiddenFor(undefined);
      } else if (moved > SCROLL_SLACK && !placed) {
        setStripHiddenFor(id);
        setMenuFor(undefined);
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
      {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged */}
      <button
        aria-label="Previous item"
        className={phoneControl}
        data-inbox-previous=""
        disabled={previous === undefined}
        onClick={previous}
        type="button"
      >
        <PhoneShape shape="previous" />
      </button>
      {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged */}
      <button
        aria-label="Next item"
        className={phoneControl}
        data-inbox-next=""
        disabled={next === undefined}
        onClick={next}
        type="button"
      >
        <PhoneShape shape="next" />
      </button>
      {/* biome-ignore lint/plugin/native-control: INFRA-8370 R4 legacy: main's native control; the design Button takes no className and only a string child, so it cannot draw this control unchanged */}
      <button
        aria-controls={menuId}
        aria-expanded={menuOpen}
        aria-label="More"
        className={phoneControl}
        data-inbox-more=""
        onClick={menuOpen ? closeMenu : openMenu}
        ref={triggerRef}
        type="button"
      >
        <PhoneShape shape="more" />
      </button>
    </>
  );
  return (
    <div
      className={
        strip
          ? "relative grid min-h-0 min-w-0 flex-1 grid-cols-[minmax(0,1fr)] grid-rows-[minmax(0,1fr)] overflow-hidden"
          : "contents"
      }
      data-inbox-reading-row={strip ? id : undefined}
      data-testid={onBack === undefined ? undefined : "inbox-reading-view"}
      ref={viewRef}
    >
      {!strip || selectionShown ? null : (
        <div
          // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open
          className={`absolute inset-x-0 top-0 z-10 flex h-11 min-w-0 items-center gap-1 transition-transform duration-200 ${canvasText} ${stripHidden ? "-translate-y-full focus-within:translate-y-0" : ""}`}
          data-inbox-reading-bar=""
          data-inbox-strip-hidden={stripHidden ? "" : undefined}
        >
          {onBack === undefined ? null : <PhoneBackButton label={backLabel} onBack={onBack} />}
          <ReadingViewTitle row={row} />
          <span className="flex shrink-0 items-center gap-1 empty:hidden" ref={setMark} />
          {itemControls}
        </div>
      )}
      {strip && selectionShown && itemControlsHost !== null
        ? createPortal(itemControls, itemControlsHost)
        : null}
      {}
      <div
        // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open
        className={`absolute inset-x-0 ${selectionShown ? "top-0" : "top-11"} z-20 max-h-[calc(100%-3rem)] overflow-y-auto rounded-xl border p-3 shadow-lg ${card}`}
        data-inbox-more-menu=""
        hidden={!menuOpen}
        id={menuId}
        ref={menuRef}
        tabIndex={-1}
      />
      <div
        className={
          !strip
            ? "contents"
            : selectionShown
              ? "min-h-0 min-w-0"
              : "min-h-0 min-w-0 [&_[data-testid=inbox-pane-scroller]]:pt-(--phone-strip) [&_[data-testid=inbox-pane-scroller]]:scroll-pt-(--phone-strip)"
        }
        ref={body}
        style={{ "--phone-strip": `${STRIP_HEIGHT}px` } as CSSProperties}
      >
        <ReadingViewSlotsContext value={strip ? slots : null}>{children}</ReadingViewSlotsContext>
      </div>
    </div>
  );
}
