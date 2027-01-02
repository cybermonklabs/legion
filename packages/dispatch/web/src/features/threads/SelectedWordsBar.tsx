import { TextButton } from "@legion/design/ui";
import { activateOnTouch } from "@legion/proof-editor/display";
import { type ReactNode, useEffect, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

import { floatLayer } from "../../components/float-layer";
import { type SelectionEnds, sameWords, selectionEnds } from "../../components/selection-ends";
import { keyTokens, useActionKeys } from "../../hooks/keymap";
import {
  selectionBarBg,
  selectionBarButtonHoverBg,
  selectionBarKey,
  selectionBarShadow,
  selectionBarText,
} from "../../theme/classes";
import {
  onTextQuotable,
  type QuotableSelection,
  quotableSelection,
  quoteSelection,
  useQuoteTarget,
} from "./quote-reply";
import { useSelectionKeysInModals } from "./selection-keys-in-modals";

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

let asideFrom: SelectionEnds | null = null;
const redraws = new Set<() => void>();

export function stepAsideFromSelection(): void {
  asideFrom = selectionEnds();
  for (const redraw of redraws) redraw();
}

function forgetOtherWords(): void {
  if (!sameWords(selectionEnds(), asideFrom)) asideFrom = null;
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
  hotkey,
  label,
  onPress,
  touch,
}: {
  hotkey: string | undefined;
  label: string;
  onPress: () => void;
  touch: boolean;
}): ReactNode {
  return (
    <span className="flex">
      <TextButton
        corner="full"
        data-selection-action={label}
        onClick={onPress}
        onTouchEnd={(event) => activateOnTouch(event.nativeEvent, event.currentTarget, onPress)}
        tone="inherit"
        wrap
      >
        <span
          className={`flex items-center gap-1 rounded-full wrap-normal ${touch ? "min-h-11 px-3 text-sm" : "min-h-5 px-1"} ${selectionBarButtonHoverBg}`}
        >
          {label}
          {hotkey === undefined ? null : (
            <kbd
              className={`min-w-4 rounded-md px-1 text-center font-mono text-xs font-medium ${selectionBarKey}`}
            >
              {keyTokens(hotkey).join(" ")}
            </kbd>
          )}
        </span>
      </TextButton>
    </span>
  );
}

export function SelectedWordsBar(): ReactNode {
  useSelectionKeysInModals();
  const [shown, setShown] = useState<{ selection: QuotableSelection; touch: boolean } | null>(null);
  const barRef = useRef<HTMLDivElement>(null);
  const quoteKey = useActionKeys("global.quote-reply")[0];
  const defineKey = useActionKeys("global.define-selected-ask-words")[0];

  useEffect(() => {
    let pointerDown = false;
    let pointerType: string | null = null;
    let timer: number | undefined;
    const touch = () =>
      pointerType === "touch" ||
      (pointerType === null && window.matchMedia?.("(pointer: coarse)").matches === true);
    const read = () => {
      timer = undefined;
      forgetOtherWords();
      const selection = asideFrom !== null || pointerDown ? null : quotableSelection();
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
    const stopWatching = onTextQuotable(() => {
      if (quotableSelection() !== null) schedule();
    });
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
      stopWatching();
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
      className={`fixed ${floatLayer("selection", selection.words)} flex w-max max-w-[calc(100vw-24px)] flex-wrap items-center justify-center gap-1 rounded-full border px-2 py-1 text-xs ${selectionBarBg} ${selectionBarShadow} ${selectionBarText} ${
        touch
          ? "bottom-[calc(env(safe-area-inset-bottom,0px)+12px)] left-1/2 -translate-x-1/2"
          : "xl:any-pointer-coarse:py-3"
      }`}
      data-selection-bar=""
      onPointerDown={(event) => event.preventDefault()}
      ref={barRef}
      role="toolbar"
      style={touch ? undefined : { left: -9999, top: -9999 }}
    >
      <BarButton hotkey={quoteKey} label="Quote reply" onPress={quoteSelection} touch={touch} />
      {define === undefined ? null : (
        <BarButton hotkey={defineKey} label="Define" onPress={define} touch={touch} />
      )}
    </div>,
    document.body
  );
}
