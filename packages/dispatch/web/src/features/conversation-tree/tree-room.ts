import { type RefObject, useEffect } from "react";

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

export function useRowsBelowStill(
  above: HTMLElement | null,
  box: RefObject<HTMLElement | null>,
  room: RefObject<HTMLElement | null>
): void {
  useEffect(() => {
    if (above === null) return;
    let seen = above.getBoundingClientRect().height;
    const watch = new ResizeObserver(() => {
      const drawn = above.getBoundingClientRect();
      const moved = drawn.height - seen;
      const was = seen;
      seen = drawn.height;
      const scrolls = box.current;
      if (scrolls === null || was === 0 || drawn.height === 0 || Math.abs(moved) < 0.5) return;
      const view = scrolls.getBoundingClientRect();
      if (drawn.bottom - moved >= Math.min(view.bottom, window.innerHeight)) return;
      const held = roomToScroll(
        room.current,
        () => (scrolls.scrollHeight > scrolls.clientHeight ? scrolls : null),
        moved
      );
      if (held !== null) held.scrollTop += moved;
    });
    watch.observe(above);
    return () => watch.disconnect();
  }, [above, box, room]);
}
