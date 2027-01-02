import { expect } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import { createElement } from "react";

import type { WriteRequest } from "../api/client";
import { PendingWritesIndicator } from "../features/writes/PendingWritesIndicator";
import { writesOf } from "../features/writes/useWrites";
import { plainWrite } from "../features/writes/write-kind";
import { KEPT_SEND_RESUME_MS } from "../features/writes/write-storage";
import type { Writes } from "../features/writes/write-store";

export function signedInClient(): QueryClient {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return client;
}

export function keptWriteOf(key: string): Record<string, unknown> {
  const raw = window.sessionStorage.getItem(`dispatch.write:${key}`);
  if (raw === null) throw new Error(`the tab keeps no write under ${key}`);
  return JSON.parse(raw) as Record<string, unknown>;
}

export async function keptBeforeReload({
  about,
  issue,
  label,
  request,
  subject,
}: {
  readonly about?: string;
  readonly issue?: string;
  readonly label: string;
  readonly request: WriteRequest;
  readonly subject: string;
}): Promise<{ readonly key: string; readonly kept: Record<string, unknown> }> {
  const writes = writesOf(signedInClient());
  try {
    void writes
      .run({
        about,
        detail: null,
        issue,
        kind: plainWrite,
        label,
        made: "saved",
        presentation: "indicator",
        request,
        subject,
      })
      .catch(() => {});
    await waitFor(() => expect(writes.rows()[0]?.sent).toBe(true));
    const key = writes.rows()[0]?.key ?? "";
    return { key, kept: keptWriteOf(key) };
  } finally {
    writes.clear();
  }
}

export function reloadWith(
  key: string,
  kept: Record<string, unknown>,
  pressedAgo = KEPT_SEND_RESUME_MS + 1_000
): { readonly client: QueryClient; readonly writes: Writes } {
  window.sessionStorage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({ ...kept, pressedAt: Date.now() - pressedAgo })
  );
  const client = signedInClient();
  const writes = writesOf(client);
  writes.resume("alice");
  return { client, writes };
}

let page: { readonly unmount: () => void; readonly writes: Writes } | undefined;

export function closePage(): void {
  page?.unmount();
  page?.writes.clear();
  page = undefined;
}

export function reload(key: string, kept: Record<string, unknown>, pressedAgo?: number): void {
  closePage();
  const { client, writes } = reloadWith(key, kept, pressedAgo);
  const { unmount } = render(
    createElement(QueryClientProvider, { client }, createElement(PendingWritesIndicator))
  );
  page = { unmount, writes };
}
