import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Comment } from "@legion/contracts";
import { type MutationKey, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import type { ComponentProps } from "react";
import { MemoryRouter } from "react-router-dom";
import { emulateChromiumFocusFixup } from "../../__tests__/chromium-focus-fixup";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { answerRequests } from "../../__tests__/network";
import { sentRequest } from "../../__tests__/stop-late-write";
import { ApiError, api } from "../../api/client";
import { heldSends } from "../conversation/held-sends";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { marginReplySendKey } from "./margin-context";
import { ThreadList } from "./ThreadList";
import type { CommentActionFailure } from "./useCommentActionQueue";
import type { Thread } from "./useMarginItems";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function comment(id: string, body: string, resolved = false): Comment {
  return {
    anchor: {
      artifact_id: "artifact-1",
      block_id: `${id}-block`,
      mark_id: `${id}-mark`,
      orphaned: false,
      quote: "selected text",
      version: 1,
    },
    ask_id: null,
    turn: null,
    author: { id: "alice", kind: "user" },
    body,
    created_at: "2026-09-10T00:00:00Z",
    edited_at: null,
    id,
    issue_key: "CORE-1",
    reply_to: null,
    resolved,
    resolved_at: resolved ? "2026-09-10T00:02:00Z" : null,
    resolved_by: resolved ? { id: "alice", kind: "user" } : null,
    suggestion: null,
    ...commentDeliveryFields(),
  };
}

function thread(id: string, resolved = false): Thread {
  const root = comment(id, `Comment ${id}`, resolved);
  return {
    anchor: root.anchor,
    key: root.id,
    lastReplyAt: undefined,
    replies: [],
    resolved,
    root: { comment: root, kind: "comment" },
  };
}

function listClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
}

function list(
  overrides: Partial<ComponentProps<typeof ThreadList>> = {},
  queryClient = listClient()
) {
  const open = thread("open");
  const resolved = thread("resolved", true);
  return (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <ThreadList
          editingCommentId={undefined}
          savingCommentEditId={undefined}
          onEditingChange={() => {}}
          actionFailures={new Map()}
          artifactSlug="spec"
          expandedThreadKey={open.key}
          hoveredMarkId="open-mark"
          hoveredItemId={undefined}
          isClosed={false}
          owner={{ key: "CORE-1", kind: "issue" }}
          blockPlacements={new Map()}
          markPlacements={new Map([["open-mark", { pos: 5, top: 180 }]])}
          onAction={() => {}}
          onEdit={async () => undefined}
          onRetryAction={() => {}}
          onSelect={() => {}}
          onToggle={() => {}}
          onToggleResolved={() => {}}
          pendingActionIds={new Set()}
          resolvedThreads={[resolved]}
          foldedAskCount={0}
          showResolved={false}
          threads={[open]}
          viewerLogin="alice"
          {...overrides}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function renderList(
  overrides: Partial<ComponentProps<typeof ThreadList>> = {},
  container?: HTMLElement
) {
  return render(list(overrides), container === undefined ? undefined : { container });
}

// If this test fails because it is brittle, delete it.
test("an anchored thread aligns to its mark and marks the hovered card", () => {
  const view = renderList();
  try {
    const card = screen.getByTestId("margin-comment-open");
    expect(card.closest<HTMLElement>("[data-thread-place] > div")?.style.top).toBe("180px");
    expect(card).toHaveAttribute("data-hovered", "true");
  } finally {
    view.unmount();
  }
});

test("Resolved (N) reveals resolved threads only when the toggle is on", async () => {
  const user = userEvent.setup();
  let showResolved = false;
  const view = renderList({
    onToggleResolved: () => {
      showResolved = true;
    },
  });
  try {
    expect(screen.queryByRole("region", { name: "Resolved" })).not.toBeInTheDocument();
    const toggle = screen.getByRole("button", { name: "Resolved (1)" });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    await user.click(toggle);
    expect(showResolved).toBe(true);
  } finally {
    view.unmount();
  }
});

test("a toggled resolved section contains resolved comment threads", () => {
  const view = renderList({ showResolved: true });
  try {
    expect(screen.getByRole("button", { name: "Resolved (1)" })).toHaveAttribute(
      "aria-expanded",
      "true"
    );
    expect(screen.getByRole("region", { name: "Resolved" })).not.toBeNull();
    expect(screen.getByTestId("margin-comment-resolved")).not.toBeNull();
  } finally {
    view.unmount();
  }
});

const REFUSED: CommentActionFailure = {
  id: "resolved",
  kind: "reopen",
  message: "Could not save this action.",
  retryable: true,
};

test("a refused action on a thread folded under Resolved stays in sight while Resolved is folded", () => {
  const view = renderList({
    actionFailures: new Map([["resolved", REFUSED]]),
  });
  try {
    expect(screen.getByRole("button", { name: "Resolved (1)" })).toHaveAttribute(
      "aria-expanded",
      "false"
    );
    expect(screen.getByText("Could not save this action.")).not.toBeNull();
    expect(screen.getByTestId("margin-comment-resolved")).not.toBeNull();
  } finally {
    view.unmount();
  }
});

test.each([
  { anchored: true, from: "beside its text", showResolved: false, shows: "folded" },
  { anchored: true, from: "beside its text", showResolved: true, shows: "open" },
  { anchored: false, from: "in Discussion", showResolved: false, shows: "folded" },
])(
  "a refused thread $from takes the focus along when its decision moves it under Resolved, $shows",
  ({ anchored, showResolved }) => {
    const stopFocusFixup = emulateChromiumFocusFixup();
    const drawn = (decided: boolean): Thread => {
      const root: Comment = {
        ...comment("open", "Comment open", decided),
        suggestion: { accepted: decided ? false : null, replace_with: "Replacement" },
      };
      const anchor = anchored ? root.anchor : null;
      return { ...thread("open", decided), anchor, root: { comment: root, kind: "comment" } };
    };
    const refused: CommentActionFailure = {
      decided: true,
      id: "open",
      kind: "accept",
      message: "This suggestion was already decided.",
      retryable: false,
    };
    const actionFailures = new Map([[refused.id, refused]]);
    const view = renderList({ actionFailures, showResolved, threads: [drawn(false)] });
    try {
      const reply = within(screen.getByTestId("margin-comment-open")).getByRole("button", {
        name: "Cancel reply",
      });
      act(() => reply.focus());
      view.rerender(
        list({ actionFailures, resolvedThreads: [drawn(true)], showResolved, threads: [] })
      );
      expect(reply.isConnected).toBe(false);
      expect(screen.getByTestId("margin-comment-open")).toHaveFocus();
    } finally {
      view.unmount();
      stopFocusFixup();
    }
  }
);

test.each([
  { anchored: true, showResolved: false, shows: "a folded", to: "beside its text" },
  { anchored: false, showResolved: true, shows: "an open", to: "in Discussion" },
])(
  "a focus on the Retry of a failed Reopen under $shows Resolved goes along when another person reopens the thread, $to",
  ({ anchored, showResolved }) => {
    const stopFocusFixup = emulateChromiumFocusFixup();
    const drawn = (resolved: boolean): Thread => {
      const root = comment("back", "Comment back", resolved);
      const anchor = anchored ? root.anchor : null;
      return { ...thread("back", resolved), anchor, root: { comment: root, kind: "comment" } };
    };
    const failed: CommentActionFailure = {
      id: "back",
      kind: "reopen",
      message: "Could not save this action.",
      retryable: true,
    };
    const view = renderList({
      actionFailures: new Map([[failed.id, failed]]),
      resolvedThreads: [drawn(true)],
      showResolved,
      threads: [],
    });
    try {
      const retry = screen.getByRole("button", { name: "Retry" });
      act(() => retry.focus());
      view.rerender(
        list({
          actionFailures: new Map(),
          resolvedThreads: [],
          showResolved,
          threads: [drawn(false)],
        })
      );
      expect(retry.isConnected).toBe(false);
      expect(screen.getByTestId("margin-comment-back")).toHaveFocus();
    } finally {
      view.unmount();
      stopFocusFixup();
    }
  }
);

test("a refused thread under an open Resolved is drawn once", () => {
  const view = renderList({
    actionFailures: new Map([["resolved", REFUSED]]),
    showResolved: true,
  });
  try {
    expect(screen.getAllByTestId("margin-comment-resolved")).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

// If this test fails because it is brittle, delete it.
test("an orphaned block anchor stays aligned to its block", () => {
  const orphan = thread("orphan");
  if (orphan.anchor === null) throw new Error("fixture thread has an anchor");
  const root = {
    ...orphan.root.comment,
    anchor: { ...orphan.anchor, block_id: "block-1", orphaned: true },
  };
  const view = renderList({
    blockPlacements: new Map([["block-1", { pos: 5, top: 240 }]]),
    markPlacements: new Map(),
    threads: [{ ...orphan, anchor: root.anchor, root: { comment: root, kind: "comment" } }],
  });
  try {
    const card = screen.getByTestId("margin-comment-orphan");
    expect(screen.getByRole("region", { name: "Anchored comments" }).contains(card)).toBe(true);
    expect(card.closest<HTMLElement>("[data-thread-place] > div")?.style.top).toBe("240px");
  } finally {
    view.unmount();
  }
});
test("a legacy orphan without a block anchor flows in Discussion", () => {
  const orphan = thread("orphan");
  if (orphan.anchor === null) throw new Error("fixture thread has an anchor");
  const root = {
    ...orphan.root.comment,
    anchor: { ...orphan.anchor, block_id: null, orphaned: true },
  };
  const view = renderList({
    markPlacements: new Map(),
    threads: [{ ...orphan, anchor: root.anchor, root: { comment: root, kind: "comment" } }],
    expandedThreadKey: "orphan",
  });
  try {
    expect(
      screen
        .getByRole("region", { name: "Discussion" })
        .contains(screen.getByTestId("margin-comment-orphan"))
    ).toBe(true);
    expect(screen.queryByRole("region", { name: "Anchored comments" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test.each([
  { from: "Anchored comments", to: "Discussion" },
  { from: "Discussion", to: "Anchored comments" },
])(
  "a thread that moves from $from to $to keeps its reply box, with the focus and the caret in it",
  async ({ from }) => {
    const user = userEvent.setup();
    const queryClient = listClient();
    const placed = (inDiscussion: boolean): Thread => {
      const base = thread("open");
      if (base.anchor === null) throw new Error("fixture thread has an anchor");
      const anchor = inDiscussion
        ? { ...base.anchor, block_id: null, orphaned: true }
        : base.anchor;
      return {
        ...base,
        anchor,
        root: { comment: { ...base.root.comment, anchor }, kind: "comment" },
      };
    };
    const page = (inDiscussion: boolean) => list({ threads: [placed(inDiscussion)] }, queryClient);
    const box = (section: string) =>
      within(screen.getByRole("region", { name: section })).getByRole<HTMLTextAreaElement>(
        "textbox",
        { name: "Reply" }
      );
    const startsInDiscussion = from === "Discussion";
    const view = render(page(startsInDiscussion));
    try {
      const field = box(from);
      await user.click(field);
      await user.keyboard("Keep this draft");
      field.setSelectionRange("Keep".length, "Keep".length);
      view.rerender(page(!startsInDiscussion));
      expect(screen.queryByRole("region", { name: from })).not.toBeInTheDocument();
      expect(box(startsInDiscussion ? "Anchored comments" : "Discussion")).toBe(field);
      expect(field).toHaveFocus();
      expect([field.selectionStart, field.selectionEnd]).toEqual(["Keep".length, "Keep".length]);
      await user.keyboard(" all of");
      expect(field).toHaveValue("Keep all of this draft");
    } finally {
      view.unmount();
    }
  }
);

test("a saving card is busy but every card's actions stay clickable", async () => {
  const user = userEvent.setup();
  const suggestion = (id: string, replaceWith: string): Thread => {
    const base = thread(id);
    const root = {
      ...base.root.comment,
      suggestion: { accepted: null, replace_with: replaceWith },
    };
    return { ...base, root: { comment: root, kind: "comment" } };
  };
  const first = suggestion("first", "swift");
  const second = suggestion("second", "red");
  const actions: [string, string][] = [];
  const view = renderList({
    expandedThreadKey: first.key,
    markPlacements: new Map([
      ["first-mark", { pos: 5, top: 100 }],
      ["second-mark", { pos: 12, top: 180 }],
    ]),
    onAction: (id, action) => {
      actions.push([id, action]);
    },
    pendingActionIds: new Set([first.key]),
    threads: [first, second],
  });
  try {
    const firstCard = screen.getByTestId("margin-comment-first");
    const secondCard = screen.getByTestId("margin-comment-second");
    expect(firstCard).toHaveAttribute("aria-busy", "true");
    expect(secondCard.getAttribute("aria-busy")).toBeNull();
    expect(within(firstCard).queryByRole("status")).not.toBeNull();
    for (const card of [firstCard, secondCard]) {
      for (const name of ["Accept suggestion", "Reject suggestion"]) {
        expect((within(card).getByRole("button", { name }) as HTMLButtonElement).disabled).toBe(
          false
        );
      }
    }
    await user.click(within(secondCard).getByRole("button", { name: "Accept suggestion" }));
    expect(actions).toEqual([["second", "accept"]]);
  } finally {
    view.unmount();
  }
});

test("an anchored card's placement ignores the margin's own scroll", () => {
  const regionOrigin = 100;
  const markTop = 400;
  const scrollport = document.createElement("div");
  document.body.append(scrollport);
  const mark = document.createElement("span");
  mark.setAttribute("data-id", "open-mark");
  document.body.append(mark);
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ): DOMRect {
    const top =
      this === mark
        ? markTop
        : this.getAttribute("aria-label") === "Anchored comments"
          ? regionOrigin - scrollport.scrollTop
          : 0;
    return { bottom: top, height: 0, left: 0, right: 0, top, width: 0, x: 0, y: top } as DOMRect;
  });

  const view = renderList({}, scrollport);
  try {
    expect(
      screen.getByTestId("margin-comment-open").closest<HTMLElement>("[data-thread-place] > div")
        ?.style.top
    ).toBe("300px");

    scrollport.scrollTop = 800;
    view.rerender(list({ markPlacements: new Map([["open-mark", { pos: 5, top: 180 }]]) }));

    expect(
      screen.getByTestId("margin-comment-open").closest<HTMLElement>("[data-thread-place] > div")
        ?.style.top
    ).toBe("300px");
  } finally {
    view.unmount();
    rect.mockRestore();
    mark.remove();
    scrollport.remove();
  }
});

const nested: Comment = {
  ...comment("nested", "The nested post"),
  anchor: null,
  author: { id: "bob", kind: "user" },
  reply_to: "held",
};

async function refuseReplyToNested(queryClient: QueryClient): Promise<MutationKey> {
  const replyKey = marginReplySendKey(nested.id);
  act(() => {
    heldSends(queryClient).send(
      replyKey,
      sentRequest("Refused words", {
        actor: nested.author,
        excerpt: "",
        id: nested.id,
        parentKind: "comment",
      })
    );
  });
  await waitFor(() => expect(heldSends(queryClient).get(replyKey)?.status).toBe("refused"));
  return replyKey;
}

test("a thread that leaves Resolved while its reply lands keeps the post it answers and takes no focus", async () => {
  const user = userEvent.setup();
  const createComment = spyOn(api, "createComment").mockRejectedValue(
    new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" })
  );
  const queryClient = listClient();
  const held = (resolved: boolean): Thread => ({
    ...thread("held", resolved),
    lastReplyAt: nested.created_at,
    replies: [nested],
  });
  const replyKey = await refuseReplyToNested(queryClient);
  const page = (overrides: Partial<ComponentProps<typeof ThreadList>>) => (
    <>
      <textarea aria-label="Your answer" />
      {list({ expandedThreadKey: "held", showResolved: true, ...overrides }, queryClient)}
    </>
  );
  const view = render(page({ resolvedThreads: [held(true)], threads: [] }));
  const card = () => screen.getByTestId("margin-comment-held");
  const answers = () =>
    card().querySelector("[data-thread-reply-editor]")?.getAttribute("data-thread-reply-editor");
  try {
    expect(
      within(screen.getByRole("region", { name: "Resolved" })).getByRole("textbox")
    ).toHaveValue("Refused words");
    expect(answers()).toBe(nested.id);
    const other = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Your answer" });
    await user.type(other, "I started ");

    act(() => {
      heldSends(queryClient).discard(replyKey);
    });
    view.rerender(page({ resolvedThreads: [], threads: [held(false)] }));
    expect(screen.queryByRole("region", { name: "Resolved" })).toBeNull();
    expect(document.activeElement, "the card's move took the focus").toBe(other);
    await user.keyboard("this");
    expect({ answers: answers(), other: other.value }).toEqual({
      answers: nested.id,
      other: "I started this",
    });
  } finally {
    view.unmount();
    createComment.mockRestore();
  }
});

for (const accepted of [true, false]) {
  for (const deleted of ["while the card shows them", "before the page opens"] as const) {
    test(`words refused under a nested post deleted ${deleted} stay once the suggestion is ${accepted ? "accepted" : "rejected"}`, async () => {
      const createComment = spyOn(api, "createComment").mockRejectedValue(
        new ApiError(409, { code: "UNAVAILABLE", error: "the server is down" })
      );
      const suggestion = (post: Comment, decision: boolean | null): Thread => {
        const base = thread("held", decision !== null);
        return {
          ...base,
          lastReplyAt: post.created_at,
          replies: [post],
          root: {
            comment: {
              ...base.root.comment,
              suggestion: { accepted: decision, replace_with: "swift" },
            },
            kind: "comment",
          },
        };
      };
      const gone: Comment = {
        ...nested,
        body: "",
        deleted_at: "2026-09-10T00:01:00Z",
        deleted_by: nested.author,
      };
      answerRequests(
        http.get("/api/v2/comments/held", () =>
          Response.json({
            ...suggestion(gone, accepted).root.comment,
            replies: [],
            suggestion_decision: {
              actor: { id: "alice", kind: "user" },
              at: "2026-09-10T00:02:00Z",
            },
          })
        )
      );
      const queryClient = listClient();
      await refuseReplyToNested(queryClient);
      const page = (current: Thread) =>
        list(
          {
            expandedThreadKey: current.key,
            resolvedThreads: current.resolved ? [current] : [],
            showResolved: true,
            threads: current.resolved ? [] : [current],
          },
          queryClient
        );
      const card = () => within(screen.getByTestId("margin-comment-held"));
      const shown = deleted === "while the card shows them";
      const view = render(page(suggestion(shown ? nested : gone, null)));
      try {
        if (shown) {
          expect(card().getByRole("textbox", { name: "Reply" })).toHaveValue("Refused words");
          view.rerender(page(suggestion(gone, null)));
        }
        expect(card().getByText("Refused words")).toBeVisible();
        const box = card().getByRole("textbox", { name: "Reply" });
        expect(box).toHaveValue("");
        expect(box.closest("[data-thread-reply-editor='held']")).not.toBeNull();

        view.rerender(page(suggestion(gone, accepted)));
        const label = accepted ? "Accepted" : "Rejected";
        expect(await card().findByText(new RegExp(`${label} by alice`))).toBeVisible();
        expect(card().getByText("Refused words")).toBeVisible();
        expect(card().getByRole("button", { name: "Discard my draft" })).toBeVisible();
      } finally {
        view.unmount();
        createComment.mockRestore();
      }
    });
  }
}

for (const sender of ["the reader", "another person"] as const) {
  test(`a reply by ${sender} that reopens a resolved thread leaves the reader in its reply box`, async () => {
    const user = userEvent.setup();
    const reply: Comment = {
      ...comment("reply", "It is not settled yet"),
      anchor: null,
      author: { id: sender === "the reader" ? "alice" : "bob", kind: "user" },
      reply_to: "held",
    };
    const createComment = spyOn(api, "createComment").mockResolvedValue(reply);
    const queryClient = listClient();
    const page = (overrides: Partial<ComponentProps<typeof ThreadList>>) =>
      list({ expandedThreadKey: "held", showResolved: true, ...overrides }, queryClient);
    const view = render(page({ resolvedThreads: [thread("held", true)], threads: [] }));
    const box = (section: string) =>
      within(screen.getByRole("region", { name: section })).getByRole<HTMLTextAreaElement>(
        "textbox",
        { name: "Reply" }
      );
    try {
      const left = box("Resolved");
      await user.click(left);
      if (sender === "another person") {
        await user.keyboard("It is settled");
        left.setSelectionRange("It is ".length, "It is ".length);
      } else {
        await user.keyboard("It is not settled yet{Control>}{Enter}{/Control}");
        await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
        await waitFor(() => expect(left).toHaveValue(""));
      }

      const reopened = { ...thread("held"), lastReplyAt: reply.created_at, replies: [reply] };
      view.rerender(page({ resolvedThreads: [], threads: [reopened] }));
      expect(left).not.toBeInTheDocument();
      expect(box("Anchored comments")).toHaveFocus();
      await user.keyboard("not ");
      expect(box("Anchored comments")).toHaveValue(
        sender === "the reader" ? "not " : "It is not settled"
      );
    } finally {
      view.unmount();
      createComment.mockRestore();
    }
  });
}

test("pressing a folded thread's toggle opens its reply with the focus in it", async () => {
  const user = userEvent.setup();
  let expanded: string | undefined;
  const queryClient = listClient();
  const page = () =>
    list(
      {
        expandedThreadKey: expanded,
        onToggle: (key) => {
          expanded = key;
          view.rerender(page());
        },
        threads: [thread("open"), thread("other")],
      },
      queryClient
    );
  const view = render(page());
  try {
    for (const key of ["open", "other"]) {
      const card = screen.getByTestId(`margin-comment-${key}`);
      await user.click(within(card).getByRole("button", { expanded: false }));
      expect(within(card).getByRole("textbox", { name: "Reply" })).toHaveFocus();
    }
    expect(screen.getAllByRole("textbox", { name: "Reply" })).toHaveLength(1);
  } finally {
    view.unmount();
  }
});
