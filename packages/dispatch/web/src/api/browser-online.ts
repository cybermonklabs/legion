import { useSyncExternalStore } from "react";

type BrowserOnline =
  | { readonly online: true; readonly offlineSince: null }
  | { readonly online: false; readonly offlineSince: number };

const ONLINE: BrowserOnline = { online: true, offlineSince: null };
const listeners = new Set<() => void>();
let state: BrowserOnline = ONLINE;

function snapshot(): BrowserOnline {
  if (listeners.size === 0) update(navigator.onLine);
  return state;
}

function update(online: boolean): void {
  if (state.online === online) return;
  state = online ? ONLINE : { online: false, offlineSince: Date.now() };
  for (const listener of listeners) listener();
}

// Keep the time of the browser's transition even when no surface is mounted.
if (typeof window !== "undefined") {
  window.addEventListener("offline", () => update(false));
  window.addEventListener("online", () => update(true));
}

/** Calls the listener at the browser's transition, before a render can coalesce events. */
export function subscribeBrowserOnline(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function useBrowserOnline(): BrowserOnline {
  return useSyncExternalStore(subscribeBrowserOnline, snapshot);
}

export function isBrowserOnline(): boolean {
  return snapshot().online;
}

const localHourMinute = new Intl.DateTimeFormat(undefined, { hour: "numeric", minute: "2-digit" });

export function formatLocalHourMinute(ms: number): string {
  return localHourMinute.format(ms);
}
