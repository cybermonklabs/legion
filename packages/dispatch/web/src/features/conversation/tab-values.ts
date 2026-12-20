import { useQueryClient } from "@tanstack/react-query";
import {
  createContext,
  useContext,
  useLayoutEffect,
  useMemo,
  useState,
  useSyncExternalStore,
} from "react";

import { keyedListeners } from "../../lib/keyed-listeners";
import {
  type AgentRow,
  cachedAgentStates,
  type RegistryNames,
  useAgentStates,
} from "../refs/agent-registry";
import { isUnread, sameObjects } from "./conversation-model";

/**
 * What the Conversation tab holds for all its cards alike that a few parts of a card read and the
 * card itself does not: the reader's unread boundary, which each card's `New` mark reads, and the
 * rows of the parties the tab's deliveries are aimed at, which each part that judges a delivery's
 * capabilities reads. A card carries neither, so a change of either draws those parts again and
 * none of the cards. The tab hands them in a store rather than as the value of a context provided
 * around the list: a change of such a value makes React walk every drawn card's fibers for the
 * components that read it, which on the largest issue would take tens of milliseconds of the task
 * that draws the agent rows and a page of comments as they land. The store is one object
 * for the tab's life, the context that hands it down (`TabValuesContext`) never changes, and a
 * change of one value tells the readers of that value alone, each of which draws again only where
 * what it reads changed (`useSyncExternalStore`).
 */
export interface TabValues {
  /** The roster delivery capabilities are judged against (`capabilitiesForTarget`): the rows of
   *  the parties the tab's deliveries are aimed at, `undefined` while their read is not current,
   *  when every capability is unknown. */
  readonly agents: readonly AgentRow[] | undefined;
  /** The reader's unread boundary: the moment of the first event they have not read. */
  readonly unreadFrom: string | undefined;
}

/** A tab's `TabValues`, and who to tell when each changes. */
export interface TabValuesStore {
  readonly agents: () => TabValues["agents"];
  readonly unreadFrom: () => TabValues["unreadFrom"];
  readonly subscribeAgents: (listener: () => void) => () => void;
  readonly subscribeUnreadFrom: (listener: () => void) => () => void;
  /** Holds `agents` and tells readers only when `sameObjects` finds different rows or order.
   *  States reads return new arrays, but the client keeps unchanged parties' row objects. Keeping
   *  the stored array means neither the tab's read returning its seed nor a states read's answer
   *  about a party that is no delivery target draws a reader again. While a full-list reader is
   *  open and the list's latest read succeeded, `agents` is the whole list, so a changed row of
   *  any party draws them. Two unknown rosters match; an unknown roster (`undefined`) is never an
   *  empty one. */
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
      if (sameObjects(agents ?? null, next ?? null)) return;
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

/** A tab's store: made once, with the unread boundary of the tab's first render and the rows of
 *  that render's delivery targets as the client holds them then (`cachedAgentStates`), and given
 *  the boundary of each commit after in a layout effect of the tab, which tells the readers before
 *  the browser paints that commit; the rows after that are the tab's read's to give
 *  (`TabAgents`). A reader drawn in the same commit reads the value of the one before and, having
 *  missed the change, is drawn again by React as it starts to listen. */
export function useTabValuesStore(
  unreadFrom: TabValues["unreadFrom"],
  deliveryTargets: RegistryNames
): TabValuesStore {
  const client = useQueryClient();
  const [store] = useState(() =>
    tabValuesStore({ agents: cachedAgentStates(client, deliveryTargets), unreadFrom })
  );
  useLayoutEffect(() => {
    store.setUnreadFrom(unreadFrom);
  }, [store, unreadFrom]);
  return store;
}

/**
 * The tab's read of the states of the parties its deliveries are aimed at (`deliveryTargets`,
 * `useAgentStates`), which gives their rows to the tab's store in a layout effect, so a change of
 * them draws this and the parts that read them (`useTabAgents`) and not the tab, whose every
 * render hands each drawn card props to compare again (`DrawnTurns`). The tab keeps this reader
 * mounted from its first render to its last. Delivery capabilities come only from a current read:
 * one that is refilling or unreachable leaves every mode unknown, never "not supported".
 */
export function TabAgents({
  deliveryTargets,
  store,
  visible,
}: {
  deliveryTargets: RegistryNames;
  store: TabValuesStore;
  visible: boolean;
}): null {
  const { agents, current } = useAgentStates(deliveryTargets, visible);
  const held = current ? agents : undefined;
  useLayoutEffect(() => {
    store.setAgents(held);
  }, [held, store]);
  return null;
}

export function useTabAgents(): TabValues["agents"] {
  const store = useContext(TabValuesContext);
  return useSyncExternalStore(store.subscribeAgents, store.agents);
}

/** The sessions of `sessionIds` the tab's roster does not show gone, as the rows
 *  `deliveryAttempts` judges each attempt's session against: those the roster holds, or every one
 *  while the roster is unknown, which shows none gone. A change of the roster draws again only the
 *  readers whose answer it changes, so a card reads it and its text is not drawn again each time
 *  the roster goes unknown and comes back. */
export function useTabLiveSessions(
  sessionIds: readonly string[]
): readonly { readonly session_id: string }[] {
  const store = useContext(TabValuesContext);
  const live = useSyncExternalStore(store.subscribeAgents, () => {
    const agents = store.agents();
    return JSON.stringify(
      agents === undefined
        ? sessionIds
        : sessionIds.filter((id) => agents.some((agent) => agent.session_id === id))
    );
  });
  return useMemo(
    () => (JSON.parse(live) as string[]).map((session_id) => ({ session_id })),
    [live]
  );
}

/** Whether activity at `at` is unread under the tab's unread boundary (`isUnread`); a change of
 *  the boundary draws again only the readers whose answer it changes. */
export function useUnread(at: string): boolean {
  const store = useContext(TabValuesContext);
  return useSyncExternalStore(store.subscribeUnreadFrom, () => isUnread(at, store.unreadFrom()));
}
