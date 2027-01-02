import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import type {
  AcceptSuggestionResponse,
  Comment,
  DisplayTree,
  IssueDetails,
} from "@legion/contracts";
import { hashKey, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { type ComponentProps, type ComponentType, type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { snippetTree } from "../../__tests__/display-trees";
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
import { answerRequests } from "../../__tests__/network";
import {
  CHANGES,
  closeOpenDocument,
  openWithoutAccept,
  openWithSentences,
  WITHOUT_ACCEPT,
} from "../../__tests__/open-sentence";
import { seedChunk } from "../../__tests__/registry-states";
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
import { issueQuery, whoAmIQuery } from "../../api/queries";
import { TurnFirstScreen } from "../../components/turn-first-screen";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { commentDeliveries } from "../conversation/delivery";
import { heldSends } from "../conversation/held-sends";
import { saveCommentEdit } from "../conversation/send-request";
import { unsentDraftsOf } from "../conversation/unsent-drafts";
import { runningAgent } from "../credentials/agent-fixture";
import { NoTooltips } from "../issue-page/NoTooltips";
import { namesValues } from "../refs/agent-registry-data";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { quotableSelection, quoteSelection } from "../threads/quote-reply";
import { seedUnread } from "../threads/replies-fixture";
import { KEPT_SEND_RESUME_MS } from "../writes/write-storage";
import { marginReplySendKey } from "./margin-context";
import { ThreadCard } from "./ThreadCard";
import {
  type CommentActionFailure,
  LOST_ACCEPT_WORDS,
  useCommentActionQueue,
} from "./useCommentActionQueue";
import type { Thread, ThreadComment } from "./useMarginItems";
import { useMarginReply } from "./useMarginReply";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(closeOpenDocument);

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
  }),
  wrapper?: ComponentType<{ children: ReactNode }>,
  address = "/"
) {
  return render(
    <MemoryRouter initialEntries={[address]}>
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
          pendingAction={undefined}
          thread={currentThread}
          viewerLogin="alice"
          {...overrides}
        />
      </QueryClientProvider>
    </MemoryRouter>,
    { wrapper }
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

// If this test fails because it is brittle, delete it.
test.each([
  ["a comment that mentions one agent mentions nobody", {}, {}],
  [
    "a post sent to one agent goes to that agent",
    { addressed_to: "session:planner" },
    { delivery: "btw", mentions: [{ target: "session:planner" }] },
  ],
])("a card's reply that names nobody under %s", async (_name, written, sent) => {
  const user = userEvent.setup();
  const target = "session:planner";
  const delivered = (delivery: string, created_at: string) => [
    { attempt: 1, created_at, delivery, session_id: "planner", state: "sent", target } as never,
  ];
  const createComment = spyOn(api, "createComment").mockReturnValue(new Promise(() => {}));
  const states = spyOn(api, "listAgentStates").mockResolvedValue([]);
  const known = spyOn(api, "getKnownSessions").mockResolvedValue([]);
  const view = renderCard(
    thread({
      replies: [{ ...reply, deliveries: delivered("btw", reply.created_at) }],
      root: {
        comment: {
          ...root,
          deliveries: delivered("steer", root.created_at),
          mentions: [{ delivery: "steer", session_id: "planner", target }],
          ...written,
        },
        kind: "comment",
      },
    })
  );
  try {
    await user.click(screen.getByLabelText("Reply"));
    await user.paste("Ship it.");
    await user.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
    expect(createComment.mock.calls[0]?.[1]).toEqual({
      body: "Ship it.",
      reply_to: root.id,
      ...sent,
    });
  } finally {
    view.unmount();
    states.mockRestore();
    known.mockRestore();
    createComment.mockRestore();
  }
});

test.each([
  [false, "own"],
  [true, "own"],
  [false, "passage and own"],
  [true, "passage and own"],
] as const)(
  "with deleted root %s, a reply's %s words quote the reply",
  async (deletedRoot, selected) => {
    const quoted: { id: string; blocks: readonly string[] }[] = [];
    const second = {
      ...reply,
      id: "reply-2",
      body: "Second reply",
      reply_block: {
        block_id: "b1",
        node: `comment/${reply.id}#b1`,
        ref: `dispatch://CORE-1/comment/${reply.id}#b-b1`,
        removed: false,
        text: "First reply",
      },
    };
    const view = renderCard(
      thread({
        replies: [reply, second],
        root: {
          comment: {
            ...root,
            ...(deletedRoot ? { deleted_at: "2026-09-10T00:03:00Z", deleted_by: root.author } : {}),
          },
          kind: "comment",
        },
      }),
      {
        onQuoteReply: (blocks) => quoted.push({ id: root.id, blocks }),
        replyToReply: {
          disabled: false,
          press: () => {},
          quote: (reply, blocks) => quoted.push({ id: reply.id, blocks }),
        },
      }
    );
    try {
      const words = await screen.findByText("Second reply");
      const row = words.closest<HTMLElement>("[data-reply]");
      if (row === null) throw new Error("expected the second reply's row");
      await waitFor(() => expect(row).toHaveTextContent("Replying to alice's passage"));
      act(() => within(view.container).getAllByRole("button", { name: "Edit" })[0]?.focus());
      const range = document.createRange();
      range.selectNodeContents(words);
      if (selected === "passage and own") {
        const passage = within(row).getByText(/First reply/);
        range.setStart(passage.firstChild ?? passage, 0);
      }
      const selection = window.getSelection();
      selection?.removeAllRanges();
      selection?.addRange(range);
      act(() => {
        quoteSelection();
      });
      expect(quoted.map(({ id }) => id)).toEqual(["reply-2"]);
      expect(quoted[0]?.blocks.at(-1)).toBe("Second reply");
    } finally {
      view.unmount();
      window.getSelection()?.removeAllRanges();
    }
  }
);

test.each(["deleted", "disabled"] as const)(
  "selected words in a %s reply do not use the root's quote target",
  async (held) => {
    const view = renderCard(
      thread({
        replies: [
          {
            ...reply,
            ...(held === "deleted"
              ? { deleted_at: "2026-09-10T00:03:00Z", deleted_by: root.author }
              : {}),
          },
        ],
      }),
      {
        onQuoteReply: () => {},
        replyToReply: { disabled: held === "disabled", press: () => {}, quote: () => {} },
      }
    );
    try {
      const words = await screen.findByText(
        held === "deleted" ? /^Deleted by alice/ : "First reply"
      );
      act(() => within(view.container).getAllByRole("button", { name: "Edit" })[0]?.focus());
      const range = document.createRange();
      range.selectNodeContents(words);
      const selection = window.getSelection();
      selection?.removeAllRanges();
      selection?.addRange(range);
      expect(quotableSelection()).toBeNull();
    } finally {
      view.unmount();
      window.getSelection()?.removeAllRanges();
    }
  }
);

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

test("a folded card says who wrote it and when above its words, once", async () => {
  const editedRoot = comment("root-1", "Root comment", root.created_at, {
    edited_at: "2026-09-10T00:04:00Z",
  });
  const view = renderCard(thread({ root: { comment: editedRoot, kind: "comment" } }), {
    expanded: false,
  });
  try {
    const card = screen.getByTestId("margin-comment-root-1");
    const words = await within(card).findByText("Root comment");
    const times = card.querySelectorAll(`time[datetime="${root.created_at}"]`);
    expect(times, "the folded card draws its comment's time once").toHaveLength(1);
    const byline = times[0]?.closest("p");
    expect(byline, "the folded card draws no line with its comment's time").not.toBeNull();
    expect(byline?.textContent).toStartWith("alice · ");
    const quote = within(card).getByText("selected text");
    for (const [what, below] of [
      ["the quote", quote],
      ["the words", words],
    ] as const) {
      expect(
        byline?.compareDocumentPosition(below) ?? 0,
        `the byline does not stand above ${what}`
      ).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
    }
    expect(card.textContent?.match(/edited/g) ?? []).toHaveLength(1);
    expect(within(card).getByRole("button", { expanded: false })).toContainElement(byline ?? null);
  } finally {
    view.unmount();
  }
});

test("a folded card names an agent's comment by the name the comment carries, with no read", async () => {
  const listAgentStates = spyOn(api, "listAgentStates").mockResolvedValue([]);
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const agentRoot = comment("root-1", "Root comment", root.created_at, {
    author: { id: "agent-1", kind: "session", origin: { session_title: "Reviewer" } },
  });
  const view = renderCard(thread({ root: { comment: agentRoot, kind: "comment" } }), {
    expanded: false,
  });
  try {
    const card = screen.getByTestId("margin-comment-root-1");
    await within(card).findByText("Root comment");
    const byline = card.querySelector(`time[datetime="${root.created_at}"]`)?.closest("p");
    expect(byline?.textContent).toStartWith("Reviewer · ");
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(listAgentStates, "the folded card read its agent's live state").not.toHaveBeenCalled();
    expect(listAgents, "the folded card read the list of agents").not.toHaveBeenCalled();
  } finally {
    view.unmount();
    listAgentStates.mockRestore();
    listAgents.mockRestore();
  }
});

for (const [where, wrapper, unnamed] of [
  ["today's page", undefined, "session:01234567…"],
  ["the new issue page", NoTooltips, "An agent"],
] as const) {
  for (const [whom, account, shown] of [
    ["a person", { owner: "alice" }, " (for alice)"],
    ["a service", { service: "system:serviceaccount:legion:dispatch" }, " (as legion/dispatch)"],
  ] as const) {
    test(`on ${where} a folded card says for whom an agent without a name wrote, for ${whom}`, async () => {
      const agentRoot = comment("root-1", "Root comment", root.created_at, {
        author: { id: "0123456789abcdef", kind: "session", ...account },
      });
      const view = renderCard(
        thread({ root: { comment: agentRoot, kind: "comment" } }),
        { expanded: false },
        undefined,
        wrapper
      );
      try {
        const card = screen.getByTestId("margin-comment-root-1");
        const byline = card.querySelector(`time[datetime="${root.created_at}"]`)?.closest("p");
        expect(byline?.textContent).toStartWith(`${unnamed}${shown} · `);
      } finally {
        view.unmount();
      }
    });
  }
}

for (const [where, wrapper, tooltip] of [
  ["today's page", undefined, "0123456789abcdef"],
  ["the new issue page", NoTooltips, null],
] as const) {
  test(`on ${where} a folded card with no words of its own shows that its agent is running`, async () => {
    const agentRoot = comment("root-1", "Hidden note.", root.created_at, {
      anchor: null,
      author: { id: "0123456789abcdef", kind: "session" },
    });
    const client = newQueryClient();
    seedChunk(client, namesValues({ sessions: ["0123456789abcdef"] }), [
      runningAgent({ session_id: "0123456789abcdef", title: "" }),
    ]);
    const view = renderCard(
      thread({
        anchor: null,
        replies: [],
        root: { comment: { ...agentRoot, body_tree: snippetTree("") }, kind: "comment" },
      }),
      { expanded: false },
      client,
      wrapper
    );
    try {
      const card = screen.getByTestId("margin-comment-root-1");
      const byline = card.querySelector<HTMLElement>(`p:has(time[datetime="${root.created_at}"])`);
      await waitFor(() =>
        expect(
          within(byline ?? card).getByRole("img", { name: /^Running/ }),
          "the folded card does not say that its agent is running"
        ).toBeVisible()
      );
      const name = byline?.querySelector('[data-agent-name="0123456789abcdef"]');
      expect(name?.getAttribute("title") ?? null).toBe(tooltip);
    } finally {
      view.unmount();
    }
  });
}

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
  const getCommentBody = spyOn(api, "getCommentBody").mockResolvedValue({
    answer: { blocks: [], body: root.body, id: root.id, indexed: false },
    etag: '"0"',
  });
  const saveCommentBody = spyOn(api, "saveCommentBody").mockResolvedValue(undefined);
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
          pendingAction={undefined}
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

for (const [name, action] of [
  ["Resolve", "resolve"],
  ["Reopen", "reopen"],
] as const) {
  test(`${name} is held while a write on its card is out: it keeps the focus, says it is busy and sends nothing`, async () => {
    const user = userEvent.setup();
    const actions: string[] = [];
    const onAction = (_id: string, sent: string) => actions.push(sent);
    const resolved = action === "reopen";
    const shown = thread({
      resolved,
      root: {
        comment: comment("root-1", "Root comment", "2026-09-10T00:00:00Z", { resolved }),
        kind: "comment",
      },
    });
    const held = renderCard(shown, {
      onAction,
      pendingAction: { kind: resolved ? "resolve" : "reopen", sent: true },
    });
    try {
      const button = screen.getByRole("button", { name });
      expect(button).toHaveAttribute("aria-disabled", "true");
      expect(button).toHaveAttribute("aria-busy", "true");
      act(() => button.focus());
      await user.keyboard("{Enter}");
      await user.click(button);
      expect(button).toHaveFocus();
      expect(actions).toEqual([]);
    } finally {
      held.unmount();
    }

    const idle = renderCard(shown, { onAction });
    try {
      const button = screen.getByRole("button", { name });
      expect(button).not.toHaveAttribute("aria-disabled");
      await user.click(button);
      expect(actions).toEqual([action]);
    } finally {
      idle.unmount();
    }
  });
}

test("an expanded text thread can keep its posts visible with Reply closed", async () => {
  const user = userEvent.setup();
  const onToggle = jest.fn();
  const view = renderCard(undefined, {
    onToggle,
    reply: {
      close: () => {},
      isOpen: false,
      mutationKey: undefined,
      open: () => undefined,
      post: undefined,
    },
  });
  try {
    expect(screen.getByText("Root comment")).toBeVisible();
    expect(screen.getByText("First reply")).toBeVisible();
    expect(screen.queryByRole("textbox", { name: "Reply" })).toBeNull();
    await user.click(screen.getByRole("button", { name: "Reply" }));
    expect(onToggle).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

const NO_HELD_REPLIES: ReadonlySet<string> = new Set();

function AgentThreadCard({ agentThread }: { agentThread: Thread }) {
  const reply = useMarginReply(agentThread, {
    expanded: true,
    held: NO_HELD_REPLIES,
    named: agentThread.key,
  });
  return (
    <EditableCard
      actionFailure={undefined}
      artifactSlug="spec"
      expanded
      hovered={false}
      isClosed={false}
      onAction={() => {}}
      onEdit={async () => undefined}
      onOpenReply={() => reply.open(agentThread.key, { mentionAgent: true })}
      onRetryAction={() => {}}
      onToggle={reply.close}
      owner={{ key: "CORE-1", kind: "issue" }}
      pendingAction={undefined}
      reply={reply}
      thread={agentThread}
      viewerLogin="alice"
    />
  );
}

for (const { kept, name, typed } of [
  { kept: false, name: "that holds only the agent's mention is not kept", typed: "" },
  { kept: true, name: "with words after the agent's mention is kept", typed: "go on" },
]) {
  test(`a cancelled reply ${name}`, async () => {
    const user = userEvent.setup();
    const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
    const agentRoot = comment("root-1", "Root comment", root.created_at, {
      author: { id: "agent-1", kind: "session", origin: { session_title: "Reviewer" } },
    });
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={newQueryClient()}>
          <AgentThreadCard
            agentThread={thread({ replies: [], root: { comment: agentRoot, kind: "comment" } })}
          />
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      await user.click(screen.getByRole("button", { name: "Reply" }));
      const field = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
      expect(field.value).toBe("[@Reviewer](dispatch://agent/agent-1) ");
      if (typed !== "") await user.type(field, typed);
      await user.click(screen.getByRole("button", { name: "Cancel reply" }));
      expect(screen.queryByRole("textbox", { name: "Reply" })).toBeNull();
      expect(/is kept/.test(screen.getByTestId("margin-comment-root-1").textContent ?? "")).toBe(
        kept
      );
    } finally {
      view.unmount();
      listAgents.mockRestore();
    }
  });
}

test("an edit that names an agent leaves the reader's open reply and their focus alone", async () => {
  const user = userEvent.setup();
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const queryClient = newQueryClient();
  const page = (rootComment: Comment) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AgentThreadCard
          agentThread={thread({ replies: [], root: { comment: rootComment, kind: "comment" } })}
        />
        <textarea aria-label="Foot" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(page(root));
  try {
    await user.click(screen.getByRole("button", { name: "Reply" }));
    const field = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
    await user.type(field, "My answer");
    const foot = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Foot" });
    await user.type(foot, "Then ");

    view.rerender(
      page({
        ...root,
        body: "Root comment for the reviewer",
        edited_at: "2026-09-10T00:02:00Z",
        mentions: [{ delivery: "steer", session_id: "agent-1", target: "session:agent-1" }],
      })
    );
    await afterFrameAndTasks();
    expect(document.activeElement, "the edit moved the focus").toBe(foot);
    await user.keyboard("this");
    expect({
      foot: foot.value,
      reply: screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Reply" }).value,
      sameField: screen.getByRole("textbox", { name: "Reply" }) === field,
    }).toEqual({ foot: "Then this", reply: "My answer", sameField: true });
  } finally {
    view.unmount();
    listAgents.mockRestore();
  }
});

test("a press begun on a held Resolve and let go after the thread is resolved does not reopen it", async () => {
  const user = userEvent.setup();
  const actions: string[] = [];
  const onAction = (_id: string, action: string) => actions.push(action);
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const resolved = thread({
    resolved: true,
    root: {
      comment: comment("root-1", "Root comment", "2026-09-10T00:00:00Z", {
        resolved: true,
        resolved_at: "2026-09-10T00:02:00Z",
        resolved_by: { id: "bob", kind: "user" },
      }),
      kind: "comment",
    },
  });
  const view = renderCard(
    undefined,
    { onAction, pendingAction: { kind: "accept", sent: true } },
    client
  );
  try {
    await user.pointer({
      keys: "[MouseLeft>]",
      target: screen.getByRole("button", { name: "Resolve" }),
    });
    view.rerender(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <EditableCard
            actionFailure={undefined}
            artifactSlug="spec"
            expanded
            hovered={false}
            isClosed={false}
            onAction={onAction}
            onEdit={async () => undefined}
            onRetryAction={() => {}}
            onToggle={() => {}}
            owner={{ key: "CORE-1", kind: "issue" }}
            pendingAction={undefined}
            thread={resolved}
            viewerLogin="alice"
          />
        </QueryClientProvider>
      </MemoryRouter>
    );
    expect(screen.getByRole("button", { name: "Reopen" })).toBeTruthy();
    await user.pointer({ keys: "[/MouseLeft]" });
    expect(actions).toEqual([]);
  } finally {
    view.unmount();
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

function ToggledCard(props: Omit<EditableCardProps, "expanded" | "onToggle">) {
  const [expanded, setExpanded] = useState(true);
  return (
    <EditableCard {...props} expanded={expanded} onToggle={() => setExpanded((open) => !open)} />
  );
}

test("an Enter held on Cancel reply closes the thread and does not open it again from its card, until it is let go", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient();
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
          pendingAction={undefined}
          thread={thread()}
          viewerLogin="alice"
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    act(() => screen.getByRole("button", { name: "Cancel reply" }).focus());
    await user.keyboard("{Enter>}");
    const card = await screen.findByRole("button", { expanded: false });
    expect(card).toHaveFocus();
    const opens = (repeat: boolean) =>
      card.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Enter", repeat })
      );
    expect(opens(true)).toBe(false);
    await user.keyboard("{/Enter}");
    expect(opens(false)).toBe(true);
  } finally {
    view.unmount();
  }
});

const replyKey = marginReplySendKey(root.id);

const refusedText = "Couldn't send — the server is down";

const stoppedText = STOPPED_NOTES.comment;

const rootReply = { actor: root.author, excerpt: "", id: root.id, parentKind: "comment" } as const;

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
          pendingAction={undefined}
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
            pendingAction={undefined}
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
            pendingAction={undefined}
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

test("a terminal suggestion shows the person who accepted it and has no Reopen control", async () => {
  const accepted = comment("root-1", "Suggested replacement.", "2026-09-10T00:00:00Z", {
    resolved: true,
    resolved_at: "2026-09-10T00:03:00Z",
    resolved_by: { id: "alice", kind: "user" },
    suggestion: { accepted: true, replace_with: "Replacement" },
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  answerRequests(
    http.get(`/api/v2/comments/${accepted.id}`, () =>
      Response.json({
        ...accepted,
        replies: [],
        suggestion_decision: { actor: { id: "bob", kind: "user" }, at: "2026-09-10T00:02:00Z" },
      })
    )
  );
  const view = renderCard(
    thread({
      resolved: true,
      root: { comment: accepted, kind: "comment" },
    }),
    {},
    queryClient
  );
  try {
    expect(screen.queryByRole("button", { name: "Reopen" })).not.toBeInTheDocument();
    expect(await screen.findByText(/Accepted by bob/)).not.toBeNull();
    expect(screen.getByText(/Resolved by alice/)).not.toBeNull();
  } finally {
    view.unmount();
  }
});

test("an expanded suggestion names its decider as soon as the pending decision lands", async () => {
  const at = "2026-09-10T00:02:00Z";
  const actor = { id: "bob", kind: "user" } as const;
  const suggestion = { accepted: true, replace_with: "Replacement" };
  const pending = suggestionThread({ resolved: true, suggestion });
  const landed = suggestionThread({
    resolved: true,
    resolved_at: at,
    resolved_by: actor,
    suggestion,
  });
  let committed = false;
  let prematureReads = 0;
  answerRequests(
    http.get(`/api/v2/comments/${root.id}`, () => {
      if (!committed) {
        prematureReads++;
        return Response.json({
          ...root,
          replies: [],
          suggestion: { accepted: null, replace_with: "Replacement" },
        });
      }
      return Response.json({
        ...root,
        replies: [],
        resolved: true,
        resolved_at: at,
        resolved_by: actor,
        suggestion,
        suggestion_decision: { actor, at },
      });
    })
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const tree = (pendingAction: boolean) => (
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
          pendingAction={pendingAction ? { kind: "accept", sent: true } : undefined}
          thread={{ ...(pendingAction ? pending : landed), resolved: true }}
          viewerLogin="bob"
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(true));
  try {
    expect(screen.getByText("Saving…")).toBeInTheDocument();
    await afterFrameAndTasks();
    committed = true;
    view.rerender(tree(false));
    expect(await screen.findByText(/Accepted by bob/)).toBeVisible();
    expect(screen.queryByText(/Resolved by bob/)).not.toBeInTheDocument();
    expect(prematureReads).toBe(0);
  } finally {
    view.unmount();
  }
});

function suggestionThread(overrides: Partial<ThreadComment> = {}): Thread {
  const suggested = comment("root-1", "Suggested replacement.", "2026-09-10T00:00:00Z", {
    suggestion: { accepted: null, replace_with: "Replacement" },
    ...overrides,
  });
  return thread({ replies: [], root: { comment: suggested, kind: "comment" } });
}

test.each(["comment", "suggestion"] as const)(
  "a collapsed wordless %s keeps its first-text presentation over an equal tree and updates for a changed tree",
  async (kind) => {
    const current =
      kind === "suggestion"
        ? suggestionThread({ anchor: null, body: "Hidden note." })
        : thread({
            anchor: null,
            replies: [],
            root: {
              comment: comment("root-1", "Hidden note.", root.created_at, { anchor: null }),
              kind: "comment",
            },
          });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const draw = (tree: DisplayTree): ReactNode => (
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <TurnFirstScreen.Provider value="first-text">
            <EditableCard
              actionFailure={undefined}
              artifactSlug="spec"
              expanded={false}
              hovered={false}
              isClosed={false}
              onAction={() => {}}
              onEdit={async () => undefined}
              onRetryAction={() => {}}
              onToggle={() => {}}
              owner={{ key: "CORE-1", kind: "issue" }}
              pendingAction={undefined}
              thread={{
                ...current,
                root: {
                  comment: { ...current.root.comment, body_tree: tree },
                  kind: "comment",
                },
              }}
              viewerLogin="alice"
            />
          </TurnFirstScreen.Provider>
        </QueryClientProvider>
      </MemoryRouter>
    );
    const empty = snippetTree("");
    const view = render(draw(empty));
    try {
      await afterFrameAndTasks();
      const card = screen.getByTestId("margin-comment-root-1");
      const firstText = card.querySelector('[elementtiming="first-text"]');
      expect(firstText?.textContent).toContain(kind === "suggestion" ? "Replacement" : "alice");
      expect(card.querySelector("[data-markdown-preview]")?.textContent).toBe("");

      view.rerender(draw(structuredClone(empty)));
      await afterFrameAndTasks();
      expect(card.querySelector('[elementtiming="first-text"]')).toBe(firstText);
      expect(firstText?.isConnected).toBe(true);
      expect(firstText?.textContent).toContain(kind === "suggestion" ? "Replacement" : "alice");

      view.rerender(draw(snippetTree("Visible note.")));
      await afterFrameAndTasks();
      expect(card.querySelector("[data-markdown-preview]")?.textContent).toBe("Visible note.");
      expect(card.querySelector('[elementtiming="first-text"]')?.textContent).toBe("Visible note.");
      expect(firstText?.isConnected).toBe(false);
      expect(card.querySelector("ins")).toBeNull();
    } finally {
      view.unmount();
    }
  }
);

test.each(["Accept suggestion", "Reject suggestion"])(
  "%s is held while a write on its card is out: it keeps the focus, says it is busy and sends nothing",
  async (name) => {
    const user = userEvent.setup();
    const actions: string[] = [];
    openWithSentences(root);
    const view = renderCard(suggestionThread(), {
      onAction: (_id, action) => actions.push(action),
      pendingAction: { kind: "accept", sent: true },
    });
    try {
      const button = screen.getByRole("button", { name });
      expect(button).toHaveAttribute("aria-disabled", "true");
      expect(button).toHaveAttribute("aria-busy", "true");
      act(() => button.focus());
      await user.keyboard("{Enter}");
      await user.click(button);
      expect(button).toHaveFocus();
      expect(actions).toEqual([]);
    } finally {
      view.unmount();
    }
  }
);

test("a collapsed suggestion card with its sentence offers Accept and Reject, and each acts without selecting", async () => {
  const user = userEvent.setup();
  openWithSentences(root);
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

const ACCEPT = { name: "Accept suggestion" };
const REJECT = { name: "Reject suggestion" };
const IN_DOCUMENT = { name: "Open in document" };

test.each([true, false])(
  "with its sentence, a suggestion card (expanded: %p) shows it whole and describes Accept by it",
  (expanded) => {
    openWithSentences(root);
    const view = renderCard(suggestionThread(), { expanded });
    try {
      const accept = screen.getByRole("button", ACCEPT);
      expect(accept).toHaveAccessibleDescription(
        "It reads removed selected text added Replacement in the text."
      );
      expect(screen.queryByRole("link", IN_DOCUMENT)).toBeNull();
      expect(view.container.querySelector("[class*=line-clamp]")).toBeNull();
    } finally {
      view.unmount();
    }
  }
);

const REASONS: Readonly<Record<string, Partial<ThreadComment>>> = {
  "a reason of its own": { body: "Say when." },
  "a reason without words": { body: "Hidden note.", body_tree: snippetTree("") },
  "the default reason": {},
};

test.each(
  ["folded", "opened", "opened with its edit box"].flatMap((view) =>
    Object.keys(REASONS).flatMap((reason) =>
      CHANGES.map((change) => [view, reason, change.name, change] as const)
    )
  )
)(
  "%s, with %s, the card of %s shows the sentence that describes its Accept",
  async (view, reason, _name, { described, mark, quote, replaceWith }) => {
    const user = userEvent.setup();
    const readBody = spyOn(api, "getCommentBody").mockResolvedValue({
      answer: { blocks: [], body: "Say when.", id: root.id, indexed: false },
      etag: '"0"',
    });
    const anchor = { ...root.anchor, quote } as NonNullable<Comment["anchor"]>;
    openWithSentences({ anchor, mark });
    const card = renderCard(
      suggestionThread({
        ...REASONS[reason],
        anchor,
        suggestion: { accepted: null, replace_with: replaceWith },
      }),
      { expanded: view !== "folded" }
    );
    try {
      await afterFrameAndTasks();
      if (view === "opened with its edit box") {
        await user.click(screen.getByRole("button", { name: "Edit" }));
        expect(await screen.findByRole("button", { name: "Save" })).toBeVisible();
      }
      expect(screen.getByRole("button", ACCEPT)).toHaveAccessibleDescription(described);
    } finally {
      card.unmount();
      readBody.mockRestore();
    }
  }
);

test.each([true, false])(
  "without its sentence, a suggestion card (expanded: %p) offers Reject, and the link only while its document is closed",
  (expanded) => {
    const queryClient = newQueryClient();
    const spec = {
      id: "artifact-1",
      issue_key: "CORE-1",
      kind: "doc",
      primary: true,
      slug: "spec",
    };
    queryClient.setQueryData(issueQuery("CORE-1").queryKey, { artifacts: [spec] } as IssueDetails);
    const view = renderCard(suggestionThread(), { expanded }, queryClient);
    try {
      const reject = screen.getByRole("button", REJECT);
      expect(screen.queryByRole("button", ACCEPT)).toBeNull();
      expect(screen.getByRole("link", IN_DOCUMENT)).toHaveAttribute(
        "href",
        "/issues/CORE-1/spec?comment=root-1"
      );
      expect(view.container.querySelector("del")).toHaveTextContent("selected text");

      openWithSentences({ anchor: { ...root.anchor, mark_id: "another" } as Comment["anchor"] });
      expect(screen.queryByRole("link", IN_DOCUMENT)).toBeNull();
      expect(screen.queryByRole("button", ACCEPT)).toBeNull();

      openWithSentences(root);
      expect(screen.getByRole("button", ACCEPT).nextElementSibling).toBe(reject);
    } finally {
      view.unmount();
    }
  }
);

test.each(
  WITHOUT_ACCEPT.flatMap((why) => [true, false].map((expanded) => [why, expanded] as const))
)(
  "while %s, a suggestion card (expanded: %p) keeps its sentence and offers Reject alone",
  (why, expanded) => {
    openWithSentences(root);
    const view = renderCard(suggestionThread(), { expanded });
    try {
      const card = screen.getByTestId("margin-comment-root-1");
      const reject = screen.getByRole("button", REJECT);
      openWithoutAccept(why, root);

      expect(screen.queryByRole("button", ACCEPT)).toBeNull();
      expect(screen.getByRole("button", REJECT) === reject).toBe(true);
      expect(card.textContent).toMatch(/It reads removed .* added Replacement in the text\./);
      expect(screen.queryByRole("link", IN_DOCUMENT)).toBeNull();

      openWithSentences(root);
      expect(screen.getByRole("button", ACCEPT)).toHaveAccessibleDescription(
        "It reads removed selected text added Replacement in the text."
      );
    } finally {
      view.unmount();
    }
  }
);

test.each(WITHOUT_ACCEPT)(
  "a refused Accept offers no Retry while %s, says nothing of one, and a focus on it goes to the card",
  (why) => {
    const actionFailure = {
      id: "root-1",
      kind: "accept",
      message: "Not saved. Retry sends it again.",
      messageWithoutRetry: "Not saved.",
      retryable: true,
    } as const;
    openWithSentences(root);
    const view = renderCard(suggestionThread(), { actionFailure });
    try {
      const retry = screen.getByRole("button", { name: "Retry" });
      expect(screen.getByText("Not saved. Retry sends it again.")).toBeVisible();
      act(() => retry.focus());

      openWithoutAccept(why, root);
      expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
      expect(screen.getByText("Not saved.")).toBeVisible();
      expect(screen.getByTestId("margin-comment-root-1")).toHaveFocus();
    } finally {
      view.unmount();
    }
  }
);

test.each([
  ["accept", "Not saved.", 0],
  ["reject", "Not saved. Retry sends it again.", 1],
] as const)("on a closed issue a refused %s says: %s", (kind, said, retries) => {
  openWithSentences(root);
  const view = renderCard(suggestionThread(), {
    actionFailure: {
      id: "root-1",
      kind,
      message: "Not saved. Retry sends it again.",
      messageWithoutRetry: kind === "accept" ? "Not saved." : undefined,
      retryable: true,
    },
    isClosed: true,
  });
  try {
    expect(screen.queryByRole("button", ACCEPT)).toBeNull();
    expect(screen.getByText(said)).toBeVisible();
    expect(screen.queryAllByRole("button", { name: "Retry" })).toHaveLength(retries);
  } finally {
    view.unmount();
  }
});

test.each([
  ["?conversation=tree", "/issues/CORE-1/spec?comment=root-1&conversation=tree"],
  ["", "/issues/CORE-1/spec?comment=root-1"],
])("on an issue's Children tab at %j, the link to the document is %s", (search, href) => {
  const queryClient = newQueryClient();
  queryClient.setQueryData(issueQuery("CORE-1").queryKey, {
    artifacts: [
      { id: "artifact-1", issue_key: "CORE-1", kind: "doc", primary: true, slug: "spec" },
    ],
  } as IssueDetails);
  const view = renderCard(
    suggestionThread(),
    {},
    queryClient,
    undefined,
    `/issues/CORE-1/children${search}`
  );
  try {
    expect(screen.getByRole("link", IN_DOCUMENT).getAttribute("href")).toBe(href);
  } finally {
    view.unmount();
  }
});

test("for a reader of the newer issue page, the link to a project's document names no conversation", () => {
  const choice = userPreferenceStorageKey("alice", "issue.page");
  window.localStorage.setItem(choice, "outline");
  const queryClient = newQueryClient();
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const view = renderCard(
    suggestionThread({ issue_key: null }),
    { owner: { artifactId: "artifact-1", kind: "document", project: "CORE", slug: "notes" } },
    queryClient
  );
  try {
    expect(screen.getByRole("link", IN_DOCUMENT).getAttribute("href")).toBe(
      "/projects/CORE/documents/notes?comment=root-1"
    );
  } finally {
    view.unmount();
    window.localStorage.removeItem(choice);
  }
});

function QueuedCards({ ids }: { ids: readonly string[] }): ReactNode {
  const queue = useCommentActionQueue({ comments: undefined });
  return ids.map((id) => {
    const suggested = comment(id, "Suggested replacement.", "2026-09-10T00:00:00Z", {
      anchor: { ...root.anchor, mark_id: id } as Comment["anchor"],
      suggestion: { accepted: null, replace_with: "Replacement" },
    });
    return (
      <EditableCard
        actionFailure={queue.actionFailures.get(id)}
        artifactSlug="spec"
        expanded={false}
        hovered={false}
        isClosed={false}
        key={id}
        onAction={(of, kind) => queue.mutateItem({ id: of, kind })}
        onEdit={async () => undefined}
        onRetryAction={queue.retryItem}
        onToggle={() => {}}
        owner={{ key: "CORE-1", kind: "issue" }}
        pendingAction={queue.pendingActions.get(id)}
        thread={thread({ key: id, replies: [], root: { comment: suggested, kind: "comment" } })}
        viewerLogin="alice"
      />
    );
  });
}

function renderQueued(...ids: readonly string[]) {
  const answer = Promise.withResolvers<never>();
  const accept = spyOn(api, "acceptComment").mockReturnValue(answer.promise);
  const marks = (...shown: readonly string[]) =>
    openWithSentences(
      root,
      ...shown.map((id) => ({ anchor: { ...root.anchor, mark_id: id } as Comment["anchor"] }))
    );
  marks(...ids);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={newQueryClient()}>
        <main>
          <QueuedCards ids={ids} />
        </main>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    card: (id: string) => screen.getByTestId(`margin-comment-${id}`),
    done: () => {
      view.unmount();
      accept.mockRestore();
    },
    marks,
    refuse: () => act(async () => answer.reject(new ApiError(403, { error: "not your thread" }))),
  };
}

test("an Accept on its way keeps the sentence it was pressed on, and a waiting one shows the text of now", async () => {
  const user = userEvent.setup();
  const { card, done, marks } = renderQueued("sent", "waits");
  try {
    await user.click(within(card("sent")).getByRole("button", ACCEPT));
    await user.click(within(card("waits")).getByRole("button", ACCEPT));

    marks();

    for (const id of ["sent", "waits"]) {
      expect(within(card(id)).getByRole("button", ACCEPT)).toHaveAttribute("aria-busy", "true");
      expect(within(card(id)).queryByRole("link", IN_DOCUMENT)).toBeNull();
    }
    expect(card("sent")).toHaveTextContent("It reads removed selected text");
    expect(card("waits")).not.toHaveTextContent("It reads");
  } finally {
    done();
  }
});

test("an accept that lost its new words to another edit says so on its card, with no Retry", async () => {
  const user = userEvent.setup();
  openWithSentences(root);
  const { card, done } = renderQueued("one");
  const accept = spyOn(api, "acceptComment").mockResolvedValue({
    id: "one",
    lost: true,
  } as AcceptSuggestionResponse);
  try {
    await user.click(within(card("one")).getByRole("button", ACCEPT));

    expect(await within(card("one")).findByText(LOST_ACCEPT_WORDS)).toBeVisible();
    expect(accept).toHaveBeenCalledTimes(1);
    expect(within(card("one")).queryByRole("button", { name: "Retry" })).toBeNull();
  } finally {
    done();
  }
});

test.each(["nothing", "an Accept pressed by keyboard that is then refused"])(
  "the focus on an Accept whose sentence goes after %s goes to the card, never to Reject",
  async (before) => {
    const user = userEvent.setup();
    const { card, done, marks, refuse } = renderQueued("one");
    try {
      act(() => within(card("one")).getByRole("button", ACCEPT).focus());
      if (before !== "nothing") await user.keyboard("{Enter}");

      marks();
      if (before !== "nothing") await refuse();

      expect(within(card("one")).queryByRole("button", ACCEPT)).toBeNull();
      expect(within(card("one")).getByRole("button", REJECT)).toBeVisible();
      await waitFor(() => expect(document.activeElement === card("one")).toBe(true));
    } finally {
      done();
    }
  }
);

test("an expanded suggestion card offers Accept and Reject exactly once", () => {
  openWithSentences(root);
  const view = renderCard(suggestionThread());

  try {
    expect(screen.getAllByRole("button", { name: "Accept suggestion" })).toHaveLength(1);
    expect(screen.getAllByRole("button", { name: "Reject suggestion" })).toHaveLength(1);
    expect(screen.queryByRole("button", { name: "Resolve" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a suggestion whose Accept was refused as already decided offers no Accept and no Resolve while it reads as undecided", () => {
  openWithSentences(root);
  const suggested = suggestionThread();
  const view = renderCard(suggested, {
    actionFailure: {
      decided: true,
      id: suggested.root.comment.id,
      kind: "accept",
      message: "This suggestion was already decided.",
      retryable: false,
    },
  });
  try {
    expect(screen.getByText("This suggestion was already decided.")).toBeVisible();
    expect(screen.queryByRole("button", { name: "Resolve" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Accept suggestion" })).toBeNull();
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

test("an open suggestion card shows the words it replaces once, struck out beside the new words, and a comment keeps its quote", () => {
  const suggested = renderCard(suggestionThread());
  try {
    const card = screen.getByTestId("margin-comment-root-1");
    expect(card.querySelector("del")).toHaveTextContent("selected text");
    expect(card.querySelector("ins")).toHaveTextContent("Replacement");
    expect(
      within(card).getAllByText("selected text"),
      "the replaced words stand again as a quote above their struck-out copy"
    ).toHaveLength(1);
  } finally {
    suggested.unmount();
  }
  const commented = renderCard(thread());
  try {
    const card = screen.getByTestId("margin-comment-root-1");
    expect(card.querySelector("blockquote")).toHaveTextContent("selected text");
  } finally {
    commented.unmount();
  }
});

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
    deliveries: {
      hasPost: () => false,
      of: (commentId) =>
        commentId === root.id
          ? commentDeliveries([
              {
                attempt: 1,
                comment_id: root.id,
                created_at: new Date().toISOString(),
                delivery: "steer",
                duplicate: false,
                envelope_id: null,
                error: null,
                reply_id: null,
                resolve_error: null,
                session_id: "worker-session",
                state: "failed",
                target: "session:worker-session",
              },
            ])
          : [],
      retry: {
        press: () => {
          retried = true;
        },
        retrying: false,
      },
    },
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

test("a failed action shows its reason, with Retry only when a retry can succeed", () => {
  for (const retryable of [false, true]) {
    const view = renderCard(thread(), {
      actionFailure: {
        id: "comment-1",
        kind: "resolve",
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

const REFUSED: CommentActionFailure = {
  id: "root-1",
  kind: "accept",
  message: "not allowed",
  retryable: true,
};

function inDrawnOrder(...parts: (Element | null)[]): boolean {
  return parts.every(
    (part, place) =>
      part !== null &&
      (place === 0 ||
        Boolean(
          parts[place - 1]?.compareDocumentPosition(part) === Node.DOCUMENT_POSITION_FOLLOWING
        ))
  );
}

test.each([
  ["the whole sentence", () => openWithSentences(root)],
  ["the words alone", () => {}],
])(
  "a refused Accept stands once, under %s that it changes and above the reason and the replies",
  async (_shown, open) => {
    open();
    const view = renderCard(
      {
        ...suggestionThread({ body: "Red reads better here." }),
        lastReplyAt: reply.created_at,
        replies: [reply],
      },
      { actionFailure: REFUSED }
    );
    try {
      const card = screen.getByTestId("margin-comment-root-1");
      const [refusal = null, ...more] = within(card).getAllByRole("alert");
      expect(more).toHaveLength(0);
      const reason = await within(card).findByText("Red reads better here.");
      const replies = within(card).getByRole("list", { name: "Replies" });
      expect(
        inDrawnOrder(
          within(card).getByRole("button", { name: "Reject suggestion" }),
          card.querySelector("del"),
          card.querySelector("ins"),
          refusal,
          reason,
          replies
        )
      ).toBe(true);
    } finally {
      view.unmount();
    }
  }
);

test.each([
  ["under the sentence", () => openWithSentences(root), ["del", "ins"]],
  ["under the head of a card that shows no words", () => {}, []],
] as const)(
  "while the comment is edited, a refused Accept stands once, %s and above the editor",
  async (_where, open, words) => {
    const readBody = spyOn(api, "getCommentBody").mockResolvedValue({
      answer: { blocks: [], body: "Say when.", id: root.id, indexed: false },
      etag: '"0"',
    });
    open();
    const view = renderCard(suggestionThread(), {
      actionFailure: REFUSED,
      editingCommentId: "root-1",
    });
    try {
      expect(await screen.findByRole("button", { name: "Save" })).toBeVisible();
      const card = screen.getByTestId("margin-comment-root-1");
      const [refusal = null, ...more] = within(card).getAllByRole("alert");
      expect(more).toHaveLength(0);
      expect(
        inDrawnOrder(
          within(card).getByRole("button", { name: "Reject suggestion" }),
          ...words.map((word) => card.querySelector(word)),
          refusal,
          within(card).getByRole("textbox", { name: "Edit comment" })
        )
      ).toBe(true);
    } finally {
      view.unmount();
      readBody.mockRestore();
    }
  }
);

test.each([
  ["the words alone, before the link to the document", () => {}, 1],
  ["the whole sentence, with no link", () => openWithSentences(root), 0],
] as const)("on a closed card a refused Accept stands once, after %s", (_shown, open, links) => {
  const queryClient = newQueryClient();
  queryClient.setQueryData(issueQuery("CORE-1").queryKey, {
    artifacts: [
      { id: "artifact-1", issue_key: "CORE-1", kind: "doc", primary: true, slug: "spec" },
    ],
  } as IssueDetails);
  open();
  const view = renderCard(
    suggestionThread(),
    { actionFailure: REFUSED, expanded: false },
    queryClient
  );
  try {
    const card = screen.getByTestId("margin-comment-root-1");
    const [refusal = null, ...more] = within(card).getAllByRole("alert");
    expect(more).toHaveLength(0);
    const shown = within(card).queryAllByRole("link", IN_DOCUMENT);
    expect(shown).toHaveLength(links);
    expect(within(card).queryAllByRole("button", ACCEPT)).toHaveLength(1 - links);
    expect(
      inDrawnOrder(card.querySelector("del"), card.querySelector("ins"), refusal, ...shown)
    ).toBe(true);
  } finally {
    view.unmount();
  }
});

test("a refused Resolve stands once, under the row of its Resolve and above the replies", () => {
  const view = renderCard(thread(), { actionFailure: { ...REFUSED, kind: "resolve" } });
  try {
    const card = screen.getByTestId("margin-comment-root-1");
    const [refusal = null, ...more] = within(card).getAllByRole("alert");
    expect(more).toHaveLength(0);
    expect(
      inDrawnOrder(
        within(card).getByRole("button", { name: "Resolve" }),
        refusal,
        within(card).getByRole("list", { name: "Replies" })
      )
    ).toBe(true);
  } finally {
    view.unmount();
  }
});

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

async function renderUnreadCard(expanded: boolean) {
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

function answerIssueSummaries() {
  return spyOn(api, "getIssueSummary").mockImplementation(async (key) => ({
    documents: [],
    key,
    project: "CORE",
    status: "in_progress",
    title: key === "CORE-2" ? "The other issue" : "The third issue",
  }));
}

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
  const deletedRoot = comment("root-1", root.body, "2026-09-10T00:00:00Z", {
    deleted_at: "2026-09-10T00:05:00Z",
    deleted_by: { id: "alice", kind: "user" },
  });
  const view = renderCard(thread({ root: { comment: deletedRoot, kind: "comment" } }));

  try {
    const card = screen.getByTestId(`margin-comment-${root.id}`);
    expect(card).toHaveTextContent("Deleted by alice");
    expect(await screen.findByText("First reply")).not.toBeNull();
    expect(card).not.toHaveTextContent("Root comment");
  } finally {
    view.unmount();
  }
});

test("a deleted comment offers no Edit and no reply, and its live reply keeps Edit", () => {
  const deleted = {
    deleted_at: "2026-09-10T00:05:00Z",
    deleted_by: { id: "alice", kind: "user" } as const,
  };

  const deletedRoot = renderCard(
    thread({ root: { comment: comment("root-1", "", root.created_at, deleted), kind: "comment" } })
  );
  try {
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
    expect(screen.getByRole("form", { name: "Comment composer" })).toBeTruthy();
  } finally {
    deletedReply.unmount();
  }
});

const deletedRoot = comment("root-1", "", root.created_at, {
  deleted_at: "2026-09-10T00:05:00Z",
  deleted_by: { id: "alice", kind: "user" },
});

function statusLines(card: HTMLElement): string[] {
  return within(card)
    .queryAllByRole("status")
    .map((status) => status.textContent ?? "");
}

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
          pendingAction={undefined}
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

test("a comment deleted in another session while the reader types a reply to it leaves the focus on its card", async () => {
  const user = userEvent.setup();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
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
          pendingAction={undefined}
          thread={current}
          viewerLogin="alice"
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(thread()));
  try {
    const field = screen.getByRole("textbox", { name: "Reply" });
    await user.click(field);
    await user.paste("A reply");
    expect(field).toHaveFocus();
    view.rerender(tree(thread({ root: { comment: deletedRoot, kind: "comment" } })));
    await afterFrameAndTasks();
    expect(field.isConnected).toBe(false);
    expect(screen.getByTestId(`margin-comment-${root.id}`)).toHaveFocus();
  } finally {
    view.unmount();
    queryClient.clear();
  }
});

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
            pendingAction={undefined}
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
      pendingAction={undefined}
      replyMutationKey={replyKey}
      thread={current}
      viewerLogin="alice"
    />
  );
}

for (const decision of ["accept", "reject"] as const) {
  for (const where of ["open", "closed"] as const) {
    const decided = decision === "accept" ? "accepted" : "rejected";
    test(`unsent work: a reply typed on a suggestion the reader then ${decided} stays on screen open and closed, until Discard my draft on the ${where} card drops it`, async () => {
      const user = userEvent.setup();
      const queryClient = new QueryClient({
        defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
      });
      answerRequests(
        http.get(`/api/v2/comments/${root.id}`, () =>
          Response.json({
            ...root,
            replies: [],
            resolved: true,
            resolved_at: "2026-09-10T00:02:00Z",
            resolved_by: { id: "alice", kind: "user" },
            suggestion: { accepted: decision === "accept", replace_with: "Replacement" },
            suggestion_decision: {
              actor: { id: "alice", kind: "user" },
              at: "2026-09-10T00:02:00Z",
            },
          })
        )
      );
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
      openWithSentences(root);
      const view = render(tree(true));
      const card = () => screen.getByTestId(`margin-comment-${root.id}`);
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
        const label = decision === "accept" ? "Accepted" : "Rejected";
        expect(await within(card()).findByText(new RegExp(`${label} by alice`))).toBeVisible();
        expect(within(card()).queryByText(/Resolved by alice/)).not.toBeInTheDocument();
        const open = reading();
        view.rerender(tree(false));
        const closed = reading();
        if (where === "open") view.rerender(tree(true));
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

const KEPT_EDIT_LINE =
  "This comment was deleted, and Dispatch saves no edit of a deleted comment. Your unsaved edit is kept in this browser.";

for (const kept of ["typed", "refused"] as const) {
  test(`an edit ${heldDraftWords[kept]} over a comment deleted since closes, and waits under the deleted line until discarded`, async () => {
    const user = userEvent.setup();
    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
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
            pendingAction={undefined}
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
      const started = field instanceof HTMLTextAreaElement ? field.value : undefined;
      await user.click(field);
      await user.keyboard("{Control>}a{/Control}");
      await user.paste(edit);
      if (kept === "refused") {
        await user.click(screen.getByRole("button", { name: "Save" }));
        await waitFor(() => expect(heldSends(queryClient).get(editKey)?.status).toBe("refused"));
      }
      const saves = onEdit.mock.calls.length;

      view.rerender(tree(thread({ root: { comment: deletedRoot, kind: "comment" } })));
      await within(card()).findByRole("button", { name: "Discard my edit" });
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
          pendingAction={undefined}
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
          pendingAction={undefined}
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
