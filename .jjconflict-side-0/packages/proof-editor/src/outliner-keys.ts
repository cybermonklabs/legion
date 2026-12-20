/**
 * The platform keys of the editor's own chords, read the same way by every handler that takes
 * one: the outliner's keydown, the outline control's keydown and shared Undo.
 */

/** Whether the browser takes Cmd as its command key, as Dispatch's keys do: any browser whose
 *  user agent names a Mac, on another host too. */
export function isMac(): boolean {
  return navigator.userAgent.includes("Mac");
}

/** Whether `event` holds the command key, Cmd on macOS and Ctrl elsewhere, without the other one.
 *  Alt and Shift are the caller's to read. */
export function hasMod(event: KeyboardEvent): boolean {
  return isMac() ? event.metaKey && !event.ctrlKey : event.ctrlKey && !event.metaKey;
}

/** The direction of the move chord `event` presses: Cmd+Shift+Up or Down on macOS, Alt+Shift+Up
 *  or Down elsewhere, never with Ctrl or with the other platform's key. Undefined for any other
 *  key or chord. */
export function moveDirection(event: KeyboardEvent): -1 | 1 | undefined {
  if (!event.shiftKey || event.ctrlKey) return undefined;
  if (isMac() ? !event.metaKey || event.altKey : !event.altKey || event.metaKey) return undefined;
  if (event.key === "ArrowUp") return -1;
  return event.key === "ArrowDown" ? 1 : undefined;
}
