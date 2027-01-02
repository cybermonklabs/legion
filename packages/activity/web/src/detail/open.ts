import type { Window } from "../../../shared/contract";
import { type DetailTarget, detailParameter, detailValue } from "./address";

export interface DetailOpening {
  target: DetailTarget;
  opener: HTMLElement | null;
  tab?: "summary" | "events";
  markerWindow?: Window;
}

type Watcher = (opening: DetailOpening) => void;

const watchers = new Set<Watcher>();
const pushedMark = "activityDetail";

export function openDetail(
  target: DetailTarget,
  { opener = null, tab, markerWindow }: Omit<Partial<DetailOpening>, "target"> = {}
): void {
  const params = new URLSearchParams(location.search);
  const value = detailValue(target);
  // The detail is already open: a second push would need a second Back.
  if (params.get(detailParameter) === value) return;
  const depth = pushedDetail() + 1;
  params.set(detailParameter, value);
  history.pushState({ [pushedMark]: depth }, "", `${location.pathname}?${params}`);
  for (const watcher of [...watchers]) watcher({ target, opener, tab, markerWindow });
}

/** How many details this page pushed on top of the page itself: Back goes that far. */
export function pushedDetail(): number {
  const state: unknown = history.state;
  if (typeof state !== "object" || state === null || !(pushedMark in state)) return 0;
  const depth = (state as Record<string, unknown>)[pushedMark];
  return typeof depth === "number" ? depth : 1;
}

export function watchDetailOpen(watcher: Watcher): () => void {
  watchers.add(watcher);
  return () => {
    watchers.delete(watcher);
  };
}
