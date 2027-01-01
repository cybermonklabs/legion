import { type QueryKey, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useSyncExternalStore } from "react";

import {
  askReadAfterDiscard,
  type ReadAfterDiscard,
  readAfterDiscard,
  watchReads,
} from "./query-refresh";

export function useReadAfterGap(queryKeys: readonly QueryKey[]): readonly ReadAfterDiscard[] {
  const client = useQueryClient();
  const drawn = useRef<{ readonly key: string; readonly reads: readonly ReadAfterDiscard[] }>({
    key: "",
    reads: [],
  });
  const subscribe = useCallback((changed: () => void) => watchReads(client, changed), [client]);
  const reads = useSyncExternalStore(subscribe, () => {
    const now = queryKeys.map((queryKey) => readAfterDiscard(client, queryKey));
    const key = now.join(" ");
    if (key !== drawn.current.key) drawn.current = { key, reads: now };
    return drawn.current.reads;
  });
  useEffect(() => {
    queryKeys.forEach((queryKey, index) => {
      if (reads[index] === "reading") askReadAfterDiscard(client, queryKey);
    });
  });
  return reads;
}
