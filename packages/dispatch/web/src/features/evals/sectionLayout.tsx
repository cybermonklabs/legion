import {
  createContext,
  type ReactNode,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";

import { COMPACT_VIEWPORT_QUERY } from "../shell/useDialog";
import type { BoxLayout, Controls } from "./sectionSizes";
import {
  layoutUnit,
  TEXT_CLASSES,
  type TextFont,
  type TextKind,
  type TextLayout,
  textLayout,
} from "./textLayout";

/** What the Evals tab's section boxes are laid out at (`useSectionLayout`). */
const ColumnLayout = createContext<BoxLayout | null>(null);

/** What a section's box is laid out at: the tab's column's width, the page's rem and its words'
 *  faces; null until the column has been read, which it is before the browser first paints it. */
export function useSectionLayout(): BoxLayout | null {
  return useContext(ColumnLayout);
}

/** The faces of `TextKind`, as many as there are. */
const KINDS = Object.keys(TEXT_CLASSES) as TextKind[];

/**
 * The face of each part a box measures, read once from the computed style of a stand-in of the
 * part's classes inside `column`, so each inherits what the part inherits there (the page's
 * family, and the line height of a size class that sets none, `text-[11px]`'s), and each face's
 * ascent and descent from `context` (its font box, which Chromium's layout reads the same font's
 * metrics for). The stand-ins stand out of the flow, hidden, and go before the next paint.
 */
function readFonts(
  column: HTMLElement,
  context: CanvasRenderingContext2D | null
): Record<TextKind, TextFont> {
  const holder = document.createElement("div");
  holder.setAttribute("aria-hidden", "true");
  holder.style.position = "absolute";
  holder.style.visibility = "hidden";
  const probes = KINDS.map((kind) => {
    const probe = document.createElement("span");
    probe.className = TEXT_CLASSES[kind];
    holder.append(probe);
    return [kind, probe] as const;
  });
  column.append(holder);
  try {
    return Object.fromEntries(
      probes.map(([kind, probe]) => {
        const style = window.getComputedStyle(probe);
        const font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
        let ascent = 0;
        let descent = 0;
        if (context !== null) {
          context.font = font;
          const metrics = context.measureText("");
          ascent = Math.round(metrics.fontBoundingBoxAscent);
          descent = Math.round(metrics.fontBoundingBoxDescent);
        }
        const line = Number.parseFloat(style.lineHeight);
        // `normal`: the font's own ascent and descent (the page sets a number on its root).
        const lineHeight = Number.isFinite(line) ? layoutUnit(line) : ascent + descent;
        return [
          kind,
          {
            above: ascent + Math.floor((lineHeight - ascent - descent) / 2),
            font,
            letterSpacing: style.letterSpacing,
            lineHeight,
          },
        ];
      })
    ) as Record<TextKind, TextFont>;
  } finally {
    holder.remove();
  }
}

/** The words of `column`'s parts' faces (`readFonts`) measured on a canvas of their own, its font
 *  and letter spacing set only where a run of words is in a face other than the last; every width
 *  0 where the page has no canvas, which is no browser the page runs in, so each text there is
 *  one line. */
function measuredIn(column: HTMLElement): TextLayout {
  const context = document.createElement("canvas").getContext("2d");
  const fonts = readFonts(column, context);
  let set: TextFont | null = null;
  return textLayout(fonts, (font, text) => {
    if (context === null) return 0;
    if (font !== set) {
      context.font = font.font;
      if ("letterSpacing" in context) {
        context.letterSpacing = font.letterSpacing === "normal" ? "0px" : font.letterSpacing;
      }
      set = font;
    }
    return context.measureText(text).width;
  });
}

/** A length a computed style gives, in px: 0 for `auto` or none. */
function pixels(value: string): number {
  const length = Number.parseFloat(value);
  return Number.isFinite(length) ? length : 0;
}

/** The sizes the page's style sheet gives a bare button and a label holding a checkbox
 *  (`Controls`), read from stand-ins inside `column`, out of the flow and hidden, gone before the
 *  next paint: at each reading, since the sheet's floor holds below a viewport width (1280px). */
function readControls(column: HTMLElement): Controls {
  const holder = document.createElement("div");
  holder.setAttribute("aria-hidden", "true");
  holder.style.position = "absolute";
  holder.style.visibility = "hidden";
  const button = document.createElement("button");
  const label = document.createElement("label");
  const box = document.createElement("input");
  box.type = "checkbox";
  label.append(box);
  holder.append(button, label);
  column.append(holder);
  try {
    const own = window.getComputedStyle(button);
    return {
      buttonFlex: own.display === "inline-flex",
      buttonMinHeight: pixels(own.minHeight),
      buttonMinWidth: pixels(own.minWidth),
      checkLabelMinHeight: pixels(window.getComputedStyle(label).minHeight),
    };
  } finally {
    holder.remove();
  }
}

/** What the page's style gives the boxes of a column: the root's font size, its parts' faces
 *  (`measuredIn`) and its controls' sizes (`readControls`). */
interface ColumnStyle {
  readonly controls: Controls;
  readonly rem: number;
  readonly text: TextLayout;
}

/** The root's font size, in CSS pixels. */
function rootRem(): number {
  return Number.parseFloat(window.getComputedStyle(document.documentElement).fontSize);
}

/** Runs `run` once the frame after this one has been drawn: in an animation frame's callback,
 *  which a browser runs before that frame's layout and its observers' notices, a task that runs
 *  after them. The function it returns cancels it. */
function afterFirstFrame(run: () => void): () => void {
  let timer: ReturnType<typeof setTimeout> | undefined;
  if (typeof requestAnimationFrame !== "function") {
    timer = setTimeout(run, 0);
    return () => clearTimeout(timer);
  }
  const frame = requestAnimationFrame(() => {
    timer = setTimeout(run, 0);
  });
  return () => {
    cancelAnimationFrame(frame);
    clearTimeout(timer);
  };
}

/**
 * The tab's column (`className` its classes), which provides what the boxes of its sections are
 * laid out at (`useSectionLayout`): its own width and what the page's style gives the boxes
 * (`ColumnStyle`): the root's font size, its parts' faces (`readFonts`) and its controls' sizes
 * (`readControls`).
 *
 * The first reading is made at the first notice of one `ResizeObserver`, which a browser sends
 * after its own layout of the column's first frame and before it paints it, so reading the
 * column's width and its style forces no layout and no style recalculation of the newly mounted
 * tab; it draws the boxes in the same task (`flushSync`), so the first painted frame holds them
 * at that width. Nothing is read in the mount's layout effect, but where there is no observer
 * (jsdom, an old browser), or the observer has not reported by the end of the first frame (a
 * column laid out nowhere: a hidden panel, a DOM with no layout): those read the column then, as
 * a browser with no observer reads it as it mounts. The observer watches a line of no height
 * beside the column, as wide as it (`data-evals-width`), rather than the column, whose height
 * grows as each of the tab's views lands and as the first reading draws the boxes: the boxes'
 * drawing inside the notice moves nothing it watches, so the browser has no notice left
 * undelivered, which it reports as "ResizeObserver loop completed with undelivered
 * notifications", unless that drawing makes the page's scrollbar appear and narrows the column
 * in the same frame, whose notice then comes with the next one.
 *
 * The width is read again whenever it changes, by that one observer and none on any box; a
 * notice at the width already read reads nothing and draws nothing. The style is read at the
 * first reading, and again only where one of its parts can have changed: when the document's
 * fonts finish loading (`loadingdone`: a face that arrives draws the same family's words at
 * other widths, and a family the page then names is read anew), when the viewport crosses the
 * style sheet's floor on every control (`styles.css`'s `@media (max-width: 1279px)`, the shell's
 * `COMPACT_VIEWPORT_QUERY`: below Tailwind's `xl`), which can change the controls' sizes, or
 * when a new width comes with a new root font size. Each reading of the style makes a new text
 * layout, whose measures are remembered for every box at that width, and draws the boxes again;
 * a new width alone keeps the style's layout. A reading after the first draws the boxes again in
 * the same task (`flushSync`), so the frame that lays the column out at its new width or in its
 * new face paints them at their new heights.
 */
export function SectionColumn({
  children,
  className,
}: {
  children: ReactNode;
  className: string;
}): ReactNode {
  const column = useRef<HTMLDivElement>(null);
  const line = useRef<HTMLDivElement>(null);
  const [layout, setLayout] = useState<BoxLayout | null>(null);
  useLayoutEffect(() => {
    const element = column.current;
    if (element === null) return;
    let width = 0;
    // Null until the first reading.
    let style: ColumnStyle | null = null;
    const restyle = (): ColumnStyle => ({
      controls: readControls(element),
      rem: rootRem(),
      text: measuredIn(element),
    });
    const publish = () => {
      if (style === null) return;
      const { controls, rem, text } = style;
      setLayout((held) =>
        held?.width === width &&
        held.rem === rem &&
        held.text === text &&
        held.controls === controls
          ? held
          : { controls, rem, text, width }
      );
    };
    const firstReading = (at: number) => {
      width = at;
      style = restyle();
      publish();
    };
    const styleChanged = () => {
      if (style === null) return;
      flushSync(() => {
        style = restyle();
        publish();
      });
    };
    const fonts = "fonts" in document ? document.fonts : undefined;
    fonts?.addEventListener("loadingdone", styleChanged);
    const floor =
      typeof window.matchMedia === "function"
        ? window.matchMedia(COMPACT_VIEWPORT_QUERY)
        : undefined;
    floor?.addEventListener("change", styleChanged);
    const observer =
      typeof ResizeObserver === "undefined"
        ? undefined
        : new ResizeObserver((entries) => {
            const entry = entries[entries.length - 1];
            if (entry === undefined) return;
            const at = entry.contentRect.width;
            if (style === null) {
              flushSync(() => firstReading(at));
              return;
            }
            if (at === width) return;
            width = at;
            // Read after the browser's layout of the frame, so the root's style is read, not
            // recalculated.
            if (rootRem() !== style.rem) styleChanged();
            else flushSync(publish);
          });
    let cancelFallback: (() => void) | undefined;
    if (observer === undefined) firstReading(element.getBoundingClientRect().width);
    else {
      observer.observe(line.current ?? element);
      cancelFallback = afterFirstFrame(() => {
        if (style === null) flushSync(() => firstReading(element.getBoundingClientRect().width));
      });
    }
    return () => {
      cancelFallback?.();
      fonts?.removeEventListener("loadingdone", styleChanged);
      floor?.removeEventListener("change", styleChanged);
      observer?.disconnect();
    };
  }, []);
  return (
    <>
      <div aria-hidden data-evals-width ref={line} style={{ height: 0 }} />
      <div className={className} data-evals-column ref={column}>
        <ColumnLayout.Provider value={layout}>{children}</ColumnLayout.Provider>
      </div>
    </>
  );
}
