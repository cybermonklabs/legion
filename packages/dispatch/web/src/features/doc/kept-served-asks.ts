import { useRef } from "react";

import { type AskBlockHost, type ServedAsk, sameServedAsk } from "./typed-block-drawing";

export function useKeptServedAsks(
  hosts: readonly AskBlockHost[],
  servedAsk: (blockId: string) => ServedAsk | undefined
): ReadonlyMap<string, ServedAsk | undefined> {
  const kept = useRef<ReadonlyMap<string, ServedAsk | undefined>>(new Map());
  const served = new Map(
    hosts.map((host) => {
      const blockId = String(host.node.attrs.blockId);
      const next = servedAsk(blockId);
      const last = kept.current.get(blockId);
      return [blockId, sameServedAsk(last, next) ? last : next] as const;
    })
  );
  kept.current = served;
  return served;
}
