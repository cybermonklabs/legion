import { useSyncExternalStore } from "react";

import type { MarkdownEngine } from "./markdown-engine";

/**
 * The shared Markdown engine once a load (`markdown-engine.ts`) has resolved, and the components
 * that draw again when it does. It is a module of its own so that the readers of a fact of the
 * syntax that the engine's own projection calls (`party-references.ts`, `text-references.ts`,
 * `code-ranges.ts`) read the engine without importing the module that imports them.
 */

/** The engine the newest resolved load produced: what a body renders with synchronously. The
 *  engine serves every pair of parse policies (each is a parse argument), and a parse that
 *  throws no longer evicts it - the headless editor drops only its own refused parser.
 *  `renderWithEngine` reads this binding itself, not `loadedEngine`, so a row that stands a
 *  cold engine in for `loadedEngine` still has a body with no tree drawn in its own task. Only
 *  `engineLoaded` writes it. */
export let readyEngine: MarkdownEngine | undefined;

/** The components that draw again once the engine loads (`useLoadedMarkdownEngine`). */
const engineListeners = new Set<() => void>();

function subscribeToEngine(listener: () => void): () => void {
  engineListeners.add(listener);
  return () => {
    engineListeners.delete(listener);
  };
}

/** Keeps `engine`, which a load resolved to, as the shared engine, and draws again every
 *  component that reads it. */
export function engineLoaded(engine: MarkdownEngine): void {
  readyEngine = engine;
  for (const listener of engineListeners) listener();
}

/**
 * The shared engine when a load has already resolved, and `undefined` until then: what a caller
 * that must answer in this task draws or parses with. It starts no load of its own - a caller
 * that wants one awaits `warmMarkdownRenderer` first, as the change marks' caller does - and so
 * is the synchronous half of `renderWithEngine` without its callback or its background load.
 */
export function loadedEngine(): MarkdownEngine | undefined {
  return readyEngine;
}

/**
 * The shared engine once it has loaded, and `undefined` before: a component that reads a fact of
 * the syntax while it draws (a draft's parties, the reader's own words, a stored text with no
 * server tree) draws again when the load lands. It starts no load: a surface warms the engine
 * when the reader turns to it (`warmMarkdownRenderer` at a box's focus), so a page whose text
 * arrives with a server tree fetches none of it before its first screen.
 */
export function useLoadedMarkdownEngine(): MarkdownEngine | undefined {
  return useSyncExternalStore(subscribeToEngine, loadedEngine, loadedEngine);
}
