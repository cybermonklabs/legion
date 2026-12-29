import type { CSSProperties } from "react";

const EDGE = 8;
const FARTHEST = 0.6;

export function waitingPlace(
  at: DOMRect,
  { align = "left", gap, width }: { align?: "left" | "right"; gap: number; width: number }
): CSSProperties {
  const { innerHeight, innerWidth } = window;
  const wanted = align === "right" ? at.right - width : at.left;
  const left = Math.max(EDGE, Math.min(wanted, innerWidth - width - EDGE));
  const below = at.top + at.bottom < innerHeight;
  const next = (below ? at.bottom : innerHeight - at.top) + gap;
  const edge = Math.max(EDGE, Math.min(next, innerHeight * FARTHEST));
  return { [below ? "top" : "bottom"]: edge, left, maxHeight: innerHeight - EDGE - edge };
}
