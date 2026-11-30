// INFRA-6706 R2 and R3. A reference's label names an ask from the page's one names read
// (`referenceNameQuery`, `GET /api/v1/reference-targets?leading_blocks=true`), gathered with
// every other label's into one request, and sends no whole ask read; a card reads the ask whole,
// at the act that opens it. The leading blocks the read answers draw the title the whole question
// draws: the first 60 characters, and the ellipsis where more words follow.
import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  // biome-ignore lint/style/noRestrictedImports: A5 triggers hover-intent with a mouse pointerType user-event cannot send.
  fireEvent,
  render,
  renderHook,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { onFakeClock, settle } from "../../__tests__/fake-clock";
import { api } from "../../api/client";
import { NAME_GATHER_QUIET_MS } from "../../api/queries";
import type { AskRead, ReferenceTarget } from "../../api/types";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { closeRefPreview, RefPreviewHost } from "./RefPreview";
import { REF_PREVIEW_OPEN_DELAY_MS } from "./ref-preview-timing";
import { useReferenceData, useReferenceTarget } from "./reference-target";
import type { DispatchReferenceRoute } from "./routes";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let restore = () => {};
afterEach(() => {
  restore();
  closeRefPreview();
});

const LONG_HEAD =
  "Should the issue page ship on Friday with the redrawn header and the new outline";
const FORMATTED_HEAD =
  "**Blocking:** should [the rollout plan](https://example.com/plan) ship with the redrawn header";
// Opens on a link whose address alone is longer than the 240 characters a member's name holds of
// its question, so the name ends inside the link (A2).
const LINKED_HEAD = `Should [the rollout plan](https://example.com/plans/${"rollout-".repeat(30)}plan) ship on Friday with the redrawn header`;
const QUESTIONS: Readonly<Record<string, { readonly whole: string; readonly lead: string }>> = {
  // Shorter than 60 characters in all: every block is sent, and the title holds every word.
  "ask-short": { lead: "Ship it?\n\nYes or no.", whole: "Ship it?\n\nYes or no." },
  // A first block past 240 runes: that block alone is sent.
  "ask-long": {
    lead: `${LONG_HEAD}. ${"Detail ".repeat(40)}`,
    whole: `${LONG_HEAD}. ${"Detail ".repeat(40)}\n\nMore.`,
  },
  // Short blocks: the blocks up to the one that reaches 240 runes.
  "ask-blocks": {
    lead: ["One short line.", "Two ".repeat(30), "Three ".repeat(30)].join("\n\n"),
    whole: ["One short line.", "Two ".repeat(30), "Three ".repeat(30), "Four ".repeat(30)].join(
      "\n\n"
    ),
  },
  // A formatted first block holding **bold** and a link: the label strips formatting and draws
  // the exact plain title the whole question draws (A2).
  "ask-formatted": {
    lead: `${FORMATTED_HEAD}? ${"Detail ".repeat(40)}`,
    whole: `${FORMATTED_HEAD}? ${"Detail ".repeat(40)}\n\nSecond paragraph.`,
  },
  // A first block that opens on a link the member's name ends inside: the name's own markdown
  // draws the link's bracket and address, and only the tree of the leading blocks draws the
  // link's words, as the whole question does (A2).
  "ask-linked": {
    lead: `${LINKED_HEAD}? ${"Detail ".repeat(40)}`,
    whole: `${LINKED_HEAD}? ${"Detail ".repeat(40)}\n\nSecond paragraph.`,
  },
};
const route = (id: string): DispatchReferenceRoute => ({ id, key: "CORE-1", kind: "ask" });
const address = (id: string) => `dispatch://CORE-1/ask/${id}`;

function member(id: string): ReferenceTarget {
  const question = QUESTIONS[id];
  if (question === undefined) throw new Error(`no question ${id}`);
  return {
    gone: false,
    kind: "ask",
    name: question.whole.slice(0, 240),
    ref: address(id),
    text_tree: displayTree(question.lead),
  };
}

function askRead(id: string): AskRead {
  const question = QUESTIONS[id]?.whole ?? "";
  return {
    ask: {
      id,
      issue_key: "CORE-1",
      options: [],
      question,
      question_tree: displayTree(question),
      state: "open",
    },
  } as unknown as AskRead;
}

function spyReads() {
  const names = spyOn(api, "getReferenceTargets").mockImplementation((refs) =>
    Promise.resolve({ targets: refs.map((ref) => member(ref.split("/").pop() ?? "")) })
  );
  const asks = spyOn(api, "getAsk").mockImplementation((id) => Promise.resolve(askRead(id)));
  restore = () => {
    names.mockRestore();
    asks.mockRestore();
  };
  return { asks, names };
}

function wrapperOf(client: QueryClient) {
  return ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, createElement(MemoryRouter, null, children));
}

// A1
test("the labels of many asks drawn at once send one names read and no whole ask read", async () => {
  const { asks, names } = spyReads();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const ids = Object.keys(QUESTIONS);
  const labels = renderHook(
    () => ids.map((id) => useReferenceTarget(route(id), { read: "name", text: false }).title),
    { wrapper: wrapperOf(client) }
  );
  try {
    await waitFor(() =>
      expect(labels.result.current.every((title) => title !== undefined)).toBe(true)
    );
    expect(names).toHaveBeenCalledTimes(1);
    expect([...(names.mock.calls[0]?.[0] ?? [])].sort()).toEqual(ids.map(address).sort());
    expect(names.mock.calls[0]?.[1]).toEqual({ leadingBlocks: true });
    expect(asks).not.toHaveBeenCalled();
  } finally {
    labels.unmount();
  }
});

// A2. A member carries its question twice: `name`, the question's first 240 characters, and
// `text_tree`, the reading of its leading blocks, which the label draws. A label drawn from the
// name alone parses the name and strips its markers as the tree does, so it draws the same title
// for every question here but `ask-linked`. That question's name ends inside its link, so such a
// label draws `Should [the rollout plan](https://example.com/plans/rollout-…` where the whole
// question draws the link's words, and the row fails on that title.
test("a label draws from the leading blocks the title the whole question draws", async () => {
  spyReads();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  for (const id of Object.keys(QUESTIONS)) {
    const both = renderHook(
      () => ({
        card: useReferenceTarget(route(id), { read: "whole", text: false }).title,
        label: useReferenceTarget(route(id), { read: "name", text: false }).title,
      }),
      { wrapper: wrapperOf(client) }
    );
    try {
      await waitFor(() => expect(both.result.current.label).toBeDefined());
      await waitFor(() => expect(both.result.current.card).toBeDefined());
      expect(both.result.current.label, id).toBe(both.result.current.card);
      if (id === "ask-formatted") {
        expect(both.result.current.label).not.toContain("**");
        expect(both.result.current.label).not.toContain("https://example.com");
      }
      if (id === "ask-linked") {
        expect(both.result.current.label).toBe(
          "Should the rollout plan ship on Friday with the redrawn head…"
        );
      }
    } finally {
      both.unmount();
    }
  }
});

// A3
test("a question under 60 characters is drawn whole, with no ellipsis", async () => {
  spyReads();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const label = renderHook(
    () => useReferenceTarget(route("ask-short"), { read: "name", text: false }).title,
    {
      wrapper: wrapperOf(client),
    }
  );
  try {
    await waitFor(() => expect(label.result.current).toBe("Ship it? Yes or no."));
  } finally {
    label.unmount();
  }
});

// A4
test("a card reads the ask whole, and no names read", async () => {
  const { asks, names } = spyReads();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const card = renderHook(
    () => useReferenceData(route("ask-long"), { read: "whole", text: false }).ask,
    {
      wrapper: wrapperOf(client),
    }
  );
  try {
    await waitFor(() =>
      expect(card.result.current?.ask.question).toBe(QUESTIONS["ask-long"]?.whole)
    );
    expect(asks).toHaveBeenCalledTimes(1);
    expect(names).not.toHaveBeenCalled();
  } finally {
    card.unmount();
  }
});

// A5. The hover itself asks for the ask's read before the card draws (`prefetchReference`), so
// that read is sent whatever the card reads, and the row holds what the card draws from it: the
// whole question, past the 60 characters of the label and past the leading blocks the names read
// holds (`More.` is in the ask's own read and in no other). A card that read the ask by name
// draws the reference's short form, and the row fails on the question's words.
test("a link to an ask reads no ask at its mount, and reads it whole once its hover card opens", async () => {
  const { asks, names } = spyReads();
  await onFakeClock(async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      createElement(
        "div",
        null,
        createElement(MarkdownBody, { markdown: `See ${address("ask-long")} here.` }),
        createElement(RefPreviewHost)
      ),
      { wrapper: wrapperOf(client) }
    );
    try {
      await act(async () => {
        jest.advanceTimersByTime(NAME_GATHER_QUIET_MS);
        await settle();
      });
      const link = within(view.container).getByRole("link", {
        name: `${LONG_HEAD.slice(0, 60)}…`,
      });
      expect(names).toHaveBeenCalledTimes(1);
      expect(asks).not.toHaveBeenCalled();

      // Hovering opens the hover card, which reads the ask whole.
      fireEvent.pointerOver(link, { pointerType: "mouse" });
      await act(async () => {
        jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
        await settle();
      });
      expect(asks).toHaveBeenCalledWith("ask-long");
      const card = screen.getByRole("tooltip");
      expect(card).toBeInTheDocument();
      expect(card.textContent).toContain(LONG_HEAD);
      expect(card.textContent).toContain("More.");
    } finally {
      view.unmount();
    }
  });
});
