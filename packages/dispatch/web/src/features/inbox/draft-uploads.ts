import { useSyncExternalStore } from "react";

export type DraftUploadKey = `answer:${string}` | `reply:${string}`;

const running = new Map<DraftUploadKey, number>();
const listeners = new Set<() => void>();

function changed(): void {
  for (const listener of [...listeners]) listener();
}

export function startDraftUploads(key: DraftUploadKey, count: number): void {
  running.set(key, (running.get(key) ?? 0) + count);
  changed();
}

export function settleDraftUpload(key: DraftUploadKey): void {
  const left = (running.get(key) ?? 0) - 1;
  if (left > 0) running.set(key, left);
  else running.delete(key);
  changed();
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function useDraftUploads(key: DraftUploadKey): number {
  return useSyncExternalStore(
    subscribe,
    () => running.get(key) ?? 0,
    () => 0
  );
}
