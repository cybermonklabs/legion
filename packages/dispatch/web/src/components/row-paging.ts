import type { QueryClient, QueryKey } from "@tanstack/react-query";

export type PagingQuery = "idle" | "fetching" | "paused";

export type PagingOutcome = "landed" | "failed" | "skipped";

export interface PagingState {
  readonly of: string | undefined;
  readonly cursor: string | undefined;
  readonly drawn: boolean;
  readonly query: PagingQuery;
  readonly attempt: number;
  readonly asked: readonly string[];
  readonly inFlight: string | undefined;
  readonly inFlightByPress: boolean;
  readonly refused: boolean;
  readonly pressed: string | undefined;
  readonly waiting: boolean;
}

export type PagingEvent =
  | {
      readonly type: "observed";
      readonly of: string | undefined;
      readonly drawn: boolean;
      readonly query: PagingQuery;
      readonly cursor: string | undefined;
    }
  | { readonly type: "show-more" }
  | { readonly type: "retry" }
  | { readonly type: "settled"; readonly cursor: string; readonly outcome: PagingOutcome };

export interface PagingStep {
  readonly state: PagingState;
  readonly request: string | undefined;
}

export function pagingStart(cursor: string | undefined, of?: string): PagingState {
  return {
    asked: [],
    attempt: 0,
    cursor,
    drawn: false,
    inFlight: undefined,
    inFlightByPress: false,
    of,
    pressed: undefined,
    query: "idle",
    refused: false,
    waiting: false,
  };
}

function absorb(state: PagingState, event: PagingEvent): PagingState {
  switch (event.type) {
    case "observed": {
      if (event.of !== state.of) {
        return { ...pagingStart(event.cursor, event.of), drawn: event.drawn, query: event.query };
      }
      const moved = event.cursor !== state.cursor;
      if (!moved && !state.waiting && event.drawn === state.drawn && event.query === state.query) {
        return state;
      }
      return {
        ...state,
        cursor: event.cursor,
        drawn: event.drawn,
        pressed: moved ? undefined : state.pressed,
        query: event.query,
        waiting: false,
      };
    }
    case "show-more":
      if (state.refused) return absorb(state, { type: "retry" });
      return state.cursor === undefined || state.pressed === state.cursor
        ? state
        : { ...state, pressed: state.cursor };
    case "retry":
      if (!state.refused) return absorb(state, { type: "show-more" });
      return {
        ...state,
        asked: [],
        attempt: state.attempt + 1,
        pressed: state.cursor,
        refused: false,
      };
    case "settled": {
      if (state.inFlight === undefined || state.inFlight !== event.cursor) return state;
      const done = { ...state, inFlight: undefined, inFlightByPress: false };
      switch (event.outcome) {
        case "landed":
          return { ...done, pressed: undefined, refused: false };
        case "failed":
          return { ...done, pressed: undefined, refused: true };
        case "skipped":
          return {
            ...done,
            asked: state.asked.filter((asked) => asked !== event.cursor),
            pressed: state.inFlightByPress ? event.cursor : undefined,
            waiting: true,
          };
      }
    }
  }
}

export function pagingWants(state: PagingState): boolean {
  const { cursor } = state;
  return (
    cursor !== undefined &&
    state.query === "idle" &&
    state.inFlight === undefined &&
    !state.refused &&
    !state.waiting &&
    (state.drawn || state.pressed === cursor) &&
    !state.asked.includes(cursor)
  );
}

export function pagingStep(state: PagingState, event: PagingEvent): PagingStep {
  const next = absorb(state, event);
  if (!pagingWants(next) || next.cursor === undefined) return { request: undefined, state: next };
  return {
    request: next.cursor,
    state: {
      ...next,
      asked: [...next.asked, next.cursor],
      inFlight: next.cursor,
      inFlightByPress: next.pressed === next.cursor,
      pressed: undefined,
    },
  };
}

export type PagingShown = "more" | "loading" | "failed" | "end";

export function pagingShown(state: PagingState): PagingShown {
  if (state.inFlight !== undefined) return "loading";
  if (state.refused) return "failed";
  return state.cursor === undefined ? "end" : "more";
}

export interface InfinitePages<Page, Param> {
  readonly pages: readonly Page[];
  readonly pageParams: readonly Param[];
}

export function nextCursorOf<Page, Param>(
  data: InfinitePages<Page, unknown> | undefined,
  nextParam: (
    last: Page,
    pages: Page[],
    lastParam: Param,
    params: Param[]
  ) => Param | null | undefined,
  cursorOf: (param: NonNullable<Param>) => string
): string | undefined {
  const last = data?.pages.at(-1);
  if (data === undefined || last === undefined || data.pageParams.length === 0) return undefined;
  const params = data.pageParams as Param[];
  const param = nextParam(last, [...data.pages], params[params.length - 1] as Param, [...params]);
  return param === null || param === undefined ? undefined : cursorOf(param);
}

export interface LiveContinuation {
  readonly key: string;
  readonly read: () => { readonly cursor: string | undefined; readonly query: PagingQuery };
  readonly subscribe: (listener: () => void) => () => void;
}

export interface QueryContinuation {
  readonly cursor: string | undefined;
  readonly query: PagingQuery;
  readonly live: LiveContinuation;
  readonly load: (cursor: string) => Promise<PagingOutcome>;
}

export function queryContinuation<Page, Param>(
  queryClient: QueryClient,
  options: {
    readonly queryKey: QueryKey;
    readonly getNextPageParam: (
      last: Page,
      pages: Page[],
      lastParam: Param,
      params: Param[]
    ) => Param | null | undefined;
  },
  cursorOf: (param: NonNullable<Param>) => string,
  rendered: {
    readonly data: InfinitePages<Page, unknown> | undefined;
    readonly fetchStatus: PagingQuery;
    readonly fetchNextPage: () => Promise<{ readonly isFetchNextPageError: boolean }>;
  }
): QueryContinuation {
  const cache = queryClient.getQueryCache();
  const read = () => ({
    cursor: nextCursorOf(
      queryClient.getQueryData<InfinitePages<Page, unknown>>(options.queryKey),
      options.getNextPageParam,
      cursorOf
    ),
    query: queryClient.getQueryState(options.queryKey)?.fetchStatus ?? "idle",
  });
  return {
    cursor: nextCursorOf(rendered.data, options.getNextPageParam, cursorOf),
    live: {
      key: JSON.stringify(options.queryKey),
      read,
      subscribe: (listener) =>
        cache.subscribe((event) => {
          if (event.query === cache.find({ exact: true, queryKey: options.queryKey })) listener();
        }),
    },
    load: async (cursor) => {
      const live = read();
      if (live.query !== "idle" || live.cursor !== cursor) return "skipped";
      const result = await rendered.fetchNextPage();
      return result.isFetchNextPageError ? "failed" : "landed";
    },
    query: rendered.fetchStatus,
  };
}
