import { TABLE_PAGE_SIZE } from "@legion/proof-editor/table-rows";
import { createContext, type ReactNode, useContext, useState } from "react";

export interface TablePage {
  readonly index: number;
  readonly size: number;
}

export interface MarkdownTableView {
  readonly sort: { readonly column: string; readonly descending: boolean } | null;
  readonly search: string;
  readonly filters: ReadonlyMap<string, string | readonly string[]>;
  readonly open: boolean;
  readonly page: TablePage | null;
  readonly allRows: boolean;
  readonly widths: ReadonlyMap<string, number>;
  readonly starts: ReadonlyMap<string, number> | undefined;
  readonly columnsOpen: boolean;
}

export const EMPTY_VIEW: MarkdownTableView = {
  allRows: false,
  columnsOpen: false,
  filters: new Map(),
  open: false,
  page: null,
  search: "",
  sort: null,
  starts: undefined,
  widths: new Map(),
};

export function tableViewActive(view: MarkdownTableView): boolean {
  return view.sort !== null || view.search.trim() !== "" || view.filters.size > 0;
}

export interface MarkdownTableViews {
  read(key: string): MarkdownTableView;
  revision(): number;
  subscribe(listener: () => void): () => void;
  update(key: string, read: (previous: MarkdownTableView) => MarkdownTableView): void;
}

function createTableViews(): MarkdownTableViews {
  const views = new Map<string, MarkdownTableView>();
  const listeners = new Set<() => void>();
  let revision = 0;
  return {
    read: (key: string) => views.get(key) ?? EMPTY_VIEW,
    revision: () => revision,
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    update(key: string, read: (previous: MarkdownTableView) => MarkdownTableView) {
      const previous = views.get(key) ?? EMPTY_VIEW;
      let next = read(previous);
      if (next === previous) return;
      if (
        next.page !== null &&
        next.page === previous.page &&
        (next.sort !== previous.sort ||
          next.search !== previous.search ||
          next.filters !== previous.filters)
      ) {
        next = { ...next, page: { ...next.page, index: 0 } };
      }
      if (next.page?.index === 0 && next.page.size === TABLE_PAGE_SIZE) {
        next = { ...next, page: null };
      }
      if (
        !next.open &&
        !next.allRows &&
        next.page === null &&
        !tableViewActive(next) &&
        next.widths.size === 0 &&
        !next.columnsOpen
      ) {
        views.delete(key);
      } else views.set(key, next);
      revision += 1;
      for (const listener of listeners) listener();
    },
  };
}

const TableViews = createContext<MarkdownTableViews | null>(null);

export function MarkdownTableViewsProvider({ children }: { readonly children: ReactNode }) {
  const [views] = useState(createTableViews);
  return <TableViews.Provider value={views}>{children}</TableViews.Provider>;
}

export function useMarkdownTableViews(): MarkdownTableViews {
  const page = useContext(TableViews);
  const [local] = useState(() => page ?? createTableViews());
  return page ?? local;
}
