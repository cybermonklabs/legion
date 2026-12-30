import { type ReactNode, useEffect, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

import { floatLayer } from "../../components/float-layer";
import {
  selectionBarBg,
  selectionBarButtonHoverBg,
  selectionBarKey,
  selectionBarShadow,
  selectionBarText,
} from "../../theme/classes";
import { keyText } from "../shell/key-text";
import { useActionKeys } from "../shell/keymap";
import {
  type QuotableSelection,
  quotableSelection,
  quoteSelection,
  useQuoteTarget,
} from "./quote-reply";

const MARGIN = 12;
const GAP = 4;
const TOUCH_SETTLE_MS = 400;

export function QuotableText({
  children,
  onQuote,
}: {
  children: ReactNode;
  onQuote: ((blocks: readonly string[]) => void) | undefined;
}): ReactNode {
  const ref = useRef<HTMLDivElement>(null);
  useQuoteTarget(ref, onQuote === undefined ? null : { quote: onQuote });
  return (
    <div className="contents" ref={ref}>
      {children}
    </div>
  );
}

let asideFrom: Range | null = null;
const redraws = new Set<() => void>();

export function stepAsideFromSelection(): void {
  const selection = window.getSelection();
  asideFrom = selection === null || selection.rangeCount === 0 ? null : selection.getRangeAt(0);
  for (const redraw of redraws) redraw();
}

function steppedAside(): boolean {
  const selection = window.getSelection();
  if (asideFrom === null || selection === null || selection.rangeCount === 0) return false;
  const range = selection.getRangeAt(0);
  const same =
    range.startContainer === asideFrom.startContainer &&
    range.startOffset === asideFrom.startOffset &&
    range.endContainer === asideFrom.endContainer &&
    range.endOffset === asideFrom.endOffset;
  if (!same) asideFrom = null;
  return same;
}

function place(bar: HTMLElement, { column, firstLine, rect }: QuotableSelection): void {
  const box = bar.getBoundingClientRect();
  const above = firstLine.top - box.height - GAP;
  const below = rect.bottom + GAP;
  const top =
    above >= MARGIN
      ? above
      : below + box.height <= window.innerHeight - MARGIN
        ? below
        : Math.max(MARGIN, Math.min(rect.top, window.innerHeight - box.height - MARGIN));
  const anchor = above >= MARGIN ? firstLine : rect;
  const center = (anchor.left + anchor.right) / 2;
  const minLeft = Math.max(MARGIN, column.left);
  const maxLeft = Math.min(window.innerWidth - MARGIN, column.right) - box.width;
  const left =
    minLeft <= maxLeft
      ? Math.max(minLeft, Math.min(center - box.width / 2, maxLeft))
      : Math.max(MARGIN, Math.min(center - box.width / 2, window.innerWidth - box.width - MARGIN));
  bar.style.left = `${left}px`;
  bar.style.top = `${top}px`;
}

function BarButton({
  keys,
  label,
  onPress,
  touch,
}: {
  keys: readonly string[];
  label: string;
  onPress: () => void;
  touch: boolean;
}): ReactNode {
  return (
    <button
      className={`flex items-center gap-1.5 rounded-full ${touch ? "min-h-11 px-3.5 text-sm" : "px-1.5 py-0.5"} ${selectionBarButtonHoverBg}`}
      data-selection-action={label}
      onClick={onPress}
      type="button"
    >
      {label}
      {keys.length === 0 ? null : (
        <kbd
          className={`min-w-[18px] rounded px-1 text-center font-mono text-xs leading-4 font-medium ${selectionBarKey}`}
        >
          {keys.map((key) => keyText(key)).join(" / ")}
        </kbd>
      )}
    </button>
  );
}

export function SelectedWordsBar(): ReactNode {
  const [shown, setShown] = useState<{ selection: QuotableSelection; touch: boolean } | null>(null);
  const barRef = useRef<HTMLDivElement>(null);
  const quoteKeys = useActionKeys("global.quote");
  const defineKeys = useActionKeys("global.define");

  useEffect(() => {
    let pointerDown = false;
    let pointerType: string | null = null;
    let timer: number | undefined;
    const touch = () =>
      pointerType === "touch" ||
      (pointerType === null && window.matchMedia?.("(pointer: coarse)").matches === true);
    const read = () => {
      timer = undefined;
      const selection = pointerDown || steppedAside() ? null : quotableSelection();
      setShown(selection === null ? null : { selection, touch: touch() });
    };
    const schedule = () => {
      window.clearTimeout(timer);
      timer = window.setTimeout(read, touch() && !pointerDown ? TOUCH_SETTLE_MS : 0);
    };
    const down = (event: PointerEvent) => {
      if (barRef.current?.contains(event.target as Node)) return;
      pointerType = event.pointerType;
      pointerDown = true;
      schedule();
    };
    const up = () => {
      if (!pointerDown) return;
      pointerDown = false;
      schedule();
    };
    redraws.add(read);
    document.addEventListener("selectionchange", schedule);
    document.addEventListener("pointerdown", down, true);
    document.addEventListener("pointerup", up, true);
    document.addEventListener("pointercancel", up, true);
    document.addEventListener("focusin", schedule);
    window.addEventListener("scroll", schedule, true);
    window.addEventListener("resize", schedule);
    return () => {
      window.clearTimeout(timer);
      redraws.delete(read);
      document.removeEventListener("selectionchange", schedule);
      document.removeEventListener("pointerdown", down, true);
      document.removeEventListener("pointerup", up, true);
      document.removeEventListener("pointercancel", up, true);
      document.removeEventListener("focusin", schedule);
      window.removeEventListener("scroll", schedule, true);
      window.removeEventListener("resize", schedule);
    };
  }, []);

  useLayoutEffect(() => {
    const bar = barRef.current;
    if (bar !== null && shown !== null && !shown.touch) place(bar, shown.selection);
  }, [shown]);

  if (shown === null) return null;
  const { selection, touch } = shown;
  const define = selection.define;
  return createPortal(
    <div
      aria-label="Selected words"
      // biome-ignore lint/plugin: the bar keeps its 6 px padding and gap; the scale has no such step
      className={`fixed ${floatLayer("selection", selection.words)} flex items-center gap-1.5 rounded-full border px-2 py-1.5 text-xs ${selectionBarBg} ${selectionBarShadow} ${selectionBarText} ${
        touch
          ? "bottom-[calc(env(safe-area-inset-bottom,0px)+12px)] left-1/2 max-w-[calc(100vw-24px)] -translate-x-1/2"
          : ""
      }`}
      data-selection-bar=""
      onPointerDown={(event) => event.preventDefault()}
      ref={barRef}
      role="toolbar"
      style={touch ? undefined : { left: -9999, top: -9999 }}
    >
      <BarButton keys={quoteKeys} label="Quote reply" onPress={quoteSelection} touch={touch} />
      {define === undefined ? null : (
        <BarButton keys={defineKeys} label="Define" onPress={define} touch={touch} />
      )}
    </div>,
    document.body
  );
}
