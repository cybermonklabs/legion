import { useCallback, useSyncExternalStore } from "react";

/**
 * The view a reader makes of one Markdown table: the widths they set,
 * the sort, the search, the filters, and whether **Search and filter** is open. It is kept in the
 * page, above any editor or painted post, keyed by a string the place that draws the table gives
 * (the block id of a document's table; the post and the table's place in it), so it stays when
 * the page builds the editor again or paints the post again. Nothing of it goes to the address,
 * to `localStorage`, to `sessionStorage` or to the server: a reload starts every table afresh,
 * and no other reader sees it.
 *
 * What it keeps by column is keyed by the column's key, which is its header's words
 * (`markdown-table-cells.ts`), so it is kept in maps: a header named `constructor`, `toString` or
 * `__proto__` reads no member of `Object.prototype`.
 */
export interface MarkdownTableViewState {
  /** The width, in CSS pixels, of each column the reader changed, by its key; a column at its
   *  start width has none. */
  readonly widths: ReadonlyMap<string, number>;
  /** The start width of every column, by its key, while any width is set: what each column took
   *  with no width set, measured once at the first width set, so a frame drawn again lays out the
   *  columns the reader left alone at the widths they had, whatever its headers hold by then. */
  readonly starts?: ReadonlyMap<string, number>;
  /** The one column the rows are sorted by, and whether from Z to A. */
  readonly sort: { readonly column: string; readonly desc: boolean } | null;
  readonly search: string;
  /** Each filter that is on, by its column's key: the values picked from a list filter, or the
   *  text typed in a text filter. The kind stays the one the filter was made with while it is on
   *  (`markdown-table-model.ts`). */
  readonly filters: ReadonlyMap<string, readonly string[] | string>;
  /** Whether **Search and filter** is open. */
  readonly open: boolean;
}

/** No filter. */
const NO_FILTERS: MarkdownTableViewState["filters"] = new Map();

/** A table as it first shows: the start widths, the order of the document, every row. */
export const EMPTY_TABLE_VIEW: MarkdownTableViewState = Object.freeze({
  filters: NO_FILTERS,
  open: false,
  search: "",
  sort: null,
  widths: new Map(),
});

const views = new Map<string, MarkdownTableViewState>();
const listeners = new Map<string, Set<() => void>>();

/** Whether `view` is a table as it first shows. */
function isEmptyView(view: MarkdownTableViewState): boolean {
  return (
    !view.open &&
    view.sort === null &&
    view.search === "" &&
    view.filters.size === 0 &&
    view.widths.size === 0
  );
}

/** The view of the table `key` names, `EMPTY_TABLE_VIEW` for one nobody changed. */
export function readTableView(key: string): MarkdownTableViewState {
  return views.get(key) ?? EMPTY_TABLE_VIEW;
}

/** Changes the view of the table `key` names and tells its subscribers. A filter that holds
 *  nothing is taken off, the start widths go with the last width, and a view that is back to
 *  `EMPTY_TABLE_VIEW` is deleted. */
export function updateTableView(
  key: string,
  update: (view: MarkdownTableViewState) => MarkdownTableViewState
): void {
  const before = readTableView(key);
  const changed = update(before);
  if (changed === before) return;
  const kept = [...changed.filters].filter(([, value]) => value.length > 0);
  let next =
    kept.length === changed.filters.size ? changed : { ...changed, filters: new Map(kept) };
  if (next.starts !== undefined && next.widths.size === 0) {
    const { starts: _, ...unsized } = next;
    next = unsized;
  }
  if (isEmptyView(next)) views.delete(key);
  else views.set(key, next);
  for (const listener of [...(listeners.get(key) ?? [])]) listener();
}

/** Calls `listener` at each change of the view of the table `key` names, until the answer is
 *  called. A key with no subscriber left keeps no set of them. */
export function subscribeTableView(key: string, listener: () => void): () => void {
  let set = listeners.get(key);
  if (set === undefined) {
    set = new Set();
    listeners.set(key, set);
  }
  set.add(listener);
  return () => {
    const current = listeners.get(key);
    current?.delete(listener);
    if (current?.size === 0) listeners.delete(key);
  };
}

/** The view of the table `key` names, drawn again at each change of it. */
export function useMarkdownTableView(key: string): MarkdownTableViewState {
  const subscribe = useCallback((listener: () => void) => subscribeTableView(key, listener), [key]);
  const read = useCallback(() => readTableView(key), [key]);
  return useSyncExternalStore(subscribe, read, read);
}

/** Whether `view` narrows or orders the rows, so the table takes no edits: a sort, a search
 *  of any word, or a filter is on. **Search and filter** open with none of them is not. */
export function tableViewActive(view: MarkdownTableViewState): boolean {
  return view.sort !== null || view.search.trim() !== "" || view.filters.size > 0;
}

/** `view` with no sort, no search and no filter: what **Clear** leaves, the widths and whether
 *  **Search and filter** is open kept. */
export function clearedView(view: MarkdownTableViewState): MarkdownTableViewState {
  return { ...view, filters: NO_FILTERS, search: "", sort: null };
}

/** The sort after a press on `column`'s sort control: A to Z, then Z to A, then the order of the
 *  document. A press on another column sorts by it alone, from A to Z. */
export function nextSort(
  sort: MarkdownTableViewState["sort"],
  column: string
): MarkdownTableViewState["sort"] {
  if (sort === null || sort.column !== column) return { column, desc: false };
  return sort.desc ? null : { column, desc: true };
}
