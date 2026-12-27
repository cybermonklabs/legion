import { beforeAll, expect, spyOn, test } from "bun:test";
import type { ReplyBlock } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import type { ComponentProps } from "react";
import { MemoryRouter } from "react-router-dom";

import { expectCutByline } from "../../__tests__/cut-byline";
import {
  answerQuestionOf,
  NAMED_ASK,
  NAMED_DOCUMENT,
  NAMED_QUESTION,
} from "../../__tests__/question-answers";
import { api } from "../../api/client";
import { INBOX_OPEN_TEXT_BOX_ATTRIBUTE, inboxOpenPrefix } from "../../lib/inbox-open-end";
import { InboxOpenGenerationContext, InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { CUT_LINE_INK_MUTED } from "../refs/byline-classes";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { TextSource } from "../refs/text-references";
import { passageItem, ReplyQuote } from "./ReplyQuote";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const planner = { id: "Planner", kind: "user" } as const;

const passage: ReplyBlock = {
  block_id: "b2",
  node: "comment/11111111-1111-4111-8111-111111111111#b2",
  ref: "dispatch://CORE-1/comment/11111111-1111-4111-8111-111111111111#b-b2",
  removed: false,
  text: "Beta.",
};

async function expectQuote(props: ComponentProps<typeof ReplyQuote>, text: string): Promise<void> {
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={new QueryClient()}>
        <ReplyQuote {...props} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() => expect(view.container.textContent).toBe(text));
  } finally {
    view.unmount();
  }
}

test("a reply that names a passage quotes the passage as its author's, not the whole parent", async () => {
  await expectQuote(
    { author: planner, block: passage, excerpt: "Alpha.\n\nBeta." },
    "Replying to Planner's passage — Beta."
  );
  await expectQuote(
    { author: undefined, block: passage, excerpt: "" },
    "Replying to a passage — Beta."
  );
  await expectQuote(
    { author: planner, block: null, excerpt: "Alpha." },
    "Replying to Planner — Alpha."
  );
});

test("a passage the parent's edit removed says so in place of its last text", async () => {
  const removed = { ...passage, removed: true };
  await expectQuote(
    { author: planner, block: removed, excerpt: "Alpha." },
    "Replying to Planner's passage — This passage was removed."
  );
  await expectQuote(
    { author: undefined, block: removed, excerpt: "" },
    "Replying to a passage — This passage was removed."
  );
});

test("a passage belongs to the item its node names, which can be another reply in the thread", () => {
  const root = { author: planner, id: "11111111-1111-4111-8111-111111111111" };
  const nested = { author: planner, id: "22222222-2222-4222-8222-222222222222" };
  expect(passageItem(passage, [root, nested])).toBe(root);
  expect(passageItem({ ...passage, node: `comment/${nested.id}#b1` }, [root, nested])).toBe(nested);
  expect(passageItem({ ...passage, node: "message/elsewhere#b1" }, [root, nested])).toBeUndefined();
});

test("a quote of a deleted parent says so in place of the parent's text", async () => {
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={new QueryClient()}>
        <ReplyQuote
          author={planner}
          deleted={{ at: "2026-09-09T03:00:00Z", by: { id: "Planner", kind: "user" } }}
          excerpt="Alpha."
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() => expect(view.container.textContent).toContain("Deleted by Planner"));
    expect(view.container.textContent).not.toContain("Alpha.");
  } finally {
    view.unmount();
  }
});

test("a quote of an edited parent says so after its author, and a parent nobody edited does not", async () => {
  await expectQuote(
    { author: planner, edited: "2026-09-09T02:00:00Z", excerpt: "Alpha." },
    "Replying to Planner · edited — Alpha."
  );
  await expectQuote(
    { author: planner, block: passage, edited: "2026-09-09T02:00:00Z", excerpt: "" },
    "Replying to Planner's passage · edited — Beta."
  );
  await expectQuote(
    { author: planner, edited: null, excerpt: "Alpha." },
    "Replying to Planner — Alpha."
  );
});

const longSession = {
  id: "reviewer-session",
  kind: "session",
  origin: { session_title: "reviewer session whose title is much more than the quote shows" },
  owner: "sjawhar",
} as const;

test("inside an Inbox result a long \"Replying to\" name is cut in a box of its own, in the quote's ink, its words in the link's colour and underline, and the link keeps its element and focus through a reselection", async () => {
  const listAgentStates = spyOn(api, "listAgentStates").mockResolvedValue([]);
  const client = new QueryClient();
  const props: ComponentProps<typeof ReplyQuote> = {
    author: longSession,
    block: passage,
    edited: "2026-09-09T02:00:00Z",
    excerpt: "",
  };
  const draw = (generation: string | undefined) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        {generation === undefined ? (
          <ReplyQuote {...props} />
        ) : (
          <InboxOpenGenerationContext value={generation}>
            <InboxOpenPaintScope threadId="comment-1">
              <ReplyQuote {...props} />
            </InboxOpenPaintScope>
          </InboxOpenGenerationContext>
        )}
      </QueryClientProvider>
    </MemoryRouter>
  );
  const base = render(draw(undefined));
  const view = render(draw("1"));
  try {
    const named = (root: HTMLElement) =>
      within(root).getByRole("link", { name: longSession.origin.session_title });
    await waitFor(() => expect(view.container.textContent).toBe(base.container.textContent));
    const link = named(view.container);
    const box = expectCutByline({
      baseLink: named(base.container),
      ink: CUT_LINE_INK_MUTED,
      link,
      words: "Replying to ",
    });
    expect(link.closest("[data-agent-name]")?.parentElement?.parentElement?.className).toContain(
      "text-ink-muted"
    );

    act(() => link.focus());
    view.rerender(draw("2"));
    expect(named(view.container) === link).toBe(true);
    expect(document.activeElement === link).toBe(true);
    const rebuilt = link.querySelector<HTMLElement>(`[${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`);
    expect(rebuilt === box).toBe(false);
    expect(rebuilt?.getAttribute("elementtiming")).toStartWith(inboxOpenPrefix("2", "comment-1"));
  } finally {
    base.unmount();
    view.unmount();
    client.clear();
    listAgentStates.mockRestore();
  }
});

function parentSource(document: string | null | undefined): TextSource {
  return { document, id: "c-parent", issue: "CORE-1", kind: "comment" };
}

function quoted(questionDocument: string | null): ComponentProps<typeof ReplyQuote>["block"] {
  return { ...passage, question_document: questionDocument, text: "Settle #q2 first." };
}

test("a passage the reply's read names a document for draws its #id from that map alone", async () => {
  const answers = answerQuestionOf("comment", "c-parent");
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ReplyQuote
          author={planner}
          block={quoted(NAMED_DOCUMENT)}
          excerpt=""
          source={parentSource(undefined)}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() =>
      expect(view.container.querySelector(`a[data-dispatch-ref="${NAMED_ASK}"]`)?.textContent).toBe(
        NAMED_QUESTION
      )
    );
    expect(answers.questions.mock.calls).toEqual([["artifact", NAMED_DOCUMENT]]);
  } finally {
    view.unmount();
    answers.restore();
  }
});

test("a passage the reply's read names no document for keeps its #id over the parent's named map", async () => {
  const answers = answerQuestionOf("comment", "c-parent");
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["references", "questions", "artifact", NAMED_DOCUMENT], {
    document: NAMED_DOCUMENT,
    questions: [{ ask: "ask-held", block_id: "q2", reference: NAMED_ASK }],
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ReplyQuote
          author={planner}
          block={quoted(null)}
          excerpt=""
          source={parentSource(NAMED_DOCUMENT)}
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() =>
      expect(view.container.textContent).toBe("Replying to Planner's passage — Settle #q2 first.")
    );
    expect(view.container.querySelector("a[data-dispatch-ref]")).toBeNull();
    expect(answers.questions).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    answers.restore();
  }
});
