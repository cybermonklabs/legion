import { type KeyboardEvent, useLayoutEffect, useState } from "react";
import { isInputMethodKey } from "./layers";

export interface UseListboxOptions {
  readonly extraRow?: (words: string) => string | undefined;
  readonly labelOf: (option: string) => string;
  readonly normalize: (words: string) => string;
  readonly onMark?: (row: string) => void;
  readonly onPick: (row: string) => void;
  readonly options: readonly string[];
  readonly startOn?: string | undefined;
  readonly startQuery?: string | undefined;
}

export interface ListboxKeys {
  readonly ends?: boolean;
  readonly space?: boolean;
}

export interface ListboxState {
  readonly active: string | undefined;
  readonly extra: string | undefined;
  readonly keys: (event: KeyboardEvent<HTMLElement>, taken?: ListboxKeys) => boolean;
  readonly matches: (label: string) => boolean;
  readonly query: string;
  readonly rows: readonly string[];
  readonly search: (text: string) => void;
  readonly setActive: (row: string | null | undefined) => void;
  readonly setQuery: (text: string) => void;
  readonly visible: readonly string[];
}

export function useListbox({
  extraRow,
  labelOf,
  normalize,
  onMark,
  onPick,
  options,
  startOn,
  startQuery,
}: UseListboxOptions): ListboxState {
  const [query, setQuery] = useState(startQuery ?? "");
  const [marked, setMarked] = useState<string | null | undefined>(startOn);
  const words = query.trim();
  const needle = normalize(words);
  const matches = (label: string) => normalize(label).includes(needle);
  const visible = options.filter((option) => matches(labelOf(option)));
  const extra = extraRow?.(words);
  const rows = extra === undefined ? visible : [...visible, extra];
  const kept =
    marked == null
      ? undefined
      : (rows.find((row) => row === marked) ??
        rows.find((row) => normalize(row) === normalize(marked)));
  const active = marked === null ? undefined : (kept ?? rows[0]);
  useLayoutEffect(() => {
    if (marked === undefined && active !== undefined) setMarked(active);
  });

  const keys = (
    event: KeyboardEvent<HTMLElement>,
    { ends = false, space = false }: ListboxKeys = {}
  ): boolean => {
    if (isInputMethodKey(event.nativeEvent)) return true;
    const mark = (row: string | undefined) => {
      event.preventDefault();
      if (row === undefined) return true;
      setMarked(row);
      onMark?.(row);
      return true;
    };
    const at = active === undefined ? -1 : rows.indexOf(active);
    switch (event.key) {
      case "ArrowDown":
        return rows.length > 0 && mark(rows[(at + 1) % rows.length]);
      case "ArrowUp":
        return rows.length > 0 && mark(at > 0 ? rows[at - 1] : rows.at(-1));
      case "Home":
        return ends && mark(rows[0]);
      case "End":
        return ends && mark(rows.at(-1));
      case "Enter":
      case " ":
        if (active === undefined || (event.key === " " && !space)) return false;
        event.preventDefault();
        if (!event.repeat) onPick(active);
        return true;
      default:
        return false;
    }
  };

  return {
    active,
    extra,
    keys,
    matches,
    query,
    rows,
    search: (text) => {
      setQuery(text);
      setMarked(undefined);
    },
    setActive: setMarked,
    setQuery,
    visible,
  };
}
