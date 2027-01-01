import { expect, spyOn, test } from "bun:test";
import type { Ask, AskRead, IssueDetails, MyReplyThreadRow } from "@legion/contracts";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerAskSnoozes } from "../../__tests__/send-answers";
import { ApiError, api, type WriteRequest } from "../../api/client";
import { askThreadQuery, whoAmIQuery } from "../../api/queries";
import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "../../api/query-client";
import { AskAssignWritesProvider } from "../inbox/AssignToMe";
import { openAsk, thread } from "../inbox/ask-card-fixture";
import { SnoozeWrites } from "../inbox/ask-snooze-fixture";
import { ThreadPaneHead } from "../inbox/ThreadPaneHead";
import { useAskSnooze } from "../inbox/useAskSnooze";
import { askQuery } from "../refs/reference-target";
import { issueAskThreadsQuery, useIssueThread } from "./useIssueThreads";

const issue = {
  key: "CORE-1",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  title: "Fix the thing",
};
const ask = openAsk({ issue_key: issue.key, waiting_on_person: undefined });
const read = thread(ask, []);
const key = askThreadQuery(ask.id).queryKey;

function newClient(): DispatchQueryClient {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  return client;
}

function listedPage(listed: Ask = ask) {
  return {
    before: null,
    remaining: 0,
    threads: [{ ...listed, last_activity_at: listed.created_at, last_reply: null, thread: read }],
  } as never;
}

function withClient(client: DispatchQueryClient) {
  return ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
}

test("a visit to Threads leaves the Snooze of an Inbox row whose question was never opened working", async () => {
  const client = newClient();
  const list = spyOn(api, "listAskThreads").mockResolvedValue(listedPage());
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(read);
  const snoozed = answerAskSnoozes().mockImplementation(() => new Promise(() => {}));
  const until = "2027-01-04T09:00:00Z";
  const inbox = renderHook(() => useAskSnooze(ask.id), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>
        <SnoozeWrites>{children}</SnoozeWrites>
      </QueryClientProvider>
    ),
  });
  try {
    await client.fetchInfiniteQuery(issueAskThreadsQuery(issue.key));
    act(() => inbox.result.current.submit(until));
    await waitFor(() =>
      expect(snoozed).toHaveBeenCalledWith(ask.id, { snoozed_until: until }, keyedAttempt)
    );
    expect(getAsk).not.toHaveBeenCalled();
  } finally {
    inbox.unmount();
    snoozed.mockRestore();
    list.mockRestore();
    getAsk.mockRestore();
    client.clear();
  }
});

for (const status of [403, 404]) {
  test(`after a visit to Threads, a read refused with ${status} and then failing with 500 leaves none of the question's words for the pane`, async () => {
    const client = newClient();
    const list = spyOn(api, "listAskThreads").mockResolvedValue(listedPage());
    const attempts: ReturnType<typeof Promise.withResolvers<AskRead>>[] = [];
    const getAsk = spyOn(api, "getAsk").mockImplementation(() => {
      const attempt = Promise.withResolvers<AskRead>();
      attempts.push(attempt);
      return attempt.promise;
    });
    try {
      await client.fetchInfiniteQuery(issueAskThreadsQuery(issue.key));
      client.setDefaultOptions({ queries: { ...APP_QUERY_DEFAULTS, retryDelay: 0 } });
      const reading = client.fetchQuery(askThreadQuery(ask.id)).catch((error: unknown) => error);
      await waitFor(() => expect(attempts).toHaveLength(1));
      attempts[0]?.reject(new ApiError(status, { error: "refused" }));
      await waitFor(() => expect(attempts).toHaveLength(2));
      attempts[1]?.reject(new ApiError(500, { error: "failed" }));
      await waitFor(() => expect(attempts).toHaveLength(3));
      attempts[2]?.reject(new ApiError(500, { error: "failed again" }));
      expect(await reading).toMatchObject({ status: 500 });
      expect(client.getQueryData(key)).toBeUndefined();
    } finally {
      list.mockRestore();
      getAsk.mockRestore();
      client.clear();
    }
  });
}

test("after a visit to Threads, the pane's head offers Assign to me only once the question's read has landed", async () => {
  const user = userEvent.setup();
  const client = newClient();
  const sent: WriteRequest[] = [];
  const landed = Promise.withResolvers<AskRead>();
  const spies = [
    spyOn(api, "listAskThreads").mockResolvedValue(listedPage()),
    spyOn(api, "getAsk").mockReturnValue(landed.promise),
    spyOn(api, "send").mockImplementation(((write: WriteRequest) => {
      sent.push(write);
      return new Promise(() => {});
    }) as typeof api.send),
    spyOn(api, "getIssue").mockResolvedValue({
      ...issue,
      assignee: null,
      closed_at: null,
    } as unknown as IssueDetails),
  ];
  const row: MyReplyThreadRow = {
    issue: { key: issue.key, title: issue.title },
    kind: "ask",
    priority_from: null,
    read_through: "2026-10-12T00:30:00Z",
    ref: `/issues/${issue.key}?ask=${ask.id}`,
    reply: {
      author: { id: "bob", kind: "user" },
      created_at: "2026-10-12T01:00:00Z",
      first_line: "Agreed.",
      id: "comment-2",
      kind: "reply",
    },
    resolved_priority: null,
    subject: ask.question,
    thread_id: ask.id,
    unread: true,
    unread_count: 1,
    version: 1,
  };
  await client.fetchInfiniteQuery(issueAskThreadsQuery(issue.key));
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AskAssignWritesProvider>
          <ThreadPaneHead thread={row} />
        </AskAssignWritesProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const page = within(view.container);
    await afterFrameAndTasks();
    expect(page.queryByRole("button", { name: /assign CORE-1 to me/i })).toBeNull();
    await act(async () => {
      landed.resolve(read);
      client.setQueryData(key, (drawn: AskRead | undefined) => drawn ?? read);
    });
    await user.click(await page.findByRole("button", { name: /assign CORE-1 to me/i }));
    await waitFor(() =>
      expect(sent.map(({ method, path }) => [method, path])).toContainEqual([
        "PATCH",
        `/api/v1/issues/${issue.key}`,
      ])
    );
  } finally {
    view.unmount();
    for (const spy of spies) spy.mockRestore();
    client.clear();
  }
});

test("a lookup by address answered after a refusal leaves a Threads list begun after the refusal whole", async () => {
  const client = newClient();
  const lookupResponse = Promise.withResolvers<AskRead>();
  const listResponse = Promise.withResolvers<never>();
  const missing = new ApiError(404, { error: "missing" });
  const list = spyOn(api, "listAskThreads").mockReturnValue(listResponse.promise);
  const spies = [
    list,
    spyOn(api, "getAsk").mockReturnValue(lookupResponse.promise),
    spyOn(api, "getComment").mockRejectedValue(missing),
    spyOn(api, "getMessage").mockRejectedValue(missing),
    spyOn(api, "getHandoff").mockRejectedValue(missing),
  ];
  const addressed = renderHook(() => useIssueThread(issue, ask.id, undefined), {
    wrapper: withClient(client),
  });
  try {
    await waitFor(() => expect(api.getAsk).toHaveBeenCalledTimes(1));
    await act(() =>
      client
        .fetchQuery({
          ...askThreadQuery(ask.id),
          queryFn: async () => {
            throw new ApiError(403, { error: "refused" });
          },
        })
        .catch(() => undefined)
    );
    const fresh = client.fetchInfiniteQuery(issueAskThreadsQuery(issue.key));
    await waitFor(() => expect(list).toHaveBeenCalledTimes(1));
    await act(async () => lookupResponse.resolve(read));
    await waitFor(() =>
      expect(client.getQueryState(askQuery(ask.id).queryKey)?.fetchStatus).toBe("idle")
    );
    listResponse.resolve(listedPage());
    const rows = (await fresh).pages.flatMap((part) => part.threads?.map((each) => each.id) ?? []);
    expect(rows).toEqual([ask.id]);
  } finally {
    addressed.unmount();
    for (const spy of spies) spy.mockRestore();
    client.clear();
  }
});
