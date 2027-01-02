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
  params.set(detailParameter, detailValue(target));
  history.pushState({ [pushedMark]: true }, "", `${location.pathname}?${params}`);
  for (const watcher of [...watchers]) watcher({ target, opener, tab, markerWindow });
}

export function pushedDetail(): boolean {
  const state: unknown = history.state;
  return typeof state === "object" && state !== null && pushedMark in state;
}

export function watchDetailOpen(watcher: Watcher): () => void {
  watchers.add(watcher);
  return () => {
    watchers.delete(watcher);
  };
}
