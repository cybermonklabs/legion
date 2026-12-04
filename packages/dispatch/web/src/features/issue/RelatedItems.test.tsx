import { afterEach, beforeAll, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { jump, realClock } from "../../__tests__/fake-clock";
import { api } from "../../api/client";
import type { DisplayTree, Suggestions, WriteSuggestion } from "../../api/types";
import { setPeriodForTests } from "../../lib/periods";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { RelatedItems } from "./RelatedItems";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const debounceMs = 47;
beforeEach(() => {
  jest.useFakeTimers();
  setPeriodForTests("relatedDebounce", debounceMs);
});
afterEach(realClock);

const answerText = "Use the private worksheet for the first example.";
const previousAsk = {
  state: "answered" as const,
  answer: {
    at: "2026-10-01T00:00:00Z",
    selected: [],
    text: answerText,
    text_tree: displayTree(answerText) as DisplayTree,
    user: "alice",
  },
};

const issueItem: WriteSuggestion = {
  href: "/issues/CORE-12",
  id: "CORE-12",
  kind: "issue",
  owner: { key: "CORE-12", kind: "issue", status: "in_progress", title: "Broadcast send order" },
  snippet: "the order broadcasts send in",
};

const documentItem: WriteSuggestion = {
  href: "/projects/CORE/documents/send-order",
  id: "doc-1",
  kind: "document",
  owner: {
    artifact_id: "art-1",
    kind: "document",
    name: "Send order",
    project: "CORE",
    slug: "send-order",
  },
  snippet: "how the send order was settled",
};

const askItem: WriteSuggestion = {
  ask: previousAsk,
  href: "/issues/CORE-30/asks/ask-1",
  id: "ask-1",
  kind: "ask",
  owner: { key: "CORE-30", kind: "issue", status: "done", title: "Which order do we send in?" },
  snippet: "which order do we send in",
};

function renderRelated(
  check: () => Promise<Suggestions>,
  project = "CORE",
  title = "Broadcast send order"
) {
  const relatedItems = spyOn(api, "relatedItems").mockImplementation(() => check());
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <RelatedItems project={project} title={title} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    relatedItems,
    unmount: () => {
      view.unmount();
      queryClient.clear();
      relatedItems.mockRestore();
    },
  };
}

test("lists each related item as a link named by its owner, with where an ask stands", async () => {
  const view = renderRelated(async () => ({
    outcome: "found",
    related: [issueItem, documentItem, askItem],
    search: "meaning_and_keywords",
  }));
  try {
    await jump(debounceMs - 2);
    expect(view.relatedItems).not.toHaveBeenCalled();
    await jump(0);
    expect(view.relatedItems).toHaveBeenCalledTimes(1);
    await screen.findByText("Related items (searched by meaning and keywords):");
    const links = screen.getAllByRole("link");
    expect(links).toHaveLength(3);

    const issueLink = screen.getByRole("link", { name: "CORE-12 Broadcast send order" });
    expect(issueLink.getAttribute("href")).toBe("/issues/CORE-12");
    expect(issueLink.getAttribute("target")).toBe("_blank");

    const documentLink = screen.getByRole("link", { name: "Send order" });
    expect(documentLink.getAttribute("href")).toBe("/projects/CORE/documents/send-order");
    expect(documentLink.getAttribute("target")).toBe("_blank");

    const askLink = screen.getByRole("link", { name: "CORE-30 Which order do we send in?" });
    expect(askLink.getAttribute("href")).toBe("/issues/CORE-30/asks/ask-1");
    expect(askLink.getAttribute("target")).toBe("_blank");
    expect(screen.getByText("Answered")).toBeTruthy();
    expect(screen.queryByText(answerText)).toBeNull();
  } finally {
    view.unmount();
  }
});

// A check that never ran must not read as one that found nothing, so the two sentences differ
// and the one for a check that never ran names the words to search by hand.
test("a search that found nothing and a check that was never made read differently", async () => {
  const searched = renderRelated(async () => ({
    outcome: "none",
    related: [],
    search: "keywords_only",
  }));
  let foundNothing: string | null;
  try {
    await jump(debounceMs);
    foundNothing = (
      await screen.findByText("Related-item check searched (keywords only) and found nothing.")
    ).textContent;
  } finally {
    searched.unmount();
  }

  const notMade = renderRelated(async () => ({
    missing: "the search timed out",
    outcome: "not_made",
    related: [],
    search_query: "broadcast send order",
  }));
  try {
    await jump(debounceMs);
    const sentence = await screen.findByText(/No related-item check was made/);
    expect(sentence.textContent).toBe(
      "No related-item check was made: the search timed out. Search Dispatch for “broadcast send order” before you rely on this being new."
    );
    expect(sentence.textContent).not.toBe(foundNothing);
  } finally {
    notMade.unmount();
  }
});

test("a failed check says so and offers Retry", async () => {
  const view = renderRelated(async () => {
    throw new Error("network down");
  });
  try {
    await jump(debounceMs);
    await screen.findByText("Could not check for related items.");
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("a title below the floor and a dialog with no project ask nothing", async () => {
  const short = renderRelated(async () => ({ outcome: "none", related: [] }), "CORE", "a");
  try {
    await jump(debounceMs);
    expect(short.relatedItems).toHaveBeenCalledTimes(0);
  } finally {
    short.unmount();
  }

  const noProject = renderRelated(async () => ({ outcome: "none", related: [] }), "");
  try {
    await jump(debounceMs);
    expect(noProject.relatedItems).toHaveBeenCalledTimes(0);
  } finally {
    noProject.unmount();
  }
});
