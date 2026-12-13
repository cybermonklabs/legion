import { spyOn } from "bun:test";
import { act } from "@testing-library/react";
import { useSyncExternalStore } from "react";

import * as engineState from "../features/refs/engine-state";
import * as markdownEngine from "../features/refs/markdown-engine";

/** The Markdown engine as a page holds it before its load lands, and the load itself. */
export interface ColdEngine {
  /** Hands every reader the engine the file loaded, and draws again every component that reads
   *  it (`useLoadedMarkdownEngine`), as a load landing does. */
  readonly load: () => void;
  readonly restore: () => void;
}

/** The engine as a page sees it before its load lands: none, to every reader of it, until
 *  `load` hands them the one the file's `beforeAll` loaded and draws again every component that
 *  reads it (`useLoadedMarkdownEngine`). A press or a focus that warms the engine finds its load
 *  started, and nothing lands until `load`. */
export function coldEngine(): ColdEngine {
  const real = engineState.loadedEngine();
  if (real === undefined) throw new Error("the Markdown engine did not load");
  let shown: markdownEngine.MarkdownEngine | undefined;
  const listeners = new Set<() => void>();
  const subscribe = (listener: () => void) => {
    listeners.add(listener);
    return () => {
      listeners.delete(listener);
    };
  };
  const read = () => shown;
  const spies = [
    spyOn(engineState, "loadedEngine").mockImplementation(read),
    spyOn(engineState, "useLoadedMarkdownEngine").mockImplementation(() =>
      useSyncExternalStore(subscribe, read, read)
    ),
    spyOn(markdownEngine, "warmMarkdownRenderer").mockResolvedValue(undefined),
  ];
  return {
    load: () =>
      act(() => {
        shown = real;
        for (const listener of listeners) listener();
      }),
    restore: () => {
      for (const spy of spies) spy.mockRestore();
    },
  };
}
