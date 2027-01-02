import { type ChangeEvent, type KeyboardEvent, useLayoutEffect, useRef, useState } from "react";
import { isInputMethodKey } from "./layers";
import { showRow } from "./panel-scroll";

export interface UseListboxRowsOptions {
  readonly hold?: boolean | undefined;
  readonly marksFirst?: boolean | undefined;
  readonly onMark?: ((row: string) => void) | undefined;
  readonly onPick?: ((row: string) => void) | undefined;
  readonly rowOf?: ((marked: string) => string | undefined) | undefined;
  readonly rows: readonly string[];
  readonly startOn?: string | null | undefined;
  readonly waits?: boolean | undefined;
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

export function listboxOpeningWords(event: KeyboardEvent<HTMLElement>): string | undefined {
  if (event.ctrlKey || event.metaKey || isInputMethodKey(event.nativeEvent)) return undefined;
  if (event.key === "ArrowDown" || event.key === "ArrowUp") return "";
  return !event.altKey && event.key.length === 1 && event.key !== " " ? event.key : undefined;
}

function rowAfter(key: string, at: number, within: number, ends: boolean): number | undefined {
  if (within === 0) return undefined;
  if (key === "ArrowDown") return at + 1 < within ? at + 1 : 0;
  if (key === "ArrowUp") return (at > 0 ? Math.min(at, within) : within) - 1;
  if (ends && key === "Home") return 0;
  return ends && key === "End" ? within - 1 : undefined;
}

export function useListboxRows({
  hold = true,
  marksFirst = true,
  onMark,
  onPick,
  rowOf,
  rows,
  startOn,
  waits = false,
}: UseListboxRowsOptions): ListboxRowsState {
  const [marked, setMarked] = useState(startOn);
  const kept = marked == null ? undefined : rows.includes(marked) ? marked : rowOf?.(marked);
  const active = marked === null ? undefined : (kept ?? (marksFirst ? rows[0] : undefined));
  const holds = marked === undefined ? hold : marked !== null && !waits;
  if (holds && active !== marked) setMarked(active);

  const move = (key: string, { ends = false, within = rows.length }: ListboxReach = {}) => {
    const at = active === undefined ? -1 : rows.indexOf(active);
    const to = rowAfter(key, at, within, ends);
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
    if (event.altKey || event.ctrlKey || event.metaKey) return false;
    const picks = event.key === "Enter" || (space && event.key === " ");
    if (picks && active !== undefined && onPick !== undefined) {
      if (!event.repeat) onPick(active);
    } else if (!move(event.key, reach) && !(reach.ends && ENDS.includes(event.key))) return false;
    event.preventDefault();
    return true;
  };

  return { active, keys, move, setActive: setMarked };
}

export interface UseListboxOptions {
  readonly extraRow?: (words: string) => string | undefined;
  readonly id: string;
  readonly labelOf: (option: string) => string;
  readonly normalize: (words: string) => string;
  readonly onMark?: (row: string) => void;
  readonly onPick: (row: string) => void;
  readonly options: readonly string[];
  readonly show?: (row: string) => void;
  readonly startOn?: string | null | undefined;
  readonly startQuery?: string | undefined;
}

export interface ListboxState extends ListboxRowsState {
  readonly activeId: string | undefined;
  readonly extra: string | undefined;
  readonly matches: (label: string) => boolean;
  readonly optionsId: string;
  readonly query: string;
  readonly rowId: (row: string) => string;
  readonly rows: readonly string[];
  readonly search: (text: string, mark?: string) => void;
  readonly searchProps: {
    readonly "aria-activedescendant": string | undefined;
    readonly "aria-controls": string;
    readonly id: string;
    readonly onChange: (event: ChangeEvent<HTMLInputElement>) => void;
    readonly onKeyDown: (event: KeyboardEvent<HTMLInputElement>) => void;
    readonly value: string;
  };
  readonly setQuery: (text: string) => void;
  readonly show: (row: string) => void;
  readonly visible: readonly string[];
}

export function useListbox({
  extraRow,
  id,
  labelOf,
  normalize,
  onMark,
  onPick,
  options,
  show: ownShow,
  startOn,
  startQuery,
}: UseListboxOptions): ListboxState {
  const rowId = (row: string) => `${id}-option-${encodeURIComponent(row)}`;
  const optionsId = `${id}-options`;
  const showDrawn = (row: string) => {
    const drawn = document.getElementById(rowId(row));
    if (drawn !== null) showRow(drawn);
  };
  const show = ownShow ?? showDrawn;
  const mark = (row: string) => {
    onMark?.(row);
    show(row);
  };
  const [query, setQuery] = useState(startQuery ?? "");
  const words = query.trim();
  const needle = normalize(words);
  const matches = (label: string) => normalize(label).includes(needle);
  const visible = options.filter((option) => matches(labelOf(option)));
  const extra = extraRow?.(words);
  const rows = extra === undefined ? visible : [...visible, extra];
  const list = useListboxRows({
    onMark: mark,
    onPick,
    rowOf: (marked) => rows.find((row) => normalize(row) === normalize(marked)),
    rows,
    startOn,
    waits: true,
  });
  const typed = useRef(false);
  const wasDrawn = useRef(false);
  useLayoutEffect(() => {
    const drawn = document.getElementById(optionsId) !== null;
    const opens = drawn && !wasDrawn.current;
    const searched = typed.current;
    wasDrawn.current = drawn;
    typed.current = false;
    if (list.active === undefined) return;
    if (searched) mark(list.active);
    else if (opens) show(list.active);
  });
  const search = (text: string, row?: string) => {
    typed.current = true;
    setQuery(text);
    list.setActive(row);
  };
  const activeId = list.active === undefined ? undefined : rowId(list.active);
  return {
    ...list,
    activeId,
    extra,
    matches,
    optionsId,
    query,
    rowId,
    rows,
    search,
    searchProps: {
      "aria-activedescendant": activeId,
      "aria-controls": optionsId,
      id: `${id}-search`,
      onChange: (event) => search(event.target.value),
      onKeyDown: (event) => {
        list.keys(event);
      },
      value: query,
    },
    setQuery,
    show,
    visible,
  };
}
