import { QueryClient } from "@tanstack/react-query";

import { KEPT_SEND_RESUME_MS } from "../features/writes/write-storage";
import { type Writes, writesOf } from "../features/writes/write-store";

/**
 * A reload of a page that kept a write, as a surface's rows of `nothing went out` and `unknown
 * outcome` go through it: page 1 presses the write, the row reads what the tab keeps for it
 * (`keptWriteOf`) before page 1 lets go of it, and page 2 takes it up again (`reloadWith`).
 */

/** A client signed in as `alice`, as the shell's cache holds the reader while a surface runs. */
export function signedInClient(): QueryClient {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return client;
}

/** What the tab keeps for the write under `key` (`WriteStorage`), as a record: its request, what
 *  its key carried (`carried`), the subject it is of (`subject`). */
export function keptWriteOf(key: string): Record<string, unknown> {
  const raw = window.sessionStorage.getItem(`dispatch.write:${key}`);
  if (raw === null) throw new Error(`the tab keeps no write under ${key}`);
  return JSON.parse(raw) as Record<string, unknown>;
}

/**
 * Page 2 after the reload: `kept` back in the tab, pressed longer ago than `KEPT_SEND_RESUME_MS`
 * so the page does not make it again on its own, and a client signed in as `alice` whose store
 * has taken it up (`Writes.resume`), ended without Dispatch's verdict.
 */
export function reloadWith(
  key: string,
  kept: Record<string, unknown>
): { readonly client: QueryClient; readonly writes: Writes } {
  window.sessionStorage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({ ...kept, pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 1_000 })
  );
  const client = signedInClient();
  const writes = writesOf(client);
  writes.resume("alice");
  return { client, writes };
}
