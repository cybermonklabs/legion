import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { createContext, useContext, useLayoutEffect, useState, useSyncExternalStore } from "react";

import type { Agent } from "../../api/types";
import { keyedListeners } from "../../lib/keyed-listeners";
import { agentsQuery } from "../refs/agent-registry";
import { isUnread } from "./conversation-model";
import { useAgents } from "./useAgents";

/**
 * What the Conversation tab holds for all its cards alike that a few parts of a card read and the
 * card itself does not: the reader's unread boundary, which each card's `New` mark reads, and the
 * agent list, which each part that judges a delivery's capabilities reads. A card carries neither,
 * so a change of either draws those parts again and none of the cards (`sameConversation`
 * compares no `unread`). The tab hands them in a store rather than as the value of a context
 * provided around the list: a change of such a value makes React walk every drawn card's fibers
 * for the components that read it, which on the largest issue (dispatch://INFRA-7630) was 36 ms
 * of one task, the one that drew the agent list and a page of comments as they landed. The store
 * is one object for the tab's life, the context that hands it down (`TabValuesContext`) never
 * changes, and a change of one value tells the readers of that value alone, each of which draws
 * again only where what it reads changed (`useSyncExternalStore`).
 */
export interface TabValues {
  /** The roster delivery capabilities are judged against (`capabilitiesForTarget`): `undefined`
   *  while the agent list's read is not current, when every capability is unknown. */
  readonly agents: readonly Agent[] | undefined;
  /** The reader's unread boundary: the moment of the first event they have not read. */
  readonly unreadFrom: string | undefined;
}

/** A tab's `TabValues`, and who to tell when each changes. */
export interface TabValuesStore {
  readonly agents: () => TabValues["agents"];
  readonly unreadFrom: () => TabValues["unreadFrom"];
  readonly subscribeAgents: (listener: () => void) => () => void;
  readonly subscribeUnreadFrom: (listener: () => void) => () => void;
  /** Holds `agents`, and tells its readers where it changed. */
  readonly setAgents: (agents: TabValues["agents"]) => void;
  /** Holds `unreadFrom`, and tells its readers where it changed. */
  readonly setUnreadFrom: (unreadFrom: TabValues["unreadFrom"]) => void;
}

function tabValuesStore(initial: TabValues): TabValuesStore {
  let { agents, unreadFrom } = initial;
  const listeners = keyedListeners();
  return {
    agents: () => agents,
    unreadFrom: () => unreadFrom,
    subscribeAgents: (listener) => listeners.subscribe("agents", listener),
    subscribeUnreadFrom: (listener) => listeners.subscribe("unreadFrom", listener),
    setAgents: (next) => {
      if (next === agents) return;
      agents = next;
      listeners.tell("agents");
    },
    setUnreadFrom: (next) => {
      if (next === unreadFrom) return;
      unreadFrom = next;
      listeners.tell("unreadFrom");
    },
  };
}

/** The store a tab hands its cards. Outside a tab it is one that holds neither value, so no mark
 *  reads as unread and every capability is unknown. */
export const TabValuesContext = createContext<TabValuesStore>(
  tabValuesStore({ agents: undefined, unreadFrom: undefined })
);

/** The agent list as the cache holds it now, as the tab's read of it reads it (`TabAgents`): the
 *  list where its latest read succeeded, which `useAgents` calls current, else undefined. */
function cachedAgents(client: QueryClient): TabValues["agents"] {
  const state = client.getQueryState(agentsQuery().queryKey);
  return state?.status === "success" ? state.data : undefined;
}

/** A tab's store: made once, with the unread boundary of the tab's first render and the agent
 *  list as the cache holds it then, and given the boundary of each commit after in a layout effect
 *  of the tab, which tells the readers before the browser paints that commit; the agent list after
 *  that is the tab's read's to give (`TabAgents`). A reader drawn in the same commit reads the
 *  value of the one before and, having missed the change, is drawn again by React as it starts to
 *  listen. */
export function useTabValuesStore(unreadFrom: TabValues["unreadFrom"]): TabValuesStore {
  const client = useQueryClient();
  const [store] = useState(() => tabValuesStore({ agents: cachedAgents(client), unreadFrom }));
  useLayoutEffect(() => {
    store.setUnreadFrom(unreadFrom);
  }, [store, unreadFrom]);
  return store;
}

/**
 * The tab's read of the agent list (`useAgents`), which gives it to the tab's store in a layout
 * effect, so a change of the list draws this and the parts that read it (`useTabAgents`) and not
 * the tab, whose every render hands each drawn card props to compare again (`DrawnTurns`). The tab
 * draws it in the same place in each of its returns, so it reads the list from the tab's first
 * render to its last. Delivery capabilities come only from a current list: one that is refilling or
 * unreachable leaves every mode unknown, never "not supported".
 */
export function TabAgents({ store, visible }: { store: TabValuesStore; visible: boolean }): null {
  const { agents, current } = useAgents(visible);
  const held = current ? agents : undefined;
  useLayoutEffect(() => {
    store.setAgents(held);
  }, [held, store]);
  return null;
}

/** The tab's agent list (`TabValues["agents"]`). */
export function useTabAgents(): TabValues["agents"] {
  const store = useContext(TabValuesContext);
  return useSyncExternalStore(store.subscribeAgents, store.agents);
}

/** Whether activity at `at` is unread under the tab's unread boundary (`isUnread`); a change of
 *  the boundary draws again only the readers whose answer it changes. */
export function useUnread(at: string): boolean {
  const store = useContext(TabValuesContext);
  return useSyncExternalStore(store.subscribeUnreadFrom, () => isUnread(at, store.unreadFrom()));
}
