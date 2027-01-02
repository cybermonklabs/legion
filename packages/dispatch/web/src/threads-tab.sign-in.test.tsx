import { beforeAll, expect, spyOn, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { commentThreadPage } from "./__tests__/comment-fixture";
import { commentB } from "./__tests__/draft-matrix-fixture";
import { answerIssuePageReads } from "./__tests__/issue-page-reads";
import { wholeText } from "./__tests__/whole-text";
import { ApiError, api } from "./api/client";
import { renderApp } from "./app-sign-out-fixture";
import { issue } from "./features/margin/margin-fixture";
import { warmMarkdownRenderer } from "./features/refs/markdown-engine";
import { buildIssuePath } from "./features/refs/page-routes";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const named = (login: string) => ({ event_head: "0", kind: "user" as const, login });

const AT = `${buildIssuePath({ key: issue.key, kind: "threads", record: commentB.id })}?threads=1`;

const NO_THREADS = { before: null, remaining: 0, threads: [] };

function answerThreadsReads() {
  const replies = spyOn(api, "listMyReplies").mockResolvedValue({
    as_of: "2026-09-20T00:02:00Z",
    limit: 200,
    offset: 0,
    rows: [],
    total: 0,
  });
  const reads = [
    replies,
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "listComments").mockResolvedValue([commentB]),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([commentB])),
    spyOn(api, "listMessageThreads").mockResolvedValue(NO_THREADS),
    spyOn(api, "listAskThreads").mockResolvedValue(NO_THREADS),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "getComment").mockResolvedValue({ comment: commentB, replies: [] }),
    spyOn(api, "getAsk").mockRejectedValue(new ApiError(404, { error: "not found" })),
    spyOn(api, "getMessage").mockRejectedValue(new ApiError(404, { error: "not found" })),
    spyOn(api, "getHandoff").mockRejectedValue(new ApiError(404, { error: "not found" })),
    spyOn(api, "listAgents").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
  ];
  answerIssuePageReads((id) => issue.artifacts?.find((artifact) => artifact.id === id));
  return {
    replies,
    restore: () => {
      for (const read of reads) read.mockRestore();
    },
  };
}

function pane(): HTMLElement {
  const found = document.querySelector<HTMLElement>(
    "#issue-threads-panel [data-testid='inbox-pane']"
  );
  if (found === null) throw new Error("the Threads tab draws no open thread");
  return found;
}

async function replyBox(): Promise<HTMLTextAreaElement> {
  return within(await waitFor(pane)).findByRole<HTMLTextAreaElement>("textbox", {
    name: "Reply",
  });
}

async function signedInAs(user: UserEvent, login: string): Promise<void> {
  await user.click(await screen.findByRole("button", { name: "Open navigation" }));
  await screen.findByText(wholeText(`Signed in as ${login}`));
  await user.click(screen.getByRole("button", { name: "Close navigation" }));
}

test("the same person's sign-in from another tab keeps the Threads tab, its open thread and the words typed in its Reply", async () => {
  const user = userEvent.setup();
  const reads = answerThreadsReads();
  let asked = 0;
  const app = renderApp({
    at: AT,
    whoAmI: async () => {
      asked += 1;
      return named("alice");
    },
  });
  app.queryClient.setQueryDefaults(["whoami"], { staleTime: 30_000 });
  const tab = new BroadcastChannel("dispatch-sign-in");
  const typed = "Alice's reply in the Threads tab";
  try {
    await signedInAs(user, "alice");
    const field = await replyBox();
    const opened = pane();
    await user.click(field);
    await user.paste(typed);
    expect(field.value).toBe(typed);

    act(() => tab.postMessage("alice"));
    await waitFor(() => expect(asked).toBe(2));
    await waitFor(() => expect(app.queryClient.isFetching({ queryKey: ["whoami"] })).toBe(0));
    expect(await replyBox(), "the same Reply box").toBe(field);
    expect(field.value).toBe(typed);
    expect(pane(), "the same open thread").toBe(opened);
  } finally {
    tab.close();
    app.teardown();
    reads.restore();
  }
});

test("another person signed in from another tab gets the Threads tab drawn again for them, with none of the words the person before typed in its Reply", async () => {
  const user = userEvent.setup();
  const reads = answerThreadsReads();
  let login = "alice";
  const app = renderApp({ at: AT, whoAmI: async () => named(login) });
  const tab = new BroadcastChannel("dispatch-sign-in");
  const typed = "Alice's reply in the Threads tab";
  try {
    await signedInAs(user, "alice");
    const field = await replyBox();
    await user.click(field);
    await user.paste(typed);
    expect(field.value).toBe(typed);

    login = "bob";
    act(() => tab.postMessage("bob"));
    await waitFor(() => expect(field.isConnected).toBe(false));
    await signedInAs(user, "bob");
    const drawn = await replyBox();
    expect(drawn, "a Reply box drawn for the person now signed in").not.toBe(field);
    expect(drawn.value).toBe("");
    await waitFor(() => expect(screen.queryAllByDisplayValue(typed)).toHaveLength(0));
    expect(pane().textContent).toContain(commentB.body);
  } finally {
    tab.close();
    app.teardown();
    reads.restore();
  }
});
