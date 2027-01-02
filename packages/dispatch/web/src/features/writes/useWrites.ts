import { hashKey, type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useCallback, useRef, useSyncExternalStore } from "react";

import { together, type WritePick } from "./write-groups";
import type { Write } from "./write-rows";
import { Writes } from "./write-store";

const stores = new WeakMap<QueryClient, Writes>();

export function captureManagedIdentityRead(client: QueryClient) {
  return stores.get(client)?.managedIdentityRead();
}

export function writesOf(client: QueryClient): Writes {
  let store = stores.get(client);
  if (store === undefined) {
    store = new Writes(client);
    stores.set(client, store);
  }
  return store;
}

export function useWrites(): Writes {
  return writesOf(useQueryClient());
}

export function useWriteSelection<R>(
  key: string,
  picks: readonly WritePick[],
  select: (rows: readonly Write[]) => R
): R {
  const store = useWrites();
  const picked = hashKey(picks);
  const subscribe = useCallback(
    (listener: () => void) => store.subscribe(listener, JSON.parse(picked) as WritePick[]),
    [picked, store]
  );
  const last = useRef<{
    readonly key: string;
    readonly picked: string;
    readonly groups: readonly (readonly Write[])[];
    readonly value: R;
  }>(undefined);
  const pick = useRef(select);
  pick.current = select;
  const read = (): R => {
    const groups = picks.map((each) => store.picked(each));
    const before = last.current;
    if (
      before !== undefined &&
      before.key === key &&
      before.picked === picked &&
      groups.every((group, index) => group === before.groups[index])
    ) {
      return before.value;
    }
    const value = pick.current(together(groups));
    const same =
      before !== undefined &&
      (Object.is(before.value, value) ||
        (Array.isArray(before.value) &&
          Array.isArray(value) &&
          before.value.length === value.length &&
          before.value.every((item, index) => Object.is(item, value[index]))));
    const kept = same ? before.value : value;
    last.current = { groups, key, picked, value: kept };
    return kept;
  };
  return useSyncExternalStore(subscribe, read, read);
}
