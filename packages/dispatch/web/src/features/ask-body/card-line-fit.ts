import {
  createRef,
  type RefCallback,
  type RefObject,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";

/** The shared byline's elements whose intrinsic sizes choose its line breaks. */
interface CardLineParts {
  readonly asked: RefObject<HTMLSpanElement | null>;
  /** The asker's group followed by the timestamp and badge group. */
  readonly line: RefObject<HTMLSpanElement | null>;
  /** Every badge state, measured independently of the visible badge. */
  readonly sizes: RefObject<HTMLSpanElement | null>;
  /** An invisible, absolutely positioned strip as wide as the byline's text column. */
  readonly strip: RefObject<HTMLSpanElement | null>;
}

interface CardLineChoice {
  readonly split: boolean;
}

const AS_DRAWN: CardLineChoice = { split: false };

/** How far the line's need may pass its width and still be read as fitting: under the 1/64 px
 *  a layout places a box's edges on, and over what summing their floating-point values loses. */
const ROUNDING = 1 / 128;

const WHOLE: Readonly<Record<string, string>> = {
  flex: "none",
  "max-width": "none",
  "white-space": "nowrap",
  width: "max-content",
};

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

/** Choose wrapping from the natural whole run and the widest badge, never a truncated name
 *  or the badge state currently drawn. The caller keeps every wrapped line in its text column. */
function lineChoice(parts: CardLineParts): CardLineChoice | undefined {
  const asked = parts.asked.current;
  const line = parts.line.current;
  const strip = parts.strip.current;
  if (asked === null || line === null || strip === null) return AS_DRAWN;
  if (asked.getBoundingClientRect().width === 0) return undefined;
  const named = line.querySelector<HTMLElement>("[data-ask-asker-name]");
  const askedWord = line.querySelector<HTMLElement>("[data-byline-asked]");
  const when = line.querySelector<HTMLElement>("[data-byline-time]");
  if (named === null || askedWord === null || when === null) return AS_DRAWN;
  const badges = parts.sizes.current?.getBoundingClientRect().width ?? 0;
  const widths = withStyles(
    [
      [named, WHOLE],
      [askedWord, WHOLE],
      [when, WHOLE],
    ],
    () =>
      named.getBoundingClientRect().width +
      askedWord.getBoundingClientRect().width +
      when.getBoundingClientRect().width
  );
  const need = widths + 2 * px(getComputedStyle(line).columnGap) + badges;
  return { split: need - strip.getBoundingClientRect().width > ROUNDING };
}

/** The line choice, root attachment and measuring refs for the shared byline. */
interface CardLineFit extends CardLineChoice {
  readonly parts: CardLineParts;
  readonly ref: RefCallback<HTMLDivElement>;
}

/**
 * Keep the shared byline's layout stable through rewriting, failure, retry and Original.
 * The widest inert badge state chooses the lines before any badge appears. Resize, content,
 * font loading and the native touch-floor condition all refresh that choice before paint.
 * The root ref reconnects the observers when a completion, form or portal replaces the byline.
 */
export function useCardLineFit({ badged }: { badged: boolean }): CardLineFit {
  const [end, setEnd] = useState<HTMLDivElement | null>(null);
  const [parts] = useState<CardLineParts>(() => ({
    asked: createRef<HTMLSpanElement>(),
    line: createRef<HTMLSpanElement>(),
    sizes: createRef<HTMLSpanElement>(),
    strip: createRef<HTMLSpanElement>(),
  }));
  const [choice, setChoice] = useState(AS_DRAWN);
  const chosen = useRef(AS_DRAWN);
  useLayoutEffect(() => {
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
      if (chosen.current.split) {
        chosen.current = AS_DRAWN;
        setChoice(AS_DRAWN);
      }
      return;
    }
    const choose = (flush: boolean) => {
      const next = lineChoice(parts);
      if (next === undefined || next.split === chosen.current.split) {
        return;
      }
      chosen.current = next;
      if (flush) flushSync(() => setChoice(next));
      else setChoice(next);
    };
    const refit = () => choose(true);
    const sizes = new ResizeObserver(refit);
    let watched: readonly Element[] = [];
    // Only the text-column width and the inert badge sizes are independent of the choice.
    const watchSizes = () => {
      const candidates: readonly (Element | null | undefined)[] = [strip, parts.sizes.current];
      const boxes = candidates.filter((box): box is Element => box !== null && box !== undefined);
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
    // A native touch floor changes a name link or badge's minimum without changing the viewport.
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
  }, [badged, end, parts]);
  return { parts, ref: setEnd, split: choice.split };
}
