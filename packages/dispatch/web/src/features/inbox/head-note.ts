import { type RefObject, useLayoutEffect } from "react";

const HEAD_PARTS = ["[data-ask-head-issue]", "[data-ask-head-controls]", "[data-ask-more]"];
const CARD = "[data-ask-card], [data-inbox-thread-card], [data-inbox-row]";
const CONTROLS = "a[href], button, input, select, textarea, [role='button']";

function controlsUnder(card: Element, note: HTMLElement): number[] {
  const box = note.getBoundingClientRect();
  return [...card.querySelectorAll(CONTROLS)].flatMap((control) => {
    if (control.closest("[data-ask-card-head], [data-ask-more-menu]") !== null) return [];
    const rect = control.getBoundingClientRect();
    const under =
      rect.width > 0 &&
      rect.height > 0 &&
      rect.left < box.right &&
      box.left < rect.right &&
      rect.top < box.bottom &&
      box.top < rect.bottom;
    return under ? [rect.left] : [];
  });
}

function clearControls(card: Element, note: HTMLElement, gap: number): void {
  for (let pass = 0; pass < 3; pass += 1) {
    const kept = note.style.width;
    const { left, right } = note.getBoundingClientRect();
    const ends = [...new Set(controlsUnder(card, note).map((start) => start - gap - left))]
      .filter((width) => width > 0 && width < right - left)
      .sort((a, b) => a - b);
    if (ends.length === 0) return;
    const fits = ends.some((width) => {
      note.style.width = `${width}px`;
      return note.scrollWidth <= note.clientWidth;
    });
    if (!fits) {
      note.style.width = kept;
      return;
    }
  }
}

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
  const cardFrame = band.closest(CARD);
  const card = cardFrame?.getBoundingClientRect();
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
  if (hangs && cardFrame !== null) clearControls(cardFrame, note, gap);
  return parts.filter((part) => part !== null);
}

export function useHeadNote(band: RefObject<HTMLElement | null>, note: HTMLElement | null): void {
  useLayoutEffect(() => {
    const frame = band.current;
    if (frame === null || note === null) return;
    const watched = new Set<Element>();
    const watch = (targets: Element[]): void => {
      for (const target of watched) {
        if (targets.includes(target)) continue;
        sizes?.unobserve(target);
        watched.delete(target);
      }
      for (const target of targets) {
        if (watched.has(target)) continue;
        sizes?.observe(target);
        watched.add(target);
      }
    };
    const place = (): void => {
      watch(note.childElementCount === 0 ? [] : [frame, ...placeNote(frame, note)]);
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
