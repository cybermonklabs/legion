import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { correction, correctionFeed, DELETION, EDITED_AT } from "../../__tests__/correction-feed";
import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { answerIssueComments } from "../../__tests__/send-answers";
import {
  answerStoppedRolePicker,
  KEPT_ROLE_ROW,
  stoppedReviewerRow,
} from "../../__tests__/stopped-role-picker";
import { ApiError, api } from "../../api/client";
import { useEventFeed } from "../../api/event-feed";
import { askThreadQuery, whoAmIQuery } from "../../api/queries";
import type {
  Ask,
  AskRead,
  Comment,
  CreateCommentInput,
  IssueAskRow,
  MyReplyRow,
} from "../../api/types";
import { InboxOpenGenerationContext, InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import * as routes from "../refs/routes";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import { AskThread, type AskThreadQuery, useUnsentReply } from "./AskThread";
import { threadOwner } from "./list-row";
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
    // The byline is the reply's last line, under its body.
    await waitFor(() => expect(corrected.textContent).toContain("Holding until Friday."));
    expect(corrected.lastElementChild?.textContent).toMatch(/^alice · .+ · edited$/);
    await waitFor(() => expect(kept.textContent).toContain("Agreed."));
    expect(kept.lastElementChild?.textContent).toMatch(/^alice · /);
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
    expect(row()?.lastElementChild?.textContent).toMatch(/^alice · .+ · edited$/);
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

// The reply is a comment of the ask's issue (`askCommentRequest`), so its mention of the issue's
// own role nobody holds is kept for the role's next session (`keptForIssueRole` in the Go API):
// the picker's row says so, as every box that writes a comment of the issue does.
test("the reply box says a mention of the issue's stopped role waits for its next session", async () => {
  const restore = answerStoppedRolePicker();
  const view = render(replyPage(signedInClient()));
  try {
    const field = view.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
    const row = await stoppedReviewerRow(userEvent.setup(), field);
    expect(row).toContain(KEPT_ROLE_ROW);
    expect(row).not.toContain("not told");
  } finally {
    view.unmount();
    restore();
  }
});

// A reply goes as the reader wrote it, so the indented code it opens with stays code, and its
// landing lets the ask's draft go, since the draft is the very text it sent. A box of whitespace
// alone sends nothing.
test("a reply goes as written and its landing empties the box, and whitespace alone sends nothing", async () => {
  const posted = answerIssueComments().mockImplementation(async (_issueKey, input) => ({
    ...reply,
    body: input.body ?? "",
  }));
  const client = signedInClient();
  const view = render(replyPage(client));
  const box = () => view.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
  try {
    await pressReply(view, " \n\t\n ");
    await userEvent.setup().clear(box());
    await pressReply(view, "\n    code\n1) b  \n");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    expect(posted.mock.calls.map(([issueKey, input]) => [issueKey, input])).toEqual([
      ["CORE-1", { ask_id: "ask-1", body: "\n    code\n1) b  \n" }],
    ]);
    await waitFor(() => expect(box().value).toBe(""));
  } finally {
    view.unmount();
    writesOf(client).clear();
  }
});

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

// The build before this one sent a reply trimmed, so a reply it kept carries the reader's draft
// trimmed. A reload of this build that lands its Retry lets the draft go all the same: the draft
// and the text sent are each read without whitespace at their ends.
test("a reply the build before kept, which it sent trimmed, lets its draft go once its Retry lands", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const before = signedInClient();
  const first = render(replyPage(before));
  const draft = "Shipped on Friday.\n";
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await pressReply(first, draft);
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    key = posted.mock.calls[0]?.[2].key ?? "";
    const own = keptWriteOf(key);
    const request = own.request as { body: CreateCommentInput };
    kept = { ...own, request: { ...request, body: { ...request.body, body: draft.trim() } } };
  } finally {
    first.unmount();
    writesOf(before).clear();
  }

  const { client, writes } = reloadWith(key, kept);
  const second = render(replyPage(client));
  try {
    const note = await screen.findByText(S3_REPLY);
    const field = screen.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
    expect(field.value).toBe(draft);
    const landed = Promise.withResolvers<Comment>();
    posted.mockImplementation(() => landed.promise);
    await userEvent
      .setup()
      .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
    expect(posted.mock.calls[1]?.[1]).toEqual({ ask_id: "ask-1", body: draft.trim() });
    await act(async () => landed.resolve({ ...reply, body: draft.trim() }));
    await waitFor(() => expect(field.value).toBe(""));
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
    const note = await screen.findByText(S3_REPLY);
    const composer = screen.getByRole("textbox", { name: "Reply" }).closest("form");
    if (composer === null) throw new Error("the reply composer draws no form");
    expect(composer).toContainElement(note);
    expect(screen.queryByRole("alert")).toBeNull();
    const refused = Promise.withResolvers<never>();
    posted.mockImplementation(() => refused.promise);
    await userEvent
      .setup()
      .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
    const words = "the reply cannot be posted";
    await act(async () => {
      refused.reject(new ApiError(422, { code: "COMMENT_INVALID", error: words }));
    });
    await waitFor(() => expect(screen.getAllByRole("alert")).toHaveLength(1));
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toContain(words);
    expect(composer).toContainElement(alert);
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

/** A thread of `count` unread replies to `answeredAsk`, oldest first, as its read answered at
 *  `at`: unread, so the fold keeps every one in view, as an Inbox row's thread does. */
function longThread(
  count: number,
  at = 1,
  body = (index: number) => `Reply ${index}.`
): { thread: AskThreadQuery; unread: Set<string> } {
  const replies = Array.from({ length: count }, (_, index) => ({
    ...reply,
    body: body(index),
    created_at: `2026-09-09T02:${String(Math.floor(index / 60)).padStart(2, "0")}:${String(index % 60).padStart(2, "0")}Z`,
    id: `comment-${index}`,
  }));
  return {
    thread: { data: { ...read, replies }, dataUpdatedAt: at } as unknown as AskThreadQuery,
    unread: new Set(replies.map(({ id }) => id)),
  };
}

/** `view`'s thread as a page outside the Inbox draws it, opened at the reply `current`. */
function longThreadPage(view: { thread: AskThreadQuery; unread: Set<string> }, current?: string) {
  return (
    <MemoryRouter>
      <QueryClientProvider client={new QueryClient()}>
        <AskThread
          ask={answeredAsk}
          currentReplyId={current}
          order="oldest"
          showComposer={false}
          thread={view.thread}
          unread={view.unread}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** `view`'s thread as the Inbox draws its selected result, opened at the reply `current`. */
function drawLong(view: { thread: AskThreadQuery; unread: Set<string> }, current?: string) {
  return (
    <InboxOpenPaintScope threadId={answeredAsk.id}>
      {longThreadPage(view, current)}
    </InboxOpenPaintScope>
  );
}

const drawnReplies = (container: HTMLElement) => container.querySelectorAll("[data-reply]").length;
const laterPlace = (container: HTMLElement) => container.querySelector("[data-inbox-open-later]");

test("a thread of hundreds of replies draws its first 40, then the rest below them in the frames after", async () => {
  const view = render(drawLong(longThread(200)));
  try {
    expect(drawnReplies(view.container)).toBe(40);
    expect(laterPlace(view.container)).not.toBeNull();
    const first = view.container.querySelector("[data-reply]");
    await waitFor(() => expect(drawnReplies(view.container)).toBe(200));
    expect(laterPlace(view.container)).toBeNull();
    expect(view.container.querySelector("[data-reply]")).toBe(first);
  } finally {
    view.unmount();
  }
});

for (const [input, fire] of [
  ["End", () => window.dispatchEvent(new KeyboardEvent("keydown", { key: "End" }))],
  [
    "Control+F",
    () => window.dispatchEvent(new KeyboardEvent("keydown", { ctrlKey: true, key: "f" })),
  ],
  ["a wheel", () => window.dispatchEvent(new WheelEvent("wheel", { deltaY: 100 }))],
  ["a press", () => window.dispatchEvent(new PointerEvent("pointerdown"))],
] as const) {
  test(`${input} before the rest of a long thread is drawn draws every reply in its own listener`, () => {
    const view = render(drawLong(longThread(200)));
    try {
      expect(drawnReplies(view.container)).toBe(40);
      act(fire);
      expect(drawnReplies(view.container)).toBe(200);
      expect(laterPlace(view.container)).toBeNull();
    } finally {
      view.unmount();
    }
  });
}

// A wheel or touch heard passively lets the browser scroll first, onto the place of the replies
// still to draw, for as long as their draw runs.
test.each([
  { place: "in a scroller", ownScroller: true },
  { place: "with no scroller of its own", ownScroller: false },
])(
  "a long thread $place holds a wheel's scroll until every reply is drawn, then stops listening",
  ({ ownScroller }) => {
    const staged = ["pointerdown", "touchstart", "wheel"];
    const heard: { on: string; type: string; passive: boolean | undefined }[] = [];
    const listening = new Map<string, Set<EventListenerOrEventListenerObject>>();
    const host = document.createElement("div");
    if (ownScroller) host.setAttribute("data-inbox-pane-scroller", "");
    document.body.append(host);
    const record = (target: EventTarget, on: string) => {
      const own = ["addEventListener", "removeEventListener"].map(
        (name) => [name, Object.getOwnPropertyDescriptor(target, name)] as const
      );
      const add = target.addEventListener.bind(target);
      const remove = target.removeEventListener.bind(target);
      target.addEventListener = (type, listener, options) => {
        const capturing = typeof options === "object" && options.capture === true;
        if (listener !== null && capturing && staged.includes(type)) {
          heard.push({ on, passive: options.passive, type });
          listening.set(type, (listening.get(type) ?? new Set()).add(listener));
        }
        add(type, listener, options);
      };
      target.removeEventListener = (type, listener, options) => {
        if (listener !== null) listening.get(type)?.delete(listener);
        remove(type, listener, options);
      };
      return () => {
        for (const [name, descriptor] of own) {
          if (descriptor === undefined) Reflect.deleteProperty(target, name);
          else Object.defineProperty(target, name, descriptor);
        }
      };
    };
    const restore = [record(window, "window"), record(host, "scroller")];
    const view = render(drawLong(longThread(200)), { container: host });
    const scroller = ownScroller ? host : window;
    try {
      expect(drawnReplies(host)).toBe(40);
      expect(heard.filter(({ on }) => on !== (ownScroller ? "scroller" : "window"))).toEqual([]);
      expect(Object.fromEntries(heard.map(({ type, passive }) => [type, passive]))).toEqual({
        pointerdown: true,
        touchstart: false,
        wheel: false,
      });
      const wheel = new WheelEvent("wheel", { bubbles: true, cancelable: true, deltaY: 100 });
      act(() => {
        scroller.dispatchEvent(wheel);
      });
      expect(drawnReplies(host)).toBe(200);
      expect(wheel.defaultPrevented).toBe(false);
      const still = [...listening]
        .filter(([, listeners]) => listeners.size > 0)
        .map(([type]) => type);
      expect(still, "the staging still listens with every reply drawn").toEqual([]);
    } finally {
      view.unmount();
      for (const undo of restore) undo();
      host.remove();
    }
  }
);

test("a key that only moves to another row draws no more of a long thread", () => {
  const view = render(drawLong(longThread(200)));
  try {
    act(() => window.dispatchEvent(new KeyboardEvent("keydown", { key: "j" })));
    expect(drawnReplies(view.container)).toBe(40);
  } finally {
    view.unmount();
  }
});

test("a scroll that brings the place of the rest within two screens draws every reply in its own listener", () => {
  let laterTop = 3 * window.innerHeight;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (!this.matches("[data-inbox-open-later]")) return new DOMRect();
    return new DOMRect(0, laterTop, 600, 400);
  });
  const view = render(drawLong(longThread(200)));
  try {
    act(() => window.dispatchEvent(new Event("scroll")));
    expect(drawnReplies(view.container)).toBe(40);
    laterTop = 1.5 * window.innerHeight;
    act(() => window.dispatchEvent(new Event("scroll")));
    expect(drawnReplies(view.container)).toBe(200);
    expect(laterPlace(view.container)).toBeNull();
  } finally {
    view.unmount();
    rect.mockRestore();
  }
});

test("opening the fold over a long thread's earlier replies draws every reply under it too", () => {
  const { thread, unread } = longThread(200);
  const view = render(drawLong({ thread, unread: new Set([...unread].slice(10)) }));
  try {
    expect(drawnReplies(view.container)).toBe(40);
    const fold = screen.getByRole("button", { name: "Show 10 earlier replies" });
    // A click with no press before it, as a key's activation makes, so only the fold draws.
    act(() => fold.click());
    expect(drawnReplies(view.container)).toBe(200);
    expect(laterPlace(view.container)).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a new answer of a long thread's read draws every reply at once", () => {
  const view = render(drawLong(longThread(200, 1)));
  try {
    expect(drawnReplies(view.container)).toBe(40);
    view.rerender(drawLong(longThread(201, 2)));
    expect(drawnReplies(view.container)).toBe(201);
  } finally {
    view.unmount();
  }
});

test("a reply a link names past the first 40 is drawn with the 40 after it", () => {
  const view = render(drawLong(longThread(200), "comment-60"));
  try {
    expect(drawnReplies(view.container)).toBe(101);
    expect(
      view.container.querySelector('[data-reply][aria-current="true"]')?.textContent
    ).toContain("Reply 60.");
  } finally {
    view.unmount();
  }
});

/** A reply of about 6,500 characters, the average of the production seed's longest comment
 *  thread, whose last words say it was drawn whole. */
const longBody = (index: number) =>
  `Reply ${index} begins. ${"Words of a long reply. ".repeat(280)}Reply ${index} ends.`;

test("a thread of long replies draws in its first commit only the few that fill two screens, each whole", () => {
  // No later frame runs, so what is drawn is the first commit's.
  const frames = spyOn(window, "requestAnimationFrame").mockImplementation(() => 0);
  const view = render(drawLong(longThread(60, 1, longBody)));
  try {
    // Text 14 px on 20 px lines, about 7 px a character, fills a screen of the widest layout
    // (1440 × 900) with at most 205 × 45 ≈ 9,200 characters: three replies of 6,500 are the fewest
    // that fill two.
    const drawn = [...view.container.querySelectorAll("[data-reply]")];
    expect(drawn).toHaveLength(3);
    for (const [index, drawnReply] of drawn.entries()) {
      expect(drawnReply.textContent).toContain(`Reply ${index} ends.`);
    }
    expect(laterPlace(view.container)).not.toBeNull();
  } finally {
    view.unmount();
    frames.mockRestore();
  }
});

test("a thread of short replies the first draw leaves short of the view draws more before its first paint", () => {
  const frames = spyOn(window, "requestAnimationFrame").mockImplementation(() => 0);
  // Each drawn reply stands a hundredth of the window tall from its top, and the place of the
  // rest under them: the view needs 100 replies.
  const replyHeight = window.innerHeight / 100;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (!this.matches("[data-inbox-open-later]")) return new DOMRect();
    return new DOMRect(0, drawnReplies(document.body) * replyHeight, 600, 400);
  });
  const view = render(drawLong(longThread(200)));
  try {
    expect(drawnReplies(view.container)).toBeGreaterThanOrEqual(100);
    expect(drawnReplies(view.container)).toBeLessThan(200);
    const place = laterPlace(view.container);
    if (place === null) throw new Error("the thread drew every reply");
    expect(place.getBoundingClientRect().top).toBeGreaterThanOrEqual(window.innerHeight);
  } finally {
    view.unmount();
    rect.mockRestore();
    frames.mockRestore();
  }
});

test("a reply a link names in a thread of long replies is drawn with the few after it that fill two screens", () => {
  const frames = spyOn(window, "requestAnimationFrame").mockImplementation(() => 0);
  const view = render(drawLong(longThread(60, 1, longBody), "comment-30"));
  try {
    // The 31 replies through the one named, and the three after it that fill two screens.
    expect(drawnReplies(view.container)).toBe(34);
    expect(
      view.container.querySelector('[data-reply][aria-current="true"]')?.textContent
    ).toContain("Reply 30 ends.");
    expect(laterPlace(view.container)).not.toBeNull();
  } finally {
    view.unmount();
    frames.mockRestore();
  }
});

test("each later frame of a thread of long replies draws only the few more that fill two screens", () => {
  const frames = new Map<number, FrameRequestCallback>();
  let requested = 0;
  const request = spyOn(window, "requestAnimationFrame").mockImplementation((callback) => {
    requested += 1;
    frames.set(requested, callback);
    return requested;
  });
  const cancel = spyOn(window, "cancelAnimationFrame").mockImplementation((id) => {
    frames.delete(id);
  });
  const frame = () =>
    act(() => {
      const due = [...frames.values()];
      frames.clear();
      for (const callback of due) callback(performance.now());
    });
  const view = render(drawLong(longThread(60, 1, longBody)));
  try {
    expect(drawnReplies(view.container)).toBe(3);
    const first = view.container.querySelector("[data-reply]");
    if (first === null) throw new Error("the first draw holds no reply");
    frame();
    expect(drawnReplies(view.container)).toBe(6);
    frame();
    const drawn = [...view.container.querySelectorAll("[data-reply]")];
    expect(drawn).toHaveLength(9);
    expect(drawn[0]).toBe(first);
    for (const [index, drawnReply] of drawn.entries()) {
      expect(drawnReply.textContent).toContain(`Reply ${index} ends.`);
    }
  } finally {
    view.unmount();
    request.mockRestore();
    cancel.mockRestore();
  }
});

/** A long thread as the Inbox draws it in generation `generation`: its selected result, or a
 *  thread the pane draws beside the selected one. */
function drawInInbox(
  view: { thread: AskThreadQuery; unread: Set<string> },
  generation: string,
  selected: boolean
) {
  return (
    <InboxOpenGenerationContext value={generation}>
      <InboxOpenPaintScope threadId={selected ? answeredAsk.id : undefined}>
        {longThreadPage(view)}
      </InboxOpenPaintScope>
    </InboxOpenGenerationContext>
  );
}

// A long thread drawn whole beside the selected result, as a decision block's card beside the
// selected decision in one document, builds every body again once it is selected: it draws from
// its first screens again instead, and the rest frame by frame.
test("a long thread drawn whole draws from its first screens again when selected anew, and nothing again when left", async () => {
  const thread = longThread(200);
  const view = render(drawInInbox(thread, "1", true));
  try {
    await waitFor(() => expect(drawnReplies(view.container)).toBe(200));
    const first = view.container.querySelector("[data-reply]");
    view.rerender(drawInInbox(thread, "2", false));
    expect(drawnReplies(view.container)).toBe(200);
    view.rerender(drawInInbox(thread, "3", true));
    expect(drawnReplies(view.container)).toBe(40);
    expect(laterPlace(view.container)).not.toBeNull();
    expect(view.container.querySelector("[data-reply]")).toBe(first);
    await waitFor(() => expect(drawnReplies(view.container)).toBe(200));
    expect(laterPlace(view.container)).toBeNull();
  } finally {
    view.unmount();
  }
});

/** The inputs the staging of a long thread listens for, on the window or on its scroller. */
const STAGING_INPUTS = ["keydown", "pointerdown", "scroll", "touchstart", "wheel"];

// A page outside the Inbox draws an ask's thread whole, with no place of replies still to draw
// and none of the staging's listeners, which would make every wheel, touch and key on the page a
// draw of the rest.
test("a long thread outside the Inbox draws every reply in its first commit and listens to no input on the window", () => {
  // No later frame runs, so what is drawn is the first commit's.
  const frames = spyOn(window, "requestAnimationFrame").mockImplementation(() => 0);
  const target: EventTarget = window;
  const own = Object.getOwnPropertyDescriptor(target, "addEventListener");
  const add = target.addEventListener.bind(target);
  const heard: string[] = [];
  target.addEventListener = (type, listener, options) => {
    heard.push(type);
    add(type, listener, options);
  };
  const view = render(longThreadPage(longThread(200)));
  try {
    expect(drawnReplies(view.container)).toBe(200);
    expect(laterPlace(view.container)).toBeNull();
    expect(heard.filter((type) => STAGING_INPUTS.includes(type))).toEqual([]);
  } finally {
    view.unmount();
    if (own === undefined) Reflect.deleteProperty(target, "addEventListener");
    else Object.defineProperty(target, "addEventListener", own);
    frames.mockRestore();
  }
});

// The Inbox open's browser rows find each reply of the selected result's thread by its id; a page
// outside the Inbox draws no such mark.
test("each reply names its id inside an Inbox scope, and none outside it", () => {
  const inbox = render(drawLong(longThread(3)));
  const page = render(longThreadPage(longThread(3)));
  try {
    expect(drawnReplies(page.container)).toBe(3);
    expect(
      [inbox.container, page.container].map((container) =>
        [...container.querySelectorAll("[data-inbox-ask-reply]")].map((reply) =>
          reply.getAttribute("data-inbox-ask-reply")
        )
      )
    ).toEqual([["comment-0", "comment-1", "comment-2"], []]);
  } finally {
    inbox.unmount();
    page.unmount();
  }
});

// The thread says whether it holds a reply that was not sent, from the draft its own composer
// writes at each keystroke, and draws every reply it shows: it reads only the text it says, so a
// keystroke draws it again only when that text changes.
test("the thread's read of its unsent reply draws again only when that text changes, not at each keystroke", () => {
  const drawn: string[] = [];
  function Thread({ ask }: { ask: Ask }): ReactNode {
    drawn.push(useUnsentReply(ask));
    return null;
  }
  const view = render(<Thread ask={answeredAsk} />);
  for (const typed of ["S", "Sh", "Shi", "Ship"]) {
    act(() => setReplyDraft(answeredAsk.id, { text: typed, writtenSettled: true }));
  }
  view.rerender(<Thread ask={{ ...answeredAsk, answer: null, state: "open" }} />);
  act(() => setReplyDraft(answeredAsk.id, { text: "Ship it", writtenSettled: true }));
  expect(drawn).toEqual(["", "Ship", "Ship it"]);
});

// The Inbox's reading column draws an ask's whole thread, and the column draws again whenever the
// thread's row is read again - a reply elsewhere, a read mark, a row added above it - and the read
// hands back the row's unchanged issue as a new object of the same value. A reply already on
// screen is not drawn again then, since a long thread drawn whole at each read holds the page
// while it draws.
test("a thread row read again with its issue unchanged draws none of the thread's replies again", () => {
  const row = {
    issue: { key: "CORE-1", title: "Ship it" },
    kind: "ask",
    last_reply_at: "2026-09-09T02:00:00Z",
    thread_id: answeredAsk.id,
  } as unknown as MyReplyRow;
  const replies = ["comment-1", "comment-2", "comment-3"].map((id) => ({
    ...reply,
    body: "Looks right.",
    id,
  }));
  const thread = { data: { ...read, replies } } as unknown as AskThreadQuery;
  const drawnReplies = spyOn(routes, "itemRoute");
  const queryClient = new QueryClient();
  const page = (shown: MyReplyRow) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskThread
          ask={answeredAsk}
          order="oldest"
          showComposer={false}
          thread={thread}
          threadOn={threadOwner(shown)}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(page(row));
  try {
    // The newest two show; the oldest is folded behind its control.
    const shown = view.container.querySelectorAll("[data-reply]").length;
    expect(shown).toBe(2);
    expect(drawnReplies).toHaveBeenCalledTimes(shown);
    const readAgain = { ...row, issue: { key: "CORE-1", title: "Ship it" } };
    view.rerender(page({ ...readAgain, last_reply_at: "2026-09-09T03:00:00Z" } as MyReplyRow));
    expect(drawnReplies).toHaveBeenCalledTimes(shown);
  } finally {
    view.unmount();
    drawnReplies.mockRestore();
  }
});
