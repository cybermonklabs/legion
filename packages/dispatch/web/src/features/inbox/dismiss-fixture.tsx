/**
 * What `dismiss.test.tsx` and `useInboxDismiss.test.tsx` both draw the Inbox with to press its
 * Dismiss: the reads it makes, answered from the rows a test names, and the page under a router
 * and the keymap.
 */
import { spyOn } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { serveListViews } from "../../__tests__/live-socket-harness";
import { api } from "../../api/client";
import { inboxThreadsQuery, myRepliesCountQuery, whoAmIQuery } from "../../api/queries";
import type { InboxRow, IssueDetails, MyRepliesResponse, MyReplyRow } from "../../api/types";
import { KeymapProvider } from "../shell/KeymapProvider";
import { Inbox } from "./Inbox";
import { inboxQuery } from "./inbox-query";

/** The read mark every thread read of these files answers with. */
export const AS_OF = "2026-10-12T02:00:00Z";

/** The Inbox's own thread read, answering `rows` whole. */
export function threadsRead(rows: readonly MyReplyRow[]): MyRepliesResponse {
  return { as_of: AS_OF, limit: 0, offset: 0, rows: [...rows], total: rows.length };
}

/** `client`, signed in as alice and holding everything the Inbox reads, with `asks` open and
 *  `rows` in the Inbox's own thread read; Dispatch's views hold the same asks and no credential
 *  request, and every read the Inbox makes again is answered from the same rows, by a spy the
 *  test puts back from `restores`. */
export function seedInbox(
  client: QueryClient,
  rows: readonly MyReplyRow[],
  asks: readonly InboxRow[],
  restores: { mockRestore: () => void }[]
): QueryClient {
  const views = serveListViews();
  views.inbox.serve([...asks]);
  restores.push(spyOn(api, "listMyReplies").mockResolvedValue(threadsRead(rows)));
  restores.push(spyOn(api, "getMyAgentState").mockResolvedValue({}));
  // The reading column reads the issue behind the thread row it is on, with that issue's
  // comments and subscribers: answered here, since no test of these files asserts them.
  restores.push(
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails)
  );
  restores.push(spyOn(api, "listComments").mockResolvedValue([]));
  restores.push(spyOn(api, "getIssueSubscribers").mockResolvedValue([]));
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(inboxQuery().queryKey, [...asks]);
  client.setQueryData(inboxThreadsQuery().queryKey, threadsRead(rows));
  client.setQueryData(myRepliesCountQuery().queryKey, rows.length);
  return client;
}

/** The Inbox at `address` over `client`, with `beside` drawn before it - the shell's Pending
 *  changes, say. */
export function renderInbox(client: QueryClient, address = "/", beside?: ReactNode): RenderResult {
  return render(
    <MemoryRouter initialEntries={[address]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          {beside}
          <Inbox />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}
