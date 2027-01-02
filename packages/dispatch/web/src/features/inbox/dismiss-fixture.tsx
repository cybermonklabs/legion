import { spyOn } from "bun:test";
import type {
  InboxRow,
  IssueDetails,
  MyAnswersResponse,
  MyRepliesResponse,
  MyReplyRow,
} from "@legion/contracts";
import type { MarkV2 } from "@legion/contracts/dispatch-api-v2";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { api } from "../../api/client";
import {
  inboxQuery,
  inboxThreadsQuery,
  myAnswersQuery,
  myInboxCountQuery,
  whoAmIQuery,
} from "../../api/queries";
import { KeymapProvider } from "../../components/KeymapProvider";
import { answersPage, answersV2Of, threadsV2Of } from "./done-fixture";
import { Inbox } from "./Inbox";

export const AS_OF = "2026-10-12T02:00:00Z";

export function threadsRead(rows: readonly MyReplyRow[]): MyRepliesResponse {
  return { as_of: AS_OF, limit: 0, offset: 0, rows: [...rows], total: rows.length };
}

export function threadMark(id: string, muted: boolean): MarkV2 {
  return { id, kind: "thread", muted };
}

export function seedInbox(
  client: QueryClient,
  rows: readonly MyReplyRow[],
  asks: readonly InboxRow[],
  restores: { mockRestore: () => void }[],
  answers: MyAnswersResponse = answersPage([])
): QueryClient {
  restores.push(spyOn(api, "getCredentialPending").mockResolvedValue({ pending: [] }));
  restores.push(spyOn(api, "listMyReplies").mockResolvedValue(threadsRead(rows)));
  restores.push(spyOn(api, "listMyThreadsV2").mockResolvedValue(threadsV2Of(threadsRead(rows))));
  restores.push(spyOn(api, "listMyAnswersV2").mockResolvedValue(answersV2Of(answers)));
  restores.push(
    spyOn(api, "listMyAgreements").mockResolvedValue({ limit: 200, offset: 0, rows: [], total: 0 })
  );
  restores.push(spyOn(api, "getMyAgentState").mockResolvedValue({}));
  restores.push(
    spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails)
  );
  restores.push(spyOn(api, "getComment").mockImplementation(() => new Promise<never>(() => {})));
  restores.push(spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }));
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(inboxQuery().queryKey, [...asks]);
  client.setQueryData(inboxThreadsQuery().queryKey, threadsRead(rows));
  client.setQueryData(myInboxCountQuery().queryKey, {
    asks_waiting: 0,
    by_type: {},
    needs_you: rows.length,
    threads_unread: rows.length,
  });
  client.setQueryData(myAnswersQuery().queryKey, { pageParams: [0], pages: [answers] });
  return client;
}

export function renderInbox(client: QueryClient, address = "/", beside?: ReactNode): RenderResult {
  return render(
    <MemoryRouter initialEntries={[address]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          {beside}
          <main>
            <Inbox />
          </main>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}
