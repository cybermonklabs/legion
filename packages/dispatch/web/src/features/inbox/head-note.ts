import { type RefObject, useLayoutEffect } from "react";

const HEAD_PARTS = ["[data-ask-head-issue]", "[data-ask-head-controls]", "[data-ask-more]"];

function placeNote(band: HTMLElement, note: HTMLElement): HTMLElement[] {
  const frame = band.getBoundingClientRect();
  if (frame.width === 0) return [];
  const style = getComputedStyle(band);
  const start = Number.parseFloat(style.paddingLeft) || 0;
  const end = band.clientWidth - (Number.parseFloat(style.paddingRight) || 0);
  const gap = Number.parseFloat(style.columnGap) || 0;
  const head = band.closest("[data-ask-card-head]") ?? band;
  const parts = HEAD_PARTS.map((selector) => head.querySelector<HTMLElement>(selector));
  const [issue, controls, more] = parts.map((part) => part?.getBoundingClientRect());
  const line = issue ?? controls;
  if (line === undefined) return [];
  const onLine = (part: DOMRect | undefined): part is DOMRect =>
    part !== undefined && part.width > 0 && part.top < line.bottom && line.top < part.bottom;
  const left = frame.left + band.clientLeft;
  const right =
    issue === undefined
      ? onLine(more)
        ? more.left - gap - left
        : end
      : onLine(controls)
        ? issue.right - left
        : end;
  const card = band.closest("[data-ask-card], [data-inbox-row]")?.getBoundingClientRect();
  const lowest = [issue, controls, more].reduce(
    (bottom, part) =>
      part !== undefined && part.width > 0 ? Math.max(bottom, part.bottom) : bottom,
    line.bottom
  );
  note.style.left = `${start}px`;
  note.style.width = `${Math.max(0, right - start)}px`;
  note.style.top = `${line.top - frame.top - band.clientTop}px`;
  note.style.minHeight = `${line.height}px`;
  note.style.maxHeight = "";
  const hangs = note.getBoundingClientRect().height > line.height + 1;
  const top = hangs ? lowest : line.top;
  if (hangs) note.style.width = `${Math.max(0, end - start)}px`;
  note.style.top = `${top - frame.top - band.clientTop}px`;
  note.style.maxHeight = card === undefined ? "" : `${Math.max(line.height, card.bottom - top)}px`;
  return parts.filter((part) => part !== null);
}

export function useHeadNote(band: RefObject<HTMLElement | null>, note: HTMLElement | null): void {
  useLayoutEffect(() => {
    const frame = band.current;
    if (frame === null || note === null) return;
    const place = (): void => {
      sizes?.disconnect();
      if (note.childElementCount === 0) return;
      const parts = placeNote(frame, note);
      sizes?.observe(frame);
      for (const part of parts) sizes?.observe(part);
    };
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(place);
    const contents =
      typeof MutationObserver === "undefined" ? undefined : new MutationObserver(place);
    place();
    contents?.observe(note, { childList: true });
    return () => {
      sizes?.disconnect();
      contents?.disconnect();
    };
  }, [band, note]);
}
