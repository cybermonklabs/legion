import type { InfiniteData } from "@tanstack/react-query";

import { standsFailed } from "./reference-target";
import {
  heldReferencedByRows,
  type ReferencedByCount,
  type ReferencedByPage,
  type ReferencedByReadState,
  referencedByView,
} from "./referenced-by-pages";

export interface ReferencedByPagesRead {
  readonly errorUpdateCount: number;
  readonly isFetching: boolean;
  readonly isPending: boolean;
}

export interface ReferencedByDrawingInput {
  readonly state: ReferencedByReadState;
  readonly pages: InfiniteData<ReferencedByPage> | undefined;
  readonly count: ReferencedByCount | undefined;
  readonly window: number;
  readonly read: ReferencedByPagesRead;
  readonly pressing: boolean;
}

export type ReferencedByFooter =
  | { readonly kind: "retry"; readonly busy: boolean; readonly window: number }
  | {
      readonly kind: "more";
      readonly left: number | undefined;
      readonly reads: boolean;
      readonly disabled: boolean;
    };

export interface ReferencedByDrawing {
  readonly heading: number | undefined;
  readonly loading: boolean;
  readonly empty: boolean;
  readonly rows: number;
  readonly unavailable: { readonly retrying: boolean } | undefined;
  readonly footer: ReferencedByFooter | undefined;
}

export function referencedByDrawing({
  count,
  pages,
  pressing,
  read,
  state,
  window,
}: ReferencedByDrawingInput): ReferencedByDrawing {
  const view = referencedByView(state, pages, count, window);
  const held = heldReferencedByRows(pages)?.length ?? 0;
  const follows = pages?.pages.at(-1)?.more === true;
  const details = state.surface === "details";
  const unavailable =
    !view.failed &&
    (standsFailed({ data: pages, errorUpdateCount: read.errorUpdateCount }) || view.refreshFailed)
      ? { retrying: read.isFetching }
      : undefined;
  const more = { disabled: pressing, kind: "more", left: view.left, reads: view.reads } as const;
  const footer: ReferencedByFooter | undefined = view.failed
    ? { busy: pressing, kind: "retry", window: state.failed?.window ?? window }
    : details
      ? view.left !== undefined || held > window || view.reads
        ? more
        : undefined
      : view.more
        ? { ...more, left: undefined }
        : undefined;
  return {
    empty: pages !== undefined && !follows && held === 0,
    footer,
    heading: details ? view.listed : pages === undefined || follows ? undefined : held,
    loading: read.isPending && unavailable === undefined,
    rows: view.rows,
    unavailable,
  };
}
