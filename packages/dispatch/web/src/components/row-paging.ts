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
  | { readonly type: "drawn"; readonly drawn: boolean }
  | { readonly type: "show-more" }
  | { readonly type: "retry" }
  | { readonly type: "settled"; readonly ok: boolean }
  | { readonly type: "query"; readonly query: PagingQuery }
  | { readonly type: "cursor"; readonly cursor: string | undefined }
  | { readonly type: "live"; readonly cursor: string | undefined };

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
    case "drawn":
      return event.drawn === state.drawn ? state : { ...state, drawn: event.drawn };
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
      if (state.inFlight === undefined) return state;
      return { ...state, inFlight: undefined, pressed: undefined, refused: !event.ok };
    case "query":
      return event.query === state.query ? state : { ...state, query: event.query };
    case "cursor":
    case "live":
      return event.cursor === state.cursor
        ? state
        : { ...state, cursor: event.cursor, pressed: undefined };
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
