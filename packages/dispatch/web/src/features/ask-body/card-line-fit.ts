import { createRef, type RefObject, useLayoutEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

/**
 * The elements of an ask card's line (`AskHeader.tsx`'s `CardAskHeader`) whose sizes choose its
 * layout, each set by the header's own `ref`.
 */
export interface CardLineParts {
  /** Who asked and when (`[data-ask-card-asked]`): its least width is the line's floor for the
   *  name, a session's state mark, host control, attribution and live link, and the time.
   *  Its measured min-content width includes the currently shown badge wrapper. */
  readonly asked: RefObject<HTMLSpanElement | null>;
  /** The badge's wrapper after the time: the algorithm subtracts its outer width from the
   *  measured `asked` min-content width before adding the widest state's outer width (`sizes`). */
  readonly badge: RefObject<HTMLSpanElement | null>;
  /** The state label's dot where no kind leads, which the wide line draws in the label/copy
   *  group and the narrow rows take out (`AskHeader`'s `LineLayout.labelDot`). */
  readonly dot: RefObject<HTMLSpanElement | null>;
  /** The line's end (`[data-ask-card-end]`). */
  readonly end: RefObject<HTMLDivElement | null>;
  /** A box that wears the wide line's gap after the kind (`AskHeader`'s `KIND_GAP`). */
  readonly gap: RefObject<HTMLSpanElement | null>;
  /** The kind, where it leads the line. */
  readonly kind: RefObject<HTMLSpanElement | null>;
  /** The state label and the copy control. */
  readonly label: RefObject<HTMLSpanElement | null>;
  /** The room the label and the copy control float over on the wide line, whose margin is the
   *  gap before them there. */
  readonly room: RefObject<HTMLSpanElement | null>;
  /** Every state of the rewrite badge in its wrapper, as wide as the widest
   *  (`RewriteBadgeSizes`). */
  readonly sizes: RefObject<HTMLSpanElement | null>;
  /** The line's sizes: as wide as the end, out of its flow, and laid out only from 32rem of ask
   *  body (`AskHeader`'s `LINE_SIZES`). */
  readonly strip: RefObject<HTMLSpanElement | null>;
}

/** How far the line's need may pass its width and still be read as fitting: under the 1/64 px
 *  a layout places a box's edges on, and over what summing their floating-point values loses. */
const ROUNDING = 1 / 128;

/** A length `getComputedStyle` gives in px, and 0 for `normal`. */
function px(length: string): number {
  return Number.parseFloat(length) || 0;
}

/**
 * What `read` answers with each element laid out by the inline styles `writes` gives it, each
 * element's `style` attribute put back as it was before anything is painted.
 */
function withStyles<T>(
  writes: readonly (readonly [HTMLElement, Readonly<Record<string, string>>])[],
  read: () => T
): T {
  const kept = writes.map(([element]) => element.getAttribute("style"));
  try {
    for (const [element, style] of writes) {
      for (const [property, value] of Object.entries(style)) {
        element.style.setProperty(property, value);
      }
    }
    return read();
  } finally {
    for (const [index, [element]] of writes.entries()) {
      const style = kept[index];
      if (style === null || style === undefined) element.removeAttribute("style");
      else element.setAttribute("style", style);
    }
  }
}

/**
 * Whether the line's wide layout cannot hold every part at once, read from `parts`; undefined
 * where the line is not laid out - under a hidden ancestor - so there is nothing to read and the
 * choice stands. Below 32rem of ask body the line's sizes are not laid out (`strip`) and the
 * container's own narrow rows stand, so the answer is false.
 *
 * The need is the line's parts side by side at their least: where a kind leads, the kind at its
 * widest and the gap after it, who asked and when at its least width without the badge that
 * shows now, the widest badge state with its wrapper's margins, and the label/copy group with
 * the room's margin before it; where none leads, who asked and when, the widest badge, the end's
 * column gap and the label/copy group. Each is read at the size the page draws it, a touch
 * floor's 44 px boxes included, and none depends on the layout chosen or on the badge shown:
 * the kind, who asked and when and the label/copy group are read at their intrinsic widths, the
 * label/copy group with the state label's dot drawn as the wide line draws it (`dot`), so the
 * narrow rows, which take that dot out, read the wide line's group too.
 */
function overflows(parts: CardLineParts, led: boolean): boolean | undefined {
  const asked = parts.asked.current;
  const end = parts.end.current;
  const strip = parts.strip.current;
  if (asked === null || end === null || strip === null) return false;
  if (asked.getBoundingClientRect().width === 0) return undefined;
  if (strip.getClientRects().length === 0) return false;
  const width = strip.getBoundingClientRect().width;
  // The badge that shows now is in who asked's least width, and the widest state stands in for
  // it; a wrapper with nothing in it, or hidden, has no box and takes no width.
  const badge = parts.badge.current;
  let shown = 0;
  if (badge !== null && badge.getClientRects().length > 0) {
    const style = getComputedStyle(badge);
    shown = badge.getBoundingClientRect().width + px(style.marginLeft) + px(style.marginRight);
  }
  const badges = parts.sizes.current?.getBoundingClientRect().width ?? 0;
  const kind = led ? parts.kind.current : null;
  const gap = parts.gap.current;
  const label = parts.label.current;
  const dot = parts.dot.current;
  const room = parts.room.current;
  const writes: [HTMLElement, Readonly<Record<string, string>>][] = [
    [asked, { flex: "none", width: "min-content" }],
  ];
  if (kind !== null) writes.push([kind, { flex: "none", width: "max-content" }]);
  if (label !== null) writes.push([label, { flex: "none", width: "max-content" }]);
  // The wide line's own display of the dot (`UNLED.labelDot`), which the narrow rows hide.
  if (dot !== null) writes.push([dot, { display: "contents" }]);
  const [least, widest, labelWidth] = withStyles(writes, (): [number, number, number] => [
    asked.getBoundingClientRect().width,
    kind?.getBoundingClientRect().width ?? 0,
    label?.getBoundingClientRect().width ?? 0,
  ]);
  // What stands beside who asked and when: the kind's gap after it, then the room the
  // label/copy group is drawn over, with the room's margin; or, with no kind, the end's column
  // gap and the label/copy group in the end's own flow.
  const beside = led
    ? (kind === null || gap === null ? 0 : px(getComputedStyle(gap).marginRight)) +
      (room === null ? 0 : labelWidth + px(getComputedStyle(room).marginLeft))
    : label === null
      ? 0
      : labelWidth + px(getComputedStyle(end).columnGap);
  return widest + least - shown + badges + beside - width > ROUNDING;
}

/** What `useCardLineFit` answers: whether the line takes its narrow rows from 32rem too, and
 *  the parts whose sizes say so, which the header sets by its own refs. */
export interface CardLineFit {
  readonly parts: CardLineParts;
  readonly stacked: boolean;
}

/**
 * Whether an ask card's line takes its narrow rows from 32rem of ask body too. Only a line its
 * host hands the rewrite badge (`badged`), which draws nothing before Rewrite, makes the choice:
 * there the line is wide only where it holds the kind, who asked and when at its least, the
 * widest state of the badge and the label/copy group (`overflows`). A line handed no badge - an
 * approval request's - keeps the container's own layout. The choice is read before the first
 * paint, from sizes that depend neither on it nor on which badge shows, so no badge state, no
 * Original toggle and no hidden badge changes it, and a change of the choice is never read back
 * as a reason to change it again.
 *
 * It is read again where what it reads can change: a size the `ResizeObserver` watches; a text
 * or a part of the line coming or going - a name, a time, a label - which the `MutationObserver`
 * of the end's children and text sees, and which the reading's own `style` writes are not; the
 * touch floor's condition; and a typeface that loaded. Each answer is drawn before the frame is
 * painted, and only where it differs from the choice in force.
 */
export function useCardLineFit({ badged, led }: { badged: boolean; led: boolean }): CardLineFit {
  const [parts] = useState<CardLineParts>(() => ({
    asked: createRef<HTMLSpanElement>(),
    badge: createRef<HTMLSpanElement>(),
    dot: createRef<HTMLSpanElement>(),
    end: createRef<HTMLDivElement>(),
    gap: createRef<HTMLSpanElement>(),
    kind: createRef<HTMLSpanElement>(),
    label: createRef<HTMLSpanElement>(),
    room: createRef<HTMLSpanElement>(),
    sizes: createRef<HTMLSpanElement>(),
    strip: createRef<HTMLSpanElement>(),
  }));
  const [stacked, setStacked] = useState(false);
  const chosen = useRef(false);
  useLayoutEffect(() => {
    const end = parts.end.current;
    const strip = parts.strip.current;
    // A line with no badge keeps the container's layout, and so does a DOM that no style sheet
    // lays out - the unit suite's, where the sizes stand in the line's flow - which has no sizes
    // to read and no touch floor to watch. A line that stops drawing a badge gives up a choice
    // of the narrow rows it made while it drew one.
    if (
      !badged ||
      end === null ||
      strip === null ||
      getComputedStyle(strip).position !== "absolute"
    ) {
      if (chosen.current) {
        chosen.current = false;
        setStacked(false);
      }
      return;
    }
    const choose = (flush: boolean) => {
      const next = overflows(parts, led);
      if (next === undefined || next === chosen.current) return;
      chosen.current = next;
      if (flush) flushSync(() => setStacked(next));
      else setStacked(next);
    };
    const refit = () => choose(true);
    const sizes = new ResizeObserver(refit);
    let watched: readonly Element[] = [];
    // The boxes whose size the choice reads and that no choice resizes, so no answer to one of
    // them resizes another in the frame it is drawn in: the sizes (the end's width, and from
    // 32rem every badge state's), the state label and the copy control.
    const watchSizes = () => {
      const label = parts.label.current;
      const boxes = [
        strip,
        parts.sizes.current,
        label?.querySelector("[data-ask-state-label]"),
        label?.querySelector("[data-copy-ref] button"),
      ].filter((box): box is Element => box !== null && box !== undefined);
      if (boxes.length === watched.length && boxes.every((box, at) => box === watched[at])) return;
      sizes.disconnect();
      for (const box of boxes) sizes.observe(box);
      watched = boxes;
    };
    watchSizes();
    const contents = new MutationObserver(() => {
      watchSizes();
      choose(true);
    });
    contents.observe(end, { characterData: true, childList: true, subtree: true });
    // The touch floor's own condition, as `styles.css` writes it for the 44 px it gives every
    // button and link - the host control and the live link among them - and for the copy
    // control's box (`--copy-box`). It can change, by a coarse pointer coming or going or by the
    // window crossing 80rem, with no box watched above changing size: below 48rem, or wherever
    // a box's own size is 44 px too, the copy control keeps its box, and the host control and the
    // live link are watched by no observer, since the choice resizes them.
    const touchFloor = window.matchMedia("(width < 80rem) and (any-pointer: coarse)");
    touchFloor.addEventListener("change", refit);
    document.fonts.addEventListener("loadingdone", refit);
    // In a layout effect, the update is drawn before the first paint.
    choose(false);
    return () => {
      sizes.disconnect();
      contents.disconnect();
      touchFloor.removeEventListener("change", refit);
      document.fonts.removeEventListener("loadingdone", refit);
    };
  }, [badged, led, parts]);
  return { parts, stacked };
}
