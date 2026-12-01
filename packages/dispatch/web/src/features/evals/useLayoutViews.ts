import { useQueries } from "@tanstack/react-query";
import { useMemo } from "react";

import { type EvalKind, evalsLayoutViewQuery } from "../../api/queries";
import type { EvalLayoutItem, EvalLayoutResponse } from "../../api/types";
import { LAYOUT_KINDS } from "./layoutViews";
import { type EvalsScope, laterOffsets } from "./useEvalsViews";

/** What a section's box reads of one kind's layout view (`evals-layout`): its first page's
 *  answer once it has landed, and every eval of the pages landed, in their order. A view that is
 *  refused, or has not answered, has no answer: the evals view's own state sizes the box then
 *  (`boxViewOf`). */
export interface LayoutViewState {
  readonly kind: EvalKind;
  readonly answer: EvalLayoutResponse | undefined;
  readonly items: readonly EvalLayoutItem[];
}

/** What a reader keeps of each page of a layout view: the page as answered, or the part of it the
 *  reader draws. One function for the reader's life, as `EvalsViewSelect` is. */
export type LayoutViewSelect = (answer: EvalLayoutResponse) => EvalLayoutResponse;

/** The items of a view that holds none yet: one array, so its readers' comparisons hold. */
const NO_ITEMS: readonly EvalLayoutItem[] = [];

/**
 * The layout views of `kinds` over `scope`, all subscribed at once (dispatch://INFRA-2918): one
 * view for each of `kinds` that has one (`LAYOUT_KINDS`), and, for a kind whose first answer
 * counts more than a page holds, one view more per page at the next offset, as `useEvalsViews`
 * reads them. A view is shared by every component that asks for it, through its query key; a kind
 * that has no layout view is not in the answer. The layout is never narrowed (the kinds it covers
 * are those no facet narrows), so `scope`'s narrowing changes none of its views. `select` keeps
 * the part of each page a reader draws, as `useEvalsViews`' does. The queries are built again only
 * when `scope`, `kinds` or `select` is another object, so a caller hands the same objects while
 * they stand.
 */
export function useLayoutViews(
  scope: EvalsScope,
  kinds: readonly EvalKind[],
  select?: LayoutViewSelect
): LayoutViewState[] {
  const held = useMemo(() => kinds.filter((kind) => LAYOUT_KINDS.includes(kind)), [kinds]);
  const firstPages = useMemo(
    () => held.map((kind) => ({ ...evalsLayoutViewQuery({ ...scope, kind, offset: 0 }), select })),
    [held, scope, select]
  );
  const firsts = useQueries({ queries: firstPages });
  const later = held.flatMap((kind, index) =>
    laterOffsets(firsts[index]?.data?.total ?? 0).map((offset) => ({ kind, offset }))
  );
  const rest = useQueries({
    queries: later.map(({ kind, offset }) => ({
      ...evalsLayoutViewQuery({ ...scope, kind, offset }),
      select,
    })),
  });
  return held.map((kind, index) => {
    const first = firsts[index]?.data;
    const pages = [first, ...rest.filter((_, at) => later[at]?.kind === kind).map((p) => p.data)];
    // A kind of one page keeps that page's items as the query holds them, the same array until
    // that view's own answer moves it.
    const items =
      pages.length === 1 ? (first?.items ?? NO_ITEMS) : pages.flatMap((page) => page?.items ?? []);
    return { answer: first, items, kind };
  });
}
