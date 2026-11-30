// INFRA-6706 R2 and R3. A reference's label names an ask from the page's one names read
// (`referenceNameQuery`, `GET /api/v1/reference-targets` with `ask_leading_blocks`), gathered with
// every other label's into one request, and sends no whole ask read; a card reads the ask whole,
// at the act that opens it. The leading blocks the read answers draw the title the whole question
// draws: the first 60 characters, and the ellipsis where more words follow.
import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { displayTree } from "../../__tests__/display-trees";
import { api } from "../../api/client";
import type { AskRead, ReferenceTarget } from "../../api/types";
import { warmMarkdownRenderer } from "./markdown-engine";
import { useReferenceData, useReferenceTarget } from "./reference-target";
import type { DispatchReferenceRoute } from "./routes";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let restore = () => {};
afterEach(() => restore());

const LONG_HEAD =
  "Should the issue page ship on Friday with the redrawn header and the new outline";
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
    ask: { id, issue_key: "CORE-1", question, question_tree: displayTree(question) },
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
    createElement(QueryClientProvider, { client }, children);
}

test("the labels of many asks drawn at once send one names read and no whole ask read", async () => {
  const { asks, names } = spyReads();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const ids = Object.keys(QUESTIONS);
  const labels = renderHook(
    () => ids.map((id) => useReferenceTarget(route(id), { ask: "name", text: false }).title),
    { wrapper: wrapperOf(client) }
  );
  try {
    await waitFor(() =>
      expect(labels.result.current.every((title) => title !== undefined)).toBe(true)
    );
    expect(names).toHaveBeenCalledTimes(1);
    expect([...(names.mock.calls[0]?.[0] ?? [])].sort()).toEqual(ids.map(address).sort());
    expect(names.mock.calls[0]?.[1]).toEqual({ askLeadingBlocks: true });
    expect(asks).not.toHaveBeenCalled();
  } finally {
    labels.unmount();
  }
});

test("a label draws from the leading blocks the title the whole question draws", async () => {
  spyReads();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  for (const id of Object.keys(QUESTIONS)) {
    const both = renderHook(
      () => ({
        card: useReferenceTarget(route(id), { ask: "whole", text: false }).title,
        label: useReferenceTarget(route(id), { ask: "name", text: false }).title,
      }),
      { wrapper: wrapperOf(client) }
    );
    try {
      await waitFor(() => expect(both.result.current.label).toBeDefined());
      await waitFor(() => expect(both.result.current.card).toBeDefined());
      expect(both.result.current.label, id).toBe(both.result.current.card);
    } finally {
      both.unmount();
    }
  }
});

test("a question under 60 characters is drawn whole, with no ellipsis", async () => {
  spyReads();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const label = renderHook(
    () => useReferenceTarget(route("ask-short"), { ask: "name", text: false }).title,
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

test("a card reads the ask whole, and no names read", async () => {
  const { asks, names } = spyReads();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const card = renderHook(
    () => useReferenceData(route("ask-long"), { ask: "whole", text: false }).ask,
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

test("a label that unmounts before the names read is sent asks nothing of it", async () => {
  const { asks, names } = spyReads();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const gone = renderHook(
    () => useReferenceTarget(route("ask-short"), { ask: "name", text: false }).title,
    { wrapper: wrapperOf(client) }
  );
  const kept = renderHook(
    () => useReferenceTarget(route("ask-long"), { ask: "name", text: false }).title,
    { wrapper: wrapperOf(client) }
  );
  gone.unmount();
  try {
    await waitFor(() => expect(kept.result.current).toBeDefined());
    // One read, of the label still drawn alone.
    expect(names.mock.calls).toEqual([[[address("ask-long")], { askLeadingBlocks: true }]]);
    expect(asks).not.toHaveBeenCalled();
  } finally {
    kept.unmount();
  }
});
