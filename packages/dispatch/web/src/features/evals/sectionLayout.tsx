import {
  createContext,
  type ReactNode,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";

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

/** The viewport widths at which the page's style sheet sets its floor on every control
 *  (`styles.css`, `@media (max-width: 1279px)`): the viewport crossing it is what can change the
 *  controls' sizes (`readControls`), besides the root's font size and the fonts. */
export const CONTROL_FLOOR_QUERY = "(max-width: 1279px)";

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

/**
 * The tab's column (`className` its classes), which provides what the boxes of its sections are
 * laid out at (`useSectionLayout`): its own width, read as it is first laid out, before the
 * browser paints it, and again whenever it changes, by one `ResizeObserver` on the column and
 * none on any box; and what the page's style gives the boxes (`ColumnStyle`): the root's font
 * size, its parts' faces (`readFonts`) and its controls' sizes (`readControls`). Those are read
 * at the first reading, and again only where one of them can have changed: when the document's
 * fonts finish loading (`loadingdone`: a face that arrives draws the same family's words at
 * other widths, and a family the page then names is read anew), when the viewport crosses the
 * sheet's floor on its controls (`CONTROL_FLOOR_QUERY`), or when a new width comes with a new
 * root font size. A notice at the width already read reads nothing and draws nothing: the
 * observer reports the column's every change of size, its height too, which grows as each of
 * the tab's views lands. Each reading of the style makes a new text layout, whose measures are
 * remembered for every box at that width, and draws the boxes again; a new width alone keeps the
 * style's layout. A reading after the first draws the boxes again in the same task (`flushSync`),
 * so the frame that lays the column out at its new width or in its new face paints them at their
 * new heights.
 */
export function SectionColumn({
  children,
  className,
}: {
  children: ReactNode;
  className: string;
}): ReactNode {
  const column = useRef<HTMLDivElement>(null);
  const [layout, setLayout] = useState<BoxLayout | null>(null);
  useLayoutEffect(() => {
    const element = column.current;
    if (element === null) return;
    let width = element.getBoundingClientRect().width;
    const restyle = (): ColumnStyle => ({
      controls: readControls(element),
      rem: rootRem(),
      text: measuredIn(element),
    });
    let style = restyle();
    const publish = () => {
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
    publish();
    const styleChanged = () =>
      flushSync(() => {
        style = restyle();
        publish();
      });
    const fonts = "fonts" in document ? document.fonts : undefined;
    fonts?.addEventListener("loadingdone", styleChanged);
    const floor =
      typeof window.matchMedia === "function" ? window.matchMedia(CONTROL_FLOOR_QUERY) : undefined;
    floor?.addEventListener("change", styleChanged);
    const observer =
      typeof ResizeObserver === "undefined"
        ? undefined
        : new ResizeObserver((entries) => {
            const entry = entries[entries.length - 1];
            if (entry === undefined || entry.contentRect.width === width) return;
            width = entry.contentRect.width;
            // Read after the browser's layout of the frame, so the root's style is read, not
            // recalculated.
            if (rootRem() !== style.rem) styleChanged();
            else flushSync(publish);
          });
    observer?.observe(element);
    return () => {
      fonts?.removeEventListener("loadingdone", styleChanged);
      floor?.removeEventListener("change", styleChanged);
      observer?.disconnect();
    };
  }, []);
  return (
    <div className={className} data-evals-column ref={column}>
      <ColumnLayout.Provider value={layout}>{children}</ColumnLayout.Provider>
    </div>
  );
}
