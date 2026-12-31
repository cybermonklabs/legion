import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { correction, correctionFeed, DELETION, EDITED_AT } from "../../__tests__/correction-feed";
import { pressHeld } from "../../__tests__/held-press";
import { details } from "../../__tests__/issue-picks";
import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { answerIssueComments } from "../../__tests__/send-answers";
import {
  answerStoppedRolePicker,
  KEPT_ROLE_ROW,
  stoppedReviewerRow,
} from "../../__tests__/stopped-role-picker";
import { ApiError, api } from "../../api/client";
import { useEventFeed } from "../../api/event-feed";
import { askThreadQuery, issueQuery, whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type {
  Ask,
  AskRead,
  Comment,
  CreateCommentInput,
  IssueAskRow,
  MyReplyRow,
} from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { askQuery } from "../refs/reference-target";
import * as routes from "../refs/routes";
import { KeptWrites } from "../writes/KeptWrites";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import { AskThread, type AskThreadQuery, useUnsentReply } from "./AskThread";
import { threadOwner } from "./list-row";
import { setReplyDraft } from "./reply-drafts";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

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

const designAsk: Ask = {
  ...answeredAsk,
  answer: null,
  id: "ask-design",
  question: "Which way round?",
  state: "open",
};

test("an Inbox reply's `#q2` names the question of the document its comment is anchored to", async () => {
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
  const thread = {
    data: { ...read, replies: [{ ...reply, question_document: "artifact-design" }] },
  } as unknown as AskThreadQuery;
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
    expect(getReferenceQuestions.mock.calls).toEqual([["artifact", "artifact-design"]]);
    expect(listIssueAsks).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getReferenceQuestions.mockRestore();
    listIssueAsks.mockRestore();
  }
});

test("a deleted reply in an ask thread reads as deleted and gives no part of its body", async () => {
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
    await waitFor(() => expect(corrected.textContent).toContain("Holding until Friday."));
    expect(corrected.lastElementChild?.textContent).toMatch(/^alice · .+ · edited$/);
    await waitFor(() => expect(kept.textContent).toContain("Agreed."));
    expect(kept.lastElementChild?.textContent).toMatch(/^alice · /);
    expect(kept.textContent).not.toContain("edited");
  } finally {
    view.unmount();
  }
});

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

test.each([
  ["Reply keeps the focus while the reply is sent", "button", "{Enter}"],
  [
    "a modified Enter in the Reply box keeps the focus in the box while the reply is sent",
    "textbox",
    "{Control>}{Enter}{/Control}",
  ],
] as const)("%s", async (_title, role, press) => {
  const user = userEvent.setup();
  const body = "Still worth a look.";
  const answer = Promise.withResolvers<Comment>();
  const sent: CreateCommentInput[] = [];
  answerIssueComments().mockImplementation((_issueKey, input) => {
    sent.push(input);
    return answer.promise;
  });
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const thread = { data: { ...read, replies: [] } } as unknown as AskThreadQuery;
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskThread ask={answeredAsk} order="oldest" thread={thread} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await user.click(view.getByRole("textbox", { name: "Reply" }));
    await user.paste(body);
    await pressHeld(user, view.getByRole(role, { name: "Reply" }), {
      name: "Reply",
      press,
      sent: () => sent.length,
    });
    expect(view.getByRole("button", { name: "Replying…" })).toBeInTheDocument();
  } finally {
    await act(async () => answer.resolve({ ...reply, body }));
    view.unmount();
    queryClient.clear();
  }
});

const S3_REPLY =
  "Dispatch has not confirmed your reply: it may have been posted. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be posted twice.";
const S4_REPLY =
  "Not sent: this page was closed before your reply went out. Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be posted twice.";

function replyPage(client: QueryClient, extra?: ReactNode): ReactNode {
  const thread = { data: { ...read, replies: [] } } as unknown as AskThreadQuery;
  return (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
        <AskThread ask={answeredAsk} order="oldest" thread={thread} />
        {extra}
      </QueryClientProvider>
    </MemoryRouter>
  );
}

async function pressReply(view: RenderResult, text: string): Promise<void> {
  const user = userEvent.setup();
  await user.click(view.getByRole("textbox", { name: "Reply" }));
  await user.paste(text);
  await user.click(view.getByRole("button", { name: "Reply" }));
}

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

test("nothing went out: a reply a reload interrupted before its request went out says Not sent beside one Pending changes row with no alert, and its Retry sends it", async () => {
  const posted = answerIssueComments().mockResolvedValue(reply);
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

test("a kept reply hides its question after refusal and restores it after a fresh read", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const before = signedInClient();
  const first = render(replyPage(before));
  const text = "Reader's separate reply.";
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    await pressReply(first, text);
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    key = posted.mock.calls[0]?.[2].key ?? "";
    kept = keptWriteOf(key);
  } finally {
    first.unmount();
    writesOf(before).clear();
  }

  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  sessionStorage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({ ...kept, state: { refusal: { kind: "stopped" }, status: "refused" } })
  );
  const writes = writesOf(client);
  writes.resume("alice");
  const readAsk = spyOn(api, "getAsk").mockResolvedValue(read);
  const query = { ...askThreadQuery("ask-1"), staleTime: 0 };
  const view = render(
    <QueryClientProvider client={client}>
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  try {
    await act(async () => {
      await client.fetchQuery(query);
    });
    expect(view.getByText(/^Not confirmed: Reply on “Should this ship\?”/)).toBeInTheDocument();
    const retry = view.getByRole("button", { name: "Retry" });
    act(() => retry.focus());

    const outage = new ApiError(503, { error: "Unavailable" });
    readAsk.mockRejectedValueOnce(outage);
    await act(async () => {
      await expect(client.fetchQuery(query)).rejects.toBe(outage);
    });
    expect(view.getByText(/^Not confirmed: Reply on “Should this ship\?”/)).toBeInTheDocument();

    const denied = new ApiError(403, { error: "Forbidden" });
    readAsk.mockRejectedValueOnce(denied);
    await act(async () => {
      await expect(client.fetchQuery(query)).rejects.toBe(denied);
    });
    expect(await view.findByText(/^Not confirmed: Reply —/)).toBeInTheDocument();
    expect(view.queryByText(/Should this ship/)).toBeNull();
    expect(retry).toHaveFocus();
    const saved = keptWriteOf(key);
    expect(saved.request).toMatchObject({ body: { ask_id: "ask-1", body: text } });
    const reopened = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    reopened.setQueryData(whoAmIQuery().queryKey, {
      event_head: "0",
      kind: "user",
      login: "alice",
    });
    act(() => writes.clear());
    sessionStorage.setItem(`dispatch.write:${key}`, JSON.stringify(saved));
    const resumed = writesOf(reopened);
    resumed.resume("alice");
    try {
      view.rerender(
        <QueryClientProvider client={reopened}>
          <PendingWritesIndicator />
        </QueryClientProvider>
      );
      expect(view.getByText(/^Not confirmed: Reply —/)).toBeInTheDocument();
      expect(view.queryByText(/Should this ship/)).toBeNull();
      const resumedRetry = view.getByRole("button", { name: "Retry" });
      act(() => resumedRetry.focus());

      act(() => reopened.setQueryData(query.queryKey, read));
      readAsk.mockResolvedValueOnce({ ...read, ask: { ...read.ask, id: "other-ask" } });
      await act(async () => {
        await reopened.fetchQuery(askThreadQuery("other-ask"));
      });
      expect(view.getByText(/^Not confirmed: Reply —/)).toBeInTheDocument();

      await act(async () => {
        await reopened.fetchQuery({ ...askQuery("ask-1"), staleTime: 0 });
      });
      expect(
        await view.findByText(/^Not confirmed: Reply on “Should this ship\?”/)
      ).toBeInTheDocument();
      expect(resumedRetry).toHaveFocus();
      expect(keptWriteOf(key).request).toEqual(saved.request);
    } finally {
      act(() => resumed.clear());
      reopened.clear();
    }
  } finally {
    view.unmount();
    readAsk.mockRestore();
    writes.clear();
    client.clear();
  }
});

test("a kept reply hides its question when the owning issue refuses before the ask thread is read", async () => {
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  const denied = new ApiError(404, { code: "ISSUE_NOT_FOUND", error: "Issue not found" });
  const readIssue = spyOn(api, "getIssue").mockResolvedValue(details);
  const readAsk = spyOn(api, "getAsk").mockResolvedValue(read);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const view = render(replyPage(client, <KeptWrites />));
  try {
    await pressReply(view, "My own reply.");
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    const list = within(view.getByRole("region", { name: "Kept changes" }));
    expect(list.getByText("Reply on “Should this ship?”")).toBeInTheDocument();

    readIssue.mockRejectedValueOnce(denied);
    await act(async () => {
      await expect(client.fetchQuery({ ...issueQuery(details.key), staleTime: 0 })).rejects.toBe(
        denied
      );
    });
    expect(readAsk).not.toHaveBeenCalled();
    expect(list.getByText("Reply")).toBeInTheDocument();
    expect(list.queryByText(/Should this ship/)).toBeNull();

    await act(async () => {
      await client.fetchQuery(askThreadQuery(answeredAsk.id));
    });
    expect(list.getByText("Reply")).toBeInTheDocument();
    await act(async () => {
      await client.fetchQuery(issueQuery(details.key, true));
    });
    expect(list.getByText("Reply on “Should this ship?”")).toBeInTheDocument();
  } finally {
    view.unmount();
    readAsk.mockRestore();
    readIssue.mockRestore();
    writesOf(client).clear();
    client.clear();
  }
});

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
