export type PopSide = "above" | "below";

export function popSide(
  kept: PopSide | undefined,
  fits: Readonly<Record<PopSide, boolean>>,
  otherwise: PopSide
): PopSide {
  if (kept !== undefined && fits[kept]) return kept;
  if (fits.below) return "below";
  return fits.above ? "above" : otherwise;
}

export function popPlace(
  at: DOMRect,
  box: HTMLElement,
  kept?: PopSide
): { readonly left: number; readonly side: PopSide; readonly top: number } {
  const width = box.offsetWidth;
  const height = box.offsetHeight;
  const page = document.documentElement.clientWidth;
  const room = window.innerHeight;
  const fits = {
    above: at.top - 4 - height >= 4,
    below: at.bottom + 4 + height <= room - 4,
  };
  const side = popSide(kept, fits, kept ?? "below");
  const wanted = side === "below" ? at.bottom + 4 : at.top - 4 - height;
  return {
    left: window.scrollX + Math.max(8, Math.min(at.left, page - width - 8)),
    side,
    top: window.scrollY + Math.max(4, Math.min(wanted, room - height - 4)),
  };
}
