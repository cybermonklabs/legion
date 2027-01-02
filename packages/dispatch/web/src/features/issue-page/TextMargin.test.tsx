import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import type { Comment, IssueDetails } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { useRef } from "react";
import { MemoryRouter } from "react-router-dom";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerRequests } from "../../__tests__/network";
import { closeOpenDocument, openWithSentences } from "../../__tests__/open-sentence";
import { renderWithQueries } from "../../__tests__/query-provider";
import { ApiError, api } from "../../api/client";
import { issueQuery } from "../../api/queries";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { TextMargin } from "./TextMargin";
import type { AddressedTextThread } from "./text-comment-landing";

let whoAmI: Mock<typeof api.whoAmI>;

beforeEach(() => {
  whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
});

afterEach(() => {
  whoAmI.mockRestore();
});

function comment(id: string, body: string, overrides: Partial<Comment> = {}): Comment {
  return {
    anchor: null,
    ask_id: null,
    author: { id: "bob", kind: "user" },
    body,
    created_at: "2026-09-10T00:00:00Z",
    edited_at: null,
    id,
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...commentDeliveryFields(),
    ...overrides,
  };
}

const root = comment("root-1", "Which ledger does this name?");

const deletedRoot = comment("root-1", "", {
  deleted_at: "2026-09-10T00:05:00Z",
  deleted_by: { id: "bob", kind: "user" },
});

function landingOn(
  reply: Comment,
  rootComment = root,
  replies: Comment[] = [reply]
): AddressedTextThread {
  return {
    artifactSlug: "spec",
    issueKey: "CORE-1",
    named: reply.id,
    reveal: [],
    thread: {
      anchor: null,
      key: root.id,
      lastReplyAt: reply.created_at,
      replies,
      resolved: false,
      root: { comment: rootComment, kind: "comment" },
    },
  };
}

function Margin({ landing }: { landing: AddressedTextThread }) {
  const row = useRef<HTMLDivElement>(null);
  const words = useRef<HTMLDivElement>(null);
  return (
    <div ref={row}>
      <div ref={words} />
      <TextMargin isClosed={false} landing={landing} row={row} words={words} />
    </div>
  );
}

for (const { answered, name, reply } of [
  {
    answered: "reply-1",
    name: "the reply that the address names",
    reply: comment("reply-1", "The export ledger.", { reply_to: root.id }),
  },
  {
    answered: "root-1",
    name: "the root when the address names a deleted reply",
    reply: comment("reply-1", "", {
      deleted_at: "2026-09-10T00:05:00Z",
      deleted_by: { id: "bob", kind: "user" },
      reply_to: root.id,
    }),
  },
]) {
  test(`Reply beside the quoted text answers ${name}`, async () => {
    const user = userEvent.setup();
    const view = render(
      <MemoryRouter>
        <QueryClientProvider
          client={
            new QueryClient({
              defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
            })
          }
        >
          <Margin landing={landingOn(reply)} />
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      await user.click(screen.getByRole("button", { name: "Reply" }));
      const field = await screen.findByRole("textbox", { name: "Reply" });
      expect(
        field.closest("[data-thread-reply-editor]")?.getAttribute("data-thread-reply-editor")
      ).toBe(answered);
    } finally {
      view.unmount();
    }
  });
}

test("a second press of Reply names the agent that an edit added, while the box is empty", async () => {
  const user = userEvent.setup();
  const reply = comment("reply-1", "The export ledger.", { reply_to: root.id });
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const page = (named: Comment) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <Margin landing={landingOn(named)} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(page(reply));
  const box = () => screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
  try {
    await user.click(screen.getByRole("button", { name: "Reply" }));
    expect((await box()).value).toBe("");
    view.rerender(
      page({
        ...reply,
        mentions: [{ delivery: "steer", session_id: "agent-1", target: "session:agent-1" }],
      })
    );
    expect((await box()).value).toBe("");
    await user.click(screen.getByRole("button", { name: "Reply" }));
    expect((await box()).value).toContain("dispatch://agent/agent-1");
    expect(await box()).toHaveFocus();
  } finally {
    view.unmount();
  }
});

for (const { deleted, name } of [
  { deleted: "while the reader types", name: "keeps the open reply" },
  { deleted: "before the address opens", name: "leaves Reply on the post" },
]) {
  test(`a root deleted ${deleted} ${name} that the address names`, async () => {
    const user = userEvent.setup();
    const createComment = spyOn(api, "createComment").mockResolvedValue(
      comment("reply-2", "Then rename it.", { reply_to: root.id })
    );
    const reply = comment("reply-1", "The export ledger.", { reply_to: root.id });
    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    const page = (rootComment: Comment) => (
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
          <Margin landing={landingOn(reply, rootComment)} />
        </QueryClientProvider>
      </MemoryRouter>
    );
    const typesFirst = deleted === "while the reader types";
    const view = render(page(typesFirst ? root : deletedRoot));
    try {
      await user.click(screen.getByRole("button", { name: "Reply" }));
      const field = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
      await user.type(field, "Then rename it.");
      if (typesFirst) view.rerender(page(deletedRoot));
      expect(screen.getByRole("textbox", { name: "Reply" })).toBe(field);
      expect(field.value).toBe("Then rename it.");
      expect(field).toHaveFocus();
      await user.click(screen.getByRole("button", { name: "Send" }));
      await waitFor(() =>
        expect(createComment).toHaveBeenCalledWith(
          "CORE-1",
          { body: "Then rename it.", reply_to: "reply-1" },
          keyedAttempt
        )
      );
    } finally {
      view.unmount();
      createComment.mockRestore();
    }
  });
}

test("the card takes the focus from a reply to the root when the root is deleted", async () => {
  const user = userEvent.setup();
  const reply = comment("reply-1", "The export ledger.", { reply_to: root.id });
  const page = (rootComment: Comment) => <Margin landing={landingOn(reply, rootComment)} />;
  const view = renderWithQueries(page(root), { wrapper: MemoryRouter });
  try {
    screen.getByRole("button", { name: "Resolve" }).focus();
    act(() => screen.getByRole("button", { name: "Reply" }).click());
    const field = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
    expect(
      field.closest("[data-thread-reply-editor]")?.getAttribute("data-thread-reply-editor")
    ).toBe(root.id);
    await user.type(field, "Then rename it.");
    const card = field.closest("article");
    expect(card).not.toBeNull();

    view.rerender(page(deletedRoot));

    expect(field).not.toBeInTheDocument();
    expect(card).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("Reply answers the root once the post under a refused reply is deleted, and the refused words stay", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockRejectedValue(
    new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" })
  );
  const reply = comment("reply-1", "The export ledger.", { reply_to: root.id });
  const page = (named: Comment) => <Margin landing={landingOn(named)} />;
  const view = renderWithQueries(page(reply), { wrapper: MemoryRouter });
  try {
    await user.click(screen.getByRole("button", { name: "Reply" }));
    await user.type(await screen.findByRole("textbox", { name: "Reply" }), "Then rename it.");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByText(/the server is down/);

    view.rerender(
      page({
        ...reply,
        body: "",
        deleted_at: "2026-09-10T00:05:00Z",
        deleted_by: { id: "bob", kind: "user" },
      })
    );
    expect(screen.getByText("Then rename it.")).toBeVisible();
    await user.click(screen.getByRole("button", { name: "Reply" }));
    const field = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
    expect(
      field.closest("[data-thread-reply-editor]")?.getAttribute("data-thread-reply-editor")
    ).toBe(root.id);
    expect(field).toHaveFocus();
    expect(field.value).toBe("");
    expect(screen.getByText("Then rename it.")).toBeVisible();
    expect(screen.getByRole("button", { name: "Discard my draft" })).toBeVisible();
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

function suggested(accepted: boolean | null): Comment {
  return comment("root-1", "Name the export ledger.", {
    suggestion: { accepted, replace_with: "the export ledger" },
  });
}

test("beside a row, an undecided suggestion offers Reject and the link that opens its document in the tree's Conversation, and Accept only with its sentence", async () => {
  const anchor = {
    artifact_id: "spec",
    block_id: "b",
    mark_id: "m",
    orphaned: false,
    quote: "the ledger",
    version: 1,
  };
  const choice = userPreferenceStorageKey("alice", "issue.page");
  window.localStorage.setItem(choice, "outline");
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(issueQuery("CORE-1").queryKey, {
    artifacts: [{ id: "spec", issue_key: "CORE-1", kind: "doc", primary: true, slug: "spec" }],
  } as IssueDetails);
  const suggestion = { ...suggested(null), anchor };
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Margin landing={landingOn(suggestion, suggestion, [])} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const accept = () => screen.queryByRole("button", { name: "Accept suggestion" });
  try {
    await waitFor(() =>
      expect(screen.getByRole("link", { name: "Open in document" })).toHaveAttribute(
        "href",
        "/issues/CORE-1/spec?comment=root-1&conversation=tree"
      )
    );
    expect(screen.getByRole("button", { name: "Reject suggestion" })).toBeVisible();
    expect(accept()).toBeNull();

    openWithSentences(suggestion);
    expect(accept()).toHaveAccessibleDescription(
      "It reads removed the ledger added the export ledger in the text."
    );
    expect(screen.queryByRole("link", { name: "Open in document" })).toBeNull();
  } finally {
    closeOpenDocument();
    view.unmount();
    window.localStorage.removeItem(choice);
  }
});

function answerDecision(accepted: boolean): void {
  answerRequests(
    http.get(`/api/v2/comments/${root.id}`, () =>
      Response.json({
        ...suggested(accepted),
        replies: [],
        suggestion_decision: {
          actor: { id: "alice", kind: "user" },
          at: "2026-09-10T00:02:00Z",
        },
      })
    )
  );
}

for (const accepted of [true, false]) {
  const decided = accepted ? "accepted" : "rejected";
  test(`words kept for one nested post stay beside another's address once the suggestion is ${decided}`, async () => {
    const user = userEvent.setup();
    answerDecision(accepted);
    const first = comment("reply-1", "The export ledger.", {
      author: { id: "carol", kind: "user" },
      reply_to: root.id,
    });
    const second = comment("reply-2", "The import ledger.", { reply_to: root.id });
    const page = (named: Comment, decision: boolean | null) => (
      <Margin landing={landingOn(named, suggested(decision), [first, second])} />
    );
    const lines = () => screen.queryAllByRole("status").map((line) => line.textContent);
    const view = renderWithQueries(page(first, null), { wrapper: MemoryRouter });
    try {
      await user.click(screen.getByRole("button", { name: "Reply" }));
      await user.type(await screen.findByRole("textbox", { name: "Reply" }), "Then rename it.");
      view.rerender(page(second, null));
      expect(lines()).toEqual([
        "Your reply to the comment by carol is kept. Press Continue reply to go on with it.",
      ]);

      view.rerender(page(second, accepted));
      const label = accepted ? "Accepted" : "Rejected";
      expect(await screen.findByText(new RegExp(`${label} by alice`))).toBeVisible();
      expect(lines()).toEqual([
        `The suggestion by bob that your reply answered was ${decided}, so its thread offers no reply. ` +
          "Your reply is kept here:Then rename it.",
      ]);
      expect(screen.queryByRole("button", { name: "Continue reply" })).toBeNull();
      await user.click(screen.getByRole("button", { name: "Discard my draft" }));
      expect(screen.queryByText("Then rename it.")).toBeNull();
    } finally {
      view.unmount();
    }
  });
}

for (const kept of ["refused", "never sent"] as const) {
  test(`words ${kept} under a post deleted since show once, with no Reply, once the suggestion is decided`, async () => {
    const user = userEvent.setup();
    answerDecision(true);
    const createComment = spyOn(api, "createComment").mockRejectedValue(
      new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" })
    );
    const reply = comment("reply-1", "The export ledger.", { reply_to: root.id });
    const gone = comment("reply-1", "", {
      deleted_at: "2026-09-10T00:01:00Z",
      deleted_by: { id: "bob", kind: "user" },
      reply_to: root.id,
    });
    const page = (named: Comment, decision: boolean | null) => (
      <Margin landing={landingOn(named, suggested(decision))} />
    );
    const view = renderWithQueries(page(reply, null), { wrapper: MemoryRouter });
    try {
      await user.click(screen.getByRole("button", { name: "Reply" }));
      await user.type(await screen.findByRole("textbox", { name: "Reply" }), "Then rename it.");
      if (kept === "refused") {
        await user.click(screen.getByRole("button", { name: "Send" }));
        await screen.findByText(/the server is down/);
      }
      view.rerender(page(gone, null));
      expect(screen.getByRole("button", { name: "Reply" })).toBeVisible();

      view.rerender(page(gone, true));
      expect(await screen.findByText(/Accepted by alice/)).toBeVisible();
      expect({
        discards: screen.queryAllByRole("button", { name: "Discard my draft" }).length,
        replies: screen.queryAllByRole("button", { name: "Reply" }).length,
        words: screen.queryAllByText("Then rename it.").length,
      }).toEqual({ discards: 1, replies: 0, words: 1 });
    } finally {
      view.unmount();
      createComment.mockRestore();
    }
  });
}

test("a refused reply opened from another post's address on a decided suggestion has no Reply beside it, and Continue reply opens it again", async () => {
  const user = userEvent.setup();
  answerDecision(true);
  const createComment = spyOn(api, "createComment").mockRejectedValue(
    new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" })
  );
  const first = comment("reply-1", "The export ledger.", { reply_to: root.id });
  const second = comment("reply-2", "The import ledger.", { reply_to: root.id });
  const page = (named: Comment, decision: boolean | null) => (
    <Margin landing={landingOn(named, suggested(decision), [first, second])} />
  );
  const view = renderWithQueries(page(first, null), { wrapper: MemoryRouter });
  try {
    await user.click(screen.getByRole("button", { name: "Reply" }));
    await user.type(await screen.findByRole("textbox", { name: "Reply" }), "Then rename it.");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await screen.findByText(/the server is down/);
    view.rerender(page(second, true));
    expect(await screen.findByText(/Accepted by alice/)).toBeVisible();

    await user.click(screen.getByRole("button", { name: "Continue reply" }));
    expect(screen.getByRole("textbox", { name: "Reply" })).toHaveValue("Then rename it.");
    expect(screen.queryByRole("button", { name: "Reply" })).toBeNull();

    await user.click(screen.getByRole("button", { name: "Cancel reply" }));
    expect(screen.queryByRole("textbox", { name: "Reply" })).toBeNull();
    await user.click(screen.getByRole("button", { name: "Continue reply" }));
    expect(screen.getByRole("textbox", { name: "Reply" })).toHaveValue("Then rename it.");
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});
