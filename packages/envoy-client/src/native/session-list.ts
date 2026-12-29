import type { Follows, ListCall, PendingChange } from "./follows";
import { isAnswerBeingSaved, listAt, listBase } from "./session-news";

const BRAKE_MS = 600_000;

function readyChanges(state: Follows, now: number): readonly PendingChange[] {
  return [...state.changes.values()].filter(
    (word) => (word.until === undefined || now >= word.until) && !isAnswerBeingSaved(state, word.id)
  );
}

export function listBrakeAt(state: Follows, now: number): number | undefined {
  if (!state.foreignDue || state.due !== undefined || state.storedContext !== state.context_id ||
    state.saved.size > 0 || readyChanges(state, now).length > 0) return undefined;
  const last = state.rightsLists?.get(`${state.context_id}/${state.listContext}`);
  return last === undefined ? undefined : last + BRAKE_MS;
}

export function nextList(state: Follows, now: number): ListCall | undefined {
  if (state.endIsOut || state.open !== undefined || now < (listBrakeAt(state, now) ?? -Infinity)) return undefined;
  if (state.recovery === "saving" && state.news.some(({ news }) => news.list !== undefined))
    return undefined;
  const restoring = typeof state.whole === "object" ? state.whole : undefined;
  const isMarkBeingSaved = state.news.some(({ news }) => news.listWasAsked);
  if (state.due === "whole" && (restoring === undefined
    ? state.whole !== "ready-empty" && state.whole !== "ready-list" : isMarkBeingSaved)) return undefined;
  let changes: readonly PendingChange[] = [];
  if (state.due === "whole") {
    changes = state.whole === "ready-empty" || restoring !== undefined
      ? [] : [...state.changes.values()].filter((word) => word.kind === "follow");
  } else if (state.due === undefined && !state.foreignDue) {
    changes = readyChanges(state, now);
    const splitting = changes.filter((word) => state.split.includes(word.id));
    if (splitting.length > 0) {
      const ends = splitting.filter((word) => word.kind === "unfollow");
      changes = ends.length > 0 ? ends : splitting.slice(0, 1);
    }
    if (changes.length === 0 && state.saved.size === 0 && state.otherList === undefined) return undefined;
  }
  return {
    call: state.calls + 1,
    version: state.version,
    ...(state.context_id === undefined ? {} : { context_id: state.context_id }),
    signIn: state.due !== undefined,
    start: state.due === "start" || state.due === "whole",
    whole: state.due === "whole",
    base: restoring !== undefined ? listBase(restoring.at)
      : state.due === "whole" || state.base === undefined ? null : listBase(listAt(state.base)),
    topics: restoring?.topics ?? state.list?.topics ?? state.savedList?.topics ?? [],
    new_session: state.isNew,
    ...((state.due === "start" || state.due === "whole") && state.pathChangeSaved !== undefined
      ? { path_change_saved: state.pathChangeSaved } : {}),
    add: restoring?.topics ?? changes.filter((word) => word.kind === "follow").map((word) => word.topic),
    remove: changes.filter((word) => word.kind === "unfollow").map((word) => word.topic),
    saved: [...state.saved],
    changes,
  };
}

export function startList(state: Follows, now: number): { readonly state: Follows; readonly call: ListCall } | undefined {
  const call = nextList(state, now);
  if (call === undefined) return undefined;
  const rightsLists = new Map([...state.rightsLists ?? []].filter(([, at]) => at + BRAKE_MS > now));
  if (state.foreignDue) rightsLists.set(`${state.context_id}/${state.listContext}`, now);
  return { state: { ...state, calls: call.call, open: call, rightsLists }, call };
}
