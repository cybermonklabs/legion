import { afterEach, beforeAll, expect, jest, spyOn } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { pressHeld } from "../../__tests__/held-press";
import { test } from "../../__tests__/unmounting-test";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import { issueQuery, userStateQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type {
  Comment,
  CommentRead,
  IssueDetails,
  MyReplyRow,
  MyReplyThreadRow,
} from "../../api/types";
import type { ThreadTurn } from "../inbox/ThreadBody";
import { ThreadPane } from "../inbox/ThreadPane";
import { resetPinState } from "../issue/pin-write";
import commentBody from "../issue-page/threads/fixtures/comment-head.json";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { commentQuery } from "../refs/reference-target";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import { ConversationPin, useThreadActions } from "./ThreadActions";

const ISSUE = "CORE-1";
const READ = commentBody as unknown as CommentRead;
const ROOT = READ.comment;
const THREAD = { kind: "comment", thread_id: ROOT.id } as MyReplyRow;
const ANCHORED = {
  ...ROOT,
  anchor: {
    artifact_id: "spec",
    block_id: null,
    mark_id: "mark-1",
    orphaned: false,
    quote: "Mirror 1",
    version: 1,
  },
  suggestion: { accepted: null, replace_with: "Mirror 2" },
} as Comment;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  cleanup();
  resetPinState();
  jest.restoreAllMocks();
});

function turnOf(comment: Comment): ThreadTurn {
  return {
    author: comment.author,
    body: comment.body,
    created_at: comment.created_at,
    deleted: null,
    edited: null,
    id: comment.id,
    issue: ISSUE,
    kind: "comment",
    questionDocument: null,
  };
}

function seeded(root: Comment, issue?: Partial<IssueDetails>): DispatchQueryClient {
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(userStateQuery().queryKey, {});
  client.setQueryData(commentQuery(root.id).queryKey, { ...READ, comment: root });
  if (issue !== undefined) client.setQueryData(issueQuery(ISSUE).queryKey, issue as IssueDetails);
  return client;
}

function Actions({
  thread,
  turn,
}: {
  readonly thread: MyReplyRow;
  readonly turn: ThreadTurn;
}): ReactNode {
  const actions = useThreadActions(ISSUE, thread);
  return <div data-testid="actions">{actions === undefined ? "none" : actions(turn)}</div>;
}

function drawActions(client: DispatchQueryClient, turn = turnOf(ROOT), thread = THREAD) {
  return render(
    <QueryClientProvider client={client}>
      <Actions thread={thread} turn={turn} />
    </QueryClientProvider>
  );
}

test("the root turn of an open comment thread offers Resolve and a resolved one Reopen, each sent for that comment", async () => {
  const user = userEvent.setup();
  const client = seeded(ROOT, { closed_at: null });
  const resolve = spyOn(api, "resolveComment").mockResolvedValue({ ...ROOT, resolved: true });
  const reopen = spyOn(api, "reopenComment").mockResolvedValue(ROOT);
  drawActions(client);
  expect(screen.queryByRole("button", { name: "Reopen" })).toBeNull();
  await user.click(screen.getByRole("button", { name: "Resolve" }));
  await waitFor(() => expect(resolve).toHaveBeenCalledTimes(1));
  expect(resolve.mock.calls[0]?.[0]).toBe(ROOT.id);

  act(() => {
    client.setQueryData(commentQuery(ROOT.id).queryKey, {
      ...READ,
      comment: { ...ROOT, resolved: true },
    });
  });
  expect(screen.queryByRole("button", { name: "Resolve" })).toBeNull();
  await user.click(await screen.findByRole("button", { name: "Reopen" }));
  await waitFor(() => expect(reopen).toHaveBeenCalledTimes(1));
  expect(reopen.mock.calls[0]?.[0]).toBe(ROOT.id);
});

for (const accepted of [true, false]) {
  test(`a suggestion ${accepted ? "accepted" : "rejected"} and then reopened offers Resolve, sent for that comment, and once resolved offers neither Resolve nor Reopen`, async () => {
    const user = userEvent.setup();
    const decided = { ...ANCHORED, suggestion: { accepted, replace_with: "Mirror 2" } } as Comment;
    const client = seeded({ ...decided, resolved: false }, { closed_at: null });
    const resolve = spyOn(api, "resolveComment").mockResolvedValue({ ...decided, resolved: true });
    drawActions(client);
    expect(screen.queryByRole("button", { name: "Accept suggestion" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Reject suggestion" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Reopen" })).toBeNull();
    await user.click(screen.getByRole("button", { name: "Resolve" }));
    await waitFor(() => expect(resolve).toHaveBeenCalledTimes(1));
    expect(resolve.mock.calls[0]?.[0]).toBe(ROOT.id);

    act(() => {
      client.setQueryData(commentQuery(ROOT.id).queryKey, {
        ...READ,
        comment: { ...decided, resolved: true },
      });
    });
    expect(screen.queryByRole("button", { name: "Resolve" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Reopen" })).toBeNull();
  });
}

test("a press begun on a pending Resolve and let go after the answer sends nothing more, so it does not reopen the thread", async () => {
  const user = userEvent.setup();
  const client = seeded(ROOT, { closed_at: null });
  const answer = Promise.withResolvers<Comment>();
  const resolve = spyOn(api, "resolveComment").mockReturnValue(answer.promise);
  const reopen = spyOn(api, "reopenComment").mockResolvedValue(ROOT);
  drawActions(client);
  const pressed = screen.getByRole("button", { name: "Resolve" });
  await user.click(pressed);
  await waitFor(() => expect(resolve).toHaveBeenCalledTimes(1));
  await user.pointer({ keys: "[MouseLeft>]", target: pressed });

  await act(async () => {
    answer.resolve({ ...ROOT, resolved: true });
    await answer.promise;
    client.setQueryData(commentQuery(ROOT.id).queryKey, {
      ...READ,
      comment: { ...ROOT, resolved: true },
    });
  });
  expect(await screen.findByRole("button", { name: "Reopen" })).toBeTruthy();
  await user.pointer({ keys: "[/MouseLeft]" });
  await act(async () => {});
  expect(reopen).not.toHaveBeenCalled();
});

test("an open suggestion offers Accept and Reject in place of Resolve, and each is sent for that comment", async () => {
  const user = userEvent.setup();
  const client = seeded(ANCHORED);
  const accept = spyOn(api, "acceptComment").mockResolvedValue({ ...ANCHORED, lost: false });
  const reject = spyOn(api, "rejectComment").mockResolvedValue(ANCHORED);
  drawActions(client, turnOf(ANCHORED));
  expect(screen.queryByRole("button", { name: "Resolve" })).toBeNull();
  await user.click(screen.getByRole("button", { name: "Accept suggestion" }));
  await waitFor(() => expect(accept).toHaveBeenCalledTimes(1));
  await user.click(screen.getByRole("button", { name: "Reject suggestion" }));
  await waitFor(() => expect(reject).toHaveBeenCalledTimes(1));
  expect([accept.mock.calls[0]?.[0], reject.mock.calls[0]?.[0]]).toEqual([ROOT.id, ROOT.id]);
});

test("Discard puts a failed Resolve's words away, and the next failure shows its own", async () => {
  const user = userEvent.setup();
  spyOn(api, "resolveComment")
    .mockRejectedValueOnce(new ApiError(409, { error: "The comment changed." }))
    .mockRejectedValueOnce(new ApiError(409, { error: "The comment changed again." }));
  drawActions(seeded(ROOT));
  await user.click(screen.getByRole("button", { name: "Resolve" }));
  expect(await screen.findByRole("alert")).toHaveTextContent("The comment changed.");
  await user.click(screen.getByRole("button", { name: "Discard" }));
  expect(screen.queryByRole("alert")).toBeNull();
  await user.click(screen.getByRole("button", { name: "Resolve" }));
  expect(await screen.findByRole("alert")).toHaveTextContent("The comment changed again.");
});

test.each([
  ["Resolve", ROOT, "resolveComment"],
  ["Accept suggestion", ANCHORED, "acceptComment"],
  ["Reject suggestion", ANCHORED, "rejectComment"],
] as const)(
  "Discard by keyboard on a refused %s gives the focus back to it",
  async (name, root, write) => {
    const user = userEvent.setup();
    spyOn(api, write).mockRejectedValueOnce(new ApiError(409, { error: "The comment changed." }));
    drawActions(seeded(root), turnOf(root));
    await user.click(screen.getByRole("button", { name }));
    expect(await screen.findByRole("alert")).toHaveTextContent("The comment changed.");
    const discard = screen.getByRole("button", { name: "Discard" });
    for (let tab = 0; tab < 4 && document.activeElement !== discard; tab += 1) await user.tab();
    expect(discard).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.getByRole("button", { name })).toHaveFocus();
  }
);

function RevisitedActions({
  turn,
  visit,
}: {
  readonly turn: ThreadTurn;
  readonly visit: number;
}): ReactNode {
  const actions = useThreadActions(ISSUE, THREAD);
  return (
    <section data-testid="inbox-pane-scroller" tabIndex={-1}>
      <div key={visit}>{actions?.(turn)}</div>
    </section>
  );
}

async function discardAfterRevisit(
  client: DispatchQueryClient,
  root: Comment,
  name: string,
  settle?: Comment
): Promise<void> {
  const user = userEvent.setup();
  const drawn = (visit: number) => (
    <QueryClientProvider client={client}>
      <RevisitedActions turn={turnOf(root)} visit={visit} />
    </QueryClientProvider>
  );
  const view = render(drawn(0));
  await user.click(screen.getByRole("button", { name }));
  expect(await screen.findByRole("alert")).toHaveTextContent("The comment changed.");
  if (settle !== undefined) {
    act(() => {
      client.setQueryData(commentQuery(root.id).queryKey, { ...READ, comment: settle });
    });
  }
  view.rerender(drawn(1));
  const discard = screen.getByRole("button", { name: "Discard" });
  for (let tab = 0; tab < 5 && document.activeElement !== discard; tab += 1) await user.tab();
  expect(discard).toHaveFocus();
  await user.keyboard("{Enter}");
  expect(screen.queryByRole("alert")).toBeNull();
}

test("Discard of a refused Resolve after the reader left the thread and came back focuses the thread's present Resolve", async () => {
  spyOn(api, "resolveComment").mockRejectedValueOnce(
    new ApiError(409, { error: "The comment changed." })
  );
  await discardAfterRevisit(seeded(ROOT), ROOT, "Resolve");
  expect(screen.getByRole("button", { name: "Resolve" })).toHaveFocus();
});

test("Discard of a refused act whose thread offers no act any more focuses the pane's scroller", async () => {
  spyOn(api, "acceptComment").mockRejectedValueOnce(
    new ApiError(409, { error: "The comment changed." })
  );
  const settled = {
    ...ANCHORED,
    resolved: true,
    suggestion: { accepted: true, replace_with: "Mirror 2" },
  } as Comment;
  await discardAfterRevisit(seeded(ANCHORED), ANCHORED, "Accept suggestion", settled);
  expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus();
});

function SwitchedActions({ root }: { readonly root: Comment }): ReactNode {
  const actions = useThreadActions(ISSUE, { kind: "comment", thread_id: root.id } as MyReplyRow);
  return (
    <section data-testid="inbox-pane-scroller" tabIndex={-1}>
      <div key={root.id}>{actions?.(turnOf(root))}</div>
    </section>
  );
}

test("Discard of a Reject refused while a Resolve of another thread waited behind it focuses the refused thread's own Reject", async () => {
  const user = userEvent.setup();
  const other = { ...ROOT, id: "comment-other" } as Comment;
  const client = seeded(ANCHORED);
  client.setQueryData(commentQuery(other.id).queryKey, { ...READ, comment: other });
  const refused = Promise.withResolvers<Comment>();
  spyOn(api, "rejectComment").mockReturnValue(refused.promise);
  spyOn(api, "resolveComment").mockResolvedValue({ ...other, resolved: true });
  const drawn = (root: Comment) => (
    <QueryClientProvider client={client}>
      <SwitchedActions root={root} />
    </QueryClientProvider>
  );
  const view = render(drawn(ANCHORED));
  await user.click(screen.getByRole("button", { name: "Reject suggestion" }));
  view.rerender(drawn(other));
  await user.click(screen.getByRole("button", { name: "Resolve" }));
  await act(async () => refused.reject(new ApiError(409, { error: "The comment changed." })));
  view.rerender(drawn(ANCHORED));
  expect(await screen.findByRole("alert")).toHaveTextContent("The comment changed.");
  const discard = screen.getByRole("button", { name: "Discard" });
  act(() => discard.focus());
  await user.keyboard("{Enter}");
  expect(screen.queryByRole("alert")).toBeNull();
  expect(screen.getByRole("button", { name: "Reject suggestion" })).toHaveFocus();
});

test("a failed Resolve says why beside the button and Retry sends it again", async () => {
  const user = userEvent.setup();
  const client = seeded(ROOT);
  const resolve = spyOn(api, "resolveComment")
    .mockRejectedValueOnce(new ApiError(409, { error: "The comment changed." }))
    .mockResolvedValue({ ...ROOT, resolved: true });
  drawActions(client);
  await user.click(screen.getByRole("button", { name: "Resolve" }));
  expect(await screen.findByRole("alert")).toHaveTextContent("The comment changed.");
  await user.click(screen.getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(resolve).toHaveBeenCalledTimes(2));
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
});

test("a reply offers no action, and the root of a closed issue's thread or of a message thread offers only Pin", () => {
  const reply = { ...ROOT, id: "reply-1", reply_to: ROOT.id };
  drawActions(seeded(ROOT), turnOf(reply));
  expect(screen.getByTestId("actions").textContent).toBe("");
  cleanup();

  drawActions(seeded(ROOT, { closed_at: "2026-11-26T12:00:00Z" }));
  expect(screen.getAllByRole("button").map((button) => button.getAttribute("aria-label"))).toEqual([
    "Pin",
  ]);
  cleanup();

  drawActions(seeded(ROOT), { ...turnOf(ROOT), id: "m-1", kind: "message" }, {
    kind: "message",
    thread_id: "m-1",
  } as MyReplyRow);
  expect(screen.getAllByRole("button").map((button) => button.getAttribute("aria-label"))).toEqual([
    "Pin",
  ]);
});

test("Pin on a thread's root pins that thread on the issue, and the pinned thread offers Unpin", async () => {
  const user = userEvent.setup();
  const client = seeded(ROOT, { closed_at: null });
  spyOn(api, "getMyState").mockResolvedValue({});
  const put = spyOn(api, "putIssueState").mockImplementation(async (_key, state) => ({
    dismissed: state.dismissed ?? null,
    last_read_seq: 0,
    pinned: false,
    seq: state.seq ?? 0,
  }));
  drawActions(client);
  await user.click(screen.getByRole("button", { name: "Pin" }));
  await waitFor(() => expect(put).toHaveBeenCalledTimes(1));
  expect(put.mock.calls[0]?.[0]).toBe(ISSUE);
  expect(put.mock.calls[0]?.[1].dismissed).toEqual([`pinned_items:comment:${ROOT.id}`]);
  expect(await screen.findByRole("button", { name: "Unpin" })).toBeInTheDocument();
});

test("Pin on a handoff or an ask pins that item on the issue", async () => {
  const user = userEvent.setup();
  const client = seeded(ROOT);
  spyOn(api, "getMyState").mockResolvedValue({});
  const put = spyOn(api, "putIssueState").mockImplementation(async (_key, state) => ({
    dismissed: state.dismissed ?? null,
    last_read_seq: 0,
    pinned: false,
    seq: state.seq ?? 0,
  }));
  render(
    <QueryClientProvider client={client}>
      <ConversationPin id="handoff-1" issueKey={ISSUE} kind="handoff" />
      <ConversationPin id="ask-1" issueKey={ISSUE} kind="ask" />
    </QueryClientProvider>
  );
  const [handoff, ask] = screen.getAllByRole("button", { name: "Pin" });
  if (handoff === undefined || ask === undefined) throw new Error("a Pin is missing");
  await user.click(handoff);
  await waitFor(() => expect(put).toHaveBeenCalledTimes(1));
  await user.click(ask);
  await waitFor(() => expect(put).toHaveBeenCalledTimes(2));
  expect(put.mock.calls.map((call) => call[1].dismissed)).toEqual([
    ["pinned_items:handoff:handoff-1"],
    ["pinned_items:ask:ask-1"],
  ]);
});

test("Pin in the head's More menu pins the question, shuts the menu and then reads Unpin", async () => {
  const user = userEvent.setup();
  spyOn(api, "getMyState").mockResolvedValue({});
  const put = spyOn(api, "putIssueState").mockImplementation(async (_key, state) => ({
    dismissed: state.dismissed ?? null,
    last_read_seq: 0,
    pinned: false,
    seq: state.seq ?? 0,
  }));
  const shut = jest.fn();
  render(
    <QueryClientProvider client={seeded(ROOT)}>
      <div role="menu">
        <ConversationPin id="ask-1" issueKey={ISSUE} kind="ask" onMenuPress={shut} />
      </div>
    </QueryClientProvider>
  );
  await user.click(screen.getByRole("menuitem", { name: "Pin" }));
  await waitFor(() => expect(put).toHaveBeenCalledTimes(1));
  expect(put.mock.calls[0]?.[1].dismissed).toEqual(["pinned_items:ask:ask-1"]);
  expect(shut).toHaveBeenCalledTimes(1);
  expect(await screen.findByRole("menuitem", { name: "Unpin" })).toBeInTheDocument();
});

function PaneWithActions({ thread }: { readonly thread: MyReplyThreadRow }): ReactNode {
  const actions = useThreadActions(ISSUE, thread);
  return <ThreadPane thread={thread} turnActions={actions} />;
}

const THREAD_ROW: MyReplyThreadRow = {
  anchor: ANCHORED.anchor ?? undefined,
  issue: { key: ISSUE, title: "Mirror catch-up" },
  kind: "comment",
  priority_from: null,
  read_through: ROOT.created_at,
  ref: `/issues/${ISSUE}/comments/${ROOT.id}`,
  reply: {
    author: ROOT.author,
    created_at: ROOT.created_at,
    first_line: "Mirror 1",
    id: ROOT.id,
    kind: "root",
  },
  resolved_priority: null,
  subject: "Mirror 1",
  thread_id: ROOT.id,
  unread: false,
  unread_count: 0,
  version: 1,
};

function threadOf(root: Comment): CommentRead {
  return { ...READ, comment: root, replies: [] };
}

function paneOf(client: DispatchQueryClient, thread: MyReplyThreadRow): ReactNode {
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <main>
          <PaneWithActions thread={thread} />
        </main>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function drawPane(client: DispatchQueryClient) {
  return render(paneOf(client, THREAD_ROW));
}

const RESOLVED: Comment = { ...ROOT, resolved: true };
const ACCEPTED = {
  ...ANCHORED,
  resolved: true,
  suggestion: { accepted: true, replace_with: "Mirror 2" },
} as Comment;
const REJECTED = {
  ...ANCHORED,
  resolved: true,
  suggestion: { accepted: false, replace_with: "Mirror 2" },
} as Comment;

const LANDINGS = [
  { after: RESOLVED, before: ROOT, name: "Resolve", place: "Reopen", write: "resolveComment" },
  { after: ROOT, before: RESOLVED, name: "Reopen", place: "Resolve", write: "reopenComment" },
  {
    after: ACCEPTED,
    before: ANCHORED,
    name: "Accept suggestion",
    place: "Pin",
    write: "acceptComment",
  },
  {
    after: REJECTED,
    before: ANCHORED,
    name: "Reject suggestion",
    place: "Pin",
    write: "rejectComment",
  },
] as const;

for (const { after, before, name, place, write } of LANDINGS) {
  for (const first of ["the write's answer", "its live event"] as const) {
    test(`${name}, pressed from the keyboard in an open thread, keeps the focus while it says "Saving…" and hands it to ${place} when ${first} comes first`, async () => {
      const user = userEvent.setup();
      const client = seeded(before, { closed_at: null });
      client.setQueryData(commentQuery(ROOT.id).queryKey, threadOf(before));
      const answer = Promise.withResolvers<never>();
      const read = Promise.withResolvers<CommentRead>();
      const send = spyOn(api, write).mockReturnValue(answer.promise);
      const readAgain = spyOn(api, "getComment").mockReturnValue(read.promise);
      drawPane(client);
      const pressed = await screen.findByRole("button", { name });
      await pressHeld(user, pressed, { name, sent: () => send.mock.calls.length });
      const turn = pressed.closest<HTMLElement>("[data-inbox-thread-turn]");
      if (turn === null) throw new Error("the action stands in no turn");
      expect(within(turn).getByRole("status")).toHaveTextContent("Saving…");

      const changed = threadOf(after);
      const land = () =>
        act(async () => {
          answer.resolve(after as never);
          await answer.promise;
        });
      if (first === "the write's answer") {
        await land();
        await waitFor(() => expect(readAgain).toHaveBeenCalled());
        expect(pressed).toHaveFocus();
        await act(async () => read.resolve(changed));
      } else {
        act(() => client.setQueryData(commentQuery(ROOT.id).queryKey, changed));
        await waitFor(() => expect(screen.getByRole("button", { name: place })).toHaveFocus());
        read.resolve(changed);
        await land();
      }
      await waitFor(() => expect(within(turn).queryByRole("status")).toBeNull());
      expect(screen.queryByRole("button", { name })).toBeNull();
      expect(screen.getByRole("button", { name: place })).toHaveFocus();
    });
  }
}

for (const lands of [true, false]) {
  test(`Retry of a failed Resolve, pressed from the keyboard, hands the focus to Resolve while it saves${lands ? ", and that to Reopen once it lands" : ", which keeps it once Dispatch refuses again"}`, async () => {
    const user = userEvent.setup();
    const client = seeded(ROOT, { closed_at: null });
    client.setQueryData(commentQuery(ROOT.id).queryKey, threadOf(ROOT));
    const answer = Promise.withResolvers<Comment>();
    const refusal = new ApiError(409, { error: "The comment changed." });
    const resolve = spyOn(api, "resolveComment")
      .mockRejectedValueOnce(refusal)
      .mockReturnValue(answer.promise);
    spyOn(api, "getComment").mockResolvedValue(threadOf(RESOLVED));
    drawPane(client);
    await user.click(await screen.findByRole("button", { name: "Resolve" }));
    const retry = await screen.findByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(resolve).toHaveBeenCalledTimes(2));
    expect(retry.isConnected).toBe(false);
    const held = screen.getByRole("button", { name: "Resolve" });
    expect(held).toHaveFocus();
    expect(held).toHaveAttribute("aria-disabled", "true");
    expect(screen.getByText("Saving…")).toHaveAttribute("role", "status");
    await act(async () => {
      if (lands) answer.resolve(RESOLVED);
      else answer.reject(refusal);
      await answer.promise.catch(() => {});
    });
    if (lands) {
      expect(await screen.findByRole("button", { name: "Reopen" })).toHaveFocus();
    } else {
      expect(await screen.findByRole("alert")).toHaveTextContent("The comment changed.");
      expect(held).toHaveFocus();
    }
  });
}

test("a Resolve that waits behind another thread's for longer than a press lasts hands the focus to Reopen when it lands", async () => {
  const other: Comment = { ...ROOT, id: "comment-2" };
  const client = seeded(ROOT, { closed_at: null });
  client.setQueryData(commentQuery(ROOT.id).queryKey, threadOf(ROOT));
  client.setQueryData(commentQuery(other.id).queryKey, threadOf(other));
  const first = Promise.withResolvers<Comment>();
  const second = Promise.withResolvers<Comment>();
  const resolve = spyOn(api, "resolveComment")
    .mockReturnValueOnce(first.promise)
    .mockReturnValue(second.promise);
  spyOn(api, "getComment").mockImplementation(async (id) =>
    threadOf(id === other.id ? { ...other, resolved: true } : RESOLVED)
  );
  const view = drawPane(client);
  await onFakeClock(async () => {
    const user = userOnFakeClock();
    await tick(100);
    await user.click(screen.getByRole("button", { name: "Resolve" }));
    view.rerender(paneOf(client, { ...THREAD_ROW, thread_id: other.id }));
    await tick(100);
    const pressed = screen.getByRole("button", { name: "Resolve" });
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    await tick(SEND_DEADLINE_MS + 1_000);
    expect(resolve.mock.calls.map(([id]) => id)).toEqual([ROOT.id]);
    expect(pressed).toHaveFocus();
    expect(pressed).toHaveAttribute("aria-disabled", "true");

    first.resolve(RESOLVED);
    await tick(100);
    expect(resolve.mock.calls.map(([id]) => id)).toEqual([ROOT.id, other.id]);
    expect(pressed).toHaveFocus();
    second.resolve({ ...other, resolved: true });
    await tick(100);
    expect(screen.getByRole("button", { name: "Reopen" })).toHaveFocus();
  });
});

test("a suggestion whose text the pane cannot place in its document shows its replacement in the root turn beside Accept", async () => {
  const client = seeded(ANCHORED, { closed_at: null });
  drawPane(client);
  const accept = await screen.findByRole("button", { name: "Accept suggestion" });
  const root = accept.closest<HTMLElement>("[data-inbox-thread-turn]");
  if (root === null) throw new Error("Accept stands in no turn");
  expect(root.getAttribute("data-inbox-thread-turn")).toBe(ROOT.id);
  expect(document.querySelector("[data-inbox-pane-fallback]")).not.toBeNull();
  const diff = within(root);
  expect(root.querySelector("del")?.textContent).toBe("Mirror 1");
  expect(root.querySelector("ins")?.textContent).toBe("Mirror 2");
  expect(diff.getByRole("button", { name: "Reject suggestion" })).toBeTruthy();
});
