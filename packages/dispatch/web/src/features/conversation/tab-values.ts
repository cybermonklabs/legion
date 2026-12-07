import { createContext, useContext, useLayoutEffect, useState, useSyncExternalStore } from "react";

import type { Agent } from "../../api/types";
import { keyedListeners } from "../../lib/keyed-listeners";
import { isUnread } from "./conversation-model";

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
  /** Holds `next`, and tells the readers of each value that changed. */
  readonly set: (next: TabValues) => void;
}

function tabValuesStore(initial: TabValues): TabValuesStore {
  let values = initial;
  const listeners = keyedListeners();
  return {
    agents: () => values.agents,
    unreadFrom: () => values.unreadFrom,
    subscribeAgents: (listener) => listeners.subscribe("agents", listener),
    subscribeUnreadFrom: (listener) => listeners.subscribe("unreadFrom", listener),
    set: (next) => {
      const before = values;
      values = next;
      if (next.agents !== before.agents) listeners.tell("agents");
      if (next.unreadFrom !== before.unreadFrom) listeners.tell("unreadFrom");
    },
  };
}

/** The store a tab hands its cards. Outside a tab it is one that holds neither value, so no mark
 *  reads as unread and every capability is unknown. */
export const TabValuesContext = createContext<TabValuesStore>(
  tabValuesStore({ agents: undefined, unreadFrom: undefined })
);

/** A tab's store: made once, with the values of the tab's first render, and given the values of
 *  each commit after in a layout effect of the tab, which tells the readers before the browser
 *  paints that commit. A reader drawn in the same commit reads the values of the one before and,
 *  having missed the change, is drawn again by React as it starts to listen. */
export function useTabValuesStore({ agents, unreadFrom }: TabValues): TabValuesStore {
  const [store] = useState(() => tabValuesStore({ agents, unreadFrom }));
  useLayoutEffect(() => {
    store.set({ agents, unreadFrom });
  }, [agents, store, unreadFrom]);
  return store;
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
