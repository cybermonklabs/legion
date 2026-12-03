import { notifyManager, useQueryClient } from "@tanstack/react-query";
import { useCallback, useMemo, useSyncExternalStore } from "react";

import type { KeyedPress } from "../writes/useKeyedWrite";
import type { AskPress } from "./outstanding-answers";

const landed = new WeakSet<AskPress>();

/** Mark the same variables object the mutation holds before starting the Inbox read hold.
 *  Publishing that hold redraws its forms. Its end does not undo the mark: TanStack can still
 *  report the mutation as pending until the success callbacks finish. */
export function markAskSendLanded(press: AskPress): void {
  landed.add(press);
}

/** The pending press holds the form through the read; only an unlanded press gets a busy word.
 *  Outside the Inbox, Reply keeps sharing its existing key and uses the pending state alone. */
export function useAskSendPress(action: "answer" | "reply", askId: string, inInbox: boolean) {
  const cache = useQueryClient().getMutationCache();
  const kind = `ask-${action}`;
  const enabled = inInbox || action === "reply";
  const mutationKey = useMemo(() => [kind, askId] as const, [askId, kind]);
  const subscribe = useCallback(
    (onChange: () => void) => {
      if (!enabled) return () => {};
      const notify = notifyManager.batchCalls(onChange);
      return cache.subscribe(({ type, mutation }) => {
        if (type !== "added" && type !== "updated" && type !== "removed") return;
        const key = mutation.options.mutationKey;
        if (key?.length === 2 && key[0] === kind && key[1] === askId) notify();
      });
    },
    [askId, cache, enabled, kind]
  );
  const snapshot = useCallback(() => {
    if (!enabled) return "idle";
    // These keyed writes stay at their exact key, unlike stored composer sends that move
    // under pastDeadlineKey. Read the original variables, not a structurally shared copy.
    let pending = false;
    const writing = cache.find({
      exact: true,
      mutationKey,
      status: "pending",
      predicate: ({ state }) => {
        const press = (state.variables as KeyedPress<AskPress> | undefined)?.variables;
        if (press?.ask.id !== askId) return false;
        pending = true;
        return !inInbox || !landed.has(press);
      },
    });
    return writing !== undefined ? "writing" : pending ? "reading" : "idle";
  }, [askId, cache, enabled, inInbox, mutationKey]);
  const state = useSyncExternalStore(subscribe, snapshot);
  return {
    mutationKey: enabled ? mutationKey : undefined,
    pending: state !== "idle",
    writing: state === "writing",
    // A press can reach another form before the cache notification reaches React.
    pendingNow: () => snapshot() !== "idle",
  };
}
