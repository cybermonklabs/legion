import { type PopSide, popSide } from "../lib/pop-place";

const EDGE = 8;
const FARTHEST = 0.6;

export function placeWaiting(
  box: HTMLElement,
  at: DOMRect,
  {
    align = "left",
    gap,
    kept,
  }: { readonly align?: "left" | "right"; readonly gap: number; readonly kept?: PopSide }
): PopSide {
  const { innerHeight, innerWidth } = window;
  const { style } = box;
  const { scrollTop } = box;
  style.setProperty("--available-width", `${innerWidth - 2 * EDGE}px`);
  style.setProperty("--available-height", `${innerHeight}px`);
  const { offsetHeight: wanted, offsetWidth: width } = box;
  const room = (from: number) => innerHeight - EDGE - from;
  const under = at.bottom + gap;
  const over = innerHeight - at.top + gap;
  const fits = { above: wanted <= room(over), below: wanted <= room(under) };
  const side = popSide(kept, fits, room(under) >= room(over) ? "below" : "above");
  const below = side === "below";
  const farthest = Math.max(innerHeight * FARTHEST, room(wanted));
  const edge = Math.max(EDGE, Math.min(below ? under : over, farthest));
  const left = align === "right" ? at.right - width : at.left;
  style.left = `${Math.max(EDGE, Math.min(left, innerWidth - width - EDGE))}px`;
  style.top = below ? `${edge}px` : "auto";
  style.bottom = below ? "auto" : `${edge}px`;
  style.setProperty("--available-height", `${room(edge)}px`);
  if (box.scrollTop !== scrollTop) box.scrollTop = scrollTop;
  return side;
}
