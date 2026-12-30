/** Where a popup drawn in the page itself stands, as the prototype's placePop puts it: under its
 *  anchor, or above it when it would pass the window's foot, and always inside the window. The place
 *  is in the page's own coordinates, for a box with `position: absolute` in the document's body. */
export function popPlace(
  at: DOMRect,
  box: HTMLElement
): { readonly left: number; readonly top: number } {
  const width = box.offsetWidth;
  const height = box.offsetHeight;
  const page = document.documentElement.clientWidth;
  const room = window.innerHeight;
  const below = at.bottom + 4 + height <= room - 4;
  const above = at.top - 4 - height >= 4;
  const wanted = below || !above ? at.bottom + 4 : at.top - 4 - height;
  return {
    left: window.scrollX + Math.max(8, Math.min(at.left, page - width - 8)),
    top: window.scrollY + Math.max(4, Math.min(wanted, room - height - 4)),
  };
}
