import { notifyManager, useQueryClient } from "@tanstack/react-query";
import { useCallback, useMemo, useSyncExternalStore } from "react";

import type { KeyedPress } from "../writes/useKeyedWrite";
import type { AskPress } from "./outstanding-answers";

const landed = new WeakSet<AskPress>();
const landedListeners = new Map<string, Set<() => void>>();

/** Mark the exact press before its read hold starts and notify its observers synchronously.
 *  Ending the read hold does not undo the mark while the mutation is still pending. */
export function markAskSendLanded(press: AskPress): void {
  if (landed.has(press)) return;
  landed.add(press);
  const listeners = landedListeners.get(press.ask.id);
  if (listeners === undefined) return;
  for (const listener of listeners) listener();
}

/** The pending press holds the form through the read; only an unlanded press gets a busy word. */
export function useAskSendPress(action: "answer" | "reply", askId: string, inboxForm: boolean) {
  const cache = useQueryClient().getMutationCache();
  const kind = `ask-${action}`;
  const enabled = inboxForm || action === "reply";
  const mutationKey = useMemo(() => [kind, askId] as const, [askId, kind]);
  const subscribe = useCallback(
    (onChange: () => void) => {
      if (!enabled) return () => {};
      const notify = notifyManager.batchCalls(onChange);
      const stopCache = cache.subscribe(({ type, mutation }) => {
        if (type !== "added" && type !== "updated" && type !== "removed") return;
        const key = mutation.options.mutationKey;
        if (key?.length === 2 && key[0] === kind && key[1] === askId) notify();
      });
      if (!inboxForm) return stopCache;
      let listeners = landedListeners.get(askId);
      if (listeners === undefined) {
        listeners = new Set();
        landedListeners.set(askId, listeners);
      }
      listeners.add(onChange);
      return () => {
        stopCache();
        listeners.delete(onChange);
        if (listeners.size === 0) landedListeners.delete(askId);
      };
    },
    [askId, cache, enabled, inboxForm, kind]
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
        return !inboxForm || !landed.has(press);
      },
    });
    return writing !== undefined ? "writing" : pending ? "reading" : "idle";
  }, [askId, cache, enabled, inboxForm, mutationKey]);
  const state = useSyncExternalStore(subscribe, snapshot);
  return {
    mutationKey: enabled ? mutationKey : undefined,
    pending: state !== "idle",
    writing: state === "writing",
    // A press can reach another form before the cache notification reaches React.
    pendingNow: () => snapshot() !== "idle",
  };
}
