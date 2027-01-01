import { hashKey, type QueryKey } from "@tanstack/react-query";
import { useEffect } from "react";

import type { PageRead } from "../lib/page-read";
import type { RefreshTarget } from "./query-refresh";

const drawn = new Set<readonly string[]>();

export function useReadsOfPins(reads: readonly PageRead[]): void {
  useEffect(() => {
    const hashes = reads.map(({ hash }) => hash);
    drawn.add(hashes);
    return () => {
      drawn.delete(hashes);
    };
  });
}

function drawsAPin(queryKey: QueryKey): boolean {
  const hash = hashKey(queryKey);
  return [...drawn].some((hashes) => hashes.includes(hash));
}

export const readsOfPins: readonly RefreshTarget[] = [
  "asks",
  "comment",
  "comments",
  "issue-message",
].map((family) => ({ matchesKey: drawsAPin, queryKey: [family] }));
