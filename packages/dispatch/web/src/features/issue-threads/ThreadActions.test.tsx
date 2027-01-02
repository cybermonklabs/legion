import { afterEach, beforeAll, expect, jest, spyOn } from "bun:test";
import type {
  Comment,
  CommentRead,
  IssueDetails,
  MyReplyRow,
  MyReplyThreadRow,
} from "@legion/contracts";
import { onlineManager, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: a paste of a file, which user-event's paste cannot carry
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { expectWords, pressHeld } from "../../__tests__/held-press";
import { dwellOn, installIntersectionObserver } from "../../__tests__/intersection-observer";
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
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import { ConversationPin, NewThreadPane, useThreadActions } from "./ThreadActions";

const ISSUE = "CORE-1";
const READ = commentBody as unknown as CommentRead;
const ROOT = READ.comment;
const THREAD = { kind: "comment", thread_id: ROOT.id } as MyReplyRow;
const RETRY_READ = "Retry loading this thread";
const RETRY_RESOLVE = "Retry resolving the thread";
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
const RESOLVED: Comment = { ...ROOT, resolved: true };

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  cleanup();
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
  ["Resolve", "Resolve", ROOT, "resolveComment"],
  ["Reopen", "Reopen", RESOLVED, "reopenComment"],
  ["Accept suggestion", "Accept", ANCHORED, "acceptComment"],
  ["Reject suggestion", "Reject", ANCHORED, "rejectComment"],
] as const)(
  "a refused %s has its own words again, and Discard by keyboard gives the focus back to it",
  async (name, words, root, write) => {
    const user = userEvent.setup();
    spyOn(api, write).mockRejectedValueOnce(new ApiError(409, { error: "The comment changed." }));
    drawActions(seeded(root), turnOf(root));
    const pressed = screen.getByRole("button", { name });
    await user.click(pressed);
    expect(await screen.findByRole("alert")).toHaveTextContent("The comment changed.");
    expectWords(pressed, { name, words });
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
  { says = "The comment changed.", settle }: { says?: string; settle?: () => Promise<void> } = {}
): Promise<void> {
  const user = userEvent.setup();
  const drawn = (visit: number) => (
    <QueryClientProvider client={client}>
      <RevisitedActions turn={turnOf(root)} visit={visit} />
    </QueryClientProvider>
  );
  const view = render(drawn(0));
  await user.click(screen.getByRole("button", { name }));
  expect(await screen.findByRole("alert")).toHaveTextContent(says);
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

test.each([
  {
    act: "a refused act",
    place: "that act, which stays",
    refusal: { error: "The comment changed." },
  },
  {
    act: "an act that came after the decision",
    place: "the pane's scroller",
    refusal: { code: "ALREADY_ACTIONED", error: "suggestion has already been actioned" },
  },
])("Discard of $act whose thread could not be read again focuses $place", async ({ refusal }) => {
  spyOn(api, "acceptComment").mockRejectedValueOnce(new ApiError(409, refusal));
  const client = seeded(ANCHORED);
  await discardAfterRevisit(client, ANCHORED, "Accept suggestion", {
    says: "code" in refusal ? DECIDED_WORDS : refusal.error,
    settle: async () => {
      await expect(
        client.fetchQuery({
          ...commentQuery(ANCHORED.id),
          queryFn: () => Promise.reject(new ApiError(503, { error: "down" })),
          staleTime: 0,
        })
      ).rejects.toThrow();
    },
  });
  const accept = screen.queryByRole("button", { name: "Accept suggestion" });
  if ("code" in refusal) expect(accept).toBeNull();
  expect(accept ?? screen.getByTestId("inbox-pane-scroller")).toHaveFocus();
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

function threadOf(root: Comment): CommentRead {
  return { ...READ, comment: root, replies: [] };
}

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
  {
    after: RESOLVED,
    before: ROOT,
    beside: [],
    busy: { words: "Resolving…" },
    name: "Resolve",
    place: "Reopen",
    write: "resolveComment",
  },
  {
    after: ROOT,
    before: RESOLVED,
    beside: [],
    busy: { words: "Reopening…" },
    name: "Reopen",
    place: "Resolve",
    write: "reopenComment",
  },
  {
    after: ACCEPTED,
    before: ANCHORED,
    beside: [{ name: "Reject suggestion", words: "Reject" }],
    busy: { name: "Accepting suggestion…", words: "Accepting…" },
    name: "Accept suggestion",
    place: "its turn",
    write: "acceptComment",
  },
  {
    after: REJECTED,
    before: ANCHORED,
    beside: [{ name: "Accept suggestion", words: "Accept" }],
    busy: { name: "Rejecting suggestion…", words: "Rejecting…" },
    name: "Reject suggestion",
    place: "its turn",
    write: "rejectComment",
  },
] as const;

const threadWrites = () => {
  const writes = [
    pinWrites(),
    ...(["acceptComment", "rejectComment", "resolveComment", "reopenComment"] as const).map((act) =>
      spyOn(api, act).mockRejectedValue(new ApiError(500, { error: "no press sends this" }))
    ),
  ];
  return () => writes.map(({ mock }) => mock.calls.length);
};

async function enterSendsNothing(user: UserEvent, sent: () => number[]) {
  const before = sent();
  await user.keyboard("{Enter}");
  await act(afterFrameAndTasks);
  expect(sent(), "Enter on the turn sent a write").toEqual(before);
}

for (const { after, before, beside, busy, name, place, write } of LANDINGS) {
  for (const first of ["the write's answer", "its live event"] as const) {
    test(`${name}, pressed from the keyboard in an open thread, keeps the focus while it alone says "${busy.words}" and hands it to ${place} when ${first} comes first`, async () => {
      const user = userEvent.setup();
      const client = seeded(before, { closed_at: null });
      client.setQueryData(commentQuery(ROOT.id).queryKey, threadOf(before));
      const answer = Promise.withResolvers<never>();
      const read = Promise.withResolvers<CommentRead>();
      const sent = threadWrites();
      const send = spyOn(api, write).mockReturnValue(answer.promise);
      const readAgain = spyOn(api, "getComment").mockReturnValue(read.promise);
      drawPane(client);
      const pressed = await screen.findByRole("button", { name });
      await pressHeld(user, pressed, { busy, name, sent: () => send.mock.calls.length });
      for (const other of beside) {
        const held = screen.getByRole("button", { name: other.name });
        expect(held).toHaveAttribute("aria-disabled", "true");
        expectWords(held, other);
      }
      const turn = pressed.closest<HTMLElement>("[data-inbox-thread-turn]");
      if (turn === null) throw new Error("the action stands in no turn");
      expect(turn).toHaveAttribute("data-inbox-thread-turn", ROOT.id);
      expect(within(turn).getByRole("status")).toHaveTextContent("Saving…");
      const landing = () =>
        place === "its turn" ? turn : screen.getByRole("button", { name: place });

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
        await waitFor(() => expect(landing()).toHaveFocus());
        read.resolve(changed);
        await land();
      }
      await waitFor(() => expect(within(turn).queryByRole("status")).toBeNull());
      expect(pressed).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name })).toBeNull();
      expect(landing()).toHaveFocus();
      if (place === "its turn") {
        await enterSendsNothing(user, sent);
        expect(turn).toHaveFocus();
      }
    });
  }
}

for (const lands of [true, false]) {
  test(`Retry of a failed Resolve, pressed from the keyboard, hands the focus to its turn while Resolve says it saves, sends nothing at a second Enter, and leaves the focus there once ${lands ? "it lands" : "Dispatch refuses again"}`, async () => {
    const user = userEvent.setup();
    const client = seeded(ROOT, { closed_at: null });
    client.setQueryData(commentQuery(ROOT.id).queryKey, threadOf(ROOT));
    const answer = Promise.withResolvers<Comment>();
    const refusal = new ApiError(409, { error: "The comment changed." });
    const sent = threadWrites();
    const resolve = spyOn(api, "resolveComment")
      .mockRejectedValueOnce(refusal)
      .mockReturnValue(answer.promise);
    let stored = ROOT;
    spyOn(api, "getComment").mockImplementation(async () => threadOf(stored));
    drawPane(client);
    await user.click(await screen.findByRole("button", { name: "Resolve" }));
    const retry = await screen.findByRole("button", { name: RETRY_RESOLVE });
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(resolve).toHaveBeenCalledTimes(2));
    expect(retry.isConnected).toBe(false);
    const held = screen.getByRole("button", { name: "Resolving…" });
    const turn = held.closest<HTMLElement>("[data-inbox-thread-turn]");
    expect(turn).toHaveAttribute("data-inbox-thread-turn", ROOT.id);
    expect(turn).toHaveFocus();
    expect(held).toHaveAttribute("aria-disabled", "true");
    await enterSendsNothing(user, sent);
    expect(screen.getByText("Saving…")).toHaveAttribute("role", "status");
    await act(async () => {
      if (lands) {
        stored = RESOLVED;
        answer.resolve(RESOLVED);
      } else answer.reject(refusal);
      await answer.promise.catch(() => {});
    });
    if (lands) {
      expect(await screen.findByRole("button", { name: "Reopen" })).toBeVisible();
    } else {
      expect(await screen.findByRole("alert")).toHaveTextContent("The comment changed.");
    }
    expect(turn).toHaveFocus();
    await enterSendsNothing(user, sent);
    expect(turn).toHaveFocus();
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
    view.rerender(paneOf(client, { ...PANE_THREAD, thread_id: other.id }));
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

const readAgain = (client: DispatchQueryClient, id = ROOT.id) =>
  act(async () => client.invalidateQueries({ queryKey: commentQuery(id).queryKey }));

const actionsOffered = () =>
  [...document.querySelectorAll("[data-inbox-turn-actions] button")].map(
    (button) => button.getAttribute("aria-label") ?? button.textContent
  );

const DECIDED_WORDS = "This suggestion was already decided.";

test("an Accept refused in the Threads tab because the suggestion was already decided says so, offers nothing to decide, and reads the comment again", async () => {
  const user = userEvent.setup();
  const client = seeded(ANCHORED, { closed_at: null });
  const reread = Promise.withResolvers<CommentRead>();
  const read = spyOn(api, "getComment").mockReturnValue(reread.promise);
  const accept = spyOn(api, "acceptComment").mockRejectedValue(
    new ApiError(409, { code: "ALREADY_ACTIONED", error: "suggestion has already been actioned" })
  );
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

test("a read that shows what a stopped Accept left open takes its line away, and a focus on its Retry goes to the turn", async () => {
  const client = seeded(ANCHORED, { closed_at: null });
  const reread = Promise.withResolvers<CommentRead>();
  const read = spyOn(api, "getComment").mockReturnValue(reread.promise);
  spyOn(api, "acceptComment").mockRejectedValue(
    new NetworkError(`/api/v1/comments/${ROOT.id}/accept`, new TypeError("Failed to fetch"))
  );
  drawPane(client);
  const accept = await screen.findByRole("button", { name: "Accept suggestion" });
  const turn = accept.closest<HTMLElement>("[data-inbox-thread-turn]");
  await onFakeClock(async () => {
    await userOnFakeClock().click(accept);
    await stopTheLateWrite(client);
  });
  expect(screen.getByRole("alert")).toHaveTextContent("may have been saved");
  const retry = screen.getByRole("button", { name: "Retry accepting the suggestion" });
  act(() => retry.focus());
  expect(read).toHaveBeenCalledTimes(1);
  await act(async () => reread.resolve({ ...READ, comment: REJECTED }));
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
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

test("a saved Resolve is not offered again when a read begun before its press lands after it and the next read fails", async () => {
  const user = userEvent.setup();
  const client = seeded(ROOT, { closed_at: null });
  const early = Promise.withResolvers<CommentRead>();
  const read = spyOn(api, "getComment").mockRejectedValue(new ApiError(503, { error: "down" }));
  const resolve = spyOn(api, "resolveComment").mockResolvedValue({ ...ROOT, resolved: true });
  drawPane(client);
  const pressed = await screen.findByRole("button", { name: "Resolve" });
  read.mockReturnValueOnce(early.promise);
  act(() => void client.invalidateQueries({ queryKey: commentQuery(ROOT.id).queryKey }));
  await waitFor(() => expect(read).toHaveBeenCalledTimes(1));
  await user.click(pressed);
  await waitFor(() => expect(resolve).toHaveBeenCalledTimes(1));
  await act(afterFrameAndTasks);

  await act(async () => early.resolve({ ...READ, comment: ROOT }));
  await screen.findByText(NOT_REFRESHED);
  await act(afterFrameAndTasks);
  expect(actionsOffered()).toEqual(["Pin"]);

  read.mockResolvedValue({ ...READ, comment: { ...ROOT, resolved: true } });
  await readAgain(client);
  await waitFor(() => expect(actionsOffered()).toEqual(["Pin", "Reopen"]));
});

test("a focus on a Resolve that nobody pressed stays when a read of the thread fails, and goes to the turn when another person resolves it", async () => {
  const client = seeded(ROOT, { closed_at: null });
  const read = spyOn(api, "getComment").mockRejectedValue(new ApiError(503, { error: "down" }));
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    drawPane(client);
    const resolve = await screen.findByRole("button", { name: "Resolve" });
    const turn = resolve.closest<HTMLElement>("[data-inbox-thread-turn]");
    act(() => resolve.focus());
    await readAgain(client);
    await screen.findByText(NOT_REFRESHED);
    await act(afterFrameAndTasks);
    expect(actionsOffered()).toEqual(["Pin", "Resolve"]);
    expect(resolve).toHaveFocus();

    read.mockResolvedValue({ ...READ, comment: { ...ROOT, resolved: true } });
    await readAgain(client);
    await waitFor(() => expect(actionsOffered()).toEqual(["Pin", "Reopen"]));
    await act(afterFrameAndTasks);
    expect(turn).toHaveFocus();
  } finally {
    stopFocusFixup();
  }
});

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

test("an Accept pressed after a failed read, answered that the suggestion was already decided, leaves its words and offers nothing to decide", async () => {
  const user = userEvent.setup();
  const client = seeded(ANCHORED, { closed_at: null });
  spyOn(api, "getComment").mockRejectedValue(new ApiError(503, { error: "down" }));
  const accept = spyOn(api, "acceptComment").mockRejectedValue(
    new ApiError(409, { code: "ALREADY_ACTIONED", error: "suggestion has already been actioned" })
  );
  drawPane(client);
  await screen.findByRole("button", { name: "Accept suggestion" });
  await readAgain(client);
  await screen.findByText(NOT_REFRESHED);
  expect(actionsOffered()).toEqual(["Pin", "Accept suggestion", "Reject suggestion"]);

  await user.click(screen.getByRole("button", { name: "Accept suggestion" }));
  expect(await screen.findByText(DECIDED_WORDS)).toBeVisible();
  await act(afterFrameAndTasks);
  expect(actionsOffered()).toEqual(["Pin", "Discard"]);
  expect(screen.getByText(NOT_REFRESHED)).toBeVisible();
  await user.click(screen.getByRole("button", { name: "Discard" }));
  expect(actionsOffered()).toEqual(["Pin"]);
  expect(accept).toHaveBeenCalledTimes(1);
});

test("a Resolve that got no answer, and no answer to the read after it, offers Pin and the two Retries alone; its Retry sends it, and a read then offers Reopen", async () => {
  const user = userEvent.setup();
  const client = seeded(ROOT, { closed_at: null });
  const resolved = { ...ROOT, resolved: true };
  const read = spyOn(api, "getComment").mockRejectedValue(new ApiError(503, { error: "down" }));
  const resolve = spyOn(api, "resolveComment").mockRejectedValue(
    new NetworkError(`/api/v1/comments/${ROOT.id}/resolve`, new TypeError("Failed to fetch"))
  );
  drawPane(client);
  const pressed = await screen.findByRole("button", { name: "Resolve" });
  await onFakeClock(async () => {
    await userOnFakeClock().click(pressed);
    await stopTheLateWrite(client);
  });
  await screen.findByText(NOT_REFRESHED);
  expect(actionsOffered()).toEqual(["Pin", RETRY_RESOLVE, "Discard"]);
  expect(screen.getByRole("button", { name: RETRY_READ })).toBeVisible();

  const sent = resolve.mock.calls.length;
  resolve.mockResolvedValue(resolved);
  read.mockResolvedValue({ ...READ, comment: resolved });
  await user.click(screen.getByRole("button", { name: RETRY_RESOLVE }));
  await waitFor(() => expect(actionsOffered()).toEqual(["Pin", "Reopen"]));
  expect(resolve).toHaveBeenCalledTimes(sent + 1);
  expect(screen.queryByText(NOT_REFRESHED)).toBeNull();
});

test("an edit that arrives after a failed read leaves the warning, and the thread's actions stay and work under it", async () => {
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
  expect(actionsOffered()).toEqual(["Pin", "Resolve"]);

  const resolved = { ...ROOT, resolved: true };
  const resolve = spyOn(api, "resolveComment").mockResolvedValue(resolved);
  read.mockResolvedValue({ ...READ, comment: resolved });
  await user.click(screen.getByRole("button", { name: "Resolve" }));
  await waitFor(() => expect(actionsOffered()).toEqual(["Pin", "Reopen"]));
  expect(resolve).toHaveBeenCalledTimes(1);
  expect(screen.queryByText(NOT_REFRESHED)).toBeNull();
});

test.each([
  { by: "a read of its own", to: "the first turn" },
  { by: "Enter", to: "the pane's More, which is no write" },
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
      const more = screen.getByRole("button", { name: "More" });
      expect(to === "the first turn" ? turn : more).toHaveFocus();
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
