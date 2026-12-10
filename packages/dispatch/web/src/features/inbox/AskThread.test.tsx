import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { recordCommits } from "../../__tests__/commits";
import { correction, correctionFeed, DELETION, EDITED_AT } from "../../__tests__/correction-feed";
import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { answerIssueComments } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { useEventFeed } from "../../api/event-feed";
import { askThreadQuery, whoAmIQuery } from "../../api/queries";
import type { Ask, AskRead, Comment, CreateCommentInput, IssueAskRow } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import { AskThread, type AskThreadQuery } from "./AskThread";
import { setReplyDraft } from "./reply-drafts";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The question block of CORE-1's spec, as the issue's ask list carries it: what a map built
 *  from that list would have named `#q2`, and what the reply below does not mean. */
const specQuestionAsk: IssueAskRow = {
  anchor: null,
  answer: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "planner", kind: "session" },
  block_artifact: { id: "artifact-1", primary: true, slug: "spec" },
  block_id: "q2",
  created_at: "2026-09-09T00:00:00Z",
  edited_at: null,
  id: "ask-2",
  issue_key: "CORE-1",
  kind: "question",
  last_reply: null,
  multiple: false,
  opened_event_id: 1,
  options: [],
  question: "Which way round?",
  state: "open",
  urgency: "med",
};

const answeredAsk: Ask = {
  anchor: null,
  answer: { at: "2026-09-09T01:00:00Z", selected: [], text: "Done.", user: "alice" },
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "session-1", kind: "session" },
  block_id: null,
  created_at: "2026-09-09T00:00:00Z",
  edited_at: null,
  id: "ask-1",
  issue_key: "CORE-1",
  kind: "question",
  multiple: false,
  opened_event_id: 1,
  options: [],
  question: "Should this ship?",
  state: "answered",
  urgency: "med",
};

const reply: Comment = {
  anchor: null,
  ask_id: answeredAsk.id,
  author: { id: "alice", kind: "user" },
  body: "Holding on #q2 for now.",
  created_at: "2026-09-09T02:00:00Z",
  edited_at: null,
  id: "comment-1",
  issue_key: "CORE-1",
  reply_to: null,
  resolved: false,
  resolved_at: null,
  resolved_by: null,
  suggestion: null,
  turn: null,
  ...commentDeliveryFields(),
};

const read: AskRead = {
  answers: [],
  ask: answeredAsk,
  claimant: null,
  edits: [],
  followers: [],
  replies: [reply],
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
};

/** The ask `#q2` names in the reply, read by the reference the reply draws to title it. */
const designAsk: Ask = {
  ...answeredAsk,
  answer: null,
  id: "ask-design",
  question: "Which way round?",
  state: "open",
};

test("an Inbox reply's `#q2` names the question of the document its comment is anchored to", async () => {
  // The reply is anchored to `design.md`, which is no primary document of the issue: the server
  // scopes the comment's text to that document (`refs.ScopeOf`), so `#q2` is that document's
  // question. A map built from the issue's ask list would have chosen the spec's `q2` instead.
  const listIssueAsks = spyOn(api, "listIssueAsks").mockResolvedValue([specQuestionAsk]);
  const getAsk = spyOn(api, "getAsk").mockResolvedValue({ ...read, ask: designAsk, replies: [] });
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockResolvedValue({
    document: "artifact-design",
    questions: [
      { ask: "ask-design", block_id: "q2", reference: "dispatch://CORE-1/ask/ask-design" },
    ],
  });
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const thread = { data: read } as unknown as AskThreadQuery;
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskThread ask={answeredAsk} order="oldest" showComposer={false} thread={thread} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const linked = () =>
      [...view.container.querySelectorAll("[data-reply] [data-dispatch-ref]")].map((anchor) =>
        anchor.getAttribute("data-dispatch-ref")
      );
    await waitFor(() => expect(linked()).toEqual(["dispatch://CORE-1/ask/ask-design"]));
    expect(getReferenceQuestions).toHaveBeenCalledWith("comment", "comment-1");
    // One map: the page reads the server's, never the issue's whole ask list.
    expect(listIssueAsks).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getReferenceQuestions.mockRestore();
    listIssueAsks.mockRestore();
  }
});

test("a deleted reply in an ask thread reads as deleted and gives no part of its body", async () => {
  // The reply keeps its body beside the marks, so only the thread's own reading of the marks
  // keeps "Holding on #q2 for now." off the page.
  const deleted: Comment = {
    ...reply,
    deleted_at: "2026-09-09T03:00:00Z",
    deleted_by: { id: "alice", kind: "user" },
  };
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const thread = { data: { ...read, replies: [deleted] } } as unknown as AskThreadQuery;
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskThread ask={answeredAsk} order="oldest" showComposer={false} thread={thread} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const row = view.container.querySelector("[data-reply]");
    if (row === null) throw new Error("the thread drew no reply");
    await waitFor(() => expect(row.textContent).toContain("Deleted by alice"));
    expect(row.textContent).not.toContain("Holding on");
  } finally {
    view.unmount();
  }
});

// A reply its author edited carries ` · edited` after its byline's time, as the post's own
// card writes it (`EditedMark`), and a reply nobody edited carries nothing there.
test("an edited reply in an ask thread marks its byline edited, and one nobody edited does not", async () => {
  const edited: Comment = {
    ...reply,
    body: "Holding until Friday.",
    edited_at: "2026-09-09T03:00:00Z",
  };
  const standing: Comment = {
    ...reply,
    body: "Agreed.",
    created_at: "2026-09-09T04:00:00Z",
    id: "comment-2",
  };
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const thread = { data: { ...read, replies: [edited, standing] } } as unknown as AskThreadQuery;
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskThread ask={answeredAsk} order="oldest" showComposer={false} thread={thread} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const rows = [...view.container.querySelectorAll("[data-reply]")];
    expect(rows).toHaveLength(2);
    const [corrected, kept] = rows as [Element, Element];
    // The byline is the reply's first line, above its body (the design's Part 2, 9.2 row 8),
    // its "·" held to the words beside it by no-break spaces. It opens with the author's
    // avatar, whose initials a screen reader skips (CR-4 of
    // dispatch://INFRA-6758/comment/9d21f1bd-ca68-4678-895d-1819530de5be), so the name is read
    // from the end of the line.
    await waitFor(() => expect(corrected.textContent).toContain("Holding until Friday."));
    expect(corrected.firstElementChild?.textContent).toMatch(/alice\s·\s.+ · edited$/);
    await waitFor(() => expect(kept.textContent).toContain("Agreed."));
    expect(kept.firstElementChild?.textContent).toMatch(/alice\s·\s/);
    expect(kept.textContent).not.toContain("edited");
  } finally {
    view.unmount();
  }
});

// R2 and R3 of dispatch://INFRA-1523, and the architect's ruling of 2026-11-20 00:23Z. A thread
// drawn inline reads the ask's shared thread (`["ask-thread", id]`) and says nothing when its
// refetch fails: it keeps the replies it held, so a reply's correction writes its own facts into
// the thread the cache holds (`markCorrectedPost`). The edited reply reads as edited, the deleted
// one as the deleted line with no word of its body, and a reply quoting a block of it holds that
// block as a read of the reply answers it: edited, then removed with no text.
test("a thread whose refetch fails after a reply's edit and delete reads the reply as edited, then deleted", async () => {
  const id = "d4e5f6a7-b8c9-4d0e-8f1a-2b3c4d5e6f7a";
  const corrected: Comment = { ...reply, body: "Holding the release for review.", id };
  const block = { block_id: "b1", node: `comment/${id}#b1`, removed: false, text: "Holding" };
  const quoting: Comment = {
    ...reply,
    body: "Agreed.",
    created_at: "2026-09-09T04:00:00Z",
    id: "e5f6a7b8-c9d0-4e1f-9a2b-3c4d5e6f7a8b",
    reply_block: block,
  };
  let failing = false;
  const getAsk = spyOn(api, "getAsk").mockImplementation(async () => {
    if (failing) throw new Error("the thread's read failed");
    return { ...read, replies: [corrected, quoting] };
  });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const feed = correctionFeed(client);
  function Page(): ReactNode {
    useEventFeed();
    const thread = useQuery(askThreadQuery(answeredAsk.id));
    return <AskThread ask={answeredAsk} order="oldest" showComposer={false} thread={thread} />;
  }
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Page />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const row = () => view.container.querySelector("[data-reply]");
  const quoted = () =>
    client.getQueryData(askThreadQuery(answeredAsk.id).queryKey)?.replies?.[1]?.reply_block;
  const ask = { ask_id: answeredAsk.id };

  try {
    await waitFor(() => expect(row()?.textContent).toContain("Holding the release for review."));
    feed.start();
    failing = true;

    await feed.deliver(correction("comment", id, true, ask), [["ask-thread"]]);
    // The byline opens with the author's avatar (CR-4), so the name is read from its end.
    expect(row()?.firstElementChild?.textContent).toMatch(/alice\s·\s.+ · edited$/);
    expect(quoted()).toEqual({ ...block, edited_at: EDITED_AT });

    await feed.deliver(correction("comment", id, false, ask), [["ask-thread"]]);
    await waitFor(() => expect(row()?.textContent).toContain("Deleted by alice"));
    expect(row()?.textContent).not.toContain("Holding");
    expect(quoted()).toEqual({
      ...block,
      ...DELETION,
      edited_at: EDITED_AT,
      removed: true,
      text: "",
    });
  } finally {
    view.unmount();
    feed.restore();
    client.clear();
    getAsk.mockRestore();
  }
});

// A settled question's conversation goes on: however an ask was resolved, its thread keeps the
// reply composer an answered ask's has, and what it sends is a reply on that ask.
test("a resolved ask's thread takes a reply on that ask, whichever way it was resolved", async () => {
  const user = userEvent.setup();
  for (const kind of ["resolved", "retracted", "declined", "withdrawn"]) {
    const resolved: Ask = {
      ...answeredAsk,
      answer: null,
      resolution: {
        actor: { id: "session-1", kind: "session" },
        at: "2026-09-09T03:00:00Z",
        kind,
        reason: "Settled elsewhere.",
      },
      state: "resolved",
    };
    const sent: [string, CreateCommentInput][] = [];
    answerIssueComments().mockImplementation(async (issueKey, input) => {
      sent.push([issueKey, input]);
      return { ...reply, body: input.body ?? "", id: `reply-${kind}` };
    });
    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    const thread = { data: { ...read, ask: resolved, replies: [] } } as unknown as AskThreadQuery;
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
          <AskThread ask={resolved} order="oldest" thread={thread} />
        </QueryClientProvider>
      </MemoryRouter>
    );

    try {
      await user.click(view.getByRole("textbox", { name: "Reply" }));
      await user.paste(`Still worth a look (${kind}).`);
      await user.click(view.getByRole("button", { name: "Reply" }));
      await waitFor(() =>
        expect(sent).toEqual([
          ["CORE-1", { ask_id: "ask-1", body: `Still worth a look (${kind}).` }],
        ])
      );
    } finally {
      view.unmount();
    }
  }
});

/** The thread's Reply as the commit drew it: held (`aria-disabled`) or free, and its label. */
function drawnReply(): string {
  const button = [...document.querySelectorAll("button")].find(
    (candidate) => candidate.textContent === "Reply" || candidate.textContent === "Replying…"
  );
  if (button === undefined) return "(no Reply)";
  return `${button.getAttribute("aria-disabled") === "true" ? "held" : "free"} ${button.textContent}`;
}

// Reply is held while its send is out and through the commit after its answer
// (`useHeldThroughAnswer`), so the button the reader pressed takes no second press in the commit
// that draws the landing. The draft gains words while the send is out, as a picture's upload
// landing then adds its reference, so the landing leaves the box with words in it and Reply has
// no empty draft to refuse: the hold alone keeps it held in that commit.
test("Reply stays held in the commit after its send lands", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<Comment>();
  answerIssueComments().mockImplementation(() => answer.promise);
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const thread = { data: { ...read, replies: [] } } as unknown as AskThreadQuery;
  const commits = recordCommits<null>(drawnReply);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <commits.Recorded host={null}>
          <AskThread ask={answeredAsk} order="oldest" thread={thread} />
        </commits.Recorded>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await user.click(view.getByRole("textbox", { name: "Reply" }));
    await user.paste("Worth a second look.");
    const button = view.getByRole("button", { name: "Reply" });
    const fromPress = commits.markAt(button, "click");
    await user.click(button);
    await waitFor(() => expect(drawnReply()).toBe("held Replying…"));
    act(() =>
      setReplyDraft(answeredAsk.id, (current) => ({
        ...current,
        text: `${current.text} See the attached log.`,
      }))
    );
    await act(async () => {
      answer.resolve({ ...reply, body: "Worth a second look.", id: "reply-held" });
      await answer.promise;
    });
    await waitFor(() => expect(drawnReply()).toBe("free Reply"));

    const changes = fromPress()
      .map(({ drawn }) => drawn)
      .filter((drawn, at, all) => at === 0 || all[at - 1] !== drawn);
    expect(changes.slice(changes.lastIndexOf("held Replying…"))).toEqual([
      "held Replying…",
      "held Reply",
      "free Reply",
    ]);
  } finally {
    view.unmount();
  }
});

/** What a reply a reload ended says after its request went out (S3), and before any did (S4),
 *  each with what its Retry does under the reply's own key. */
const S3_REPLY =
  "Dispatch has not confirmed your reply: it may have been posted. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be posted twice.";
const S4_REPLY =
  "Not sent: this page was closed before your reply went out. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be posted twice.";

/** The answered ask's thread with its reply composer, beside the shell's Pending changes, as a
 *  page of the app draws them over `client`. */
function replyPage(client: QueryClient): ReactNode {
  const thread = { data: { ...read, replies: [] } } as unknown as AskThreadQuery;
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
        <AskThread ask={answeredAsk} order="oldest" thread={thread} />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** Writes `text` in the reply composer page 1 draws, and presses Reply. */
async function pressReply(view: RenderResult, text: string): Promise<void> {
  const user = userEvent.setup();
  await user.click(view.getByRole("textbox", { name: "Reply" }));
  await user.paste(text);
  await user.click(view.getByRole("button", { name: "Reply" }));
}

// A reply a reload interrupted before any request of it went out reached nothing: the composer
// drawn for its ask after the reload says it was not sent, as plain text, beside one Pending
// changes row of the same write with no alert of its own, and its Retry sends it under its key,
// which takes both away once it lands.
test("nothing went out: a reply a reload interrupted before its request went out says Not sent beside one Pending changes row with no alert, and its Retry sends it", async () => {
  const posted = answerIssueComments().mockResolvedValue(reply);
  // Page 1: another tab's sign-out holds alice's writes, so Reply keeps its request and sends
  // nothing (`carried: null`).
  const before = signedInClient();
  const beforeWrites = writesOf(before);
  beforeWrites.holdFor("alice");
  const first = render(replyPage(before));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await pressReply(first, "Shipped on Friday.");
    await waitFor(() => expect(beforeWrites.rows()).toHaveLength(1));
    expect(posted).not.toHaveBeenCalled();
    key = beforeWrites.rows()[0]?.key ?? "";
    kept = keptWriteOf(key);
    expect(kept.carried).toBeNull();
    expect(kept.subject).toBe("reply:ask-1");
  } finally {
    first.unmount();
    beforeWrites.clear();
  }

  // Page 2, after the reload.
  const { client, writes } = reloadWith(key, kept);
  const second = render(replyPage(client));
  try {
    const note = await screen.findByText(S4_REPLY);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("status")).toBeNull();
    const corner = screen.getByTestId("pending-writes");
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(
      within(corner).getByText(
        /^Not saved: Reply on .* — this page was closed before it went out\./
      )
    ).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();
    // Discard on the composer's line and on the row: each drops the one write.
    expect(within(second.container).getAllByRole("button", { name: "Discard" })).toHaveLength(2);
    const landed = Promise.withResolvers<Comment>();
    posted.mockImplementation(() => landed.promise);
    await userEvent
      .setup()
      .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    expect(posted.mock.calls[0]?.[0]).toBe("CORE-1");
    expect(posted.mock.calls[0]?.[1]).toEqual({ ask_id: "ask-1", body: "Shipped on Friday." });
    expect(posted.mock.calls[0]?.[2].key).toBe(key);
    await act(async () => landed.resolve({ ...reply, body: "Shipped on Friday." }));
    await waitFor(() => expect(screen.queryByText(S4_REPLY)).toBeNull());
    expect(screen.queryByTestId("pending-writes")).toBeNull();
  } finally {
    second.unmount();
    writes.clear();
  }
});

// A reply a reload interrupted after its request went out may have been posted: the composer
// drawn for its ask says Dispatch has not confirmed it, as plain text, beside one Pending
// changes row of the same write with no alert of its own, and its Retry goes under the reply's own
// key, which takes both away once it lands.
test("unknown outcome: a reply a reload interrupted after its request went out says Dispatch has not confirmed it beside one Pending changes row with no alert, and its Retry keeps its key", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const before = signedInClient();
  const first = render(replyPage(before));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await pressReply(first, "Shipped on Friday.");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    key = posted.mock.calls[0]?.[2].key ?? "";
    kept = keptWriteOf(key);
    expect(kept.carried).toBe("POST");
    expect(kept.subject).toBe("reply:ask-1");
  } finally {
    first.unmount();
    writesOf(before).clear();
  }

  const { client, writes } = reloadWith(key, kept);
  const second = render(replyPage(client));
  try {
    const note = await screen.findByText(S3_REPLY);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("status")).toBeNull();
    const corner = screen.getByTestId("pending-writes");
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(within(corner).getByText(/^Not confirmed: Reply on /)).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();
    const landed = Promise.withResolvers<Comment>();
    posted.mockImplementation(() => landed.promise);
    await userEvent
      .setup()
      .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
    expect(posted.mock.calls[1]?.[2].key).toBe(key);
    await act(async () => landed.resolve({ ...reply, body: "Shipped on Friday." }));
    await waitFor(() => expect(screen.queryByText(S3_REPLY)).toBeNull());
    expect(screen.queryByTestId("pending-writes")).toBeNull();
    expect(writes.rows()).toEqual([]);
  } finally {
    second.unmount();
    writes.clear();
  }
});

// A kept reply the composer made again is the composer's own send in all but name while it is
// out: the field is held (read-only, `aria-disabled`, never `disabled`, as for the composer's own
// send) and Reply says Replying… and takes no press, so the same words never go out a second time
// under a new key.
test("a kept reply's Retry holds the composer as Replying… while it is out, and Reply sends nothing more", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const before = signedInClient();
  const first = render(replyPage(before));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await pressReply(first, "Shipped on Friday.");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    key = posted.mock.calls[0]?.[2].key ?? "";
    kept = keptWriteOf(key);
  } finally {
    first.unmount();
    writesOf(before).clear();
  }

  const { client, writes } = reloadWith(key, kept);
  const second = render(replyPage(client));
  try {
    const user = userEvent.setup();
    const note = await screen.findByText(S3_REPLY);
    expect(screen.queryByRole("alert")).toBeNull();
    const landed = Promise.withResolvers<Comment>();
    posted.mockImplementation(() => landed.promise);
    await user.click(
      within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" })
    );
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
    expect(posted.mock.calls[1]?.[2].key).toBe(key);

    const field = screen.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
    await waitFor(() => expect(field).toHaveAttribute("aria-disabled", "true"));
    expect(field.readOnly).toBe(true);
    const busy = screen.getByRole("button", { name: "Replying…" });
    expect(busy).toHaveAttribute("aria-disabled", "true");
    await user.click(busy);
    expect(posted).toHaveBeenCalledTimes(2);

    await act(async () => landed.resolve({ ...reply, body: "Shipped on Friday." }));
    await waitFor(() => expect(screen.getByRole("button", { name: "Reply" })).toBeInTheDocument());
    expect(posted).toHaveBeenCalledTimes(2);
    expect(writes.rows()).toEqual([]);
  } finally {
    second.unmount();
    writes.clear();
  }
});

// A Retry pressed on the composer's own kept reply is a press in the page: where Dispatch refuses
// it, the composer keeps its note of the reply, which says Dispatch's refusal as the one alert,
// inside the composer, while Pending changes still names the write with no alert of its own
// (b-c-refused-retry).
test("a kept reply's refused own Retry is the composer's one alert, in Dispatch's words, and no alert of Pending changes", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const before = signedInClient();
  const first = render(replyPage(before));
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await pressReply(first, "Shipped on Friday.");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    key = posted.mock.calls[0]?.[2].key ?? "";
    kept = keptWriteOf(key);
  } finally {
    first.unmount();
    writesOf(before).clear();
  }

  const { client, writes } = reloadWith(key, kept);
  const second = render(replyPage(client));
  try {
    const thread = second.getByTestId(`thread-${answeredAsk.id}`);
    const composer = within(thread).getByRole("textbox", { name: "Reply" }).closest("form");
    if (composer === null) throw new Error("the reply composer draws no form");
    // Reply and its notice stand in this thread's footer, outside the form they belong to.
    const controls = thread.nextElementSibling;
    if (!(controls instanceof HTMLElement)) throw new Error("the reply thread draws no controls");
    const send = within(controls).getByRole("button", { name: "Reply" });
    expect(composer.id).not.toBe("");
    expect(send).toHaveAttribute("form", composer.id);
    const note = await screen.findByText(S3_REPLY);
    expect(controls).toContainElement(note);
    expect(screen.queryByRole("alert")).toBeNull();
    const refused = Promise.withResolvers<never>();
    posted.mockImplementation(() => refused.promise);
    await userEvent
      .setup()
      .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
    expect(posted.mock.calls[1]?.[2].key).toBe(key);
    const words = "the reply cannot be posted";
    await act(async () => {
      refused.reject(new ApiError(422, { code: "COMMENT_INVALID", error: words }));
    });
    await waitFor(() => expect(screen.getAllByRole("alert")).toHaveLength(1));
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toContain(words);
    expect(controls).toContainElement(alert);
    const corner = screen.getByTestId("pending-writes");
    expect(corner).not.toContainElement(alert);
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(
      within(corner).getByText(/^Not saved: Reply on .* — the reply cannot be posted$/)
    ).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();
  } finally {
    second.unmount();
    writes.clear();
  }
});
