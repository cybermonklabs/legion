import { focusManager, type Query } from "@tanstack/react-query";

/** Event spacing would add latency after a count notice's pending read or hidden-page wait. */
export function noticeQueryRefreshes(selectQueries: () => readonly Query[]): {
  readonly notice: (needsRead: (query: Query) => boolean) => void;
  readonly stop: () => void;
} {
  let active = true;
  let received = 0;
  let latest: (query: Query) => boolean;
  let applied = 0;
  const waiting = new Set<Query>();
  let unfocus: (() => void) | undefined;

  const apply = (queries: readonly Query[]) => {
    if (!active) return;
    applied = received;
    const frame = received;
    const needsRead = latest;
    const answer = (query: Query) => {
      if (needsRead(query)) {
        void query.fetch(undefined, { cancelRefetch: false }).catch(() => undefined);
      }
    };
    for (const query of queries) {
      const inFlight = query.state.fetchStatus === "idle" ? undefined : query.promise;
      if (inFlight === undefined) {
        answer(query);
        continue;
      }
      const settled = () => {
        if (!active || received !== frame || !query.isActive()) return;
        if (focusManager.isFocused()) {
          answer(query);
          return;
        }
        waiting.add(query);
        unfocus ??= focusManager.subscribe(resume);
      };
      void inFlight.then(settled, settled);
    }
  };

  const resume = (focused: boolean) => {
    if (!focused) return;
    unfocus?.();
    unfocus = undefined;
    const queries = selectQueries();
    const due = applied === received ? queries.filter((query) => waiting.has(query)) : queries;
    waiting.clear();
    apply(due);
  };

  return {
    notice: (needsRead) => {
      if (!active) return;
      received += 1;
      latest = needsRead;
      waiting.clear();
      if (!focusManager.isFocused()) {
        unfocus ??= focusManager.subscribe(resume);
        return;
      }
      unfocus?.();
      unfocus = undefined;
      apply(selectQueries());
    },
    stop: () => {
      active = false;
      unfocus?.();
      unfocus = undefined;
    },
  };
}
