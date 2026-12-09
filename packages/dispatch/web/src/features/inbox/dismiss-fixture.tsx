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

import { api } from "../../api/client";
import { meInboxCountQuery, meInboxQuery, openAsksQuery, whoAmIQuery } from "../../api/queries";
import type { InboxRow, IssueDetails, MyReplyRow } from "../../api/types";
import { KeymapProvider } from "../shell/KeymapProvider";
import { Inbox } from "./Inbox";
import { answerOneRead, ONE_READ_AS_OF, oneReadAnswer } from "./inbox-fixture";
import { askWaitingOnPerson } from "./list-row";

/** The read mark every answer of the one read these files make carries. */
export const AS_OF = ONE_READ_AS_OF;

/** `client`, signed in as alice and holding everything the Inbox reads, with `asks` open and
 *  `rows` the reader's Reply and Agent rows, each drawn from the one read, as the reader's own
 *  asks among `asks` are; every read of the one read the Inbox makes again is answered from the
 *  same rows, by a spy the test puts back from `restores`. */
export function seedInbox(
  client: QueryClient,
  rows: readonly MyReplyRow[],
  asks: readonly InboxRow[],
  restores: { mockRestore: () => void }[]
): QueryClient {
  const mine = asks.filter((ask) => askWaitingOnPerson(ask) === "alice");
  restores.push(spyOn(api, "getCredentialPending").mockResolvedValue({ pending: [] }));
  restores.push(answerOneRead({ asks: mine, threads: rows }));
  // The unread set of the issue a thread row is on, which the reading column reads, is the one
  // read's `unread` state narrowed to that issue, which `answerOneRead` answers from `rows`.
  restores.push(spyOn(api, "getMyAgentState").mockResolvedValue({}));
  // The reading column reads the issue behind the thread row it is on, with that issue's
  // comments and subscribers: answered here, since no test of these files asserts them.
  restores.push(
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails)
  );
  restores.push(spyOn(api, "listComments").mockResolvedValue([]));
  restores.push(spyOn(api, "getIssueSubscribers").mockResolvedValue([]));
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(openAsksQuery().queryKey, [...asks]);
  client.setQueryData(meInboxQuery().queryKey, oneReadAnswer([...mine, ...rows]));
  client.setQueryData(meInboxCountQuery().queryKey, rows.length);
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
