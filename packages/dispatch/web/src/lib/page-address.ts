import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { cutText } from "@legion/contracts/text-cut";
import type {
  ColumnFiltersState,
  GroupingState,
  PaginationState,
  SortingState,
} from "@tanstack/react-table";
import { createElement, type ReactElement, useCallback, useMemo } from "react";
import {
  Navigate,
  type NavigationType,
  useLocation,
  useNavigate,
  useNavigationType,
  useSearchParams,
} from "react-router-dom";

export function useAddressParams(): URLSearchParams {
  const [params] = useSearchParams();
  return params;
}

export interface PageAddress {
  readonly hash: string;
  readonly pathname: string;
  readonly search: string;
}

export function usePageAddress(): PageAddress {
  return useLocation();
}

export function useNavigationState(): unknown {
  return useLocation().state;
}

export interface HistoryEntry {
  readonly back: () => void;
  readonly key: string;
  readonly navigationType: NavigationType;
  readonly state: unknown;
}

let traversals = 0;
let traversedTo: string | undefined;

if (typeof window !== "undefined") {
  window.addEventListener("popstate", () => {
    traversals += 1;
    const state: unknown = window.history.state;
    const key =
      typeof state === "object" && state !== null && "key" in state ? state.key : undefined;
    traversedTo = typeof key === "string" && key !== "" ? key : "default";
  });
}

/** How many Backs and Forwards the page has taken. Each is counted before the router draws the
 *  entry it goes to, since this module is loaded before the router listens. */
export function traversalsSoFar(): number {
  return traversals;
}

/** The key, as `useHistoryEntry` gives it, of the history entry the last Back or Forward went to. */
export function lastTraversedTo(): string | undefined {
  return traversedTo;
}

export function useHistoryEntry(): HistoryEntry {
  const { key, state } = useLocation();
  const navigationType = useNavigationType();
  const navigate = useNavigate();
  const back = useCallback(() => navigate(-1), [navigate]);
  return useMemo(() => ({ back, key, navigationType, state }), [back, key, navigationType, state]);
}

export type AddressUpdate = (rewrite: (params: URLSearchParams) => URLSearchParams) => void;

export function useAddressUpdate(): AddressUpdate {
  const [, setSearchParams] = useSearchParams();
  return useCallback(
    (rewrite: (params: URLSearchParams) => URLSearchParams) => {
      setSearchParams((current) => rewrite(copyAddress(current)), { replace: true });
    },
    [setSearchParams]
  );
}

export interface AddressNavigateOptions {
  readonly replace?: boolean;
  readonly state?: unknown;
}

export function useAddressNavigate(): (path: string, options?: AddressNavigateOptions) => void {
  const navigate = useNavigate();
  return useCallback(
    (path: string, options?: AddressNavigateOptions) => {
      navigate(path, { replace: options?.replace ?? true, state: options?.state });
    },
    [navigate]
  );
}

export function loadWholePage(href: string): void {
  window.location.assign(href);
}

export interface AddressRedirectProps {
  readonly keepQuery?: boolean;
  readonly to: string;
}

export function AddressRedirect({ keepQuery = false, to }: AddressRedirectProps): ReactElement {
  const { search } = usePageAddress();
  return createElement(Navigate, {
    replace: true,
    to: keepQuery ? { pathname: to, search } : to,
  });
}

export function copyAddress(init?: string | URLSearchParams): URLSearchParams {
  return new URLSearchParams(init);
}

export function addressPath(pathname: string, query: URLSearchParams, hash = ""): string {
  const search = query.toString();
  return `${pathname}${search === "" ? "" : `?${search}`}${hash}`;
}

export function addressWithParam(location: PageAddress, name: string, value: string): string {
  const params = copyAddress(location.search);
  params.set(name, value);
  return addressPath(location.pathname, params, location.hash);
}

export function capSearchQuery(next: string): string {
  return cutText(next, SEARCH_QUERY_MAX);
}

export interface AddressParam<T> {
  read(params: URLSearchParams, name: string): T;
  write(params: URLSearchParams, name: string, value: T): void;
}

export function textParam(): AddressParam<string> {
  return {
    read: (params, name) => params.get(name) ?? "",
    write: (params, name, value) => {
      if (value === "") params.delete(name);
      else params.set(name, value);
    },
  };
}

export function cappedTextParam(): AddressParam<string> {
  return {
    read: (params, name) => params.get(name) ?? "",
    write: (params, name, value) => {
      if (value === "") params.delete(name);
      else params.set(name, capSearchQuery(value));
    },
  };
}

export function commaListText(values: readonly string[]): string {
  return values.map((value) => value.replace(/[\\,]/g, (char) => `\\${char}`)).join(",");
}

export function commaListParam(): AddressParam<readonly string[]> {
  return {
    read: (params, name) =>
      (params.get(name)?.match(/(?:\\[\\,]|[^,])+/g) ?? []).map((value) =>
        value.replace(/\\([\\,])/g, "$1")
      ),
    write: (params, name, value) => {
      if (value.length === 0) params.delete(name);
      else params.set(name, commaListText(value));
    },
  };
}

export function repeatedParam(): AddressParam<readonly string[]> {
  return {
    read: (params, name) => params.getAll(name),
    write: (params, name, value) => {
      params.delete(name);
      for (const one of value) params.append(name, one);
    },
  };
}

export function flagParam(): AddressParam<boolean> {
  return {
    read: (params, name) => params.get(name) === "1",
    write: (params, name, value) => {
      if (value) params.set(name, "1");
      else params.delete(name);
    },
  };
}

export function choiceParam<T extends string>(values: readonly T[], fallback: T): AddressParam<T> {
  return {
    read: (params, name) => {
      const value = params.get(name);
      return values.find((one) => one === value) ?? fallback;
    },
    write: (params, name, value) => {
      if (value === fallback) params.delete(name);
      else params.set(name, value);
    },
  };
}

export function numberParam(fallback: number): AddressParam<number> {
  return {
    read: (params, name) => {
      const value = Number(params.get(name));
      return params.has(name) && Number.isSafeInteger(value) ? value : fallback;
    },
    write: (params, name, value) => {
      if (value === fallback) params.delete(name);
      else params.set(name, String(value));
    },
  };
}

export type AddressSpec = Readonly<Record<string, AddressParam<unknown>>>;

export type AddressValues<S extends AddressSpec> = {
  [K in keyof S]: S[K] extends AddressParam<infer T> ? T : never;
};

function writeAddressFields<S extends AddressSpec>(
  params: URLSearchParams,
  spec: S,
  values: Partial<AddressValues<S>>
): URLSearchParams {
  const written = values as Record<string, unknown>;
  for (const [name, param] of Object.entries(spec)) {
    if (name in written) param.write(params, name, written[name]);
  }
  return params;
}

export function withAddressFields<S extends AddressSpec>(
  params: URLSearchParams,
  spec: S,
  values: Partial<AddressValues<S>>
): URLSearchParams {
  return writeAddressFields(copyAddress(params), spec, values);
}

export function fieldsAddress<S extends AddressSpec>(
  pathname: string,
  spec: S,
  values: Partial<AddressValues<S>>
): string | null {
  const params = writeAddressFields(copyAddress(), spec, values);
  const given = values as Record<string, unknown>;
  for (const [name, param] of Object.entries(spec)) {
    if (name in given && !sameAddressValue(param.read(params, name), given[name])) return null;
  }
  return addressPath(pathname, params);
}

function sameAddressValue(read: unknown, given: unknown): boolean {
  if (Array.isArray(read) && Array.isArray(given)) {
    return read.length === given.length && read.every((one, index) => one === given[index]);
  }
  return read === given;
}

export function useAddressFields<S extends AddressSpec>(
  spec: S
): readonly [AddressValues<S>, (next: Partial<AddressValues<S>>) => void] {
  const params = useAddressParams();
  const update = useAddressUpdate();
  const values = useMemo(() => {
    const read: Record<string, unknown> = {};
    for (const [name, param] of Object.entries(spec)) read[name] = param.read(params, name);
    return read as AddressValues<S>;
  }, [params, spec]);
  const set = useCallback(
    (next: Partial<AddressValues<S>>) =>
      update((current) => writeAddressFields(current, spec, next)),
    [spec, update]
  );
  return [values, set] as const;
}

export function useAddressParam<T>(
  name: string,
  param: AddressParam<T>
): readonly [T, (next: T) => void] {
  const params = useAddressParams();
  const update = useAddressUpdate();
  const value = useMemo(() => param.read(params, name), [name, param, params]);
  const set = useCallback(
    (next: T) =>
      update((current) => {
        param.write(current, name, next);
        return current;
      }),
    [name, param, update]
  );
  return [value, set] as const;
}

const CAPPED_TEXT = cappedTextParam();

export function useCappedAddressParam(name: string): readonly [string, (next: string) => void] {
  return useAddressParam(name, CAPPED_TEXT);
}

export interface TableAddressView {
  sorting: SortingState;
  grouping: GroupingState;
  filters: ColumnFiltersState;
  search: string;
  page: number;
  pageSize: number;
}

export interface TableAddressGrammar<V extends TableAddressView = TableAddressView> {
  read(params: URLSearchParams): V;
  write(params: URLSearchParams, view: V): URLSearchParams;
}

export interface TableAddressColumn {
  readonly id: string;
  readonly groups: boolean;
  readonly filter: "text" | "values" | "none";
}

export interface TableAddressOptions {
  prefix?: string;
  pageSize?: number;
  pageSizes?: readonly number[];
  defaultSorting?: SortingState;
  columns?: readonly TableAddressColumn[];
}

const TABLE_GROUP = textParam();
const TABLE_SEARCH = textParam();
const TABLE_FILTER = repeatedParam();

function sortingText(sorting: SortingState): string {
  return sorting.map(({ id, desc }) => `${desc ? "-" : ""}${id}`).join(",");
}

export function tableAddressGrammar(options: TableAddressOptions = {}): TableAddressGrammar {
  const { columns, defaultSorting = [], pageSizes } = options;
  const prefix = options.prefix === undefined || options.prefix === "" ? "" : `${options.prefix}.`;
  const defaultPageSize = options.pageSize ?? 25;
  const sortName = `${prefix}sort`;
  const groupName = `${prefix}group`;
  const searchName = `${prefix}q`;
  const pageName = `${prefix}page`;
  const sizeName = `${prefix}size`;
  const filterPrefix = `${prefix}f.`;
  const page = numberParam(1);
  const size = numberParam(defaultPageSize);
  const defaultSort = sortingText(defaultSorting);
  const named = columns === undefined ? undefined : new Set(columns.map(({ id }) => id));
  const grouped =
    columns === undefined
      ? undefined
      : new Set(columns.filter((column) => column.groups).map(({ id }) => id));
  return {
    read: (params) => {
      const sort = params.get(sortName);
      const sorting = (sort ?? "")
        .split(",")
        .filter((part) => part !== "" && part !== "-")
        .map((part) => ({ id: part.replace(/^-/, ""), desc: part.startsWith("-") }))
        .filter(({ id }) => named === undefined || named.has(id));
      const group = TABLE_GROUP.read(params, groupName);
      const pageSize = size.read(params, sizeName);
      return {
        sorting: sort === "" ? [] : sorting.length > 0 ? sorting : defaultSorting,
        grouping: group !== "" && (grouped === undefined || grouped.has(group)) ? [group] : [],
        filters:
          columns === undefined
            ? [...new Set(params.keys())]
                .filter((key) => key.startsWith(filterPrefix))
                .map((key) => ({ id: key.slice(filterPrefix.length), value: params.getAll(key) }))
            : columns.flatMap(({ id, filter }) => {
                const values = TABLE_FILTER.read(params, `${filterPrefix}${id}`);
                if (filter === "none" || values.length === 0) return [];
                return [{ id, value: filter === "text" ? values[0] : values }];
              }),
        search: TABLE_SEARCH.read(params, searchName),
        page: Math.max(page.read(params, pageName) - 1, 0),
        pageSize:
          pageSizes === undefined
            ? Math.max(pageSize, 1)
            : pageSizes.includes(pageSize)
              ? pageSize
              : defaultPageSize,
      };
    },
    write: (params, view) => {
      const next = copyAddress(params);
      for (const key of [...next.keys()]) {
        if (!key.startsWith(filterPrefix)) continue;
        if (named === undefined || named.has(key.slice(filterPrefix.length))) next.delete(key);
      }
      const sort = sortingText(view.sorting);
      if (sort === defaultSort) next.delete(sortName);
      else next.set(sortName, sort);
      TABLE_GROUP.write(next, groupName, view.grouping[0] ?? "");
      for (const filter of view.filters) {
        const values = Array.isArray(filter.value) ? filter.value : [filter.value];
        const written = values.map((value) => String(value));
        TABLE_FILTER.write(
          next,
          `${filterPrefix}${filter.id}`,
          columns === undefined ? written : written.filter((value) => value !== "")
        );
      }
      TABLE_SEARCH.write(next, searchName, view.search);
      page.write(next, pageName, view.page + 1);
      size.write(next, sizeName, view.pageSize);
      return next;
    },
  };
}

export interface TableAddress<V extends TableAddressView = TableAddressView> {
  params: URLSearchParams;
  view: V;
  setSorting: (update: SortingState | ((current: SortingState) => SortingState)) => void;
  setGrouping: (update: GroupingState | ((current: GroupingState) => GroupingState)) => void;
  setFilters: (
    update: ColumnFiltersState | ((current: ColumnFiltersState) => ColumnFiltersState)
  ) => void;
  setSearch: (search: string) => void;
  setPagination: (
    update: PaginationState | ((current: PaginationState) => PaginationState)
  ) => void;
}

export function useTableAddress<V extends TableAddressView>(
  grammar: TableAddressGrammar<V>
): TableAddress<V> {
  const params = useAddressParams();
  const update = useAddressUpdate();
  const view = useMemo(() => grammar.read(params), [grammar, params]);
  const updateView = (next: (current: V) => V) =>
    update((current) => grammar.write(current, next(grammar.read(current))));
  return {
    params,
    view,
    setSorting: (update) =>
      updateView((current) => ({
        ...current,
        sorting: typeof update === "function" ? update(current.sorting) : update,
        page: 0,
      })),
    setGrouping: (update) =>
      updateView((current) => ({
        ...current,
        grouping: typeof update === "function" ? update(current.grouping) : update,
        page: 0,
      })),
    setFilters: (update) =>
      updateView((current) => ({
        ...current,
        filters: typeof update === "function" ? update(current.filters) : update,
        page: 0,
      })),
    setSearch: (search) =>
      updateView((current) => ({ ...current, search: capSearchQuery(search), page: 0 })),
    setPagination: (update) =>
      updateView((current) => {
        const next =
          typeof update === "function"
            ? update({ pageIndex: current.page, pageSize: current.pageSize })
            : update;
        return { ...current, page: next.pageIndex, pageSize: next.pageSize };
      }),
  };
}
