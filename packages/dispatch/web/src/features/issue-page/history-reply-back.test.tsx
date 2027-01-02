import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import type { Comment, IssueDetails } from "@legion/contracts";
import { QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { Link, MemoryRouter, Route, Routes, useNavigate } from "react-router-dom";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { conversationPage } from "../conversation-tree/tree-fixtures";
import { TreeReplyProvider } from "../conversation-tree/tree-reply";
import { conversationTreeQuery } from "../conversation-tree/useConversationTree";
import { DESKTOP_WIDTH, stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { DetailsHistory } from "./details-more";
import { useHandoffFold } from "./HistoryHandoff";
import { IssueHistory } from "./IssueHistory";
import { type MarginDrawer, MarginSlotProvider } from "./margin-slot";
import { CONTROL_LABELS } from "./page-words";
import { FollowingReaderActsProvider } from "./reader-acts";

const KEY = "CORE-1";
const COMMENT = "c-agent";
const DRAFT = "The first line of the reply.\nIts second line.";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let restores: (() => void)[] = [];
beforeEach(() => {
  const comment: Comment = {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: { id: "planner", kind: "session" },
    body: "The agent's comment.",
    created_at: new Date(Date.now() - 60_000).toISOString(),
    edited_at: null,
    id: COMMENT,
    issue_key: KEY,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
  const reads = [
    spyOn(api, "listSteps").mockResolvedValue({ issue: KEY, tasks: [] }),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "listComments").mockResolvedValue([comment]),
  ];
  restores = [stubViewport(DESKTOP_WIDTH), ...reads.map((read) => () => read.mockRestore())];
});
afterEach(() => {
  for (const restore of restores) restore();
});

function History({ details }: { readonly details: boolean }): ReactNode {
  const fold = useHandoffFold(KEY);
  const state = { [KEY]: { dismissed: [], last_read_seq: 99, pinned: false, seq: 0 } };
  const issue = {
    artifacts: [],
    closed_at: null,
    created_at: "2026-11-18T09:00:00Z",
    key: KEY,
    last_seq: 100,
    status: "in_progress",
    title: "Review the spec",
  } as unknown as IssueDetails;
  return details ? (
    <FollowingReaderActsProvider>
      <DetailsHistory issue={issue} state={state} />
    </FollowingReaderActsProvider>
  ) : (
    <IssueHistory
      activityFollowing={undefined}
      addressed={undefined}
      fold={fold}
      issue={issue}
      item={undefined}
      open
      state={state}
      visitMark={99}
    />
  );
}

function Shell({ details }: { readonly details: boolean }): ReactNode {
  const navigate = useNavigate();
  const [open, setOpen] = useState(true);
  const drawer: MarginDrawer = {
    closedByReader: () => false,
    open,
    setOpen,
    setPage: () => undefined,
  };
  return (
    <>
      <nav aria-label="Rail">
        <Link to="/inbox">Inbox</Link>
        <button onClick={() => navigate(-1)} type="button">
          Back
        </button>
      </nav>
      <input aria-label="Another field" />
      <Routes>
        <Route element={<p>The Inbox.</p>} path="/inbox" />
        <Route
          element={
            <MarginSlotProvider drawer={drawer}>
              <TreeReplyProvider show={() => {}} threads writes>
                <History details={details} />
              </TreeReplyProvider>
            </MarginSlotProvider>
          }
          path="/issues/:key/conversation"
        />
      </Routes>
    </>
  );
}

function drawPage(details = false): () => void {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["agents"], []);
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(conversationTreeQuery(KEY).queryKey, {
    pageParams: [null],
    pages: [conversationPage([])],
  });
  const view = render(
    <MemoryRouter
      future={{ v7_relativeSplatPath: true, v7_startTransition: true }}
      initialEntries={[`/issues/${KEY}/conversation`]}
    >
      <QueryClientProvider client={client}>
        <Shell details={details} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return () => view.unmount();
}

async function replyBox(): Promise<HTMLElement> {
  return await waitFor(() => {
    const drawn = document.querySelector<HTMLElement>(`[data-history-reply-box="${COMMENT}"]`);
    if (drawn === null) throw new Error("the history draws no reply box under the comment");
    return drawn;
  });
}

async function writeDraft(): Promise<void> {
  const reply = await waitFor(() => {
    const drawn = document.querySelector<HTMLElement>(`[data-history-reply="${COMMENT}"]`);
    if (drawn === null) throw new Error("the comment offers no Reply");
    return drawn;
  });
  await userEvent.click(reply);
  const field = within(await replyBox()).getByRole("textbox");
  await waitFor(() => expect(document.activeElement, "Reply gave the box no caret").toBe(field));
  await userEvent.type(
    field,
    "The first line of the reply.{Shift>}{Enter}{/Shift}Its second line."
  );
  expect(field).toHaveValue(DRAFT);
}

async function goToTheInboxAndBack(): Promise<void> {
  await userEvent.click(screen.getByRole("link", { name: "Inbox" }));
  await waitFor(() => expect(document.body.textContent).toContain("The Inbox."));
  expect(document.querySelector("[data-history-reply-box]")).toBeNull();
  await userEvent.click(screen.getByRole("button", { name: "Back" }));
  await waitFor(() =>
    expect(document.querySelector(`[data-history-item="${COMMENT}"]`)).not.toBeNull()
  );
}

test("Back from the Inbox opens the history's reply box again with its two-line draft and the caret in it", async () => {
  const unmount = drawPage();
  try {
    await writeDraft();

    await goToTheInboxAndBack();

    const field = within(await replyBox()).getByRole("textbox");
    expect(field, "the box came back without the draft's two lines").toHaveValue(DRAFT);
    await waitFor(() =>
      expect(document.activeElement, "the box came back without the caret").toBe(field)
    );
  } finally {
    unmount();
  }
});

test("a box the reader left for another field comes back after Back with its draft, and the caret stays out of it", async () => {
  const unmount = drawPage();
  try {
    await writeDraft();
    await userEvent.click(screen.getByRole("textbox", { name: "Another field" }));

    await goToTheInboxAndBack();

    const field = within(await replyBox()).getByRole("textbox");
    expect(field).toHaveValue(DRAFT);
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(
      document.activeElement,
      "the box took a caret it did not hold when the reader left"
    ).not.toBe(field);
  } finally {
    unmount();
  }
});

test("a box shut with Escape stays shut after Back, and Reply opens it with the words kept", async () => {
  const unmount = drawPage();
  try {
    await writeDraft();
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(document.querySelector("[data-history-reply-box]")).toBeNull());

    await goToTheInboxAndBack();

    expect(
      document.querySelector("[data-history-reply-box]"),
      "a shut box opened on Back"
    ).toBeNull();
    const reply = document.querySelector<HTMLElement>(`[data-history-reply="${COMMENT}"]`);
    if (reply === null) throw new Error("the comment offers no Reply after Back");
    await userEvent.click(reply);
    expect(within(await replyBox()).getByRole("textbox")).toHaveValue(DRAFT);
  } finally {
    unmount();
  }
});

test("Back from the Inbox shows the whole history again when the reply box was left open in it", async () => {
  const unmount = drawPage(true);
  try {
    await userEvent.click(await screen.findByRole("button", { name: CONTROL_LABELS.show_history }));
    await waitFor(() =>
      expect(document.querySelector('[data-testid="issue-history"]')).not.toBeNull()
    );
    await writeDraft();

    await goToTheInboxAndBack();

    expect(
      document.querySelector('[data-testid="issue-history"]'),
      "Back drew the newest entries, not the whole history the box was left open in"
    ).not.toBeNull();
    expect(within(await replyBox()).getByRole("textbox")).toHaveValue(DRAFT);
  } finally {
    unmount();
  }
});
