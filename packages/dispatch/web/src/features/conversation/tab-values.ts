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

export interface TabValues {
  readonly agents: readonly AgentRow[] | undefined;
  readonly unreadFrom: string | undefined;
}

export interface TabValuesStore {
  readonly agents: () => TabValues["agents"];
  readonly unreadFrom: () => TabValues["unreadFrom"];
  readonly subscribeAgents: (listener: () => void) => () => void;
  readonly subscribeUnreadFrom: (listener: () => void) => () => void;
  readonly setAgents: (agents: TabValues["agents"]) => void;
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

export const TabValuesContext = createContext<TabValuesStore>(
  tabValuesStore({ agents: undefined, unreadFrom: undefined })
);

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

export function useUnread(at: string): boolean {
  const store = useContext(TabValuesContext);
  return useSyncExternalStore(store.subscribeUnreadFrom, () => isUnread(at, store.unreadFrom()));
}
