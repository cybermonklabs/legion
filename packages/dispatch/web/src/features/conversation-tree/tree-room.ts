function grow(room: HTMLElement, by: number): void {
  room.style.height = `${room.offsetHeight + Math.ceil(by)}px`;
}

function shortBy(box: HTMLElement, moved: number): number {
  return box.scrollTop + moved - (box.scrollHeight - box.clientHeight);
}

export function roomToScroll(
  room: HTMLElement | null,
  scroller: () => HTMLElement | null,
  moved: number
): HTMLElement | null {
  const box = scroller();
  if (moved <= 0 || room === null || (box !== null && shortBy(box, moved) <= 0)) return box;
  grow(room, moved + window.innerHeight);
  const grown = scroller();
  if (grown !== null) grow(room, Math.min(shortBy(grown, moved), 0));
  return grown;
}
