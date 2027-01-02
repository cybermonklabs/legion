import { type RefObject, useLayoutEffect, useRef, useState } from "react";

const SUBPIXEL_ROOM = 0.5;

function wordsRuler(
  element: Element,
  context: CanvasRenderingContext2D
): (words: string) => number {
  const style = getComputedStyle(element);
  context.font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
  const spacing = Number.parseFloat(style.letterSpacing) || 0;
  return (words) =>
    context.measureText(words).width + Math.max(0, Array.from(words).length - 1) * spacing;
}

function wordsWidth(element: Element, words: string): number | undefined {
  const context = document.createElement("canvas").getContext("2d");
  return context === null ? undefined : wordsRuler(element, context)(words);
}

const graphemes = new Intl.Segmenter(undefined, { granularity: "grapheme" });

function longestFit(
  title: string,
  stops: readonly number[],
  fits: (words: string) => boolean
): string | undefined {
  let low = 0;
  let high = stops.length - 1;
  let fit: string | undefined;
  while (low <= high) {
    const middle = Math.floor((low + high) / 2);
    const candidate = `${title.slice(0, stops[middle])}…`;
    if (fits(candidate)) {
      fit = candidate;
      low = middle + 1;
    } else high = middle - 1;
  }
  return fit;
}

export function useFittedTitle(
  title: string,
  withoutRoom: "empty" | "keep"
): { readonly ref: RefObject<HTMLSpanElement | null>; readonly shown: string } {
  const ref = useRef<HTMLSpanElement>(null);
  const [shown, setShown] = useState(title);
  useLayoutEffect(() => {
    const element = ref.current;
    const context = document.createElement("canvas").getContext("2d");
    if (element === null || context === null) return;
    const words = Array.from(title.matchAll(/\S+(?=\s|$)/gu));
    const ends = words.map((word) => word.index + word[0].length);
    const [first] = words;
    const firstEnd = ends[0] ?? 0;
    const inFirstWord =
      first === undefined
        ? []
        : Array.from(
            graphemes.segment(title.slice(0, firstEnd)),
            (part) => part.index + part.segment.length
          ).filter((end) => end > first.index && end < firstEnd);
    const measure = () => {
      const room = element.getBoundingClientRect().width + SUBPIXEL_ROOM;
      if (room <= SUBPIXEL_ROOM) {
        if (withoutRoom === "empty") setShown("");
        return;
      }
      const width = wordsRuler(element, context);
      if (width(title) <= room) {
        setShown(title);
        return;
      }
      const fits = (text: string) => width(text) <= room;
      setShown(
        longestFit(title, ends, fits) ??
          longestFit(title, inFirstWord, fits) ??
          (fits("…") ? "…" : "")
      );
    };
    measure();
    const observer =
      typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    observer?.observe(element);
    document.fonts?.addEventListener("loadingdone", measure);
    return () => {
      observer?.disconnect();
      document.fonts?.removeEventListener("loadingdone", measure);
    };
  }, [title, withoutRoom]);
  return { ref, shown };
}

interface KindRoom {
  readonly controls: number;
  readonly headGap: number;
  readonly key: number | undefined;
  readonly kind: number;
  readonly outer: number;
  readonly showIssue: boolean;
  readonly title?: number | undefined;
  readonly width: number;
}

function kindTakesCompact({
  controls,
  headGap,
  key,
  kind,
  outer,
  showIssue,
  title = outer / 2,
  width,
}: KindRoom): boolean {
  const room =
    key !== undefined
      ? width - Math.min(outer / 2, title) - key - headGap
      : showIssue
        ? width / 2
        : width - controls - headGap;
  return kind > room + 0.5;
}

export interface KindParts {
  readonly glyph: string;
  readonly issue: string;
  readonly key: string;
  readonly kind: string;
  readonly word: string;
}

function wide(element: Element | null | undefined): number {
  return element?.getBoundingClientRect().width ?? 0;
}

function columnGap(element: Element): number {
  return Number.parseFloat(getComputedStyle(element).columnGap) || 0;
}

const OUT_OF_FLOW: Readonly<Record<string, true>> = { absolute: true, fixed: true };

function inTheFlow(part: Element): readonly Element[] {
  return getComputedStyle(part).display === "contents" ? [...part.children] : [part];
}

function besideTheTitle(issue: Element, title: Element): number {
  const others = [...issue.children]
    .flatMap(inTheFlow)
    .filter(
      (part) =>
        !part.contains(title) &&
        wide(part) > 0 &&
        !Object.hasOwn(OUT_OF_FLOW, getComputedStyle(part).position)
    );
  return others.reduce((room, part) => room + wide(part) + columnGap(issue), 0);
}

function partsWidth(line: Element): number {
  const parts = [...line.children]
    .flatMap(inTheFlow)
    .map(wide)
    .filter((width) => width > 0);
  return (
    parts.reduce((sum, width) => sum + width, 0) + Math.max(0, parts.length - 1) * columnGap(line)
  );
}

function takesCompactKind(
  band: HTMLElement,
  controls: HTMLElement,
  parts: KindParts,
  title: string | undefined
): boolean {
  const kind = band.querySelector(parts.kind);
  const word = kind?.querySelector(parts.word);
  if (kind == null || word == null) return false;
  const style = getComputedStyle(band);
  const words = document.createRange();
  words.selectNodeContents(word);
  const issue = band.querySelector(parts.issue);
  const key = issue?.querySelector(parts.key);
  const drawnTitle = issue?.querySelector("[data-card-issue-title]");
  const besideControls =
    issue === null &&
    kind.getBoundingClientRect().top < controls.getBoundingClientRect().bottom &&
    controls.getBoundingClientRect().top < kind.getBoundingClientRect().bottom;
  return kindTakesCompact({
    controls: besideControls ? partsWidth(controls) : 0,
    headGap: columnGap(band),
    key:
      issue == null || key == null || drawnTitle == null
        ? undefined
        : wide(key) + besideTheTitle(issue, drawnTitle),
    kind:
      wide(kind.querySelector(parts.glyph)) + columnGap(kind) + words.getBoundingClientRect().width,
    outer: band.clientWidth,
    showIssue: issue !== null,
    title: drawnTitle == null || !title ? undefined : wordsWidth(drawnTitle, title),
    width:
      band.clientWidth -
      (Number.parseFloat(style.paddingLeft) || 0) -
      (Number.parseFloat(style.paddingRight) || 0),
  });
}

export function watchCompactKind(
  band: HTMLElement,
  controls: HTMLElement,
  parts: KindParts,
  title: string | undefined,
  onMeasure: (compact: boolean) => void
): () => void {
  const measure = () => {
    if (band.clientWidth > 0) onMeasure(takesCompactKind(band, controls, parts, title));
  };
  measure();
  const observer = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
  for (const part of [
    band,
    controls,
    ...controls.children,
    ...band.querySelectorAll(`${parts.issue} > *`),
  ])
    observer?.observe(part);
  document.fonts?.addEventListener("loadingdone", measure);
  return () => {
    observer?.disconnect();
    document.fonts?.removeEventListener("loadingdone", measure);
  };
}
