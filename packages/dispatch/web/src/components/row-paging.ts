import {
  type DefaultError,
  type InfiniteData,
  InfiniteQueryObserver,
  type InfiniteQueryObserverOptions,
  type QueryClient,
  type QueryKey,
} from "@tanstack/react-query";

import { canReadAgain } from "../api/client";
import { continuingRead } from "../api/continued-read";
import { lastReadContext } from "../api/query-client";
import { promote } from "../api/read-purpose";

export type PagingQuery = "idle" | "fetching" | "paused";

export type PagingOutcome = "landed" | "failed" | "refused" | "skipped";

export interface PagingState {
  readonly of: string | undefined;
  readonly cursor: string | undefined;
  readonly sent: number;
  readonly drawn: boolean;
  readonly query: PagingQuery;
  readonly attempt: number;
  readonly asked: readonly string[];
  readonly inFlight: string | undefined;
  readonly inFlightId: number | undefined;
  readonly inFlightByPress: boolean;
  readonly refused: false | "failed" | "refused";
  readonly pressed: string | undefined;
  readonly waiting: boolean;
}

export type PagingEvent =
  | {
      readonly type: "observed";
      readonly of: string | undefined;
      readonly replaced: boolean;
      readonly drawn: boolean;
      readonly query: PagingQuery;
      readonly cursor: string | undefined;
    }
  | { readonly type: "show-more" }
  | { readonly type: "retry" }
  | {
      readonly type: "settled";
      readonly of: string | undefined;
      readonly id: number;
      readonly cursor: string;
      readonly outcome: PagingOutcome;
    };

export interface PagingStep {
  readonly state: PagingState;
  readonly request: string | undefined;
  readonly id: number | undefined;
}

export function pagingStart(cursor: string | undefined, of?: string, sent = 0): PagingState {
  return {
    asked: [],
    attempt: 0,
    cursor,
    drawn: false,
    inFlight: undefined,
    inFlightByPress: false,
    inFlightId: undefined,
    of,
    pressed: undefined,
    query: "idle",
    refused: false,
    sent,
    waiting: false,
  };
}

function absorb(state: PagingState, event: PagingEvent): PagingState {
  switch (event.type) {
    case "observed": {
      if (event.of !== state.of || event.replaced) {
        return {
          ...pagingStart(event.cursor, event.of, state.sent),
          drawn: event.drawn,
          query: event.query,
        };
      }
      const moved = event.cursor !== state.cursor;
      if (!moved && !state.waiting && event.drawn === state.drawn && event.query === state.query) {
        return state;
      }
      return {
        ...state,
        asked: moved ? state.asked.filter((asked) => asked !== state.cursor) : state.asked,
        cursor: event.cursor,
        drawn: event.drawn,
        pressed: moved ? undefined : state.pressed,
        query: event.query,
        refused: moved && state.refused ? "failed" : state.refused,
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
      if (event.of !== state.of || event.id !== state.inFlightId) return state;
      if (state.inFlight === undefined || state.inFlight !== event.cursor) return state;
      const done = { ...state, inFlight: undefined, inFlightByPress: false, inFlightId: undefined };
      switch (event.outcome) {
        case "landed":
          return { ...done, pressed: undefined, refused: false };
        case "failed":
        case "refused":
          return { ...done, pressed: undefined, refused: event.outcome };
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

export function pagingHeld(state: PagingState): boolean {
  return state.query !== "idle" && pagingWants({ ...state, query: "idle" });
}

export function pagingStep(state: PagingState, event: PagingEvent): PagingStep {
  const next = absorb(state, event);
  if (!pagingWants(next) || next.cursor === undefined) {
    return { id: undefined, request: undefined, state: next };
  }
  const id = next.sent + 1;
  return {
    id,
    request: next.cursor,
    state: {
      ...next,
      asked: [...next.asked, next.cursor],
      inFlight: next.cursor,
      inFlightByPress: next.pressed === next.cursor,
      inFlightId: id,
      pressed: undefined,
      sent: id,
    },
  };
}

export type PagingShown = "more" | "loading" | "failed" | "refused" | "end";

export function pagingShown(state: PagingState): PagingShown {
  if (state.inFlight !== undefined) return "loading";
  if (state.cursor === undefined) return "end";
  return state.refused || "more";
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
  readonly read: () => {
    readonly cursor: string | undefined;
    readonly loaded: number;
    readonly of: string;
    readonly query: PagingQuery;
  };
  readonly subscribe: (listener: (landedPages?: number) => void) => () => void;
}

export const ONE_POPULATION = Symbol("one population");

export type OnePopulation = typeof ONE_POPULATION;

export interface QueryContinuation {
  readonly cursor: string | undefined;
  readonly population: string;
  readonly query: PagingQuery;
  readonly live: LiveContinuation;
  readonly load: (
    cursor: string,
    of: string | undefined,
    continues?: boolean
  ) => Promise<PagingOutcome>;
  readonly hurry: () => void;
}

export function queryContinuation<Page, Param, Key extends QueryKey>(
  queryClient: QueryClient,
  options: InfiniteQueryObserverOptions<Page, DefaultError, InfiniteData<Page>, Key, Param>,
  cursorOf: (param: NonNullable<Param>) => string,
  rendered: {
    readonly data: InfinitePages<Page, unknown> | undefined;
    readonly fetchStatus: PagingQuery;
  },
  population: OnePopulation | ((page: Page | undefined) => string)
): QueryContinuation {
  const cache = queryClient.getQueryCache();
  const key = queryClient.defaultQueryOptions(options).queryHash;
  const identity = (first: Page | undefined) =>
    population === ONE_POPULATION ? key : `${key}|${population(first)}`;
  const read = () => {
    const state = cache.get<Page, DefaultError, InfiniteData<Page, Param>, Key>(key)?.state;
    const held = state?.data;
    return {
      cursor: nextCursorOf(held, options.getNextPageParam, cursorOf),
      loaded: held?.pages.length ?? 0,
      of: identity(held?.pages[0]),
      query: state?.fetchStatus ?? "idle",
    };
  };
  return {
    cursor: nextCursorOf(rendered.data, options.getNextPageParam, cursorOf),
    population: identity(rendered.data?.pages[0]),
    live: {
      key,
      read,
      subscribe: (listener) =>
        cache.subscribe((event) => {
          if (event.query.queryHash !== key) return;
          if (event.type === "updated" && event.action.type === "success") {
            const landed = event.action.data as InfinitePages<Page, unknown>;
            listener(landed.pages.length);
          } else {
            listener();
          }
        }),
    },
    load: async (cursor, of, continues = false) => {
      const live = read();
      if (live.query !== "idle" || live.cursor !== cursor || live.of !== of) return "skipped";
      // The hook's observer can still point at the previous key during a child effect.
      const observer = new InfiniteQueryObserver(queryClient, options);
      const query = observer.getCurrentQuery();
      const startedWith = query.state.data;
      let replaced = false;
      const unsubscribe = cache.subscribe((event) => {
        if (
          event.query !== query ||
          event.type !== "updated" ||
          event.action.type !== "success" ||
          !event.action.manual ||
          event.action.data === startedWith ||
          replaced
        ) {
          return;
        }
        replaced = true;
        // TanStack reverts cancellation to the state saved by the manual write.
        void query.cancel({ revert: true });
      });
      try {
        const next = () => observer.fetchNextPage({ cancelRefetch: false });
        const pending = continues ? continuingRead(queryClient, query.queryKey, next) : next();
        if (replaced) void query.cancel({ revert: true });
        const result = await pending;
        if (replaced) return "skipped";
        if (result.isFetchNextPageError) return canReadAgain(result.error) ? "failed" : "refused";
        const held = query.state.data;
        const param = held?.pageParams[live.loaded];
        return param != null && cursorOf(param) === cursor && identity(held?.pages[0]) === of
          ? "landed"
          : "skipped";
      } finally {
        unsubscribe();
        observer.destroy();
      }
    },
    hurry: () => {
      const query = cache.get(key);
      if (query !== undefined) promote(lastReadContext(query));
    },
    query: rendered.fetchStatus,
  };
}
