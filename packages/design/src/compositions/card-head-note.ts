import { type RefObject, useLayoutEffect } from "react";

export const CARD_HEAD = "data-card-head";
const HEAD_PARTS = [
  '[data-place="issue"]',
  '[data-place="controls"]',
  '[data-place="more"] button',
];
const CONTROLS = "a[href], button, input, select, textarea, [role='button']";

function controlsUnder(card: Element, note: HTMLElement): Element[] {
  const box = note.getBoundingClientRect();
  return [...card.querySelectorAll(CONTROLS)].filter((control) => {
    if (control.closest(`[${CARD_HEAD}]`) !== null) return false;
    const rect = control.getBoundingClientRect();
    return (
      rect.width > 0 &&
      rect.height > 0 &&
      rect.left < box.right &&
      box.left < rect.right &&
      rect.top < box.bottom &&
      box.top < rect.bottom
    );
  });
}

function clearControls(card: Element, note: HTMLElement, gap: number): void {
  const covered = controlsUnder(card, note);
  if (covered.length === 0) return;
  const kept = note.style.width;
  const { left, right } = note.getBoundingClientRect();
  const widths = new Set(
    covered
      .map((control) => control.getBoundingClientRect().left - gap - left)
      .filter((width) => width > 0 && width < right - left)
  );
  let best = { covers: covered.length, width: kept };
  for (const width of [...widths].sort((a, b) => b - a)) {
    note.style.width = `${width}px`;
    if (note.scrollWidth > note.clientWidth) continue;
    const under = controlsUnder(card, note);
    if (under.some((control) => !covered.includes(control))) continue;
    if (under.length < best.covers) best = { covers: under.length, width: note.style.width };
  }
  note.style.width = best.width;
}

function placeNote(band: HTMLElement, note: HTMLElement, over: string | undefined): HTMLElement[] {
  const frame = band.getBoundingClientRect();
  if (frame.width === 0) return [];
  const style = getComputedStyle(band);
  const start = Number.parseFloat(style.paddingLeft) || 0;
  const end = band.clientWidth - (Number.parseFloat(style.paddingRight) || 0);
  const gap = Number.parseFloat(style.columnGap) || 0;
  const head = band.closest(`[${CARD_HEAD}]`) ?? band;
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
  const cardFrame = over === undefined ? null : band.closest(over);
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

export function useHeadNote(
  band: RefObject<HTMLElement | null>,
  note: RefObject<HTMLElement | null>,
  over: string | undefined,
  place: string
): void {
  // biome-ignore lint/correctness/useExhaustiveDependencies: the head draws its band and its note anew for another place, and the refs do not say so
  useLayoutEffect(() => {
    const frame = band.current;
    const words = note.current;
    if (frame === null || words === null) return;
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
      watch(words.childElementCount === 0 ? [] : [frame, ...placeNote(frame, words, over)]);
    };
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(place);
    const contents =
      typeof MutationObserver === "undefined" ? undefined : new MutationObserver(place);
    place();
    contents?.observe(words, { childList: true });
    return () => {
      sizes?.disconnect();
      contents?.disconnect();
    };
  }, [band, note, over, place]);
}
