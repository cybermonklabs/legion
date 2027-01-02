import { createContext, useContext, useSyncExternalStore } from "react";

import type { LinesShown } from "./tree-line-store";
import type { Line } from "./tree-lines";

export interface LinesNow {
  readonly lineOf: (key: string) => Line | undefined;
  readonly subscribe: (listener: () => void) => () => void;
}

const NO_LINES: LinesNow = { lineOf: () => undefined, subscribe: () => () => undefined };

const LinesNowContext = createContext<LinesNow>(NO_LINES);

export const LinesNowProvider = LinesNowContext.Provider;

function sameFields(one: Line, other: Line): boolean {
  const fields = Object.keys(one);
  return (
    fields.length === Object.keys(other).length &&
    fields.every((field) => Reflect.get(one, field) === Reflect.get(other, field))
  );
}

export function freshLines(
  store: {
    readonly snapshot: () => LinesShown;
    readonly subscribe: (listener: () => void) => () => void;
  },
  shown: (line: Line) => Line
): LinesNow {
  const drawn = new WeakMap<Line, Line>();
  return {
    lineOf: (key) => {
      const line = store.snapshot().lines.find((each) => each.key === key);
      if (line === undefined) return undefined;
      const now = shown(line);
      if (now === line) return line;
      const held = drawn.get(line);
      if (held !== undefined && sameFields(held, now)) return held;
      drawn.set(line, now);
      return now;
    },
    subscribe: store.subscribe,
  };
}

export function useLineNow(key: string): Line | undefined {
  const { lineOf, subscribe } = useContext(LinesNowContext);
  const read = () => lineOf(key);
  return useSyncExternalStore(subscribe, read, read);
}
