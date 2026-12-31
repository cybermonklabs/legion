import { afterEach, expect, spyOn } from "bun:test";
import type { CommentThreadPage, MessageThreadPage } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { test } from "../../__tests__/unmounting-test";
import { api } from "../../api/client";
import {
  handoffsQuery,
  inboxQuery,
  myRepliesOwnerQuery,
  userStateQuery,
  whoAmIQuery,
} from "../../api/queries";
import type { IssueDetails, MyReplyRow } from "../../api/types";
import { dashboardRepliesQuery } from "../dashboard/unread-replies";
import commentsBody from "../issue-page/threads/fixtures/comments-in.json";
import messagesInBody from "../issue-page/threads/fixtures/messages-in.json";
import agentMessagesBody from "../issue-page/threads/fixtures/messages-none.json";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { issueThreadRow } from "./issue-thread-rows";
import ThreadsTab from "./ThreadsTab";
import { threadEventsQuery } from "./thread-events";
import {
  issueAskThreadsQuery,
  issueCommentThreadsQuery,
  issueMessageThreadsQuery,
} from "./useIssueThreads";

const ISSUE = {
  key: "CORE-1",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  title: "Threads of one issue",
};
const COMMENTS = (commentsBody as unknown as CommentThreadPage).threads ?? [];
const MESSAGES_IN = (messagesInBody as unknown as MessageThreadPage).threads ?? [];
const AGENT_MESSAGES = (agentMessagesBody as unknown as MessageThreadPage).threads ?? [];

const restores: { mockRestore: () => void }[] = [];
afterEach(() => {
  cleanup();
  for (const mock of restores.splice(0)) mock.mockRestore();
});

function page<T>(threads: readonly T[]) {
  return { pageParams: [null], pages: [{ before: null, remaining: 0, threads: [...threads] }] };
}

function seeded(): QueryClient {
  const client = new QueryClient({
    defaultOptions: {
      queries: { gcTime: Number.POSITIVE_INFINITY, retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  client.setQueryData(issueCommentThreadsQuery(ISSUE.key).queryKey, page(COMMENTS));
  client.setQueryData(
    issueMessageThreadsQuery(ISSUE.key, { person: "in" }).queryKey,
    page(MESSAGES_IN)
  );
  client.setQueryData(
    issueMessageThreadsQuery(ISSUE.key, { person: "none" }).queryKey,
    page(AGENT_MESSAGES)
  );
  client.setQueryData(issueAskThreadsQuery(ISSUE.key).queryKey, page([]));
  client.setQueryData(handoffsQuery(ISSUE.key).queryKey, []);
  const answer = { as_of: "2026-11-26T12:00:00Z", limit: 50, offset: 0, rows: [], total: 0 };
  client.setQueryData(myRepliesOwnerQuery({ issue: ISSUE.key }).queryKey, answer);
  client.setQueryData(dashboardRepliesQuery(ISSUE.key).queryKey, answer);
  client.setQueryData(inboxQuery().queryKey, []);
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(userStateQuery().queryKey, {});
  client.setQueryData(["events", ISSUE.key, "head"], []);
  client.setQueryData(["events", ISSUE.key, "unread-boundary", 0], []);
  client.setQueryData(threadEventsQuery(ISSUE.key).queryKey, { pageParams: [null], pages: [[]] });
  return client;
}

for (const kind of ["comment", "message"] as const) {
  test(`REVIEW Threads tab: an opened ${kind} — slow, failed, Retry; subject kept; then a refresh that fails keeps its turns`, async () => {
    const stopFocusFixup = emulateChromiumFocusFixup();
    restores.push(
      spyOn(api, "getIssue").mockResolvedValue({ closed_at: null } as unknown as IssueDetails),
      spyOn(api, "getIssueSubscribers").mockResolvedValue([] as never)
    );
    const listed = kind === "comment" ? COMMENTS[0] : MESSAGES_IN[0];
    if (listed === undefined) throw new Error("no fixture thread");
    const row: MyReplyRow =
      kind === "comment"
        ? issueThreadRow(ISSUE, { kind: "comment", row: listed as (typeof COMMENTS)[number] })
        : issueThreadRow(ISSUE, { kind: "message", row: listed as (typeof MESSAGES_IN)[number] });
    const id = row.thread_id;
    const gates: PromiseWithResolvers<unknown>[] = [];
    const held = () => {
      const gate = Promise.withResolvers<unknown>();
      gates.push(gate);
      return gate.promise as never;
    };
    const answer =
      kind === "comment"
        ? {
            comment: (listed as (typeof COMMENTS)[number]).comment,
            replies: (listed as (typeof COMMENTS)[number]).replies ?? [],
          }
        : {
            message: (listed as (typeof MESSAGES_IN)[number]).message,
            replies: (listed as (typeof MESSAGES_IN)[number]).replies ?? [],
          };
    restores.push(
      kind === "comment"
        ? spyOn(api, "getComment").mockImplementation(held)
        : spyOn(api, "getMessage").mockImplementation(held)
    );
    const client = seeded();
    render(
      <MemoryRouter initialEntries={[`/issues/${ISSUE.key}/threads/${id}?threads=1`]}>
        <QueryClientProvider client={client}>
          <main>
            <ThreadsTab issueKey={ISSUE.key} priorities={ISSUE} record={id} title={ISSUE.title} />
          </main>
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      const pane = await screen.findByTestId("inbox-pane");
      await waitFor(() => expect(gates.length).toBeGreaterThan(0));
      const subjectShown = () => {
        const copy = pane.cloneNode(true) as HTMLElement;
        for (const hidden of copy.querySelectorAll(".sr-only")) hidden.remove();
        return (copy.textContent ?? "").includes(row.subject.trim().slice(0, 30));
      };
      console.log(`REVIEW tab ${kind} subject="${row.subject.slice(0, 50)}"`);
      console.log(`REVIEW tab ${kind} slow: skeleton=${within(pane).queryByRole("status", { name: /^Opening the/ }) !== null} subject=${subjectShown()}`);
      await act(async () => gates.at(-1)?.reject(new Error("503")));
      const failure = await within(pane).findByRole("alert");
      console.log(`REVIEW tab ${kind} failed: alert="${failure.textContent}" subject=${subjectShown()}`);
      expect(subjectShown()).toBe(true);
      const retry = within(failure).getByRole("button", { name: "Retry" });
      act(() => retry.focus());
      await userEvent.setup().keyboard("{Enter}");
      await waitFor(() => expect(gates.length).toBe(2));
      await act(async () => gates.at(-1)?.resolve(answer));
      await waitFor(() => expect(within(pane).queryByRole("alert")).toBeNull());
      await afterFrameAndTasks();
      const turns = pane.querySelectorAll("[data-inbox-thread-turn]").length;
      console.log(`REVIEW tab ${kind} retried: turns=${turns} subject=${subjectShown()} focus=${document.activeElement === document.body ? "body" : document.activeElement?.tagName}`);
      const before = pane.textContent;
      await act(async () => {
        void client.refetchQueries({
          queryKey: kind === "comment" ? ["comment", id] : ["issue-message", ISSUE.key, id],
        });
      });
      await waitFor(() => expect(gates.length).toBe(3));
      await act(async () => gates.at(-1)?.reject(new Error("503 again")));
      await afterFrameAndTasks();
      console.log(`REVIEW tab ${kind} refresh failed: same text=${pane.textContent === before} alert=${within(pane).queryByRole("alert")?.textContent ?? null}`);
      expect(pane.textContent).toBe(before);
    } finally {
      cleanup();
      stopFocusFixup();
    }
  });
}
