import type { WriteRequest } from "../../api/client";
import type { Write } from "./write-rows";
import type { Writes } from "./write-store";

type DiscardListener = (row: Write, request: WriteRequest | undefined) => void;

const listeners = new Set<DiscardListener>();

export function onDiscardByReader(listener: DiscardListener): void {
  listeners.add(listener);
}

export function discardWrite(writes: Writes, row: Write): boolean {
  const request = writes.requestOf(row.id);
  if (!writes.discard(row.id)) return false;
  for (const listener of listeners) listener(row, request);
  return true;
}
