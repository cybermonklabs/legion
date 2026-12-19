// This module imports nothing, and must keep it that way: the browser rows read its value under
// Node, where every module this one imported would load too, outside the Vite build the app's
// modules are written for.

/** A test hook: the attribute the selected item's element carries, naming the item, while it
 *  stands placed under its block. Tests wait on it for the placement; nothing in the app reads
 *  it. */
export const PLACED_TEST_HOOK = "data-inbox-placed";
