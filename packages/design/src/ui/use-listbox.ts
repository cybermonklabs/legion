import { type KeyboardEvent, useState } from "react";
import { isInputMethodKey } from "./layers";

export interface UseListboxRowsOptions {
  readonly hold?: boolean | undefined;
  readonly marksFirst?: boolean | undefined;
  readonly onMark?: ((row: string) => void) | undefined;
  readonly onPick?: ((row: string) => void) | undefined;
  readonly rows: readonly string[];
}

export interface ListboxReach {
  readonly ends?: boolean;
  readonly within?: number;
}

export interface ListboxKeys extends ListboxReach {
  readonly space?: boolean;
}

export interface ListboxRowsState {
  readonly active: string | undefined;
  readonly keys: (event: KeyboardEvent<HTMLElement>, taken?: ListboxKeys) => boolean;
  readonly move: (key: string, reach?: ListboxReach) => boolean;
  readonly setActive: (row: string | null | undefined) => void;
}

const ENDS: readonly string[] = ["Home", "End"];

function rowAfter(
  key: string,
  at: number,
  { ends = false, within = 0 }: ListboxReach
): number | undefined {
  if (within === 0) return undefined;
  if (key === "ArrowDown") return (at + 1) % within;
  if (key === "ArrowUp") return at > 0 ? at - 1 : within - 1;
  if (ends && key === "Home") return 0;
  return ends && key === "End" ? within - 1 : undefined;
}

function useMarkedRow(
  { hold = true, marksFirst = true, onMark, onPick, rows }: UseListboxRowsOptions,
  marking: {
    readonly kept: (marked: string) => string | undefined;
    readonly startOn?: string | null | undefined;
    readonly waits: boolean;
  }
): ListboxRowsState {
  const [marked, setMarked] = useState<string | null | undefined>(marking.startOn);
  const kept = marked == null ? undefined : marking.kept(marked);
  const active = marked === null ? undefined : (kept ?? (marksFirst ? rows[0] : undefined));
  const holds = marked === undefined ? hold : marked !== null && !marking.waits;
  if (holds && active !== undefined && active !== marked) setMarked(active);

  const move = (key: string, reach: ListboxReach = {}): boolean => {
    const at = active === undefined ? -1 : rows.indexOf(active);
    const to = rowAfter(key, at, { within: rows.length, ...reach });
    const row = to === undefined ? undefined : rows[to];
    if (row === undefined) return false;
    setMarked(row);
    onMark?.(row);
    return true;
  };

  const keys = (
    event: KeyboardEvent<HTMLElement>,
    { space = false, ...reach }: ListboxKeys = {}
  ): boolean => {
    if (isInputMethodKey(event.nativeEvent)) return true;
    const picks = event.key === "Enter" || (space && event.key === " ");
    if (picks && active !== undefined && onPick !== undefined) {
      if (!event.repeat) onPick(active);
    } else if (!move(event.key, reach) && !(reach.ends && ENDS.includes(event.key))) return false;
    event.preventDefault();
    return true;
  };

  return { active, keys, move, setActive: setMarked };
}

export function useListboxRows(options: UseListboxRowsOptions): ListboxRowsState {
  return useMarkedRow(options, {
    kept: (marked) => options.rows.find((row) => row === marked),
    waits: false,
  });
}

export interface UseListboxOptions {
  readonly extraRow?: (words: string) => string | undefined;
  readonly labelOf: (option: string) => string;
  readonly normalize: (words: string) => string;
  readonly onMark?: (row: string) => void;
  readonly onPick: (row: string) => void;
  readonly options: readonly string[];
  readonly startOn?: string | null | undefined;
  readonly startQuery?: string | undefined;
}

export interface ListboxState extends ListboxRowsState {
  readonly extra: string | undefined;
  readonly matches: (label: string) => boolean;
  readonly query: string;
  readonly rows: readonly string[];
  readonly search: (text: string) => void;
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
  const words = query.trim();
  const needle = normalize(words);
  const matches = (label: string) => normalize(label).includes(needle);
  const visible = options.filter((option) => matches(labelOf(option)));
  const extra = extraRow?.(words);
  const rows = extra === undefined ? visible : [...visible, extra];
  const list = useMarkedRow(
    { onMark, onPick, rows },
    {
      kept: (marked) =>
        rows.find((row) => row === marked) ??
        rows.find((row) => normalize(row) === normalize(marked)),
      startOn,
      waits: true,
    }
  );
  return {
    ...list,
    extra,
    matches,
    query,
    rows,
    search: (text) => {
      setQuery(text);
      list.setActive(undefined);
    },
    setQuery,
    visible,
  };
}
