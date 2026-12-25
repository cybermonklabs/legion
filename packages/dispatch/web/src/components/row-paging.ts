export type PagingQuery = "idle" | "fetching" | "paused";

export interface PagingState {
  readonly cursor: string | undefined;
  readonly drawn: boolean;
  readonly query: PagingQuery;
  readonly attempt: number;
  readonly asked: readonly string[];
  readonly inFlight: string | undefined;
  readonly refused: boolean;
  readonly pressed: string | undefined;
}

export type PagingEvent =
  | {
      readonly type: "observed";
      readonly drawn: boolean;
      readonly query: PagingQuery;
      readonly cursor: string | undefined;
    }
  | { readonly type: "show-more" }
  | { readonly type: "retry" }
  | { readonly type: "settled"; readonly cursor: string; readonly ok: boolean };

export interface PagingStep {
  readonly state: PagingState;
  readonly request: string | undefined;
}

export function pagingStart(cursor: string | undefined): PagingState {
  return {
    asked: [],
    attempt: 0,
    cursor,
    drawn: false,
    inFlight: undefined,
    pressed: undefined,
    query: "idle",
    refused: false,
  };
}

function absorb(state: PagingState, event: PagingEvent): PagingState {
  switch (event.type) {
    case "observed": {
      const moved = event.cursor !== state.cursor;
      if (!moved && event.drawn === state.drawn && event.query === state.query) return state;
      return {
        ...state,
        cursor: event.cursor,
        drawn: event.drawn,
        pressed: moved ? undefined : state.pressed,
        query: event.query,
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
    case "settled":
      if (state.inFlight === undefined || state.inFlight !== event.cursor) return state;
      return { ...state, inFlight: undefined, pressed: undefined, refused: !event.ok };
  }
}

export function pagingWants(state: PagingState): boolean {
  const { cursor } = state;
  return (
    cursor !== undefined &&
    state.query === "idle" &&
    state.inFlight === undefined &&
    !state.refused &&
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

export async function fetchPageAt(
  cursor: string,
  nextCursor: () => string | undefined,
  fetchNext: () => Promise<{ readonly isFetchNextPageError: boolean }>
): Promise<boolean | undefined> {
  if (nextCursor() !== cursor) return undefined;
  const result = await fetchNext();
  return !result.isFetchNextPageError;
}
