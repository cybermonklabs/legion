import { createRef, type RefObject, useLayoutEffect, useRef, useState } from "react";
import { flushSync } from "react-dom";

/**
 * The elements of an ask card's line (`AskHeader.tsx`'s `CardAskHeader`) whose sizes choose its
 * layout, each set by the header's own `ref`.
 */
export interface CardLineParts {
  /** Who asked and when (`[data-ask-card-asked]`), which has no box under a hidden ancestor. */
  readonly asked: RefObject<HTMLSpanElement | null>;
  /** The state label's dot where no kind leads, which the wide line draws in the label/copy
   *  group and the narrow rows take out (`AskHeader`'s `LineLayout.labelDot`). */
  readonly dot: RefObject<HTMLSpanElement | null>;
  /** The line's end (`[data-ask-card-end]`). */
  readonly end: RefObject<HTMLDivElement | null>;
  /** A box laid out only from 32rem of ask body, where the line has a layout to choose, that
   *  wears the wide line's gap after the kind (`AskHeader`'s `WIDE_GAP`). */
  readonly gap: RefObject<HTMLSpanElement | null>;
  /** The kind, where it leads the line. */
  readonly kind: RefObject<HTMLSpanElement | null>;
  /** The state label and the copy control. */
  readonly label: RefObject<HTMLSpanElement | null>;
  /** The line who asked and when stand on: who asked as its first child - the asker's name, or a
   *  session's control with its state mark, attribution and live link - then the time's group,
   *  which holds the time and the badge after it. */
  readonly line: RefObject<HTMLSpanElement | null>;
  /** The room the label and the copy control float over on the wide line, whose margin is the
   *  gap before them there. */
  readonly room: RefObject<HTMLSpanElement | null>;
  /** Every state of the rewrite badge in its wrapper, as wide as the widest
   *  (`RewriteBadgeSizes`): in the line's sizes (`strip`), or inside `NoTooltips` beside the
   *  badge's wrapper after the time, where it holds the widest state's room on the time's line. */
  readonly sizes: RefObject<HTMLSpanElement | null>;
  /** The line's sizes: as wide as the end, out of its flow and of no height (`AskHeader`'s
   *  `LINE_SIZES`). */
  readonly strip: RefObject<HTMLSpanElement | null>;
}

/** The lines an ask card's line takes (`useCardLineFit`): its narrow rows from 32rem of ask body
 *  too (`stacked`), and the time with the badge on a line of their own under who asked
 *  (`split`). */
export interface CardLineChoice {
  readonly split: boolean;
  readonly stacked: boolean;
}

/** The lines the container's own rules draw, which a line takes where it has nothing to read. */
const AS_DRAWN: CardLineChoice = { split: false, stacked: false };

/** How far the line's need may pass its width and still be read as fitting: under the 1/64 px
 *  a layout places a box's edges on, and over what summing their floating-point values loses. */
const ROUNDING = 1 / 128;

/** The inline styles that lay a part out at its least width, and whole on one line. */
const LEAST: Readonly<Record<string, string>> = { flex: "none", width: "min-content" };
const WHOLE: Readonly<Record<string, string>> = { flex: "none", width: "max-content" };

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
 * The lines the card's line takes, read from `parts`; undefined where the line is not laid out -
 * under a hidden ancestor - so there is nothing to read and the choice stands.
 *
 * Who asked and when need, side by side: who asked, the line's gap, the time, and the widest
 * badge state with its wrapper's margin (`sizes`); the time's separator takes no width of its own
 * (`AskHeader`'s `SEPARATOR`). Who asked is read at its least width - the name's floor, a
 * session's state mark, host control, attribution and live link - and inside `NoTooltips`
 * (`whole`), where the name and the time are never cut, also whole, on one line. Each part is
 * read at the size the page draws it, a touch floor's 44 px boxes included, and none depends on
 * the lines chosen or on the badge shown: who asked and the time are read at their intrinsic
 * widths, and the badge by its widest state alone, never by the wrapper of the one that shows.
 *
 * From 32rem of ask body, where the gap's box is laid out, the line is wide - the kind, who asked
 * and when, and the label/copy group on one line - only where it holds the kind at its widest and
 * the gap after it, who asked and when at their least, and the label/copy group with the room's
 * margin before it; where no kind leads, who asked and when, the end's column gap and the
 * label/copy group. The label/copy group is read with the state label's dot drawn as the wide
 * line draws it (`dot`), so the narrow rows, which take that dot out, read the wide line's group
 * too. Where the wide line cannot hold them, the line takes its narrow rows (`stacked`), in which
 * who asked and when have the end's whole width, as they have below 32rem.
 *
 * Where who asked and when do not fit the width they have - at their least, or inside
 * `NoTooltips` whole - the time and the badge take a line of their own under who asked
 * (`split`), so no badge state stands past the card's edge.
 */
function lineChoice(
  parts: CardLineParts,
  led: boolean,
  whole: boolean
): CardLineChoice | undefined {
  const asked = parts.asked.current;
  const end = parts.end.current;
  const line = parts.line.current;
  const strip = parts.strip.current;
  if (asked === null || end === null || line === null || strip === null) return AS_DRAWN;
  if (asked.getBoundingClientRect().width === 0) return undefined;
  // Who asked is the line's first child; with no asker drawn the first child is the time's own
  // group, which holds nothing to measure apart from the time.
  const named = line.firstElementChild;
  const time = line.querySelector("time");
  if (!(named instanceof HTMLElement) || time === null || named.contains(time)) return AS_DRAWN;
  const width = strip.getBoundingClientRect().width;
  const gap = parts.gap.current;
  const wide = gap !== null && gap.getClientRects().length > 0;
  const badges = parts.sizes.current?.getBoundingClientRect().width ?? 0;
  const kind = led ? parts.kind.current : null;
  const label = parts.label.current;
  const dot = parts.dot.current;
  const room = parts.room.current;
  const writes: [HTMLElement, Readonly<Record<string, string>>][] = [
    [named, LEAST],
    [time, WHOLE],
  ];
  if (kind !== null) writes.push([kind, WHOLE]);
  if (label !== null) writes.push([label, WHOLE]);
  // The wide line's own display of the dot (`UNLED.labelDot`), which the narrow rows hide.
  if (dot !== null) writes.push([dot, { display: "contents" }]);
  const [least, when, widest, labelWidth] = withStyles(
    writes,
    (): [number, number, number, number] => [
      named.getBoundingClientRect().width,
      time.getBoundingClientRect().width,
      kind?.getBoundingClientRect().width ?? 0,
      label?.getBoundingClientRect().width ?? 0,
    ]
  );
  const most = whole
    ? withStyles([[named, WHOLE]], () => named.getBoundingClientRect().width)
    : least;
  // What follows who asked on their line: the line's gap, the time and the widest badge state.
  const after = px(getComputedStyle(line).columnGap) + when + badges;
  // What stands beside who asked and when on the wide line: the kind and the gap after it, then
  // the room the label/copy group is drawn over, with the room's margin; or, with no kind, the
  // end's column gap and the label/copy group in the end's own flow.
  const beside = led
    ? widest +
      (kind === null || gap === null ? 0 : px(getComputedStyle(gap).marginRight)) +
      (room === null ? 0 : labelWidth + px(getComputedStyle(room).marginLeft))
    : label === null
      ? 0
      : labelWidth + px(getComputedStyle(end).columnGap);
  const stacked = wide && least + after + beside - width > ROUNDING;
  // Who asked and when stand between the kind and the label/copy room on the wide line, and
  // across the end's whole width in the narrow rows.
  const across = wide && !stacked ? width - beside : width;
  return { split: most + after - across > ROUNDING, stacked };
}

/** What `useCardLineFit` answers: the lines the card's line takes, and the parts whose sizes say
 *  so, which the header sets by its own refs. */
export interface CardLineFit extends CardLineChoice {
  readonly parts: CardLineParts;
}

/**
 * The lines an ask card's line takes (`lineChoice`). Only a line its host hands the rewrite badge
 * (`badged`), which draws nothing before Rewrite, makes the choice, as only the badge's widest
 * state is counted before it shows: a line handed no badge - an approval request's - keeps the
 * container's own layout. The choice is read before the first paint, from sizes that depend
 * neither on it nor on which badge shows, so no badge state, no Original toggle and no hidden
 * badge changes it, and a change of the choice is never read back as a reason to change it
 * again. `whole` is true inside `NoTooltips`, where the asker's name and the time wrap rather
 * than being cut.
 *
 * It is read again where what it reads can change: a size the `ResizeObserver` watches; a text
 * or a part of the line coming or going - a name, a time, a label - which the `MutationObserver`
 * of the end's children and text sees, and which the reading's own `style` writes are not; the
 * touch floor's condition; and a typeface that loaded. Each answer is drawn before the frame is
 * painted, and only where it differs from the choice in force.
 */
export function useCardLineFit({
  badged,
  led,
  whole,
}: {
  badged: boolean;
  led: boolean;
  whole: boolean;
}): CardLineFit {
  const [parts] = useState<CardLineParts>(() => ({
    asked: createRef<HTMLSpanElement>(),
    dot: createRef<HTMLSpanElement>(),
    end: createRef<HTMLDivElement>(),
    gap: createRef<HTMLSpanElement>(),
    kind: createRef<HTMLSpanElement>(),
    label: createRef<HTMLSpanElement>(),
    line: createRef<HTMLSpanElement>(),
    room: createRef<HTMLSpanElement>(),
    sizes: createRef<HTMLSpanElement>(),
    strip: createRef<HTMLSpanElement>(),
  }));
  const [choice, setChoice] = useState(AS_DRAWN);
  const chosen = useRef(AS_DRAWN);
  useLayoutEffect(() => {
    const end = parts.end.current;
    const strip = parts.strip.current;
    // A line with no badge keeps the container's layout, and so does a DOM that no style sheet
    // lays out - the unit suite's, where the sizes stand in the line's flow - which has no sizes
    // to read and no touch floor to watch. A line that stops drawing a badge gives up the lines
    // it chose while it drew one.
    if (
      !badged ||
      end === null ||
      strip === null ||
      getComputedStyle(strip).position !== "absolute"
    ) {
      if (chosen.current.split || chosen.current.stacked) {
        chosen.current = AS_DRAWN;
        setChoice(AS_DRAWN);
      }
      return;
    }
    const choose = (flush: boolean) => {
      const next = lineChoice(parts, led, whole);
      if (
        next === undefined ||
        (next.split === chosen.current.split && next.stacked === chosen.current.stacked)
      ) {
        return;
      }
      chosen.current = next;
      if (flush) flushSync(() => setChoice(next));
      else setChoice(next);
    };
    const refit = () => choose(true);
    const sizes = new ResizeObserver(refit);
    let watched: readonly Element[] = [];
    // The boxes whose size the choice reads and that no choice resizes, so no answer to one of
    // them resizes another in the frame it is drawn in: the sizes (the end's width, and every
    // badge state's), the state label and the copy control.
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
  }, [badged, led, parts, whole]);
  return { parts, split: choice.split, stacked: choice.stacked };
}
