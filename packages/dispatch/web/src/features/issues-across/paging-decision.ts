export type ListQueryStatus = "idle" | "fetching" | "paused";

export interface PagingState {
  readonly nextOffset: number | undefined;
  readonly endDrawn: boolean;
  readonly query: ListQueryStatus;
  readonly inFlight: number | undefined;
  readonly requested: number | undefined;
  readonly failed: readonly number[];
  readonly pressed: number | undefined;
}

export type PagingEvent =
  | { readonly type: "end drawn"; readonly drawn: boolean }
  | { readonly type: "show more" }
  | { readonly type: "retry" }
  | { readonly type: "settled"; readonly offset: number; readonly ok: boolean }
  | { readonly type: "query"; readonly status: ListQueryStatus }
  | { readonly type: "next offset"; readonly offset: number | undefined };

export interface PagingStep {
  readonly state: PagingState;
  readonly request: number | undefined;
}

export const INITIAL_PAGING: PagingState = {
  nextOffset: undefined,
  endDrawn: false,
  query: "idle",
  inFlight: undefined,
  requested: undefined,
  failed: [],
  pressed: undefined,
};

function applyEvent(state: PagingState, event: PagingEvent): PagingState {
  switch (event.type) {
    case "end drawn":
      return { ...state, endDrawn: event.drawn };
    case "show more":
      return state.nextOffset === undefined || state.failed.includes(state.nextOffset)
        ? state
        : { ...state, pressed: state.nextOffset };
    case "retry": {
      if (state.failed.length === 0) return state;
      const here = state.nextOffset !== undefined && state.failed.includes(state.nextOffset);
      return {
        ...state,
        failed: [],
        requested: here ? undefined : state.requested,
        pressed: here ? state.nextOffset : state.pressed,
      };
    }
    case "settled":
      return {
        ...state,
        inFlight: state.inFlight === event.offset ? undefined : state.inFlight,
        failed:
          event.ok || state.failed.includes(event.offset)
            ? state.failed
            : [...state.failed, event.offset],
        pressed: undefined,
      };
    case "query":
      return { ...state, query: event.status };
    case "next offset":
      return state.nextOffset === event.offset
        ? state
        : { ...state, nextOffset: event.offset, requested: undefined, pressed: undefined };
  }
}

export function pagingStep(state: PagingState, event: PagingEvent): PagingStep {
  const next = applyEvent(state, event);
  const offset = next.nextOffset;
  const wanted =
    offset !== undefined &&
    next.query === "idle" &&
    next.inFlight === undefined &&
    !next.failed.includes(offset) &&
    (next.pressed === offset || (next.endDrawn && next.requested !== offset));
  if (!wanted) return { state: next, request: undefined };
  return {
    state: {
      ...next,
      inFlight: offset,
      pressed: undefined,
      query: "fetching",
      requested: offset,
    },
    request: offset,
  };
}
