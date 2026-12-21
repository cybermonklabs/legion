import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { hashKey, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ComponentProps, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import {
  endAsAReload,
  newQueryClient,
  STOPPED_NOTES,
  signedInAsReader,
} from "../../__tests__/draft-matrix-fixture";
import { jump, realClock } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { dwellOn, installIntersectionObserver } from "../../__tests__/intersection-observer";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { expectSameElements } from "../../__tests__/same-elements";
import { type WatchedScroll, watchScrolls } from "../../__tests__/scroll-box";
import { answerThreadReads } from "../../__tests__/send-answers";
import {
  heldDraftWords,
  sentRequest,
  stopReplySend,
  stopSend,
} from "../../__tests__/stop-late-write";
import { ApiError, api, commentBodyRequest } from "../../api/client";
import type { Comment } from "../../api/types";
import { heldSends } from "../conversation/held-sends";
import { saveCommentEdit } from "../conversation/send-request";
import { unsentDraftsOf } from "../conversation/unsent-drafts";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { seedUnread } from "../threads/replies-fixture";
import { KEPT_SEND_RESUME_MS } from "../writes/write-storage";
import { marginReplySendKey } from "./margin-context";
import { ThreadCard } from "./ThreadCard";
import type { Thread } from "./useMarginItems";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

function comment(
  id: string,
  body: string,
  createdAt: string,
  overrides: Partial<Comment> = {}
): Comment {
  return {
    anchor: {
      artifact_id: "artifact-1",
      block_id: null,
      mark_id: "mark-1",
      orphaned: false,
      quote: "selected text",
      version: 1,
    },
    ask_id: null,
    turn: null,
    author: { id: "alice", kind: "user" },
    body,
    created_at: createdAt,
    edited_at: null,
    id,
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    ...commentDeliveryFields(),
    ...overrides,
  };
}

const root = comment("root-1", "Root comment", "2026-09-10T00:00:00Z");
const reply = comment("reply-1", "First reply", "2026-09-10T00:01:00Z", {
  anchor: null,
  reply_to: root.id,
});

function thread(overrides: Partial<Thread> = {}): Thread {
  return {
    anchor: root.anchor,
    key: root.id,
    lastReplyAt: reply.created_at,
    replies: [reply],
    resolved: false,
    root: { comment: root, kind: "comment" },
    ...overrides,
  };
}

function listThread(): Thread {
  const listRoot = comment("root-1", "- first\n- second", "2026-09-10T00:00:00Z");
  return thread({ replies: [], root: { comment: listRoot, kind: "comment" } });
}

type EditableCardProps = Omit<
  ComponentProps<typeof ThreadCard>,
  "editingCommentId" | "onEditingChange" | "savingCommentEditId"
> &
  Partial<
    Pick<
      ComponentProps<typeof ThreadCard>,
      "editingCommentId" | "onEditingChange" | "savingCommentEditId"
    >
  >;

/** Owns the edit-in-progress id the way the margin does, so these tests drive the card alone. */
function EditableCard(props: EditableCardProps) {
  const [editingCommentId, setEditingCommentId] = useState<string>();
  return (
    <ThreadCard
      {...props}
      savingCommentEditId={props.savingCommentEditId}
      editingCommentId={props.editingCommentId ?? editingCommentId}
      onEditingChange={props.onEditingChange ?? setEditingCommentId}
    />
  );
}

function renderCard(
  currentThread = thread(),
  overrides: Partial<ComponentProps<typeof ThreadCard>> = {},
  queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  })
) {
  return render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <EditableCard
          actionFailure={undefined}
          artifactSlug="spec"
          expanded
          hovered={false}
          isClosed={false}
          onAction={() => {}}
          onEdit={async () => undefined}
          onRetryAction={() => {}}
          onToggle={() => {}}
          owner={{ key: "CORE-1", kind: "issue" }}
          pendingAction={false}
          thread={currentThread}
          viewerLogin="alice"
          {...overrides}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("an expanded comment thread renders flat replies and posts an inline reply to its root", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockResolvedValue({
    ...reply,
    body: "Second reply",
    id: "reply-2",
  });

  let view: RenderResult | undefined;
  try {
    view = renderCard();
    const card = screen.getByTestId(`margin-comment-${root.id}`);
    expect(card).toHaveAttribute("aria-expanded", "true");
    expect(card.querySelector(`[data-margin-item="${reply.id}"]`)).toBeNull();
    expect((await screen.findByText("First reply")).closest("li")?.style.marginLeft).toBe("0px");

    const composer = screen.getByRole("form", { name: "Comment composer" });
    await user.click(screen.getByLabelText("Reply"));
    await user.paste("Second reply");
    await user.keyboard("{Control>}{Enter}{/Control}");

    await waitFor(() =>
      expect(createComment).toHaveBeenCalledWith(
        "CORE-1",
        {
          body: "Second reply",
          reply_to: root.id,
        },
        keyedAttempt
      )
    );
    expect(composer.querySelector("blockquote")).toBeNull();
  } finally {
    view?.unmount();
    createComment.mockRestore();
  }
});

test("a margin reply that names a passage quotes it as its author's, or says it was removed", async () => {
  const bob = { id: "bob", kind: "user" } as const;
  const passage = {
    block_id: "b2",
    node: "comment/reply-1#b2",
    ref: "dispatch://CORE-1/comment/reply-1#b-b2",
    removed: false,
    text: "Beta.",
  };
  const nested = comment("reply-1", "Alpha.\n\nBeta.", "2026-09-10T00:01:00Z", {
    anchor: null,
    author: bob,
    reply_to: root.id,
  });
  // A reply's `reply_to` is the thread's root, while the passage it names is another reply's.
  const toNested = comment("reply-2", "Yes to that.", "2026-09-10T00:02:00Z", {
    anchor: null,
    reply_block: passage,
    reply_to: root.id,
  });
  const toRemoved = comment("reply-3", "And that?", "2026-09-10T00:03:00Z", {
    anchor: null,
    author: bob,
    reply_block: { ...passage, block_id: "b1", node: `comment/${root.id}#b1`, removed: true },
    reply_to: root.id,
  });
  const view = renderCard(thread({ replies: [nested, toNested, toRemoved] }));

  try {
    const row = async (body: string) => {
      const element = (await screen.findByText(body)).closest("li");
      if (element === null) throw new Error(`${body} has no reply row`);
      return element;
    };
    const yes = await row("Yes to that.");
    await waitFor(() => expect(yes).toHaveTextContent("Replying to bob's passage — Beta."));
    const removed = await row("And that?");
    expect(removed).toHaveTextContent("Replying to alice's passage — This passage was removed.");
    // A reply that names no passage carries no quote: the thread is its parent.
    expect((await row("Beta.")).textContent).not.toContain("Replying to");
  } finally {
    view.unmount();
  }
});

test("a collapsed preview flattens a list-only body onto one line with no nested <ul>", async () => {
  const view = renderCard(listThread(), { expanded: false });

  try {
    const preview = await within(view.container).findByText("first second");
    expect(preview.querySelector("ul")).toBeNull();
  } finally {
    view.unmount();
  }
});
test("a resolved comment thread names its resolver and exposes Reopen", async () => {
  const user = userEvent.setup();
  const onAction = spyOn({ call: () => {} }, "call");
  const resolvedRoot = comment("root-1", "Root comment", "2026-09-10T00:00:00Z", {
    resolved: true,
    resolved_at: "2026-09-10T00:02:00Z",
    resolved_by: { id: "bob", kind: "user" },
  });

  const view = renderCard(
    thread({ resolved: true, root: { comment: resolvedRoot, kind: "comment" } }),
    {
      onAction: onAction,
    }
  );
  try {
    expect(screen.getByText(/Resolved by bob/)).not.toBeNull();
    await user.click(screen.getByRole("button", { name: "Reopen" }));
    expect(onAction).toHaveBeenCalledWith("root-1", "reopen");
  } finally {
    view.unmount();
    onAction.mockRestore();
  }
});

// An agent's comment and an agent's resolution name it through `AgentName`: a link to its live
// conversation, with the service attribution as text after it. Following that link is not a
// click on the card, so it does not select the thread.
test("an agent author and resolver link to their live conversations", async () => {
  const user = userEvent.setup();
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const onSelect = jest.fn();
  const agent = {
    id: "legion-worker-session",
    kind: "session" as const,
    origin: { session_title: "Implementer" },
    service: "system:serviceaccount:legion:legion-worker",
  };
  const agentRoot = comment("root-1", "Root comment", "2026-09-10T00:00:00Z", {
    author: agent,
    resolved: true,
    resolved_at: "2026-09-10T00:02:00Z",
    resolved_by: agent,
  });
  const view = renderCard(
    thread({ replies: [], resolved: true, root: { comment: agentRoot, kind: "comment" } }),
    { onSelect }
  );
  try {
    const card = screen.getByTestId(`margin-comment-${root.id}`);
    expect(card).toHaveTextContent("Implementer (as legion/legion-worker) ·");
    expect(card).toHaveTextContent("Resolved by Implementer (as legion/legion-worker) ·");
    // The author, the resolver, and the thread composer's `Replying to <root author>`.
    expect(card).toHaveTextContent("Replying to Implementer (as legion/legion-worker)");
    const names = within(card).getAllByRole("link", { name: "Implementer" });
    expect(names.map((name) => name.getAttribute("href"))).toEqual([
      "/agents/legion-worker-session/live",
      "/agents/legion-worker-session/live",
      "/agents/legion-worker-session/live",
    ]);
    await user.click(names[0] as HTMLElement);
    expect(onSelect).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    listAgents.mockRestore();
  }
});

test("the author can edit a comment and an edited comment carries its marker", async () => {
  const user = userEvent.setup();
  // The margin's edit reads the comment's body with its ETag; this comment is not indexed, so the
  // save carries no block ids.
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue({
    answer: { blocks: [], body: root.body, id: root.id, indexed: false },
    etag: '"0"',
  });
  const saveCommentBody = spyOn(api, "saveCommentBody").mockResolvedValue(undefined);
  // The host's save wraps the request the press made, which it neither sees nor moves.
  const onEdit = spyOn(
    { call: async (_id: string, save: () => Promise<unknown>) => save() },
    "call"
  );
  const view = renderCard(undefined, { onEdit: onEdit });

  try {
    const rootEdit = within(screen.getByTestId(`margin-comment-${root.id}`)).getAllByRole(
      "button",
      { name: "Edit" }
    )[0];
    if (rootEdit === undefined) {
      throw new Error("The root comment has no Edit button.");
    }
    await user.click(rootEdit);
    // Save names itself once the comment-body read the editor is held to is in.
    expect(await screen.findByRole("button", { name: "Save" })).not.toBeNull();
    const field = screen.getByLabelText("Edit comment");
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Updated root");
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(saveCommentBody).toHaveBeenCalledWith(
        commentBodyRequest(root.id, { body: "Updated root" }, '"0"'),
        keyedAttempt
      )
    );
    expect(onEdit).toHaveBeenCalledWith(root.id, expect.any(Function));

    view.rerender(
      <QueryClientProvider client={new QueryClient()}>
        <EditableCard
          actionFailure={undefined}
          artifactSlug="spec"
          expanded
          hovered={false}
          isClosed={false}
          onAction={() => {}}
          onEdit={async () => undefined}
          onRetryAction={() => {}}
          onToggle={() => {}}
          owner={{ key: "CORE-1", kind: "issue" }}
          pendingAction={false}
          thread={thread({
            root: {
              comment: { ...root, body: "Updated root", edited_at: "2026-09-10T00:02:00Z" },
              kind: "comment",
            },
          })}
          viewerLogin="alice"
        />
      </QueryClientProvider>
    );
    expect(await screen.findByText("Updated root")).not.toBeNull();
    expect(screen.getByTestId(`margin-comment-${root.id}`)).toHaveTextContent("edited");
  } finally {
    view.unmount();
    onEdit.mockRestore();
    getCommentBody.mockRestore();
    saveCommentBody.mockRestore();
  }
});

test("a saving comment edit hides every Edit control across the card", () => {
  const idle = renderCard(undefined, { savingCommentEditId: undefined });
  try {
    expect(screen.getAllByRole("button", { name: "Edit" })).toHaveLength(2);
  } finally {
    idle.unmount();
  }

  const saving = renderCard(undefined, { savingCommentEditId: root.id });
  try {
    expect(screen.queryAllByRole("button", { name: "Edit" })).toHaveLength(0);
  } finally {
    saving.unmount();
  }
});

test("a different author never sees an Edit control", () => {
  const view = renderCard(undefined, { viewerLogin: "bob" });
  try {
    expect(screen.queryByRole("button", { name: "Edit" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a comment body with inline code renders it as <code>", async () => {
  const codeRoot = comment("root-1", "Run `npm install` first.", "2026-09-10T00:00:00Z");
  const view = renderCard(thread({ root: { comment: codeRoot, kind: "comment" } }));
  try {
    expect(await screen.findByText("npm install", { selector: "code" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("Escape with an empty inline reply collapses the thread", async () => {
  const user = userEvent.setup();
  let collapsed = false;
  const view = renderCard(undefined, {
    onToggle: () => {
      collapsed = true;
    },
  });
  try {
    await user.click(screen.getByLabelText("Reply"));
    await user.keyboard("{Escape}");
    expect(collapsed).toBe(true);
  } finally {
    view.unmount();
  }
});

/** A card its host opens and closes as the margin's list does: its toggle flips `expanded`. */
function ToggledCard(props: Omit<EditableCardProps, "expanded" | "onToggle">) {
  const [expanded, setExpanded] = useState(true);
  return (
    <EditableCard {...props} expanded={expanded} onToggle={() => setExpanded((open) => !open)} />
  );
}

/** The thread's reply send name, as the margin names it. */
const replyKey = marginReplySendKey(root.id);

/** What a refusal Dispatch gave says in the reply composer. */
const refusedText = "Couldn't send — the server is down";

/** What a send the reader stopped says in its composer at its own address, in a comment's words:
 *  Dispatch has not confirmed it, it may have been posted, and its Retry asks again under its own
 *  key. */
const stoppedText = STOPPED_NOTES.comment;

/** The thread's reply, as a stopped send answers it (`stopReplySend`). */
const rootReply = { actor: root.author, excerpt: "", id: root.id, parentKind: "comment" } as const;

// The editor's own close - Escape, then Discard of the question it asks over the edit, or Discard
// draft over a save the reader stopped - draws the comment again with its Edit: the focus goes to
// that Edit, the control that opened the editor, rather than to the page's body. The card is one
// component in each of its hosts, so this holds in the Conversation's list and phone view and in
// the margin's list and phone view alike.
test.each(["Escape, then the prompt's Discard", "Discard draft after a stopped save"] as const)(
  "a comment editor closed by %s from the keyboard hands the focus to the comment's Edit drawn again",
  async (close) => {
    const user = userEvent.setup();
    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue({
      answer: { blocks: [], body: root.body, id: root.id, indexed: false },
      etag: '"0"',
    });
    const saveCommentBody = spyOn(api, "saveCommentBody");
    const stopped = close === "Discard draft after a stopped save";
    if (stopped) {
      const edit = {
        base: root.body,
        blocks: undefined,
        id: root.id,
        ifMatch: '"0"',
        save: saveCommentEdit,
      };
      await stopSend(
        queryClient,
        ["comment-edit", root.id],
        sentRequest("An edit the reader stopped", null, { edit }),
        [saveCommentBody]
      );
    }
    const view = renderCard(undefined, {}, queryClient);
    const card = () => screen.getByTestId(`margin-comment-${root.id}`);
    try {
      let field: HTMLElement;
      let discard: HTMLElement;
      if (stopped) {
        field = await within(card()).findByRole("textbox", { name: "Edit comment" });
        discard = await within(card()).findByRole("button", { name: "Discard draft" });
      } else {
        const [rootEdit] = within(card()).getAllByRole("button", { name: "Edit" });
        if (rootEdit === undefined) throw new Error("The root comment has no Edit button.");
        await user.click(rootEdit);
        field = within(card()).getByRole("textbox", { name: "Edit comment" });
        await user.click(field);
        await user.keyboard("{Control>}a{/Control}");
        await user.paste("An edit the reader closes");
        act(() => field.focus());
        await user.keyboard("{Escape}");
        const question = within(card()).getByText("Discard draft?").parentElement as HTMLElement;
        discard = within(question).getByRole("button", { name: "Discard" });
      }
      act(() => discard.focus());

      await user.keyboard("{Enter}");
      await waitFor(() => expect(field.isConnected).toBe(false));
      await afterFrameAndTasks();
      const [edit] = within(card()).getAllByRole("button", { name: "Edit" });
      expect({
        editor: field.isConnected,
        onBody: document.activeElement === document.body,
        onEdit: document.activeElement === edit,
      }).toEqual({ editor: false, onBody: false, onEdit: true });
    } finally {
      view.unmount();
      getCommentBody.mockRestore();
      saveCommentBody.mockRestore();
    }
  }
);

// A closed issue takes no edit, so the card draws no Edit, while an editor opened before the close
// stays open. The editor's own close, Escape and then the prompt's Discard, hands the focus to the
// card itself, at a stop of its own and without a scroll, rather than to the page's body.
test("a comment editor closed by Escape and Discard from the keyboard once its issue closed in another session hands the focus to the card itself", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue({
    answer: { blocks: [], body: root.body, id: root.id, indexed: false },
    etag: '"0"',
  });
  const tree = (isClosed: boolean) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <EditableCard
          actionFailure={undefined}
          artifactSlug="spec"
          expanded
          hovered={false}
          isClosed={isClosed}
          onAction={() => {}}
          onEdit={async () => undefined}
          onRetryAction={() => {}}
          onToggle={() => {}}
          owner={{ key: "CORE-1", kind: "issue" }}
          pendingAction={false}
          thread={thread()}
          viewerLogin="alice"
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(false));
  const card = () => screen.getByTestId(`margin-comment-${root.id}`);
  const scrolls: WatchedScroll[] = [];
  let stopWatching = () => {};
  try {
    const [rootEdit] = within(card()).getAllByRole("button", { name: "Edit" });
    if (rootEdit === undefined) throw new Error("The root comment has no Edit button.");
    await user.click(rootEdit);
    const field = within(card()).getByRole("textbox", { name: "Edit comment" });
    await user.click(field);
    await user.paste(" and more");
    view.rerender(tree(true));
    act(() => field.focus());

    stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
    await user.keyboard("{Escape}");
    const question = within(card()).getByText("Discard draft?").parentElement as HTMLElement;
    const discard = within(question).getByRole("button", { name: "Discard" });
    act(() => discard.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(field.isConnected).toBe(false));
    await afterFrameAndTasks();
    expect({
      edit: within(card()).queryByRole("button", { name: "Edit" }) !== null,
      onBody: document.activeElement === document.body,
      onCard: document.activeElement === card(),
      scrolls,
    }).toEqual({ edit: false, onBody: false, onCard: true, scrolls: [] });
  } finally {
    stopWatching();
    view.unmount();
    getCommentBody.mockRestore();
  }
});

// The reply's own close - Cancel reply, Escape in its field, or Discard draft over a send the
// reader stopped - closes the card it was written in: the focus goes to the card's expand button,
// the control that opens the thread again, rather than to the page's body.
test.each(["Cancel reply", "Escape in the field", "Discard draft after a stopped Send"] as const)(
  "a margin reply closed by %s from the keyboard hands the focus to the card's expand button",
  async (close) => {
    const user = userEvent.setup();
    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    const createComment = spyOn(api, "createComment");
    const body = "A reply the reader closes";
    const stopped = close === "Discard draft after a stopped Send";
    if (stopped) await stopReplySend(queryClient, createComment, replyKey, body, rootReply);
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
          <ToggledCard
            actionFailure={undefined}
            artifactSlug="spec"
            hovered={false}
            isClosed={false}
            onAction={() => {}}
            onEdit={async () => undefined}
            onRetryAction={() => {}}
            owner={{ key: "CORE-1", kind: "issue" }}
            pendingAction={false}
            replyMutationKey={replyKey}
            thread={thread()}
            viewerLogin="alice"
          />
        </QueryClientProvider>
      </MemoryRouter>
    );
    const card = () => screen.getByTestId(`margin-comment-${root.id}`);
    try {
      const field = within(card()).getByRole("textbox", { name: "Reply" });
      if (stopped) {
        await within(card()).findByText(stoppedText);
      } else {
        await user.click(field);
        await user.paste(body);
      }
      const control =
        close === "Escape in the field"
          ? field
          : within(card()).getByRole("button", { name: stopped ? "Discard draft" : close });
      act(() => control.focus());

      await user.keyboard(close === "Escape in the field" ? "{Escape}" : "{Enter}");
      await waitFor(() => expect(card()).toHaveAttribute("aria-expanded", "false"));
      await afterFrameAndTasks();
      expect({
        composer: field.isConnected,
        onBody: document.activeElement === document.body,
        onExpand:
          document.activeElement === within(card()).getByRole("button", { expanded: false }),
      }).toEqual({ composer: false, onBody: false, onExpand: true });
    } finally {
      view.unmount();
      createComment.mockRestore();
    }
  }
);

// Cancel reply is the reader's own move, and a margin thread has no other composer to take the
// reply to: the reply is kept under its own send name, the card says so until the reader goes on
// with it, and the card's Reply puts it back in the field - its text, a refusal's note, and a
// stopped send's note that it may have been posted. Nothing is sent until the reader presses:
// a refusal's Retry then goes under a key of its own, and a stopped send's under the key it went
// out under, at the address it went to.
for (const kept of ["typed", "refused", "stopped"] as const) {
  test(`Cancel reply keeps a margin reply ${heldDraftWords[kept]}, the card says so, and its Reply brings it back`, async () => {
    const user = userEvent.setup();
    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    const createComment = spyOn(api, "createComment");
    const body = `Reply ${heldDraftWords[kept]}, then Cancel reply`;
    if (kept === "stopped") {
      await stopReplySend(queryClient, createComment, replyKey, body, rootReply);
    }
    createComment.mockResolvedValue({ ...reply, body, id: "reply-2" });
    if (kept === "refused") {
      createComment.mockRejectedValueOnce(
        new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" })
      );
    }
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
          <ToggledCard
            actionFailure={undefined}
            artifactSlug="spec"
            hovered={false}
            isClosed={false}
            onAction={() => {}}
            onEdit={async () => undefined}
            onRetryAction={() => {}}
            owner={{ key: "CORE-1", kind: "issue" }}
            pendingAction={false}
            replyMutationKey={replyKey}
            thread={thread()}
            viewerLogin="alice"
          />
        </QueryClientProvider>
      </MemoryRouter>
    );
    const card = screen.getByTestId(`margin-comment-${root.id}`);

    try {
      if (kept === "stopped") {
        expect(within(card).getByText(stoppedText)).toBeTruthy();
      } else {
        await user.click(within(card).getByRole("textbox", { name: "Reply" }));
        await user.paste(body);
        if (kept === "refused") {
          await user.click(within(card).getByRole("button", { name: "Send" }));
          await within(card).findByText(refusedText);
        }
      }
      const sent = createComment.mock.calls.length;

      await user.click(within(card).getByRole("button", { name: "Cancel reply" }));
      expect(card).toHaveAttribute("aria-expanded", "false");
      expect(within(card).queryByRole("textbox", { name: "Reply" })).not.toBeInTheDocument();
      expect(within(card).getByRole("status").textContent).toBe(
        "Your reply to the comment by alice is kept. Press Reply to go on with it."
      );
      expect(createComment).toHaveBeenCalledTimes(sent);

      await user.click(within(card).getByRole("button", { name: "Reply" }));
      expect(card).toHaveAttribute("aria-expanded", "true");
      // The text and the note in one comparison, so a row that fails says which of them is gone.
      expect({
        refusal: within(card).queryByText(refusedText) !== null,
        stopped: within(card).queryByText(stoppedText) !== null,
        text: within(card).getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" }).value,
      }).toEqual({ refusal: kept === "refused", stopped: kept === "stopped", text: body });
      expect(within(card).queryByText(/is kept/)).not.toBeInTheDocument();
      expect(createComment).toHaveBeenCalledTimes(sent);

      if (kept === "typed") return;
      await user.click(within(card).getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(createComment).toHaveBeenCalledTimes(sent + 1));
      const keys = createComment.mock.calls.map(([, , bounds]) => bounds.key);
      if (kept === "refused") expect(keys[1]).not.toBe(keys[0]);
      if (kept === "stopped") expect(keys.at(-1)).toBe("stopped-send");
    } finally {
      view.unmount();
      createComment.mockRestore();
    }
  });
}

test("a terminal suggestion shows its disposition and has no Reopen control", () => {
  const accepted = comment("root-1", "Suggested replacement.", "2026-09-10T00:00:00Z", {
    resolved: true,
    resolved_at: "2026-09-10T00:02:00Z",
    resolved_by: { id: "bob", kind: "user" },
    suggestion: { accepted: true, replace_with: "Replacement" },
  });
  const view = renderCard(
    thread({
      resolved: true,
      root: { comment: accepted, kind: "comment" },
    })
  );
  try {
    expect(screen.queryByRole("button", { name: "Reopen" })).not.toBeInTheDocument();
    expect(screen.getByText(/Accepted by bob/)).not.toBeNull();
  } finally {
    view.unmount();
  }
});

function suggestionThread(overrides: Partial<Comment> = {}): Thread {
  const suggested = comment("root-1", "Suggested replacement.", "2026-09-10T00:00:00Z", {
    suggestion: { accepted: null, replace_with: "Replacement" },
    ...overrides,
  });
  return thread({ replies: [], root: { comment: suggested, kind: "comment" } });
}

test("a collapsed suggestion card shows its diff and Accept/Reject, and Accept acts without selecting", async () => {
  const user = userEvent.setup();
  const onAction = spyOn({ call: () => {} }, "call");
  const onSelect = spyOn({ call: () => {} }, "call");
  const view = renderCard(suggestionThread(), { expanded: false, onAction, onSelect });

  try {
    const card = screen.getByTestId("margin-comment-root-1");
    expect(within(card).getByText("Suggestion")).not.toBeNull();
    expect(card.querySelector("del")?.textContent).toBe("selected text");
    expect(card.querySelector("ins")?.textContent).toBe("Replacement");
    await user.click(within(card).getByRole("button", { name: "Accept suggestion" }));
    expect(onAction).toHaveBeenCalledWith("root-1", "accept");
    await user.click(within(card).getByRole("button", { name: "Reject suggestion" }));
    expect(onAction).toHaveBeenCalledWith("root-1", "reject");
    expect(onSelect).not.toHaveBeenCalled();
    expect(card).toHaveAttribute("aria-expanded", "false");
  } finally {
    view.unmount();
    onAction.mockRestore();
    onSelect.mockRestore();
  }
});

test("an expanded suggestion card offers Accept and Reject exactly once", () => {
  const view = renderCard(suggestionThread());

  try {
    expect(screen.getAllByRole("button", { name: "Accept suggestion" })).toHaveLength(1);
    expect(screen.getAllByRole("button", { name: "Reject suggestion" })).toHaveLength(1);
    expect(screen.queryByRole("button", { name: "Resolve" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a collapsed comment card keeps its text preview and offers no suggestion controls", async () => {
  const view = renderCard(thread(), { expanded: false });

  try {
    const card = screen.getByTestId("margin-comment-root-1");
    expect(await within(card).findByText("Root comment")).not.toBeNull();
    expect(card.querySelector("del, ins")).toBeNull();
    expect(within(card).queryByText("Suggestion")).not.toBeInTheDocument();
    expect(
      within(card).queryByRole("button", { name: "Accept suggestion" })
    ).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("an orphaned suggestion shows its diff and Text changed but offers neither Accept nor Reject", () => {
  const orphaned = suggestionThread({
    anchor: {
      artifact_id: "artifact-1",
      block_id: "block-1",
      mark_id: "mark-1",
      orphaned: true,
      quote: "selected text",
      version: 1,
    },
  });

  for (const expanded of [false, true]) {
    const view = renderCard(orphaned, { expanded });
    try {
      const card = screen.getByTestId("margin-comment-root-1");
      expect(within(card).getByText("Suggestion")).not.toBeNull();
      expect(within(card).getByText(/Text changed\./)).not.toBeNull();
      expect(card.querySelector("ins")?.textContent).toBe("Replacement");
      expect(
        within(card).queryByRole("button", { name: "Accept suggestion" })
      ).not.toBeInTheDocument();
      expect(
        within(card).queryByRole("button", { name: "Reject suggestion" })
      ).not.toBeInTheDocument();
      if (expanded) {
        expect(within(card).getByRole("button", { name: "Resolve" })).not.toBeNull();
      }
    } finally {
      view.unmount();
    }
  }
});

// Dispatch refuses Accept on a suggestion tied to no text ("accept requires an anchored
// suggestion"), and takes its Reject: the card offers Reject alone on one, collapsed or expanded.
test("a suggestion tied to no text offers Reject and no Accept", () => {
  const floating = suggestionThread({ anchor: null });

  for (const expanded of [false, true]) {
    const view = renderCard(floating, { expanded });
    try {
      const card = screen.getByTestId("margin-comment-root-1");
      expect(
        within(card).queryByRole("button", { name: "Accept suggestion" }),
        "a suggestion tied to no text offers Accept"
      ).toBeNull();
      expect(within(card).getByRole("button", { name: "Reject suggestion" })).not.toBeNull();
    } finally {
      view.unmount();
    }
  }
});

test("a document-owned comment thread posts its inline reply to the artifact route", async () => {
  const user = userEvent.setup();
  const createArtifactComment = spyOn(api, "createArtifactComment").mockResolvedValue(
    undefined as never
  );
  const documentRoot = comment("document-root", "Document-owned comment", "2026-09-10T00:00:00Z", {
    issue_key: null,
  });
  const view = renderCard(
    thread({
      key: documentRoot.id,
      root: { comment: documentRoot, kind: "comment" },
    }),
    {
      owner: {
        artifactId: "artifact-1",
        kind: "document",
        project: "CORE",
        slug: "design-notes",
      },
    }
  );
  try {
    const reply = screen.getByLabelText("Reply");
    await user.click(reply);
    await user.paste("Document reply");
    await user.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() =>
      expect(createArtifactComment).toHaveBeenCalledWith(
        "artifact-1",
        {
          body: "Document reply",
          reply_to: documentRoot.id,
        },
        keyedAttempt
      )
    );
  } finally {
    view.unmount();
    createArtifactComment.mockRestore();
  }
});

test("a collapsed card's delivery controls sit outside the toggle button and don't trigger it", async () => {
  const user = userEvent.setup();
  let toggled = false;
  let retried = false;
  const view = renderCard(thread(), {
    expanded: false,
    onToggle: () => {
      toggled = true;
    },
    renderDeliveries: (comment) =>
      comment.id === root.id ? (
        <button
          onClick={() => {
            retried = true;
          }}
          type="button"
        >
          Retry
        </button>
      ) : null,
  });

  try {
    const retryButton = screen.getByRole("button", { name: "Retry" });
    expect(retryButton.parentElement?.closest("button") ?? null).toBeNull();
    await user.click(retryButton);
    expect(retried).toBe(true);
    expect(toggled).toBe(false);
  } finally {
    view.unmount();
  }
});

// A failed action shows the reason the card was given; Retry is offered only when retrying can
// succeed.
test("a failed action shows its reason, with Retry only when a retry can succeed", () => {
  for (const retryable of [false, true]) {
    const view = renderCard(thread(), {
      actionFailure: {
        id: "comment-1",
        message: 'ask block "a1" holds a second bullet list',
        retryable,
      },
    });
    try {
      expect(screen.getByRole("alert")).toHaveTextContent(
        'ask block "a1" holds a second bullet list'
      );
      expect(screen.queryByRole("button", { name: "Retry" }) !== null).toBe(retryable);
    } finally {
      view.unmount();
    }
  }
});

// LEGION-540. A suggestion's note is Markdown its author wrote; the collapsed card previews it
// formatted on one line beside the diff, never as `**` and `-`.
test("a collapsed suggestion card previews its note formatted on one line", async () => {
  const view = renderCard(
    suggestionThread({ body: "**Tighter** wording:\n\n- drops `very`\n- keeps the claim" }),
    { expanded: false }
  );
  try {
    const card = screen.getByTestId("margin-comment-root-1");
    await waitFor(() => expect(card.querySelector("strong")?.textContent).toBe("Tighter"));
    const preview = card.querySelector<HTMLElement>("[data-markdown-preview]");
    if (preview === null) throw new Error("the suggestion's note is not a preview");
    expect(preview.querySelector("code")?.textContent).toBe("very");
    expect(preview.textContent?.replace(/\s+/g, " ").trim()).toBe(
      "Tighter wording: drops very keeps the claim"
    );
    expect(preview.querySelector("ul, li, p")).toBeNull();
  } finally {
    view.unmount();
  }
});

afterEach(() => {
  jest.useRealTimers();
});

/** Renders the card on `CORE-1`, whose root-1 thread is unread for alice, with time and the
 *  screen in the test's hands. */
async function renderUnreadCard(expanded: boolean) {
  // A reply is Markdown (`MarkdownBody`), empty until the lazy Markdown engine loads in real time.
  await warmMarkdownRenderer();
  jest.useFakeTimers();
  const screen = installIntersectionObserver();
  const mark = answerThreadReads().mockResolvedValue(undefined);
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  seedUnread(queryClient, { issue: "CORE-1" }, [root.id]);
  const view = renderCard(thread(), { expanded }, queryClient);
  return {
    cleanup: () => {
      view.unmount();
      mark.mockRestore();
      screen.restore();
    },
    mark,
    screen,
    view,
  };
}

test("an expanded thread is marked read once its newest reply has been on screen", async () => {
  const card = await renderUnreadCard(true);
  try {
    const newest = (await card.view.findByText("First reply")).closest("li");
    if (newest === null) throw new Error("expected the newest reply's item");
    // The watched element is the newest reply's own, not the card around the whole thread.
    expectSameElements(card.screen.observed(), [newest]);
    await dwellOn(card.screen, newest);
    expect(card.mark.mock.calls).toEqual([
      [root.id, { read_through: reply.created_at }, keyedAttempt],
    ]);
  } finally {
    card.cleanup();
  }
});

test("a collapsed thread shows no reply and marks nothing", async () => {
  const card = await renderUnreadCard(false);
  try {
    expect(card.screen.observed().length).toBe(0);
    await dwellOn(card.screen, screen.getByTestId(`margin-comment-${root.id}`));
    expect(card.mark).not.toHaveBeenCalled();
  } finally {
    card.cleanup();
  }
});

// A margin thread folds nothing and offers no order control of its own: it follows the one
// choice the reader made in the Inbox's View menu, replies and reply box alike.
for (const order of ["oldest", "newest"] as const) {
  test(`a margin thread reads ${order} first, with its reply box beside the newest message`, async () => {
    const key = userPreferenceStorageKey("alice", "inbox.thread-order");
    window.localStorage.setItem(key, order);
    const second = comment("reply-2", "Second reply", "2026-09-10T00:02:00Z", {
      anchor: null,
      reply_to: root.id,
    });
    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    seedUnread(queryClient, { issue: "CORE-1" }, []);
    const view = renderCard(thread({ replies: [reply, second] }), {}, queryClient);
    try {
      const replies = await screen.findByRole("list", { name: "Replies" });
      await waitFor(() =>
        expect(Array.from(replies.querySelectorAll("li"), (item) => item.textContent)).toEqual(
          order === "oldest"
            ? [expect.stringContaining("First reply"), expect.stringContaining("Second reply")]
            : [expect.stringContaining("Second reply"), expect.stringContaining("First reply")]
        )
      );
      const composer = screen.getByRole("form", { name: "Comment composer" });
      const composerFirst =
        (replies.compareDocumentPosition(composer) & Node.DOCUMENT_POSITION_PRECEDING) !== 0;
      expect(composerFirst).toBe(order === "newest");
    } finally {
      view.unmount();
      window.localStorage.removeItem(key);
    }
  });
}

/** Each issue's summary as these rows read it: CORE-2 and CORE-3, both in progress. */
function answerIssueSummaries() {
  return spyOn(api, "getIssueSummary").mockImplementation(async (key) => ({
    documents: [],
    key,
    project: "CORE",
    status: "in_progress",
    title: key === "CORE-2" ? "The other issue" : "The third issue",
  }));
}

// The margin follows the one predicate that decides which bodies show cards. A comment of two or
// more references draws each inline, as its status mark and its key, and draws no card.
test("a comment of several references shows no card, and draws each as its status mark and its key", async () => {
  const getIssueSummary = answerIssueSummaries();
  const references = comment(
    "root-1",
    "dispatch://CORE-2 dispatch://CORE-3",
    "2026-09-10T00:00:00Z"
  );
  const view = renderCard(thread({ replies: [], root: { comment: references, kind: "comment" } }));

  try {
    const card = within(screen.getByTestId(`margin-comment-${references.id}`));
    const links = [
      await card.findByRole("link", { name: "CORE-2, In progress, The other issue" }),
      await card.findByRole("link", { name: "CORE-3, In progress, The third issue" }),
    ];
    expect(links.map((link) => link.getAttribute("href"))).toEqual([
      "/issues/CORE-2",
      "/issues/CORE-3",
    ]);
    expect(links.map((link) => link.textContent?.trim())).toEqual(["CORE-2", "CORE-3"]);
    for (const link of links) {
      expect(link.querySelector("svg[data-status-glyph]")).toHaveAttribute(
        "aria-label",
        "In progress"
      );
    }
    expect(card.queryByRole("region", { name: "References" })).toBeNull();
    expect(card.queryByText("The other issue")).toBeNull();
  } finally {
    getIssueSummary.mockRestore();
    view.unmount();
  }
});

// A comment of exactly one reference keeps its one card, which shows the issue's title.
test("a comment of one reference shows its card", async () => {
  const getIssueSummary = answerIssueSummaries();
  const reference = comment("root-1", "dispatch://CORE-2", "2026-09-10T00:00:00Z");
  const view = renderCard(thread({ replies: [], root: { comment: reference, kind: "comment" } }));

  try {
    const card = screen.getByTestId(`margin-comment-${reference.id}`);
    const cards = await within(card).findByRole("region", { name: "References" });
    await within(cards).findByText("The other issue");
    expect(within(cards).getByRole("link")).toHaveAttribute("href", "/issues/CORE-2");
  } finally {
    getIssueSummary.mockRestore();
    view.unmount();
  }
});

test("a deleted comment reads as deleted where its body was, and its reply keeps its own text", async () => {
  // The deleted root keeps its body, "Root comment", beside the marks, so only the card's own
  // reading of the marks keeps it off the page. The card draws a body after its first paint, so
  // the body's absence is read once the reply's body is on the page.
  const deletedRoot = comment("root-1", root.body, "2026-09-10T00:00:00Z", {
    deleted_at: "2026-09-10T00:05:00Z",
    deleted_by: { id: "alice", kind: "user" },
  });
  const view = renderCard(thread({ root: { comment: deletedRoot, kind: "comment" } }));

  try {
    const card = screen.getByTestId(`margin-comment-${root.id}`);
    expect(card).toHaveTextContent("Deleted by alice");
    // The thread keeps its shape: the reply below the deleted root still reads as its author
    // wrote it.
    expect(await screen.findByText("First reply")).not.toBeNull();
    expect(card).not.toHaveTextContent("Root comment");
  } finally {
    view.unmount();
  }
});

// A deleted post takes no new text: the server refuses an edit of one and a reply to one (409),
// so the card offers neither where the post is gone, and both where it stands.
test("a deleted comment offers no Edit and no reply, and its live reply keeps Edit", () => {
  const deleted = {
    deleted_at: "2026-09-10T00:05:00Z",
    deleted_by: { id: "alice", kind: "user" } as const,
  };

  const deletedRoot = renderCard(
    thread({ root: { comment: comment("root-1", "", root.created_at, deleted), kind: "comment" } })
  );
  try {
    // Only the reply below it, which alice wrote and nobody deleted, is hers to edit.
    expect(screen.getAllByRole("button", { name: "Edit" })).toHaveLength(1);
    expect(screen.queryByRole("form", { name: "Comment composer" })).toBeNull();
  } finally {
    deletedRoot.unmount();
  }

  const deletedReply = renderCard(
    thread({
      replies: [
        comment("reply-1", "", reply.created_at, { ...deleted, anchor: null, reply_to: root.id }),
      ],
    })
  );
  try {
    expect(screen.getAllByRole("button", { name: "Edit" })).toHaveLength(1);
    // The root stands, so the thread still takes a reply.
    expect(screen.getByRole("form", { name: "Comment composer" })).toBeTruthy();
  } finally {
    deletedReply.unmount();
  }
});

/** `root` as its author left it once they deleted it: the body cleared, the marks set. */
const deletedRoot = comment("root-1", "", root.created_at, {
  deleted_at: "2026-09-10T00:05:00Z",
  deleted_by: { id: "alice", kind: "user" },
});

/** The words every role="status" region of `card` holds, in order. */
function statusLines(card: HTMLElement): string[] {
  return within(card)
    .queryAllByRole("status")
    .map((status) => status.textContent ?? "");
}

// A comment its author deletes in another session closes the reader's editor over it with the
// focus in its field. A deleted comment draws no Edit, so a close of the reader's would hand the
// focus to the card itself; no press of the reader's took this editor away, so the focus stays on
// the page's body and nothing scrolls, as for every loss the reader did not cause.
test("a comment editor its comment's deletion in another session closes, with the focus in its field, leaves the focus on the body and scrolls nothing", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue({
    answer: { blocks: [], body: root.body, id: root.id, indexed: false },
    etag: '"0"',
  });
  const tree = (current: Thread) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <EditableCard
          actionFailure={undefined}
          artifactSlug="spec"
          expanded
          hovered={false}
          isClosed={false}
          onAction={() => {}}
          onEdit={async () => undefined}
          onRetryAction={() => {}}
          onToggle={() => {}}
          owner={{ key: "CORE-1", kind: "issue" }}
          pendingAction={false}
          thread={current}
          viewerLogin="alice"
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(thread()));
  const card = () => screen.getByTestId(`margin-comment-${root.id}`);
  const scrolls: WatchedScroll[] = [];
  let stopWatching = () => {};
  try {
    const [rootEdit] = within(card()).getAllByRole("button", { name: "Edit" });
    if (rootEdit === undefined) throw new Error("The root comment has no Edit button.");
    await user.click(rootEdit);
    const field = within(card()).getByRole("textbox", { name: "Edit comment" });
    await user.click(field);
    await user.paste(" and more");
    expect(field).toHaveFocus();

    stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
    view.rerender(tree(thread({ root: { comment: deletedRoot, kind: "comment" } })));
    await within(card()).findByRole("button", { name: "Discard my edit" });
    await afterFrameAndTasks();
    expect({
      editor: field.isConnected,
      onBody: document.activeElement === document.body,
      scrolls,
    }).toEqual({ editor: false, onBody: true, scrolls: [] });
  } finally {
    stopWatching();
    view.unmount();
    getCommentBody.mockRestore();
  }
});

// A root its author deleted takes no reply (the server refuses one, 409), so the card draws no
// reply composer under it, and the Reply its kept line names would open nothing. A reply the
// reader kept for the thread - typed, refused or stopped - is drawn itself instead, closed and
// open, saying the comment was deleted and giving no word of it, with no Reply, and Discard my
// draft drops it where it is kept. Nothing is sent.
for (const kept of ["typed", "refused", "stopped"] as const) {
  test(`a margin reply ${heldDraftWords[kept]} under a root deleted since is drawn itself, with no Reply to go on with it`, async () => {
    const user = userEvent.setup();
    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    const createComment = spyOn(api, "createComment");
    const body = `Reply ${heldDraftWords[kept]}, then the root's delete`;
    if (kept === "stopped") {
      await stopReplySend(queryClient, createComment, replyKey, body, rootReply);
    }
    createComment.mockResolvedValue({ ...reply, body, id: "reply-2" });
    if (kept === "refused") {
      createComment.mockRejectedValueOnce(
        new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" })
      );
    }
    const tree = (current: Thread) => (
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
          <ToggledCard
            actionFailure={undefined}
            artifactSlug="spec"
            hovered={false}
            isClosed={false}
            onAction={() => {}}
            onEdit={async () => undefined}
            onRetryAction={() => {}}
            owner={{ key: "CORE-1", kind: "issue" }}
            pendingAction={false}
            replyMutationKey={replyKey}
            thread={current}
            viewerLogin="alice"
          />
        </QueryClientProvider>
      </MemoryRouter>
    );
    const view = render(tree(thread()));
    const card = () => screen.getByTestId(`margin-comment-${root.id}`);
    const gone =
      "The comment by alice that your reply answered was deleted, so it takes no reply. " +
      `Your reply is kept here:${body}` +
      (kept === "stopped"
        ? "Dispatch has not confirmed this reply: it may have been posted, and if it was, it is listed in this thread."
        : "");

    try {
      if (kept !== "stopped") {
        await user.click(within(card()).getByRole("textbox", { name: "Reply" }));
        await user.paste(body);
        if (kept === "refused") {
          await user.click(within(card()).getByRole("button", { name: "Send" }));
          await within(card()).findByText(refusedText);
        }
      }
      await user.click(within(card()).getByRole("button", { name: "Cancel reply" }));
      const sent = createComment.mock.calls.length;

      view.rerender(tree(thread({ root: { comment: deletedRoot, kind: "comment" } })));
      const closed = {
        lines: statusLines(card()),
        reply: within(card()).queryByRole("button", { name: "Reply" }) !== null,
      };
      await user.click(within(card()).getByRole("button", { expanded: false }));
      const open = {
        composer: within(card()).queryByRole("form", { name: "Comment composer" }) !== null,
        expanded: card().getAttribute("aria-expanded"),
        lines: statusLines(card()),
      };
      // Pressed where it is drawn, so a card that draws none fails in the comparison below, which
      // says what the card drew instead.
      const discard = within(card()).queryByRole("button", { name: "Discard my draft" });
      if (discard !== null) await user.click(discard);

      expect({
        closed,
        discarded: {
          held: heldSends(queryClient).get(replyKey) !== undefined,
          lines: statusLines(card()),
          typed: unsentDraftsOf(queryClient).read(hashKey(replyKey)) !== undefined,
        },
        open,
        sent: createComment.mock.calls.length - sent,
      }).toEqual({
        closed: { lines: [gone], reply: false },
        discarded: { held: false, lines: [], typed: false },
        open: { composer: false, expanded: "true", lines: [gone] },
        sent: 0,
      });
      expect(card()).not.toHaveTextContent("Root comment");
    } finally {
      view.unmount();
      createComment.mockRestore();
    }
  });
}

// A reply a reload interrupted before any request of it went out never reached Dispatch: the spy
// on `api.createComment` never tells the page a request went out (`WriteBounds.sent`) and never
// answers. Pressed longer ago than a page makes it again on its own, the page the reload loads
// holds it refused, not sent; under a root deleted since, the card draws it saying it was not
// sent, never that it may have been posted, with Discard my draft. Nothing is sent.
test("a margin reply a reload interrupted before it went out, under a root deleted since, says it was not sent", async () => {
  const createComment = spyOn(api, "createComment").mockImplementation(
    () => new Promise<Comment>(() => {})
  );
  const body = "Reply a reload interrupted, then the root's delete";
  jest.useFakeTimers();
  let view: RenderResult | undefined;
  try {
    const before = signedInAsReader(newQueryClient());
    act(() => {
      heldSends(before).send(replyKey, sentRequest(body, rootReply));
    });
    await jump(KEPT_SEND_RESUME_MS + 1);
    endAsAReload(() => {});
    const after = signedInAsReader(newQueryClient());
    const sent = createComment.mock.calls.length;
    view = renderCard(
      thread({ root: { comment: deletedRoot, kind: "comment" } }),
      { replyMutationKey: replyKey },
      after
    );
    const card = screen.getByTestId(`margin-comment-${root.id}`);

    expect({
      lines: statusLines(card),
      sent: createComment.mock.calls.length - sent,
    }).toEqual({
      lines: [
        "The comment by alice that your reply answered was deleted, so it takes no reply. " +
          `Your reply is kept here:${body}` +
          "Not sent: this page was closed before your reply went out.",
      ],
      sent: 0,
    });
    expect(card).not.toHaveTextContent(/may have been posted/);
    expect(within(card).getByRole("button", { name: "Discard my draft" })).toBeTruthy();
  } finally {
    view?.unmount();
    realClock();
    createComment.mockRestore();
  }
});

/** A pending suggestion's card under its host: the host decides the suggestion as the margin
 *  does once the reader's Accept or Reject lands, since its next read of the thread comes back
 *  resolved by the reader, the suggestion accepted or rejected; and it opens and closes the card
 *  as `open` says, as the margin's list does when the reader opens another thread and comes
 *  back. */
function DecidingCard({ open }: { open: boolean }) {
  const [current, setCurrent] = useState(() => suggestionThread());
  return (
    <EditableCard
      actionFailure={undefined}
      artifactSlug="spec"
      expanded={open}
      hovered={false}
      isClosed={false}
      onAction={(_id, action) => {
        if (action !== "accept" && action !== "reject") return;
        const decided = suggestionThread({
          resolved: true,
          resolved_at: "2026-09-10T00:02:00Z",
          resolved_by: { id: "alice", kind: "user" },
          suggestion: { accepted: action === "accept", replace_with: "Replacement" },
        });
        setCurrent({ ...decided, resolved: true });
      }}
      onEdit={async () => undefined}
      onRetryAction={() => {}}
      onToggle={() => {}}
      owner={{ key: "CORE-1", kind: "issue" }}
      pendingAction={false}
      replyMutationKey={replyKey}
      thread={current}
      viewerLogin="alice"
    />
  );
}

// A decided suggestion's thread offers no reply: its reply composer only finishes a send of its
// own still out, or that send's refusal (`finishing`), and draws no field. A reply the reader
// typed on the pending suggestion and never sent stays on screen once their Accept or Reject
// lands, the card open and closed: its exact words, once, with Discard my draft, saying the
// suggestion was decided - never that it was deleted - and naming no Reply that would open no
// field. Discard my draft, pressed on the open card or the closed one, drops it where it is kept.
// Switching between open and closed cards after Discard must not restore the words, either on
// screen or in storage.
// Nothing is sent.
for (const decision of ["accept", "reject"] as const) {
  for (const where of ["open", "closed"] as const) {
    const decided = decision === "accept" ? "accepted" : "rejected";
    test(`unsent work: a reply typed on a suggestion the reader then ${decided} stays on screen open and closed, until Discard my draft on the ${where} card drops it`, async () => {
      const user = userEvent.setup();
      const queryClient = new QueryClient({
        defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
      });
      const body = `Typed before the ${decision}, never sent`;
      const createComment = spyOn(api, "createComment").mockResolvedValue({
        ...reply,
        body,
        id: "reply-2",
      });
      const tree = (open: boolean) => (
        <MemoryRouter>
          <QueryClientProvider client={queryClient}>
            <DecidingCard open={open} />
          </QueryClientProvider>
        </MemoryRouter>
      );
      const view = render(tree(true));
      const card = () => screen.getByTestId(`margin-comment-${root.id}`);
      /** What the card shows of the reply - its status lines, how many times its exact words are
       *  drawn, and whether a reply field, a Reply and Discard my draft are there - and what the
       *  thread's reply send name keeps of it. */
      const reading = () => ({
        copies: within(card()).queryAllByText(body).length,
        discard: within(card()).queryByRole("button", { name: "Discard my draft" }) !== null,
        field: within(card()).queryByRole("textbox", { name: "Reply" }) !== null,
        lines: statusLines(card()),
        reply: within(card()).queryByRole("button", { name: "Reply" }) !== null,
        stored: unsentDraftsOf(queryClient).read(hashKey(replyKey))?.body ?? null,
      });
      const kept = {
        copies: 1,
        discard: true,
        field: false,
        lines: [
          `The suggestion by alice that your reply answered was ${decided}, so its thread offers no reply. ` +
            `Your reply is kept here:${body}`,
        ],
        reply: false,
        stored: body,
      };
      const gone = {
        copies: 0,
        discard: false,
        field: false,
        lines: [],
        reply: false,
        stored: null,
      };

      try {
        await user.type(within(card()).getByRole("textbox", { name: "Reply" }), body);
        const typed = reading().stored;
        await user.click(
          within(card()).getByRole("button", {
            name: decision === "accept" ? "Accept suggestion" : "Reject suggestion",
          })
        );
        const open = reading();
        view.rerender(tree(false));
        const closed = reading();
        if (where === "open") view.rerender(tree(true));
        // Pressed where it is drawn, so a card that draws none fails in the comparison below,
        // which says what the card drew instead.
        const discard = within(card()).queryByRole("button", { name: "Discard my draft" });
        if (discard !== null) await user.click(discard);
        const discardedHere = reading();
        view.rerender(tree(where !== "open"));
        const discardedThere = reading();
        view.rerender(tree(where === "open"));
        const drawnAgain = reading();

        expect({
          closed,
          discarded: { drawnAgain, here: discardedHere, there: discardedThere },
          open,
          sent: createComment.mock.calls.length,
          typed,
        }).toEqual({
          closed: kept,
          discarded: { drawnAgain: gone, here: gone, there: gone },
          open: kept,
          sent: 0,
          typed: body,
        });
        expect(card()).not.toHaveTextContent(/deleted/);
      } finally {
        view.unmount();
        createComment.mockRestore();
      }
    });
  }
}

/** The line a kept edit over a comment deleted since is announced by, which says it is the
 *  reader's own. */
const KEPT_EDIT_LINE =
  "This comment was deleted, and Dispatch saves no edit of a deleted comment. Your unsaved edit is kept in this browser.";

// Dispatch saves no edit of a deleted comment (409 POST_DELETED). An editor open over a comment
// its author then deletes - holding words of the reader's own, or a save Dispatch refused - is
// not left open on an empty body: the comment reads as deleted where its body was, and the edit
// waits as the reader's own until Discard my edit drops it where it is kept. By the architect's
// ruling of 2026-11-20 07:52Z the edit is announced and not drawn: an edit is mostly the words of
// the comment it was written over, so the card says under the deleted line that the unsaved edit
// is kept in this browser, offers Copy my edit and Discard my edit and nothing else - no editor,
// no Save - and draws no word of the edit, and so none of the comment the edit was written over.
for (const kept of ["typed", "refused"] as const) {
  test(`an edit ${heldDraftWords[kept]} over a comment deleted since closes, and waits under the deleted line until discarded`, async () => {
    const user = userEvent.setup();
    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    // The editor reads the comment's body with its ETag; this comment is not indexed, so the
    // save carries no block ids.
    const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue({
      answer: { blocks: [], body: root.body, id: root.id, indexed: false },
      etag: '"0"',
    });
    const onEdit = jest.fn(async () => {
      throw new ApiError(409, { code: "POST_DELETED", error: "the comment was deleted" });
    });
    const tree = (current: Thread) => (
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
          <EditableCard
            actionFailure={undefined}
            artifactSlug="spec"
            expanded
            hovered={false}
            isClosed={false}
            onAction={() => {}}
            onEdit={onEdit}
            onRetryAction={() => {}}
            onToggle={() => {}}
            owner={{ key: "CORE-1", kind: "issue" }}
            pendingAction={false}
            thread={current}
            viewerLogin="alice"
          />
        </QueryClientProvider>
      </MemoryRouter>
    );
    const view = render(tree(thread()));
    const card = () => screen.getByTestId(`margin-comment-${root.id}`);
    const editKey = ["comment-edit", root.id];
    const edit = `An edit ${heldDraftWords[kept]}`;

    try {
      const [rootEdit] = within(card()).getAllByRole("button", { name: "Edit" });
      if (rootEdit === undefined) throw new Error("The root comment has no Edit button.");
      await user.click(rootEdit);
      const field = screen.getByLabelText("Edit comment");
      // The body the editor opens on, which the edit is written over: the root's own words.
      const started = field instanceof HTMLTextAreaElement ? field.value : undefined;
      await user.click(field);
      await user.keyboard("{Control>}a{/Control}");
      await user.paste(edit);
      if (kept === "refused") {
        await user.click(screen.getByRole("button", { name: "Save" }));
        await waitFor(() => expect(heldSends(queryClient).get(editKey)?.status).toBe("refused"));
      }
      // The refused edit's one save is the reader's own press, before the delete.
      const saves = onEdit.mock.calls.length;

      view.rerender(tree(thread({ root: { comment: deletedRoot, kind: "comment" } })));
      await within(card()).findByRole("button", { name: "Discard my edit" });
      // The card's words outside its replies, its controls and its times: the words of the
      // document the comment is anchored to, the deleted line, the root's byline and the label,
      // and nothing of the edit or of the comment the edit was written over.
      const words = card().cloneNode(true);
      if (words instanceof Element) {
        for (const part of words.querySelectorAll('ol[aria-label="Replies"], button, time')) {
          part.remove();
        }
      }
      const offer = within(card()).getByRole("status").parentElement;
      const offered = {
        actions: [...(offer?.querySelectorAll("button") ?? [])].map((press) => press.textContent),
        body: card().textContent?.includes(root.body),
        deleted: card().textContent?.includes("Deleted by alice"),
        edit: card().textContent?.includes(edit),
        editor: within(card()).queryByLabelText("Edit comment") !== null,
        field: screen.queryByLabelText("Edit comment") !== null,
        lines: statusLines(card()),
        save: within(card()).queryByRole("button", { name: "Save" }) !== null,
        words: words.textContent,
      };
      await user.click(within(card()).getByRole("button", { name: "Discard my edit" }));

      expect({
        discarded: {
          held: heldSends(queryClient).get(editKey) !== undefined,
          kept: unsentDraftsOf(queryClient).readAway(hashKey(editKey), null) !== undefined,
          lines: statusLines(card()),
        },
        offered,
        saves: { after: onEdit.mock.calls.length - saves, before: saves },
        started,
      }).toEqual({
        discarded: { held: false, kept: false, lines: [] },
        offered: {
          actions: ["Copy my edit", "Discard my edit"],
          body: false,
          deleted: true,
          edit: false,
          editor: false,
          field: false,
          lines: [KEPT_EDIT_LINE],
          save: false,
          words: `${root.anchor?.quote}Deleted by alice · alice · ${KEPT_EDIT_LINE}`,
        },
        saves: { after: 0, before: kept === "refused" ? 1 : 0 },
        started: root.body,
      });
      expect(card()).not.toHaveTextContent("Root comment");
    } finally {
      view.unmount();
      getCommentBody.mockRestore();
    }
  });
}

/** A card whose root the reader was editing when its author deleted it, with `draft` typed over
 *  the root's whole body and never saved: the edit waits under the deleted line. */
async function editKeptOverDeletedRoot(draft: string) {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue({
    answer: { blocks: [], body: root.body, id: root.id, indexed: false },
    etag: '"0"',
  });
  const tree = (current: Thread) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <EditableCard
          actionFailure={undefined}
          artifactSlug="spec"
          expanded
          hovered={false}
          isClosed={false}
          onAction={() => {}}
          onEdit={async () => {}}
          onRetryAction={() => {}}
          onToggle={() => {}}
          owner={{ key: "CORE-1", kind: "issue" }}
          pendingAction={false}
          thread={current}
          viewerLogin="alice"
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(thread()));
  const card = () => screen.getByTestId(`margin-comment-${root.id}`);
  const [rootEdit] = within(card()).getAllByRole("button", { name: "Edit" });
  if (rootEdit === undefined) throw new Error("The root comment has no Edit button.");
  await user.click(rootEdit);
  await user.click(screen.getByLabelText("Edit comment"));
  await user.keyboard("{Control>}a{/Control}");
  await user.paste(draft);
  view.rerender(tree(thread({ root: { comment: deletedRoot, kind: "comment" } })));
  await within(card()).findByRole("button", { name: "Copy my edit" });
  return {
    card,
    done: () => {
      view.unmount();
      getCommentBody.mockRestore();
    },
    kept: () =>
      unsentDraftsOf(queryClient).readAway(hashKey(["comment-edit", root.id]), null) !== undefined,
    user,
  };
}

// The kept edit is drawn nowhere, so Copy my edit is how the reader takes it with them: the whole
// edit, every line of it, goes to the clipboard, and still none of it is drawn.
test("Copy my edit puts the whole kept edit on the clipboard, and draws none of it", async () => {
  const draft = "Root comment, said again.\n\nAnd a second paragraph of mine.";
  const kept = await editKeptOverDeletedRoot(draft);
  const originalClipboard = navigator.clipboard;
  const writeText = spyOn({ writeText: async (_text: string) => undefined }, "writeText");
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  try {
    await kept.user.click(within(kept.card()).getByRole("button", { name: "Copy my edit" }));
    await waitFor(() => expect(writeText.mock.calls).toEqual([[draft]]));
    await waitFor(() =>
      expect(statusLines(kept.card())).toEqual([`${KEPT_EDIT_LINE}Your edit is copied.`])
    );
    expect(kept.card()).not.toHaveTextContent("said again");
    expect(kept.kept()).toBe(true);
  } finally {
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: originalClipboard });
    kept.done();
  }
});

// A browser can refuse the clipboard (its permission denied, and the older copy too): the card
// says the edit was not copied, and the edit stays kept, with both its presses.
test("a Copy my edit the browser refuses says so in words and keeps the edit", async () => {
  const kept = await editKeptOverDeletedRoot("Root comment, said again.");
  const originalClipboard = navigator.clipboard;
  const originalExecCommand = document.execCommand;
  const writeText = spyOn(
    {
      writeText: async (_text: string): Promise<void> => {
        throw new DOMException("Write permission denied.", "NotAllowedError");
      },
    },
    "writeText"
  );
  const execCommand = spyOn({ execCommand: (_command: string) => false }, "execCommand");
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  Object.defineProperty(document, "execCommand", { configurable: true, value: execCommand });
  try {
    await kept.user.click(within(kept.card()).getByRole("button", { name: "Copy my edit" }));
    await waitFor(() =>
      expect(statusLines(kept.card())).toEqual([
        `${KEPT_EDIT_LINE}Your edit was not copied: this browser refused the clipboard. It is still kept here.`,
      ])
    );
    expect(writeText).toHaveBeenCalledTimes(1);
    expect(kept.card()).not.toHaveTextContent("said again");
    expect(kept.kept()).toBe(true);
    expect(
      within(kept.card())
        .getAllByRole("button")
        .map((press) => press.textContent)
        .filter((label) => label?.includes("my edit"))
    ).toEqual(["Copy my edit", "Discard my edit"]);
  } finally {
    Object.defineProperty(document, "execCommand", {
      configurable: true,
      value: originalExecCommand,
    });
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: originalClipboard });
    kept.done();
  }
});

// The card's reply box quotes the thread's root, so the root's edit is marked in that quote as on
// the root's own byline, as the Inbox's box quoting the same thread marks it: a quote of an
// edited root carries ` · edited`, a quote of a root nobody edited does not.
test("a margin thread's reply quote marks an edited root edited, and a standing root carries no mark", () => {
  const editedRoot = comment("root-1", "Root comment", root.created_at, {
    edited_at: "2026-09-10T00:04:00Z",
  });
  const edited = renderCard(thread({ root: { comment: editedRoot, kind: "comment" } }));
  try {
    const composer = screen.getByRole("form", { name: "Comment composer" });
    expect(composer).toHaveTextContent("Replying to alice · edited");
  } finally {
    edited.unmount();
  }

  const standing = renderCard(thread());
  try {
    const composer = screen.getByRole("form", { name: "Comment composer" });
    expect(composer).toHaveTextContent("Replying to alice");
    expect(composer).not.toHaveTextContent("edited");
  } finally {
    standing.unmount();
  }
});

// A collapsed card folds its byline away, so the root's ` · edited` sits beside the preview: an
// edited root carries it, a root nobody edited does not, and a deleted root reads as deleted.
test("a collapsed card marks an edited root beside its preview, and a standing root carries no mark", async () => {
  const editedRoot = comment("root-1", "Root comment", "2026-09-10T00:00:00Z", {
    edited_at: "2026-09-10T00:04:00Z",
  });
  const edited = renderCard(thread({ root: { comment: editedRoot, kind: "comment" } }), {
    expanded: false,
  });
  try {
    const card = screen.getByTestId("margin-comment-root-1");
    await within(card).findByText("Root comment");
    expect(card).toHaveTextContent("Root comment · edited");
  } finally {
    edited.unmount();
  }

  const standing = renderCard(thread(), { expanded: false });
  try {
    const card = screen.getByTestId("margin-comment-root-1");
    await within(card).findByText("Root comment");
    expect(card).not.toHaveTextContent("edited");
  } finally {
    standing.unmount();
  }
});

// The quote of a passage prints the post it is a passage of, so that post's edit is marked in
// the quote as on the post's own byline.
test("a margin reply's quote of a passage of an edited post marks the post as edited", async () => {
  const bob = { id: "bob", kind: "user" } as const;
  const passage = {
    block_id: "b2",
    node: "comment/reply-1#b2",
    ref: "dispatch://CORE-1/comment/reply-1#b-b2",
    removed: false,
    text: "Beta.",
  };
  const editedReply = comment("reply-1", "Alpha.\n\nBeta.", "2026-09-10T00:01:00Z", {
    anchor: null,
    author: bob,
    edited_at: "2026-09-10T00:01:30Z",
    reply_to: root.id,
  });
  const toEdited = comment("reply-2", "Yes to that.", "2026-09-10T00:02:00Z", {
    anchor: null,
    reply_block: passage,
    reply_to: root.id,
  });
  const toStanding = comment("reply-3", "And that?", "2026-09-10T00:03:00Z", {
    anchor: null,
    author: bob,
    reply_block: { ...passage, block_id: "b1", node: `comment/${root.id}#b1`, text: "Root." },
    reply_to: root.id,
  });
  const view = renderCard(thread({ replies: [editedReply, toEdited, toStanding] }));

  try {
    const row = async (body: string) => {
      const element = (await screen.findByText(body)).closest("li");
      if (element === null) throw new Error(`${body} has no reply row`);
      return element;
    };
    const yes = await row("Yes to that.");
    await waitFor(() =>
      expect(yes).toHaveTextContent("Replying to bob's passage · edited — Beta.")
    );
    const other = await row("And that?");
    await waitFor(() => expect(other).toHaveTextContent("Replying to alice's passage — Root."));
    expect(other).not.toHaveTextContent("edited");
  } finally {
    view.unmount();
  }
});

// R3 of dispatch://INFRA-1523 and the architect's ruling of 2026-11-20 05:13Z: an edit kept under a
// comment its author deleted holds no word of the comment the edit was written over. An edit that
// adds to the comment's own words, rather than replacing them, keeps those words in its draft, and
// the card drew them under the deleted line as "Your edit is kept here: Root comment Also Friday."
// (test round at 869d340e). The comment's words are not drawn anywhere in the card; Discard my edit
// stays its one action.
test("an edit that added to a comment deleted since draws none of the comment's words under the deleted line", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue({
    answer: { blocks: [], body: root.body, id: root.id, indexed: false },
    etag: '"0"',
  });
  const tree = (current: Thread) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <EditableCard
          actionFailure={undefined}
          artifactSlug="spec"
          expanded
          hovered={false}
          isClosed={false}
          onAction={() => {}}
          onEdit={async () => {}}
          onRetryAction={() => {}}
          onToggle={() => {}}
          owner={{ key: "CORE-1", kind: "issue" }}
          pendingAction={false}
          thread={current}
          viewerLogin="alice"
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(thread()));
  const card = () => screen.getByTestId(`margin-comment-${root.id}`);
  try {
    const [rootEdit] = within(card()).getAllByRole("button", { name: "Edit" });
    if (rootEdit === undefined) throw new Error("The root comment has no Edit button.");
    await user.click(rootEdit);
    const field = screen.getByLabelText("Edit comment");
    // The positive control: the editor opens on the comment's own words, which the edit keeps.
    expect(field instanceof HTMLTextAreaElement ? field.value : undefined).toBe(root.body);
    await user.click(field);
    await user.keyboard("{Control>}{End}{/Control}");
    await user.paste(" Also Friday.");

    view.rerender(tree(thread({ root: { comment: deletedRoot, kind: "comment" } })));
    await within(card()).findByRole("button", { name: "Discard my edit" });
    expect(card()).toHaveTextContent("Deleted by alice");
    expect(card()).not.toHaveTextContent(root.body);
  } finally {
    view.unmount();
    getCommentBody.mockRestore();
  }
});
