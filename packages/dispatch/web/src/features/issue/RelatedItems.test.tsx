import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { onFakeClock, onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { api } from "../../__tests__/shared-api";
import { createApiClient, type ReadAdmission } from "../../api/client";
import { issueCoverageQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { READ_SCOPE_QUIET_MS, readInBackground } from "../../api/read-purpose";
import type { DisplayTree, Suggestions, WriteSuggestion } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { RelatedItems } from "./RelatedItems";
import { RELATED_DEBOUNCE_MS } from "./related-timing";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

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
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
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
    await screen.findByText("Could not check for related items.");
    expect(screen.getByRole("button", { name: "Retry" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("a title below the floor and a dialog with no project ask nothing", async () => {
  jest.useFakeTimers();
  try {
    const short = renderRelated(async () => ({ outcome: "none", related: [] }), "CORE", "a");
    try {
      // Past the debounce: the component waits that long before it asks at all.
      await tick(RELATED_DEBOUNCE_MS + 200);
      expect(short.relatedItems).toHaveBeenCalledTimes(0);
    } finally {
      short.unmount();
    }

    const noProject = renderRelated(async () => ({ outcome: "none", related: [] }), "");
    try {
      // Past the debounce: the component waits that long before it asks at all.
      await tick(RELATED_DEBOUNCE_MS + 200);
      expect(noProject.relatedItems).toHaveBeenCalledTimes(0);
    } finally {
      noProject.unmount();
    }
  } finally {
    realClock();
  }
});

// A title typed away from and back to before the debounce settles another keeps its check
// mounted under the same key, so no new observer brings it to a person's scope. A background
// refresh of that check - a focus, a reconnect, the whole-cache refresh after a gap in the feed -
// can be waiting then for a start the budget never hands out. The debounce that settles the title
// asks for its check by its key, so that refresh goes at once as the person's, the answer stays
// drawn, and the page's own unrelated read still waits.
test("read ownership: a title typed away from and back to sends its check's refresh already out as the person's while admission stays shut", async () => {
  await onFakeClock(async () => {
    const title = "Broadcast send order";
    // Each related-item check sent, by the read it names.
    const checks: (string | null)[] = [];
    let claims = 0;
    const admission: ReadAdmission = {
      admit: ({ signal }) => {
        claims += 1;
        const { promise, reject } = Promise.withResolvers<never>();
        signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
        return promise;
      },
    };
    const queryClient = new DispatchQueryClient({
      api: createApiClient(
        async (input, init) => {
          const path = String(input);
          if (path.startsWith("/api/v1/projects/CORE/related?")) {
            checks.push(new Headers(init?.headers).get("Dispatch-Web-Read"));
            return Response.json({
              outcome: "found",
              related: [issueItem],
              search: "keywords_only",
            } satisfies Suggestions);
          }
          return Response.json({ code: "NOT_FOUND", error: path }, { status: 404 });
        },
        undefined,
        undefined,
        "initial",
        admission
      ),
      defaultOptions: { queries: { retry: false } },
    });
    const drawn = (typed: string) => (
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
          <RelatedItems project="CORE" title={typed} />
        </QueryClientProvider>
      </MemoryRouter>
    );
    const view = render(drawn(title));
    const answered = () => screen.queryByRole("link", { name: "CORE-12 Broadcast send order" });
    try {
      await tick(RELATED_DEBOUNCE_MS);
      await onRealTurns(() => answered() !== null, "the settled title's check answered");
      expect(checks).toEqual(["interactive"]);
      // The scope the debounce opened, closed by its quiet wait.
      await tick(READ_SCOPE_QUIET_MS * 2);
      checks.length = 0;
      const asked = claims + 2;
      act(() => {
        readInBackground(queryClient, () => {
          void queryClient.prefetchQuery(issueCoverageQuery("CORE-2"));
          void queryClient.invalidateQueries({ exact: true, queryKey: ["related", "CORE", title] });
        });
      });
      await onRealTurns(() => claims === asked, "the background reads waiting for a start");

      // A letter typed past the title and taken back inside the debounce.
      view.rerender(drawn(`${title}s`));
      await tick(RELATED_DEBOUNCE_MS / 4);
      view.rerender(drawn(title));
      expect(checks).toEqual([]);
      await tick(RELATED_DEBOUNCE_MS);
      expect(checks, "the settled title's check refresh was not sent as the person's").toEqual([
        "interactive",
      ]);
      await onRealTurns(
        () => queryClient.getQueryState(["related", "CORE", title])?.fetchStatus === "idle",
        "the check's refresh answered"
      );
      expect(answered()).not.toBeNull();
      expect(queryClient.getQueryState(issueCoverageQuery("CORE-2").queryKey)?.fetchStatus).toBe(
        "fetching"
      );
    } finally {
      await act(async () => {
        view.unmount();
        queryClient.clear();
      });
    }
  });
});
