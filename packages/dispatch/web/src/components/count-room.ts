export const ROOMS_GIVEN_UP = "[&_[data-count-room]]:absolute";

export function countRoomOf(tab: Element): number {
  const room = tab.querySelector("[data-count-room]");
  if (room === null) return 0;
  return (
    room.getBoundingClientRect().width + (Number.parseFloat(getComputedStyle(room).marginLeft) || 0)
  );
}
