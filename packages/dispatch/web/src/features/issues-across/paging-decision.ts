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

export interface ListSnapshot {
  readonly status: ListQueryStatus;
  readonly endDrawn: boolean;
  readonly nextOffset: number | undefined;
}

export type PagingEvent =
  | ({ readonly type: "observed" } & ListSnapshot)
  | { readonly type: "show more" }
  | { readonly type: "retry" }
  | { readonly type: "settled"; readonly offset: number; readonly ok: boolean };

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
    case "observed": {
      const moved = state.nextOffset !== event.nextOffset;
      return {
        ...state,
        endDrawn: event.endDrawn,
        query: event.status,
        nextOffset: event.nextOffset,
        requested: moved ? undefined : state.requested,
        pressed: moved ? undefined : state.pressed,
      };
    }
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
  }
}

function decide(next: PagingState): PagingStep {
  const offset = next.nextOffset;
  const wanted =
    offset !== undefined &&
    next.query === "idle" &&
    next.inFlight === undefined &&
    !next.failed.includes(offset) &&
    (next.pressed === offset || (next.endDrawn && next.requested !== offset));
  if (!wanted) return { state: next, request: undefined };
  return {
    state: { ...next, inFlight: offset, pressed: undefined, query: "fetching", requested: offset },
    request: offset,
  };
}

export function pagingStep(state: PagingState, event: PagingEvent): PagingStep {
  return decide(applyEvent(state, event));
}

/** Applies a fresh snapshot of the list and then the event before deciding, so a decision never uses a stale draw or offset. */
export function pagingStepNow(
  state: PagingState,
  snapshot: ListSnapshot,
  event?: PagingEvent
): PagingStep {
  const observed = applyEvent(state, { type: "observed", ...snapshot });
  return decide(event === undefined ? observed : applyEvent(observed, event));
}
