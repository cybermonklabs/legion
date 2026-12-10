import { useQueryClient } from "@tanstack/react-query";
import { createContext, useContext, useLayoutEffect, useState, useSyncExternalStore } from "react";

import { keyedListeners } from "../../lib/keyed-listeners";
import {
  type AgentRow,
  cachedAgentStates,
  type RegistryNames,
  useAgentStates,
} from "../refs/agent-registry";
import { isUnread } from "./conversation-model";

/**
 * What the Conversation tab holds for all its cards alike that a few parts of a card read and the
 * card itself does not: the reader's unread boundary, which each card's `New` mark reads, and the
 * state rows of the tab's delivery targets, which each part that judges a delivery's capabilities
 * reads. A card carries neither, so a change of either draws those parts again and none of the
 * cards. The tab hands them in a store rather than as the value of a context provided around the
 * list: a change of such a value makes React walk every drawn card's fibers
 * for the components that read it, which on the largest issue would take tens of milliseconds of
 * the task that draws the rows and a page of comments as they land. The store is one object
 * for the tab's life, the context that hands it down (`TabValuesContext`) never changes, and a
 * change of one value tells the readers of that value alone, each of which draws again only where
 * what it reads changed (`useSyncExternalStore`).
 */
export interface TabValues {
  /** The roster delivery capabilities are judged against (`capabilitiesForTarget`): `undefined`
   *  while the delivery targets' rows are not current, when every capability is unknown. */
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
  /** Holds `agents`, and tells its readers where it changed. */
  readonly setAgents: (agents: TabValues["agents"]) => void;
  /** Holds `unreadFrom`, and tells its readers where it changed. */
  readonly setUnreadFrom: (unreadFrom: TabValues["unreadFrom"]) => void;
}

/** Whether two rosters of the tab hold the same rows, one by one. The registry builds a new array
 *  at each answer naming any value of the page's set, and keeps a session's row object where the
 *  answer left that row as it was (`StatesLedger`), so an answer that changed none of the tab's
 *  rows tells no reader. */
function sameRows(left: TabValues["agents"], right: TabValues["agents"]): boolean {
  if (left === undefined || right === undefined) return left === right;
  return left.length === right.length && left.every((row, index) => row === right[index]);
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
      if (sameRows(next, agents)) return;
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
 *  `targets`, the tab's delivery targets, as the client holds them then (`cachedAgentStates`), and
 *  given the boundary of each commit after in a layout effect of the tab, which tells the readers
 *  before the browser paints that commit; the rows after that are the tab's read's to give
 *  (`TabAgents`). A reader drawn in the same commit reads the value of the one before and, having
 *  missed the change, is drawn again by React as it starts to listen. */
export function useTabValuesStore(
  unreadFrom: TabValues["unreadFrom"],
  targets: RegistryNames
): TabValuesStore {
  const client = useQueryClient();
  const [store] = useState(() =>
    tabValuesStore({ agents: cachedAgentStates(client, targets), unreadFrom })
  );
  useLayoutEffect(() => {
    store.setUnreadFrom(unreadFrom);
  }, [store, unreadFrom]);
  return store;
}

/**
 * The tab's read of the state rows of its delivery targets, `names` (`useAgentStates`), which
 * gives them to the tab's store in a layout effect, so a change of the rows draws this and the
 * parts that read them (`useTabAgents`) and not the tab, whose every render hands each drawn card
 * props to compare again (`DrawnTurns`). The tab keeps this reader mounted from its first render to
 * its last. Delivery capabilities come only from current rows: rows that are refilling or
 * unreachable leave every mode unknown, never "not supported".
 */
export function TabAgents({
  names,
  store,
  visible,
}: {
  names: RegistryNames;
  store: TabValuesStore;
  visible: boolean;
}): null {
  const { agents, current } = useAgentStates(names, visible);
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

/** Whether activity at `at` is unread under the tab's unread boundary (`isUnread`); a change of
 *  the boundary draws again only the readers whose answer it changes. */
export function useUnread(at: string): boolean {
  const store = useContext(TabValuesContext);
  return useSyncExternalStore(store.subscribeUnreadFrom, () => isUnread(at, store.unreadFrom()));
}
