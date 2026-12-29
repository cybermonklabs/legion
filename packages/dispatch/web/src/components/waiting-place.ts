import type { CSSProperties } from "react";

const EDGE = 8;

export function waitingPlace(
  at: DOMRect,
  { align = "left", gap, width }: { align?: "left" | "right"; gap: number; width: number }
): CSSProperties {
  const wanted = align === "right" ? at.right - width : at.left;
  const left = Math.max(EDGE, Math.min(wanted, window.innerWidth - width - EDGE));
  return at.top + at.bottom < window.innerHeight
    ? { left, top: at.bottom + gap }
    : { bottom: window.innerHeight - at.top + gap, left };
}
