import { afterEach, beforeAll, expect, jest, spyOn } from "bun:test";
import type {
  Comment,
  CommentRead,
  IssueDetails,
  MyReplyRow,
  MyReplyThreadRow,
} from "@legion/contracts";
import { onlineManager, QueryClientProvider, useQuery } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: a paste of a file, which user-event's paste cannot carry
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { onFakeClock } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { dwellOn, installIntersectionObserver } from "../../__tests__/intersection-observer";
import {
  CHANGES,
  closeOpenDocument,
  openWithoutAccept,
  openWithSentences,
  WITHOUT_ACCEPT,
} from "../../__tests__/open-sentence";
import { answerThreadReads } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { test } from "../../__tests__/unmounting-test";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { issueQuery, myRepliesOwnerQuery, userStateQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { ThreadTurn } from "../inbox/ThreadBody";
import { ThreadPane } from "../inbox/ThreadPane";
import { resetPinState } from "../issue/pin-write";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import commentBody from "../issue-page/threads/fixtures/comment-head.json";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { commentQuery } from "../refs/reference-target";
import { ConversationPin, NewThreadPane, useThreadActions } from "./ThreadActions";

const ISSUE = "CORE-1";
const READ = commentBody as unknown as CommentRead;
const ROOT = READ.comment;
const THREAD = { kind: "comment", thread_id: ROOT.id } as MyReplyRow;
const RETRY_READ = "Retry loading this thread";
const RETRY_RESOLVE = "Retry resolving the thread";
const RETRY_ACCEPT = "Retry accepting the suggestion";
const NOT_REFRESHED = "Could not refresh this thread. Showing what was last loaded.";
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
  closeOpenDocument();
  resetPinState();
  jest.restoreAllMocks();
});

function turnOf(comment: Comment, kind: ThreadTurn["kind"] = "comment"): ThreadTurn {
  return {
    author: comment.author,
    body: comment.body,
    created_at: comment.created_at,
    deleted: null,
    edited: null,
    id: comment.id,
    issue: ISSUE,
    kind,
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

function DrawnTurn({
  actions,
  turn,
}: {
  readonly actions: ReturnType<typeof useThreadActions>;
  readonly turn: ThreadTurn;
}): ReactNode {
  const comment = useQuery({ ...commentQuery(turn.id), enabled: false }).data?.comment;
  return (
    <>
      {actions?.acts(turn)}
      {comment === undefined ? null : actions?.suggestion(comment)}
    </>
  );
}

function Actions({
  thread,
  turn,
}: {
  readonly thread: MyReplyRow;
  readonly turn: ThreadTurn;
}): ReactNode {
  const actions = useThreadActions(ISSUE, thread);
  return (
    <div data-testid="actions">
      {actions === undefined ? "none" : <DrawnTurn actions={actions} turn={turn} />}
    </div>
  );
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
  const accept = spyOn(api, "acceptComment").mockResolvedValue({
    ...ANCHORED,
    before_version: null,
    lost: false,
    sentence: null,
  });
  const reject = spyOn(api, "rejectComment").mockResolvedValue(ANCHORED);
  openWithSentences(ANCHORED);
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
    openWithSentences(ANCHORED);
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
      <DrawnTurn actions={actions} key={visit} turn={turn} />
    </section>
  );
}

async function discardAfterRevisit(
  client: DispatchQueryClient,
  root: Comment,
  name: string,
  settle?: () => Promise<void>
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
  if (settle !== undefined) await act(settle);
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

test("Discard of a refused act whose thread could not be read again focuses the pane's scroller", async () => {
  spyOn(api, "acceptComment").mockRejectedValueOnce(
    new ApiError(409, { error: "The comment changed." })
  );
  const client = seeded(ANCHORED);
  openWithSentences(ANCHORED);
  await discardAfterRevisit(client, ANCHORED, "Accept suggestion", async () => {
    await expect(
      client.fetchQuery({
        ...commentQuery(ANCHORED.id),
        queryFn: () => Promise.reject(new ApiError(503, { error: "down" })),
        staleTime: 0,
      })
    ).rejects.toThrow();
  });
  expect(screen.queryByRole("button", { name: "Accept suggestion" })).toBeNull();
  expect(screen.getByTestId("inbox-pane-scroller")).toHaveFocus();
});

function SwitchedActions({ root }: { readonly root: Comment }): ReactNode {
  const actions = useThreadActions(ISSUE, { kind: "comment", thread_id: root.id } as MyReplyRow);
  return (
    <section data-testid="inbox-pane-scroller" tabIndex={-1}>
      <DrawnTurn actions={actions} key={root.id} turn={turnOf(root)} />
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
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <SwitchedActions root={root} />
      </QueryClientProvider>
    </MemoryRouter>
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
  await user.click(screen.getByRole("button", { name: RETRY_RESOLVE }));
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

  drawActions(seeded(ROOT), turnOf({ ...ROOT, id: "m-1" }, "message"), {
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

function PaneWithActions({ thread }: { readonly thread: MyReplyThreadRow }): ReactNode {
  const actions = useThreadActions(ISSUE, thread);
  return <ThreadPane thread={thread} turnActions={actions} withinIssue={ISSUE} />;
}

const PANE_THREAD: MyReplyThreadRow = {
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

function paneOf(client: DispatchQueryClient, thread: MyReplyThreadRow = PANE_THREAD): ReactNode {
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <main tabIndex={-1}>
          <PaneWithActions thread={thread} />
        </main>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function drawPane(client: DispatchQueryClient, thread?: MyReplyThreadRow) {
  return render(paneOf(client, thread));
}

const readAgain = (client: DispatchQueryClient, id = ROOT.id) =>
  act(async () => client.invalidateQueries({ queryKey: commentQuery(id).queryKey }));

const actionsOffered = () =>
  [...document.querySelectorAll("[data-inbox-turn-actions] button:not([data-accept-place] *)")].map(
    (button) => button.getAttribute("aria-label") ?? button.textContent
  );

const DECIDED_WORDS = "This suggestion was already decided.";
const REJECTED: Comment = {
  ...ANCHORED,
  resolved: true,
  suggestion: { accepted: false, replace_with: "Mirror 2" },
};

test("an Accept refused in the Threads tab because the suggestion was already decided says so, offers nothing to decide, and reads the comment again", async () => {
  const user = userEvent.setup();
  const client = seeded(ANCHORED, { closed_at: null });
  const reread = Promise.withResolvers<CommentRead>();
  const read = spyOn(api, "getComment").mockReturnValue(reread.promise);
  const accept = spyOn(api, "acceptComment").mockRejectedValue(
    new ApiError(409, { code: "ALREADY_ACTIONED", error: "suggestion has already been actioned" })
  );
  openWithSentences(ANCHORED);
  drawPane(client);
  await user.click(await screen.findByRole("button", { name: "Accept suggestion" }));
  expect(await screen.findByRole("alert")).toHaveTextContent(DECIDED_WORDS);
  for (const name of ["Accept suggestion", "Reject suggestion", "Resolve", /^Retry/]) {
    expect(screen.queryByRole("button", { name }), String(name)).toBeNull();
  }
  expect(read).toHaveBeenCalledTimes(1);
  await act(async () => reread.resolve({ ...READ, comment: REJECTED }));
  expect(screen.queryByRole("button", { name: "Resolve" })).toBeNull();
  expect(accept).toHaveBeenCalledTimes(1);
});

test.each([
  ["Accept suggestion", ANCHORED, "acceptComment", "under the suggestion"],
  ["Reject suggestion", ANCHORED, "rejectComment", "under the suggestion"],
  ["Resolve", ROOT, "resolveComment", "in the head"],
] as const)(
  "the note of a refused %s stands where it covers no suggestion",
  async (name, root, write, where) => {
    const user = userEvent.setup();
    spyOn(api, "getComment").mockResolvedValue({ ...READ, comment: root });
    spyOn(api, write).mockRejectedValue(new ApiError(409, { error: "The comment changed." }));
    openWithSentences(ANCHORED);
    drawPane(seeded(root, { closed_at: null }));
    await user.click(await screen.findByRole("button", { name }));
    const note = (await screen.findByRole("alert")).closest("[data-inbox-turn-refusal]");
    const inHead = note?.closest("[data-inbox-turn-actions]") != null;
    const underSuggestion = note?.previousElementSibling?.querySelector("del, ins") != null;
    expect({ inHead, underSuggestion }).toEqual({
      inHead: where === "in the head",
      underSuggestion: where === "under the suggestion",
    });
  }
);

test("a read that shows what a stopped Accept left open takes its line away, and a focus on its Retry goes to the turn", async () => {
  const client = seeded(ANCHORED, { closed_at: null });
  const reread = Promise.withResolvers<CommentRead>();
  const read = spyOn(api, "getComment").mockReturnValue(reread.promise);
  spyOn(api, "acceptComment").mockRejectedValue(
    new NetworkError(`/api/v1/comments/${ROOT.id}/accept`, new TypeError("Failed to fetch"))
  );
  openWithSentences(ANCHORED);
  drawPane(client);
  const accept = await screen.findByRole("button", { name: "Accept suggestion" });
  const turn = accept.closest<HTMLElement>("[data-inbox-thread-turn]");
  await onFakeClock(async () => {
    await userOnFakeClock().click(accept);
    await stopTheLateWrite(client);
  });
  expect(screen.getByRole("alert")).toHaveTextContent("may have been saved");
  const retry = screen.getByRole("button", { name: RETRY_ACCEPT });
  act(() => retry.focus());
  expect(read).toHaveBeenCalledTimes(1);
  await act(async () => reread.resolve({ ...READ, comment: REJECTED }));
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
  expect(turn).toHaveFocus();
});

test("while the thread's read fails, a stopped Accept keeps its words and offers no Retry, a good read brings Accept and its Retry back, and a focus on that Retry goes to the turn when a read fails again", async () => {
  const client = seeded(ANCHORED, { closed_at: null });
  const read = spyOn(api, "getComment").mockRejectedValue(new ApiError(503, { error: "down" }));
  spyOn(api, "acceptComment").mockRejectedValue(
    new NetworkError(`/api/v1/comments/${ROOT.id}/accept`, new TypeError("Failed to fetch"))
  );
  openWithSentences(ANCHORED);
  drawPane(client);
  const accept = await screen.findByRole("button", { name: "Accept suggestion" });
  await onFakeClock(async () => {
    await userOnFakeClock().click(accept);
    await stopTheLateWrite(client);
  });
  const offered = () =>
    ["Accept suggestion", RETRY_ACCEPT, RETRY_READ].map(
      (name) => screen.queryByRole("button", { name }) !== null
    );
  const words = () => document.querySelector("[data-inbox-turn-refusal] [role=alert]")?.textContent;
  await waitFor(() => expect(offered()).toEqual([false, false, true]));
  expect(words()).toContain("may have been saved");
  expect(words()).not.toContain("Retry");

  read.mockResolvedValue({ ...READ, comment: ANCHORED });
  await readAgain(client);
  await waitFor(() => expect(offered()).toEqual([true, true, false]));
  expect(words()).toContain("may have been saved");

  const retry = screen.getByRole("button", { name: RETRY_ACCEPT });
  const turn = retry.closest("[data-inbox-thread-turn]");
  act(() => retry.focus());
  read.mockRejectedValue(new ApiError(503, { error: "down" }));
  await readAgain(client);
  await waitFor(() => expect(offered()).toEqual([false, false, true]));
  expect(turn).toHaveFocus();
});

const paneFocus = () => {
  const focused = document.activeElement;
  return {
    control: focused?.matches("[data-inbox-thread-turn]")
      ? "its turn"
      : (focused?.getAttribute("aria-label") ?? focused?.textContent ?? ""),
    inPane: focused?.closest("[data-inbox-thread]") !== null,
  };
};

const pinWrites = () =>
  spyOn(api, "putIssueState").mockImplementation(async (_key, state) => ({
    dismissed: state.dismissed ?? null,
    last_read_seq: 0,
    pinned: false,
    seq: state.seq ?? 0,
  }));

test("Enter on an Accept that is refused leaves the focus in the thread, and a second Enter decides nothing", async () => {
  const user = userEvent.setup();
  const client = seeded(ANCHORED, { closed_at: null });
  spyOn(api, "getComment").mockResolvedValue({ ...READ, comment: REJECTED });
  const accept = spyOn(api, "acceptComment").mockRejectedValue(
    new ApiError(409, { code: "ALREADY_ACTIONED", error: "suggestion has already been actioned" })
  );
  const pin = pinWrites();
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    openWithSentences(ANCHORED);
    drawPane(client);
    const pressed = await screen.findByRole("button", { name: "Accept suggestion" });
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    expect(await screen.findByRole("alert")).toHaveTextContent(DECIDED_WORDS);
    await act(afterFrameAndTasks);
    expect(pressed.isConnected).toBe(false);
    expect(paneFocus()).toEqual({ control: "its turn", inPane: true });
    await user.keyboard("{Enter}");
    await act(afterFrameAndTasks);
    expect(accept).toHaveBeenCalledTimes(1);
    expect(pin).not.toHaveBeenCalled();
  } finally {
    stopFocusFixup();
  }
});

test("Enter on the Retry of a failed Resolve leaves the focus in the thread when it lands, and a second Enter sends nothing", async () => {
  const user = userEvent.setup();
  const client = seeded(ROOT, { closed_at: null });
  const resolved = { ...ROOT, resolved: true };
  const read = spyOn(api, "getComment").mockResolvedValue(READ);
  const resolve = spyOn(api, "resolveComment").mockRejectedValueOnce(
    new ApiError(409, { error: "The comment changed." })
  );
  resolve.mockImplementation(async () => {
    read.mockResolvedValue({ ...READ, comment: resolved });
    return resolved;
  });
  const reopen = spyOn(api, "reopenComment").mockResolvedValue(ROOT);
  const pin = pinWrites();
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    drawPane(client);
    await user.click(await screen.findByRole("button", { name: "Resolve" }));
    const retry = await screen.findByRole("button", { name: RETRY_RESOLVE });
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await screen.findByRole("button", { name: "Reopen" });
    await act(afterFrameAndTasks);
    expect(retry.isConnected).toBe(false);
    expect(paneFocus()).toEqual({ control: "its turn", inPane: true });
    await user.keyboard("{Enter}");
    await act(afterFrameAndTasks);
    expect(resolve).toHaveBeenCalledTimes(2);
    expect(reopen).not.toHaveBeenCalled();
    expect(pin).not.toHaveBeenCalled();
  } finally {
    stopFocusFixup();
  }
});

test.each([
  {
    after: "Reopen",
    kept: { ...ROOT, resolved: true },
    name: "Resolve",
    root: ROOT,
    write: "resolveComment",
  },
  {
    after: "Resolve",
    kept: ROOT,
    name: "Reopen",
    root: { ...ROOT, resolved: true },
    write: "reopenComment",
  },
] as const)("Enter on $name puts the focus on $after once it lands", async (row) => {
  const user = userEvent.setup();
  const client = seeded(row.root, { closed_at: null });
  spyOn(api, "getComment").mockResolvedValue({ ...READ, comment: row.kept });
  const write = spyOn(api, row.write).mockResolvedValue(row.kept);
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    drawPane(client);
    const pressed = await screen.findByRole("button", { name: row.name });
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(pressed.isConnected).toBe(false));
    await act(afterFrameAndTasks);
    expect(paneFocus()).toEqual({ control: row.after, inPane: true });
    expect(write).toHaveBeenCalledTimes(1);
  } finally {
    stopFocusFixup();
  }
});

test("Enter on Reject suggestion puts the focus on its turn once it lands, and a second Enter sends nothing", async () => {
  const user = userEvent.setup();
  const client = seeded(ANCHORED, { closed_at: null });
  spyOn(api, "getComment").mockResolvedValue({ ...READ, comment: REJECTED });
  const reject = spyOn(api, "rejectComment").mockResolvedValue(REJECTED);
  const pin = pinWrites();
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    drawPane(client);
    const pressed = await screen.findByRole("button", { name: "Reject suggestion" });
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(pressed.isConnected).toBe(false));
    await act(afterFrameAndTasks);
    expect(paneFocus()).toEqual({ control: "its turn", inPane: true });
    await user.keyboard("{Enter}");
    await act(afterFrameAndTasks);
    expect(reject).toHaveBeenCalledTimes(1);
    expect(pin).not.toHaveBeenCalled();
  } finally {
    stopFocusFixup();
  }
});

test("a refused Accept whose next read fails keeps the thread, its warning, and the reply being written with its selection and the focus", async () => {
  const user = userEvent.setup();
  const client = seeded(ANCHORED, { closed_at: null });
  const failing = Promise.withResolvers<CommentRead>();
  const read = spyOn(api, "getComment").mockReturnValue(failing.promise);
  spyOn(api, "acceptComment").mockRejectedValue(
    new ApiError(409, { code: "ALREADY_ACTIONED", error: "suggestion has already been actioned" })
  );
  openWithSentences(ANCHORED);
  drawPane(client);
  await user.click(await screen.findByRole("button", { name: "Accept suggestion" }));
  await waitFor(() => expect(read).toHaveBeenCalledTimes(1));
  const reply = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
  await user.type(reply, "Keep this draft");
  act(() => reply.setSelectionRange(5, 9));
  await act(async () => failing.reject(new ApiError(503, { error: "down" })));
  await act(afterFrameAndTasks);
  expect(screen.queryByText("Could not load this thread.")).toBeNull();
  expect(screen.getByText(DECIDED_WORDS)).toBeVisible();
  expect(screen.queryByRole("button", { name: "Resolve" })).toBeNull();
  expect(screen.getByText(NOT_REFRESHED)).toBeVisible();
  expect(reply).toBeVisible();
  expect(reply).toHaveValue("Keep this draft");
  expect([reply.selectionStart, reply.selectionEnd]).toEqual([5, 9]);
  expect(reply).toHaveFocus();
  read.mockResolvedValue({ ...READ, comment: REJECTED });
  await user.click(screen.getByRole("button", { name: RETRY_READ }));
  await waitFor(() => expect(screen.queryByText(NOT_REFRESHED)).toBeNull());
  expect(read).toHaveBeenCalledTimes(2);
  expect(reply.isConnected).toBe(true);
  expect(reply).toHaveValue("Keep this draft");
});

test("Enter on a Resolve that is saved offers no action but Pin while the read after it fails, and Reopen once a read brings the thread", async () => {
  const user = userEvent.setup();
  const client = seeded(ROOT, { closed_at: null });
  const read = spyOn(api, "getComment").mockRejectedValue(new ApiError(503, { error: "down" }));
  const resolve = spyOn(api, "resolveComment").mockResolvedValue({ ...ROOT, resolved: true });
  const pin = pinWrites();
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    drawPane(client);
    const pressed = await screen.findByRole("button", { name: "Resolve" });
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    await screen.findByText(NOT_REFRESHED);
    await act(afterFrameAndTasks);
    expect(actionsOffered()).toEqual(["Pin"]);
    expect(paneFocus().inPane).toBe(true);
    await user.keyboard("{Enter}");
    await act(afterFrameAndTasks);
    expect(resolve).toHaveBeenCalledTimes(1);
    expect(actionsOffered()).toEqual(["Pin"]);
    expect(pin).not.toHaveBeenCalled();

    read.mockResolvedValue({ ...READ, comment: { ...ROOT, resolved: true } });
    await readAgain(client);
    await waitFor(() => expect(actionsOffered()).toEqual(["Pin", "Reopen"]));
  } finally {
    stopFocusFixup();
  }
});

test.each<{ after: string[]; answer: CommentRead | undefined; change: string }>([
  { after: ["Pin"], answer: undefined, change: "a read of it fails" },
  {
    after: ["Pin", "Reopen"],
    answer: { ...READ, comment: { ...ROOT, resolved: true } },
    change: "another person resolves the thread",
  },
])(
  "a focus on a Resolve that nobody pressed goes to the turn when $change",
  async ({ after, answer }) => {
    const client = seeded(ROOT, { closed_at: null });
    const read = spyOn(api, "getComment");
    if (answer === undefined) read.mockRejectedValue(new ApiError(503, { error: "down" }));
    else read.mockResolvedValue(answer);
    const stopFocusFixup = emulateChromiumFocusFixup();
    try {
      drawPane(client);
      const resolve = await screen.findByRole("button", { name: "Resolve" });
      const turn = resolve.closest<HTMLElement>("[data-inbox-thread-turn]");
      act(() => resolve.focus());
      await readAgain(client);
      await waitFor(() => expect(actionsOffered()).toEqual(after));
      await act(afterFrameAndTasks);
      expect(turn).toHaveFocus();
    } finally {
      stopFocusFixup();
    }
  }
);

test("a suggestion that was already decided and could not be read again offers nothing to decide after an action on another thread", async () => {
  const user = userEvent.setup();
  const client = seeded(ANCHORED, { closed_at: null });
  const other = { ...ROOT, id: "other-root" };
  client.setQueryData(commentQuery(other.id).queryKey, { ...READ, comment: other });
  spyOn(api, "getComment").mockImplementation(async (id) => {
    if (id === ANCHORED.id) throw new ApiError(503, { error: "down" });
    return { ...READ, comment: { ...other, resolved: true } };
  });
  const accept = spyOn(api, "acceptComment").mockRejectedValue(
    new ApiError(409, { code: "ALREADY_ACTIONED", error: "suggestion has already been actioned" })
  );
  spyOn(api, "resolveComment").mockResolvedValue({ ...other, resolved: true });
  openWithSentences(ANCHORED);
  const { rerender } = drawPane(client);
  await user.click(await screen.findByRole("button", { name: "Accept suggestion" }));
  await screen.findByText(NOT_REFRESHED);

  rerender(paneOf(client, { ...PANE_THREAD, anchor: undefined, thread_id: other.id }));
  await user.click(await screen.findByRole("button", { name: "Resolve" }));
  await screen.findByRole("button", { name: "Reopen" });

  rerender(paneOf(client));
  await screen.findByText(NOT_REFRESHED);
  expect(actionsOffered()).toEqual(["Pin"]);
  expect(accept).toHaveBeenCalledTimes(1);
});

test.each([
  { answer: "the thread is gone", status: 404 },
  { answer: "the thread is not theirs any more", status: 403 },
])(
  "a read that answers that $answer leaves the words of the thread's row and no Retry, takes its actions and its reply box away, and keeps the reply being written",
  async ({ status }) => {
    const user = userEvent.setup();
    const client = seeded(ROOT, { closed_at: null });
    const read = spyOn(api, "getComment").mockRejectedValue(new ApiError(status, { error: "no" }));
    drawPane(client);
    await user.type(await screen.findByRole("textbox", { name: "Reply" }), "Keep this draft");
    await readAgain(client);
    expect(await screen.findByText("Could not load this thread.")).toBeVisible();
    expect(screen.queryByText(ROOT.body)).toBeNull();
    expect(screen.queryByRole("textbox", { name: "Reply" })).toBeNull();
    for (const name of ["Resolve", "Pin", RETRY_READ, "Retry"]) {
      expect(screen.queryByRole("button", { name }), name).toBeNull();
    }
    const turn = document.querySelector<HTMLElement>("[data-inbox-thread-turn]");
    if (turn === null) throw new Error("the thread has no turn");
    expect(within(turn).getByText(PANE_THREAD.subject, { ignore: ".sr-only" })).toBeVisible();

    read.mockRejectedValue(new ApiError(503, { error: "down" }));
    await readAgain(client);
    expect(await screen.findByRole("button", { name: "Retry" })).toBeVisible();
    expect(read).toHaveBeenCalledTimes(2);
    expect(screen.getByText("Could not load this thread.")).toBeVisible();
    expect(screen.queryByText(ROOT.body)).toBeNull();

    read.mockResolvedValue(READ);
    await readAgain(client);
    expect(await screen.findByRole("textbox", { name: "Reply" })).toHaveValue("Keep this draft");
  }
);

const NOT_LOADED = [
  { refused: true, why: "was refused before the server failed" },
  { refused: false, why: "was never read" },
];

async function drawNotLoaded(refused: boolean) {
  const client = seeded(ROOT, { closed_at: null });
  if (!refused) client.removeQueries({ queryKey: commentQuery(ROOT.id).queryKey });
  const down = new ApiError(503, { error: "down" });
  const read = spyOn(api, "getComment").mockRejectedValue(
    refused ? new ApiError(403, { error: "no" }) : down
  );
  drawPane(client);
  if (refused) {
    await readAgain(client);
    await screen.findByText("Could not load this thread.");
    read.mockRejectedValue(down);
    await readAgain(client);
  }
  const retry = await screen.findByRole("button", { name: "Retry" });
  expect(screen.getByText("Could not load this thread.")).toBeVisible();
  act(() => retry.focus());
  read.mockClear();
  read.mockResolvedValue(READ);
  return { client, read, retry };
}

test.each(NOT_LOADED)(
  "when a read brings a thread that $why, a focus on its Retry that nobody pressed goes to the turn",
  async ({ refused }) => {
    const stopFocusFixup = emulateChromiumFocusFixup();
    try {
      const { client, retry } = await drawNotLoaded(refused);
      const turn = document.querySelector<HTMLElement>("[data-inbox-thread-turn]");
      await readAgain(client);
      expect(await screen.findByRole("textbox", { name: "Reply" })).toBeVisible();
      await act(afterFrameAndTasks);
      expect(retry.isConnected).toBe(false);
      expect(turn).toHaveFocus();
    } finally {
      stopFocusFixup();
    }
  }
);

test.each(
  NOT_LOADED.flatMap((row) => [
    { ...row, connection: "with a connection", online: true },
    { ...row, connection: "before the connection is back", online: false },
  ])
)(
  "Enter $connection on the Retry of a thread that $why puts the focus on its turn once the thread is there",
  async ({ online, refused }) => {
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    try {
      const { read, retry } = await drawNotLoaded(refused);
      act(() => onlineManager.setOnline(online));
      await user.keyboard("{Enter}");
      if (!online) {
        await act(afterFrameAndTasks);
        await act(afterFrameAndTasks);
        expect(read).not.toHaveBeenCalled();
        expect(retry).toHaveFocus();
        await act(async () => onlineManager.setOnline(true));
      }
      expect(await screen.findByRole("textbox", { name: "Reply" })).toBeVisible();
      await act(afterFrameAndTasks);
      expect(retry.isConnected).toBe(false);
      expect(paneFocus()).toEqual({ control: "its turn", inPane: true });
    } finally {
      onlineManager.setOnline(true);
      stopFocusFixup();
    }
  }
);

test("a reply that came while the thread could not be read again is marked read only once a read has brought it to the page", async () => {
  const reply: Comment = {
    ...ROOT,
    author: { id: "threads-planner", kind: "session" },
    body: "Mirror 2 is still behind.",
    created_at: "2026-11-26T12:00:00Z",
    id: "late-reply",
    reply_to: ROOT.id,
  };
  const unread: MyReplyThreadRow = {
    ...PANE_THREAD,
    anchor: undefined,
    reply: { ...PANE_THREAD.reply, created_at: reply.created_at, id: reply.id, kind: "reply" },
    unread: true,
    unread_count: 1,
  };
  const client = seeded(ROOT, { closed_at: null });
  client.setQueryData(commentQuery(ROOT.id).queryKey, { comment: ROOT, replies: [] });
  client.setQueryData(myRepliesOwnerQuery({ issue: ISSUE }).queryKey, {
    as_of: reply.created_at,
    limit: 200,
    offset: 0,
    rows: [unread],
    total: 1,
  });
  const read = spyOn(api, "getComment").mockRejectedValue(new ApiError(503, { error: "down" }));
  const mark = answerThreadReads().mockResolvedValue(undefined);
  const sight = installIntersectionObserver();
  const lastTurn = () => {
    const turn = [...document.querySelectorAll("[data-inbox-thread-turn]")].at(-1);
    if (!(turn?.parentElement instanceof HTMLElement)) throw new Error("the thread has no turn");
    return turn.parentElement;
  };
  try {
    drawPane(client, unread);
    await screen.findByRole("button", { name: "Resolve" });
    await readAgain(client);
    await screen.findByText(NOT_REFRESHED);
    await onFakeClock(() => dwellOn(sight, lastTurn()));
    expect(screen.queryByText(reply.body)).toBeNull();
    expect(mark).not.toHaveBeenCalled();

    read.mockResolvedValue({ comment: ROOT, replies: [reply] });
    await readAgain(client);
    await screen.findByText(reply.body);
    const line = document.querySelector<HTMLElement>('[data-foot-line][aria-expanded="false"]');
    if (line === null) throw new Error("the foot draws no folded line");
    await act(async () => line.click());
    await waitFor(() =>
      expect(document.querySelector(`[data-inbox-thread-turn="${reply.id}"]`)).not.toBeNull()
    );
    await onFakeClock(() => dwellOn(sight, lastTurn()));
    await waitFor(() => expect(mark).toHaveBeenCalledTimes(1));
    expect(mark.mock.calls[0]?.slice(0, 2)).toEqual([ROOT.id, { read_through: reply.created_at }]);
  } finally {
    sight.restore();
  }
});

test("an edit that arrives after a failed read leaves the warning and offers no action until the thread is read again", async () => {
  const user = userEvent.setup();
  const client = seeded(ROOT, { closed_at: null });
  const read = spyOn(api, "getComment").mockRejectedValue(new ApiError(503, { error: "down" }));
  drawPane(client);
  await screen.findByRole("button", { name: "Resolve" });
  await readAgain(client);
  await screen.findByText(NOT_REFRESHED);
  act(() => {
    client.setQueryData(commentQuery(ROOT.id).queryKey, (kept: CommentRead | undefined) =>
      structuredClone(kept)
    );
  });
  await act(afterFrameAndTasks);
  expect(screen.getAllByText(NOT_REFRESHED)).toHaveLength(1);
  expect(screen.queryByRole("button", { name: "Resolve" })).toBeNull();

  read.mockResolvedValue(READ);
  await user.click(screen.getByRole("button", { name: RETRY_READ }));
  expect(await screen.findByRole("button", { name: "Resolve" })).toBeVisible();
  expect(screen.queryByText(NOT_REFRESHED)).toBeNull();
});

test.each([
  { by: "a read of its own", to: "the first turn" },
  { by: "Enter", to: "its Pin" },
] as const)(
  "a focus on the Retry of a failed read goes to $to when $by brings the thread again",
  async ({ by, to }) => {
    const user = userEvent.setup();
    const client = seeded(ROOT, { closed_at: null });
    const read = spyOn(api, "getComment").mockRejectedValue(new ApiError(503, { error: "down" }));
    const stopFocusFixup = emulateChromiumFocusFixup();
    try {
      drawPane(client);
      await screen.findByRole("button", { name: "Resolve" });
      await readAgain(client);
      const retry = await screen.findByRole("button", { name: RETRY_READ });
      act(() => retry.focus());
      read.mockResolvedValue(READ);
      await (by === "Enter" ? user.keyboard("{Enter}") : readAgain(client));
      await waitFor(() => expect(retry.isConnected).toBe(false));
      await act(afterFrameAndTasks);
      expect(read).toHaveBeenCalledTimes(2);
      const turn = document.querySelector<HTMLElement>("[data-inbox-thread-turn]");
      if (turn === null) throw new Error("the thread has no turn");
      const pin = within(turn).getByRole("button", { name: "Pin" });
      expect(to === "the first turn" ? turn : pin).toHaveFocus();
    } finally {
      stopFocusFixup();
    }
  }
);

test("beside a refused Resolve and a failed read, each Retry is named for what it repeats and repeats only that", async () => {
  const user = userEvent.setup();
  const client = seeded(ROOT, { closed_at: null });
  const read = spyOn(api, "getComment").mockRejectedValue(new ApiError(503, { error: "down" }));
  const resolve = spyOn(api, "resolveComment").mockRejectedValue(
    new ApiError(409, { error: "The comment changed." })
  );
  const sent = () => ({ reads: read.mock.calls.length, writes: resolve.mock.calls.length });
  drawPane(client);
  await user.click(await screen.findByRole("button", { name: "Resolve" }));
  const readAgain = await screen.findByRole("button", { name: RETRY_READ });
  const resolveAgain = screen.getByRole("button", { name: RETRY_RESOLVE });
  expect([readAgain, resolveAgain].map((button) => button.textContent)).toEqual(["Retry", "Retry"]);
  expect(sent()).toEqual({ reads: 1, writes: 1 });
  await user.click(readAgain);
  await waitFor(() => expect(sent()).toEqual({ reads: 2, writes: 1 }));
  await user.click(resolveAgain);
  await waitFor(() => expect(sent()).toEqual({ reads: 3, writes: 2 }));
});

test.each(["Pin", RETRY_RESOLVE])(
  "another person closes and reopens the issue while the focus is on %s: the focus stays in the thread",
  async (name) => {
    const user = userEvent.setup();
    const client = seeded(ROOT, { closed_at: null });
    spyOn(api, "getComment").mockResolvedValue(READ);
    spyOn(api, "resolveComment").mockRejectedValue(
      new ApiError(409, { error: "The comment changed." })
    );
    const issueRead = (closed_at: string | null) =>
      act(() => {
        client.setQueryData(issueQuery(ISSUE).queryKey, { closed_at } as IssueDetails);
      });
    drawPane(client);
    await user.click(await screen.findByRole("button", { name: "Resolve" }));
    await screen.findByRole("button", { name: RETRY_RESOLVE });
    const pin = screen.getByRole("button", { name: "Pin" });
    const turn = pin.closest<HTMLElement>("[data-inbox-thread-turn]");
    act(() => screen.getByRole("button", { name }).focus());
    issueRead("2026-12-30T11:00:00Z");
    expect(screen.queryByRole("button", { name: "Resolve" })).toBeNull();
    const kept = name === "Pin" ? pin : turn;
    expect(kept).toHaveFocus();
    issueRead(null);
    expect(screen.getByRole("button", { name: "Resolve" })).toBeVisible();
    expect(kept).toHaveFocus();
  }
);

const turnDrawn = async () => {
  const reject = await screen.findByRole("button", { name: "Reject suggestion" });
  const turn = reject.closest<HTMLElement>("[data-inbox-thread-turn]");
  if (turn === null) throw new Error("Reject stands in no turn");
  const acts = turn.querySelector("[data-inbox-turn-actions]");
  return {
    accept: screen.queryByRole("button", { name: "Accept suggestion" }),
    acceptPlaces: acts?.querySelectorAll("[data-accept-place], [data-thread-act=accept]").length,
    link: within(turn).queryByRole("link", { name: "Open in document" }),
    reject,
    turn,
  };
};

const specHeld = (client: DispatchQueryClient) =>
  act(() => {
    client.setQueryData(issueQuery(ISSUE).queryKey, {
      artifacts: [{ id: "spec", issue_key: ISSUE, kind: "doc", primary: true, slug: "spec" }],
      closed_at: null,
    } as IssueDetails);
  });

test.each([
  ["an open suggestion in the Threads tab", null, true],
  ["an accepted suggestion in the Threads tab", true, true],
  ["a rejected suggestion in the Threads tab", false, true],
  ["an open suggestion in the Inbox", null, false],
] as const)("the turn of %s draws its words in place", async (_name, accepted, inThreadsTab) => {
  const reason = "The mirror has a new name.";
  const suggested = {
    ...ANCHORED,
    body: reason,
    body_tree: undefined,
    resolved: accepted !== null,
    suggestion: { accepted, replace_with: "Mirror 2" },
  } as Comment;
  const client = seeded(suggested, { closed_at: null });
  spyOn(api, "getComment").mockResolvedValue({ ...READ, comment: suggested });
  openWithSentences(suggested);
  render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        {inThreadsTab ? (
          <PaneWithActions thread={PANE_THREAD} />
        ) : (
          <ThreadPane thread={PANE_THREAD} />
        )}
      </QueryClientProvider>
    </MemoryRouter>
  );
  const words = await screen.findByText(reason);
  const suggestion = document.querySelector(
    "[data-inbox-thread-turn] [data-inbox-thread-suggestion]"
  );
  if (suggestion === null) throw new Error("the turn draws no suggestion");
  const follows = suggestion.compareDocumentPosition(words) & Node.DOCUMENT_POSITION_FOLLOWING;
  expect(follows !== 0, "the reason follows the suggestion").toBe(inThreadsTab);
});

test("the root turn of an open suggestion offers Accept beside its sentence, else Reject with Accept's place kept and the link to a document that is not open", async () => {
  const client = seeded({ ...ANCHORED, issue_key: ISSUE }, { closed_at: null });
  drawPane(client);
  specHeld(client);
  const closed = await turnDrawn();
  expect(closed.turn.getAttribute("data-inbox-thread-turn")).toBe(ROOT.id);
  expect(document.querySelector("[data-inbox-pane-fallback]")).not.toBeNull();
  expect(closed.turn.querySelector("del")?.textContent).toBe("Mirror 1");
  expect(closed.turn.querySelector("ins")?.textContent).toBe("Mirror 2");
  expect(closed).toMatchObject({ accept: null, acceptPlaces: 1 });
  expect(closed.link).toHaveAttribute("href", `/issues/${ISSUE}/spec?comment=${ROOT.id}`);

  openWithSentences({ anchor: { ...ANCHORED.anchor, mark_id: "another" } as Comment["anchor"] });
  expect(await turnDrawn()).toMatchObject({ accept: null, acceptPlaces: 1, link: null });

  openWithSentences(ANCHORED);
  const open = await turnDrawn();
  expect(open.accept).toHaveAccessibleDescription(
    "It reads removed Mirror 1 added Mirror 2 in the text."
  );
  expect(open).toMatchObject({ acceptPlaces: 1, link: null });
  expect(open.turn.querySelectorAll("del")).toHaveLength(1);
});

test.each(
  [0, 14].flatMap((replies) => CHANGES.map((change) => [change.name, replies, change] as const))
)(
  "the turn of %s, with %d replies, shows the sentence that describes its Accept",
  async (_name, replies, { described, mark, quote, replaceWith }) => {
    const anchor = { ...ANCHORED.anchor, quote } as NonNullable<Comment["anchor"]>;
    const suggested = {
      ...ANCHORED,
      anchor,
      suggestion: { accepted: null, replace_with: replaceWith },
    };
    const reply = READ.replies?.[0];
    if (reply === undefined) throw new Error("the fixture has no reply");
    const client = seeded(suggested, { closed_at: null });
    client.setQueryData(commentQuery(ROOT.id).queryKey, {
      ...READ,
      comment: suggested,
      replies: Array.from({ length: replies }, (_, nth) => ({ ...reply, id: `reply-${nth}` })),
    });
    drawPane(client);
    openWithSentences({ anchor, mark });

    const { accept } = await turnDrawn();
    expect(accept).toHaveAccessibleDescription(described);
    expect(screen.queryAllByRole("button", { name: / 14 replies$/ })).toHaveLength(
      replies === 14 ? 1 : 0
    );
  }
);

test.each(WITHOUT_ACCEPT)(
  "while %s, the turn of an open suggestion keeps its sentence and Accept's place, and offers Reject alone",
  async (why) => {
    const client = seeded(ANCHORED, { closed_at: null });
    drawPane(client);
    openWithSentences(ANCHORED);
    const before = await turnDrawn();
    expect(before.accept !== null).toBe(true);

    openWithoutAccept(why, ANCHORED);

    const { accept, acceptPlaces, link, reject, turn } = await turnDrawn();
    expect([accept === null, acceptPlaces, link === null]).toEqual([true, 1, true]);
    expect([reject === before.reject, turn === before.turn]).toEqual([true, true]);
    expect(turn.textContent).toMatch(/It reads removed .* added Mirror 2 in the text\./);
  }
);

test("an Accept pressed by keyboard that fails after its sentence went leaves the focus on the turn, says so with no Retry, and its Discard goes back to the turn", async () => {
  const user = userEvent.setup();
  const client = seeded(ANCHORED, { closed_at: null });
  spyOn(api, "getComment").mockResolvedValue({ ...READ, comment: ANCHORED });
  const answer = Promise.withResolvers<never>();
  spyOn(api, "acceptComment").mockReturnValue(answer.promise);
  const reject = spyOn(api, "rejectComment");
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    openWithSentences(ANCHORED);
    drawPane(client);
    const { accept, turn } = await turnDrawn();
    act(() => accept?.focus());
    await user.keyboard("{Enter}");
    openWithSentences({ anchor: { ...ANCHORED.anchor, mark_id: "another" } as Comment["anchor"] });
    expect(turn).toHaveTextContent("It reads removed Mirror 1");
    expect(accept).toHaveFocus();

    await act(async () => answer.reject(new ApiError(403, { error: "Not your thread." })));
    await act(afterFrameAndTasks);
    expect(accept?.isConnected).toBe(false);
    expect(document.activeElement === turn).toBe(true);
    expect(screen.getByRole("alert")).toHaveTextContent("Not your thread.");
    expect(screen.queryByRole("button", { name: RETRY_ACCEPT })).toBeNull();

    act(() => screen.getByRole("button", { name: "Discard" }).focus());
    await user.keyboard("{Enter}");
    await act(afterFrameAndTasks);
    expect(document.activeElement === turn).toBe(true);
    await user.keyboard("{Enter}");
    expect(reject).not.toHaveBeenCalled();
  } finally {
    stopFocusFixup();
  }
});

function drawNewThread(onClose: () => void): void {
  spyOn(api, "getIssueCollaborators").mockResolvedValue({
    agents: [],
    issue_key: ISSUE,
    legion_registry: "ok",
    people: [],
  });
  render(
    <QueryClientProvider client={seeded(ROOT, { closed_at: null })}>
      <MemoryRouter>
        <NewThreadPane issueKey={ISSUE} onClose={onClose} onSent={() => undefined} />
      </MemoryRouter>
    </QueryClientProvider>
  );
}

test("New thread opens on Comment, Message draws the agent chooser and the message box, and Close shuts it", async () => {
  const user = userEvent.setup();
  const onClose = jest.fn();
  drawNewThread(onClose);
  expect(screen.getByRole("button", { name: "Comment" })).toHaveAttribute("aria-pressed", "true");
  expect(screen.queryByRole("listbox", { name: "Agent" })).toBeNull();
  await user.click(screen.getByRole("button", { name: "Message" }));
  expect(screen.getByRole("listbox", { name: "Agent" })).toBeTruthy();
  expect(screen.getByRole("textbox", { name: "Message" })).toBeTruthy();
  await user.click(screen.getByRole("button", { name: "Close" }));
  expect(onClose).toHaveBeenCalledTimes(1);
});

test("Close on New thread with an empty comment shuts it at once", async () => {
  const user = userEvent.setup();
  const onClose = jest.fn();
  drawNewThread(onClose);
  await user.click(screen.getByRole("button", { name: "Close" }));
  expect(onClose).toHaveBeenCalledTimes(1);
  expect(screen.queryByText("Discard draft?")).toBeNull();
});

test("Close on New thread with a started comment asks first, as Escape in the comment box does: Keep leaves the words, Discard shuts it", async () => {
  const user = userEvent.setup();
  const onClose = jest.fn();
  drawNewThread(onClose);
  const box = screen.getByRole("textbox", { name: /comment/i });
  await user.type(box, "The mirror's clock needs a better name.");
  await user.click(screen.getByRole("button", { name: "Close" }));
  expect(onClose).not.toHaveBeenCalled();
  expect(await screen.findByText("Discard draft?")).toBeTruthy();
  await user.click(screen.getByRole("button", { name: "Keep" }));
  expect(screen.queryByText("Discard draft?")).toBeNull();
  expect(screen.getByRole("textbox", { name: /comment/i })).toHaveValue(
    "The mirror's clock needs a better name."
  );
  await user.click(screen.getByRole("button", { name: "Close" }));
  await user.click(await screen.findByRole("button", { name: "Discard" }));
  expect(onClose).toHaveBeenCalledTimes(1);
});

const commentField = () => screen.getByRole<HTMLTextAreaElement>("textbox", { name: /comment/i });

test("a file pasted into Comment keeps its reference when the reader switches to Message while it uploads and comes back", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<never>();
  const upload = spyOn(api, "uploadArtifact").mockReturnValue(answer.promise);
  drawNewThread(() => undefined);
  const file = new File(["# Notes"], "notes.md", { type: "text/markdown" });
  fireEvent.paste(commentField(), { clipboardData: { files: [file] } });
  await waitFor(() => expect(upload).toHaveBeenCalledTimes(1));
  await user.click(screen.getByRole("button", { name: "Message" }));
  await act(async () => {
    answer.resolve({ artifact: { slug: "notes-md" }, version: {} } as never);
    await answer.promise;
  });
  await user.click(screen.getByRole("button", { name: "Comment" }));
  await waitFor(() => expect(commentField().value).toContain("/artifact/notes-md"));
});

test("words typed into the agent filter of Message stay when the reader switches to Comment and back", async () => {
  const user = userEvent.setup();
  drawNewThread(() => undefined);
  await user.click(screen.getByRole("button", { name: "Message" }));
  await user.type(screen.getByPlaceholderText("Filter agents"), "release");
  await user.click(screen.getByRole("button", { name: "Comment" }));
  await user.click(screen.getByRole("button", { name: "Message" }));
  expect(screen.getByPlaceholderText("Filter agents")).toHaveValue("release");
});

test("with Message chosen, the comment box kept behind it is hidden, Escape raises no question of its own, and Close shuts New thread", async () => {
  const user = userEvent.setup();
  const onClose = jest.fn();
  drawNewThread(onClose);
  await user.type(commentField(), "The mirror's clock needs a better name.");
  const kept = commentField();
  await user.click(screen.getByRole("button", { name: "Message" }));
  expect(kept.closest("[hidden]")).not.toBeNull();
  await user.click(screen.getByRole("textbox", { name: "Message" }));
  await user.keyboard("{Escape}");
  expect(screen.queryByText("Discard draft?")).toBeNull();
  await user.click(screen.getByRole("button", { name: "Close" }));
  expect(screen.queryByText("Discard draft?")).toBeNull();
  expect(onClose).toHaveBeenCalledTimes(1);
});
