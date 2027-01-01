import type { FetchStatus, InfiniteData } from "@tanstack/react-query";

import { standsFailed } from "./reference-target";
import {
  type ReferencedByCount,
  type ReferencedByListState,
  type ReferencedByPage,
  referencedByView,
  stopsShort,
} from "./referenced-by-pages";

export interface ReferencedByPagesRead {
  readonly errorUpdateCount: number;
  readonly fetchStatus: FetchStatus;
  readonly isPending: boolean;
}

export interface ReferencedByDrawingInput {
  readonly state: ReferencedByListState;
  readonly pages: InfiniteData<ReferencedByPage> | undefined;
  readonly count: ReferencedByCount | undefined;
  readonly read: ReferencedByPagesRead;
}

export type ReferencedByFooter =
  | { readonly kind: "retry"; readonly busy: boolean }
  | { readonly kind: "more"; readonly left: number | undefined; readonly disabled: boolean };

export interface ReferencedByDrawing {
  readonly filling: boolean;
  readonly loading: boolean;
  readonly empty: boolean;
  readonly rows: number;
  readonly unavailable: { readonly retrying: boolean } | undefined;
  readonly footer: ReferencedByFooter | undefined;
}

export function referencedByDrawing({
  count,
  pages,
  read,
  state,
}: ReferencedByDrawingInput): ReferencedByDrawing {
  const { pressing, window } = state;
  const view = referencedByView(state, pages, count, window);
  const retries = view.failed || pressing === "retry";
  const control = pressing ?? (retries ? "retry" : view.more ? "more" : undefined);
  const unavailable =
    !retries &&
    (standsFailed({ data: pages, errorUpdateCount: read.errorUpdateCount }) || view.refreshFailed)
      ? { retrying: read.fetchStatus === "fetching" }
      : undefined;
  const busy = pressing !== undefined;
  const footer: ReferencedByFooter | undefined =
    control === "retry"
      ? { busy, kind: "retry" }
      : control === "more"
        ? { disabled: busy, kind: "more", left: view.left }
        : undefined;
  return {
    empty: view.empty,
    filling:
      pages === undefined
        ? read.isPending
        : read.fetchStatus !== "idle" && stopsShort(pages, window),
    footer,
    loading: read.isPending && !retries && unavailable === undefined,
    rows: view.rows,
    unavailable,
  };
}
