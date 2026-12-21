import { beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import { DISPATCH_BLOCK_UNITS } from "@legion/contracts/dispatch-tools-constants";
import { GITHUB_ADDRESSES } from "@legion/contracts/github-addresses";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import type { Window as HappyDOMWindow } from "happy-dom";

import { appQueryClient, inABrowser } from "../../__tests__/app-query-client";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { countEngineParses, displayTree } from "../../__tests__/display-trees";
import { onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { graphNode } from "../../__tests__/graph-fixture";
import { restorePageVisibility, setPageHidden } from "../../__tests__/page-visibility";
import { ApiError, api } from "../../api/client";
import type {
  AskRead,
  CommentRead,
  IssueAskRow,
  IssueReferenceSummary,
  ReferenceQuestions,
} from "../../api/types";
import { INBOX_OPEN_TEXT_BOX_ATTRIBUTE, inboxOpenPrefix } from "../../lib/inbox-open-end";
import { InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { warmMarkdownRenderer } from "./markdown-engine";
import { Unfurl } from "./Unfurl";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The test DOM is happy-dom's window (`__tests__/setup.ts` registers it), which TypeScript
 *  knows only as the DOM's; a dashboard address is read against the page's own origin, so the
 *  test that writes one puts the page on an origin first. */
const testWindow = window as unknown as HappyDOMWindow;

/** A wall-clock budget, not one of the machine-sensitive waits this package's defaults cover
 *  (`web/src/__tests__/setup.ts`): the regression the rows that read it guard, catastrophic
 *  backtracking, costs minutes rather than milliseconds, so a budget far above what any loaded
 *  pod spends on a single pass fails a rewrite that backtracks and nothing else. */
const BACKTRACKING_BUDGET_MS = 2_000;

function renderUnfurl(body: string, source?: Parameters<typeof Unfurl>[0]["source"]) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={queryClient}>
      <Unfurl body={body} source={source} />
    </QueryClientProvider>
  );
}

test("Unfurl trims terminal punctuation before resolving a GitHub reference", async () => {
  const githubRest = spyOn(api, "githubRest").mockResolvedValue(
    new Response(JSON.stringify({ title: "Issue title" }), {
      headers: { "Content-Type": "application/json" },
    })
  );

  const view = renderUnfurl("https://github.com/owner/repository/issues/1.");
  try {
    await waitFor(() => {
      expect(githubRest).toHaveBeenCalledWith("/repos/owner/repository/issues/1");
    });
    await within(view.container).findByRole("link", { name: "Issue title" });
  } finally {
    view.unmount();
    githubRest.mockRestore();
  }
});

// Each row of the shared address table (`@legion/contracts`), which the server's citation reader
// is held to, as a body of that address alone. An issue or a pull request cards, linked to the
// address the body wrote, and asks GitHub's issues endpoint, which answers for a pull request
// too; any other address shows no GitHub card and asks GitHub nothing.
for (const { value, address } of GITHUB_ADDRESSES) {
  test(`a body of the address ${value} ${address === null ? "shows no GitHub card" : "shows its GitHub card"}`, async () => {
    const answer = (path: string) => `The answer to ${path}`;
    const githubRest = spyOn(api, "githubRest").mockImplementation(
      async (path) => new Response(JSON.stringify({ title: answer(path) }))
    );
    const view = renderUnfurl(value);
    try {
      if (address === null) {
        expect(view.container.querySelector("section")).toBeNull();
        expect(githubRest).not.toHaveBeenCalled();
        return;
      }
      const path = `/repos/${address.owner}/${address.name}/issues/${address.number}`;
      // The card is read from the text alone, so it is drawn at once, before GitHub answers.
      const card = within(view.container).getByRole("link");
      // The address the body wrote is the value without the whitespace around it, which the
      // body holds as space beside the word, not as part of it.
      expect(card.getAttribute("href")).toBe(value.trim());
      await within(card).findByText(answer(path));
      expect(githubRest.mock.calls).toEqual([[path]]);
    } finally {
      view.unmount();
      githubRest.mockRestore();
    }
  });
}

test("Unfurl renders a forty-second GitHub body stream without a later request abort", async () => {
  jest.useFakeTimers();
  let body: ReadableStreamDefaultController<Uint8Array> | undefined;
  let signal: AbortSignal | undefined;
  let pulls = 0;
  let fetch: Mock<typeof globalThis.fetch> | undefined;
  let client: QueryClient | undefined;
  let view: RenderResult | undefined;
  try {
    fetch = spyOn(globalThis, "fetch");
    fetch.mockImplementation((async (input: RequestInfo | URL, init?: RequestInit) => {
      expect(input.toString()).toBe("/api/github/rest/repos/acme/widgets/issues/7");
      signal = init?.signal ?? undefined;
      return new Response(
        new ReadableStream<Uint8Array>(
          {
            start(controller) {
              body = controller;
              signal?.addEventListener("abort", () => controller.error(signal?.reason), {
                once: true,
              });
            },
            pull() {
              pulls += 1;
            },
          },
          { highWaterMark: 0 }
        ),
        { headers: { "Content-Type": "application/json" } }
      );
    }) as typeof globalThis.fetch);
    client = new QueryClient({
      defaultOptions: { queries: { gcTime: Infinity, retry: false } },
    });
    const href = "https://github.com/acme/widgets/issues/7";
    view = render(
      <QueryClientProvider client={client}>
        <Unfurl body={href} />
      </QueryClientProvider>
    );
    const { container } = view;
    await onRealTurns(() => pulls > 0, "Unfurl waiting for the first GitHub body byte");
    const pieces = ['{"title":', '"Streamed issue",', '"body":', '"**Complete body**"}'];
    for (const [index, piece] of pieces.entries()) {
      act(() => jest.advanceTimersByTime(10_000));
      expect(signal?.aborted).toBe(false);
      act(() => body?.enqueue(new TextEncoder().encode(piece)));
      await onRealTurns(() => pulls >= index + 2, "Unfurl waiting for the next GitHub body byte");
    }
    act(() => body?.close());
    await onRealTurns(
      () => within(container).queryByText("Complete body") !== null,
      "Unfurl rendering the completed GitHub stream"
    );
    const card = within(container).getByRole("link", {
      name: "Streamed issue Complete body",
    });
    expect(card).toHaveAttribute("href", href);
    expect(within(card).getByText("Complete body").tagName).toBe("STRONG");
    const completedSignal = signal;
    expect(completedSignal?.aborted).toBe(false);
    expect(fetch).toHaveBeenCalledTimes(1);
    // GITHUB polls while visible; this clock advance concerns only the completed request.
    setPageHidden(true);
    expect(document.visibilityState).toBe("hidden");
    act(() => jest.advanceTimersByTime(10 * 60_000));
    expect(completedSignal?.aborted).toBe(false);
    expect(within(card).getByText("Streamed issue")).toBeInTheDocument();
    expect(within(card).getByText("Complete body")).toBeInTheDocument();
    expect(fetch).toHaveBeenCalledTimes(1);
  } finally {
    // Each step runs whatever the step before it threw, in this order.
    try {
      view?.unmount();
    } finally {
      try {
        client?.clear();
      } finally {
        try {
          body?.error(new Error("the GitHub card was removed"));
        } finally {
          try {
            fetch?.mockRestore();
          } finally {
            try {
              restorePageVisibility();
            } finally {
              try {
                realClock();
              } finally {
                jest.useRealTimers();
              }
            }
          }
        }
      }
    }
  }
});

/** CORE-1's summary read, with its spec `design`. */
const coreSummary: IssueReferenceSummary = {
  documents: [
    {
      id: "artifact-1",
      kind: "doc",
      latest_version: 3,
      name: "design.md",
      primary: true,
      slug: "design",
    },
  ],
  key: "CORE-1",
  project: "CORE",
  status: "testing",
  title: "Design decision",
};

test("Unfurl shows an issue's title and status from its summary, without the full issue read", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    ...coreSummary,
    documents: [],
  });
  const getIssue = spyOn(api, "getIssue");
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  const view = render(
    <QueryClientProvider client={queryClient}>
      <Unfurl body="dispatch://CORE-1" />
    </QueryClientProvider>
  );

  try {
    await within(view.container).findByText("Design decision");
    await within(view.container).findByText("testing");
    expect(getIssueSummary).toHaveBeenCalledWith("CORE-1");
    expect(getIssue).not.toHaveBeenCalled();
  } finally {
    getIssue.mockRestore();
    getIssueSummary.mockRestore();
    view.unmount();
  }
});

test("Unfurl reads the immutable document version named by a reference", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(coreSummary);
  const getIssue = spyOn(api, "getIssue");
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "Live document",
    version: null,
    unsettled: true,
    token: "sha256:live-document",
  });
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockResolvedValue({
    authors: [],
    created_at: "2026-09-09T00:00:00Z",
    markdown: "Version three",
    named: true,
    number: 3,
    summary: "Version three",
  });
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });

  try {
    const view = render(
      <QueryClientProvider client={queryClient}>
        <Unfurl body="dispatch://CORE-1/artifact/design@v3" />
      </QueryClientProvider>
    );

    await screen.findByText("Version three");
    expect(screen.getByText("design.md")).toBeDefined();
    expect(getArtifactVersion).toHaveBeenCalledWith("artifact-1", 3);
    expect(getArtifactText).not.toHaveBeenCalled();
    expect(getIssue).not.toHaveBeenCalled();
    view.unmount();
  } finally {
    getArtifactVersion.mockRestore();
    getArtifactText.mockRestore();
    getIssue.mockRestore();
    getIssueSummary.mockRestore();
  }
});

test("Unfurl unfurls a dispatch project document reference with its name and document link", async () => {
  const getProjectDocumentSummary = spyOn(api, "getProjectDocumentSummary").mockResolvedValue({
    id: "artifact-1",
    kind: "doc",
    latest_version: 3,
    name: "Design notes",
    project: "CORE",
    slug: "design-notes",
  });
  const getProjectArtifact = spyOn(api, "getProjectArtifact");
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockResolvedValue({
    authors: [],
    created_at: "2026-09-10T00:00:00Z",
    markdown: "Project version three",
    named: true,
    number: 3,
    summary: "Version three",
  });
  const getIssue = spyOn(api, "getIssue");
  const getIssueSummary = spyOn(api, "getIssueSummary");
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });

  try {
    const view = render(
      <QueryClientProvider client={queryClient}>
        <Unfurl body="dispatch://CORE/artifact/design-notes@v3" />
      </QueryClientProvider>
    );

    await screen.findByText("Project version three");
    expect(getProjectDocumentSummary).toHaveBeenCalledWith("CORE", "design-notes");
    expect(getProjectArtifact).not.toHaveBeenCalled();
    expect(getIssue).not.toHaveBeenCalled();
    expect(getIssueSummary).not.toHaveBeenCalled();
    expect(screen.getByRole("link", { name: /Design notes/ }).getAttribute("href")).toBe(
      "/projects/CORE/documents/design-notes?version=3"
    );
    view.unmount();
  } finally {
    getIssueSummary.mockRestore();
    getIssue.mockRestore();
    getArtifactVersion.mockRestore();
    getProjectArtifact.mockRestore();
    getProjectDocumentSummary.mockRestore();
  }
});

test("Unfurl unfurls a dispatch ask reference with the question, reading no issue", async () => {
  await warmMarkdownRenderer();
  const askRead: AskRead = {
    ask: {
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      block_id: null,
      id: "ask-1",
      issue_key: "CORE-1",
      kind: "question",
      author: { id: "alice", kind: "user" },
      question: "Should we ship this on Friday or wait for the review to land first?",
      question_tree: displayTree(
        "Should we ship this on Friday or wait for the review to land first?"
      ),
      options: [],
      multiple: false,
      urgency: "med",
      anchor: null,
      state: "open",
      answer: null,
      opened_event_id: 1,
      created_at: "2026-09-09T00:00:00Z",
      edited_at: null,
    },
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [],
  };
  const getIssue = spyOn(api, "getIssue");
  const getIssueSummary = spyOn(api, "getIssueSummary");
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(askRead);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  const view = render(
    <QueryClientProvider client={queryClient}>
      <Unfurl body="dispatch://CORE-1/ask/ask-1" />
    </QueryClientProvider>
  );

  try {
    await within(view.container).findByText(
      "Should we ship this on Friday or wait for the review to land…"
    );
    expect(getAsk).toHaveBeenCalledWith("ask-1");
    expect(getIssue).not.toHaveBeenCalled();
    expect(getIssueSummary).not.toHaveBeenCalled();
  } finally {
    getAsk.mockRestore();
    getIssueSummary.mockRestore();
    getIssue.mockRestore();
    view.unmount();
  }
});

test("Unfurl unfurls a dispatch comment reference with its own words, reading no issue", async () => {
  await warmMarkdownRenderer();
  const commentRead: CommentRead = {
    comment: {
      id: "comment-1",
      issue_key: "CORE-1",
      author: { id: "alice", kind: "user" },
      body: "**Looks** good overall.\nOne nit below.",
      body_tree: displayTree("**Looks** good overall.\nOne nit below."),
      anchor: null,
      reply_to: null,
      ask_id: null,
      turn: null,
      resolved: false,
      resolved_by: null,
      resolved_at: null,
      edited_at: null,
      suggestion: null,
      created_at: "2026-09-09T00:00:00Z",
      ...commentDeliveryFields(),
    },
    replies: [],
  };
  const getIssue = spyOn(api, "getIssue");
  const getIssueSummary = spyOn(api, "getIssueSummary");
  const getComment = spyOn(api, "getComment").mockResolvedValue(commentRead);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  const view = render(
    <QueryClientProvider client={queryClient}>
      <Unfurl body="dispatch://CORE-1/comment/comment-1" />
    </QueryClientProvider>
  );

  try {
    // The title is the comment projected to plain words: the soft-wrapped line is one
    // paragraph (as the editor reads it), and the bold is dropped, not shown as `**`.
    await within(view.container).findByText("Looks good overall. One nit below.");
    expect(getComment).toHaveBeenCalledWith("comment-1");
    expect(getIssue).not.toHaveBeenCalled();
    expect(getIssueSummary).not.toHaveBeenCalled();
  } finally {
    getComment.mockRestore();
    getIssueSummary.mockRestore();
    getIssue.mockRestore();
    view.unmount();
  }
});

// A title reads none of the references in the text it is cut from, since a name inside a name
// resolves nothing, so a `dispatch://` one reads as its short form for good, written bare or as
// its own link's words: no name will ever take its place, and a title never shows the scheme.
// It reads so from the tree the server sends under `Dispatch-Trees: 1` and from the body alone,
// which is what a server older than the trees sends and the page parses.
test("a comment card's title reads each dispatch:// reference in it as its short form, bare or as its own link's words", async () => {
  await warmMarkdownRenderer();
  const body = "Blocked on dispatch://CORE-2/ask/a1 and [dispatch://CORE-3](dispatch://CORE-3).";
  const comment: CommentRead["comment"] = {
    id: "comment-1",
    issue_key: "CORE-1",
    author: { id: "alice", kind: "user" },
    body,
    anchor: null,
    reply_to: null,
    ask_id: null,
    turn: null,
    resolved: false,
    resolved_by: null,
    resolved_at: null,
    edited_at: null,
    suggestion: null,
    created_at: "2026-09-09T00:00:00Z",
    ...commentDeliveryFields(),
  };
  const getComment = spyOn(api, "getComment");
  try {
    for (const { answer, read } of [
      { answer: "the server's tree", read: { ...comment, body_tree: displayTree(body) } },
      { answer: "the body alone", read: comment },
    ]) {
      getComment.mockResolvedValue({ comment: read, replies: [] });
      const view = renderUnfurl("dispatch://CORE-1/comment/comment-1");
      try {
        const card = await within(view.container).findByRole("link");
        // Each check names the answer it read, so a failure says which of the two it was.
        await waitFor(() =>
          expect({ answer, title: card.textContent }).toEqual({
            answer,
            title: "Blocked on CORE-2 ask and CORE-3.",
          })
        );
      } finally {
        view.unmount();
      }
    }
  } finally {
    getComment.mockRestore();
  }
});

// A part of an ask - its question, an option or its answer - is a whole stored text, which the
// server reads past the one byte order mark it starts with, so the key right after the mark
// starts the text and is cited. A block of a comment is cut from inside the comment's body: a
// piece, where a U+FEFF it starts with is its first character and the key against it cites
// nothing (`blockTextIsAPiece`). A card draws a block's text under its title only where the
// title had to cut it, so the text runs past the title's length.
test("an ask part's card links the key after the byte order mark its text opens with, and a comment block's card of the same text links nothing", async () => {
  const ask = "22222222-2222-4222-8222-222222222222";
  const comment = "11111111-1111-4111-8111-111111111111";
  const getReferences = spyOn(api, "getReferences").mockImplementation(async (reference) => {
    const [holder, id] = reference.includes("/ask/")
      ? (["ask", ask] as const)
      : (["comment", comment] as const);
    return {
      edges: [],
      node: graphNode({
        block_id: "b1",
        id: `${holder}/${id}#b1`,
        issue_key: "CORE-1",
        kind: "block",
        parent: { id, kind: holder, ref: `dispatch://CORE-1/${holder}/${id}` },
        project: "CORE",
        ref: reference,
        text: "\ufeffCORE-1 needs review before the release goes out to every region on Friday.",
      }),
    };
  });
  // The cache says CORE-1 exists, so a bare `CORE-1` a card's text cites links. The row names
  // what a text links, never what a title says, so the summary's own read stays out and reaches
  // no network when the cached answer goes stale.
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["issue-summary", "CORE-1"], coreSummary);
  const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  const view = render(
    <QueryClientProvider client={queryClient}>
      <Unfurl body={`dispatch://CORE-1/ask/${ask}#b-b1`} />
      <Unfurl body={`dispatch://CORE-1/comment/${comment}#b-b1`} />
    </QueryClientProvider>
  );
  try {
    const [part, block] = within(view.container).getAllByRole("link");
    if (part === undefined || block === undefined) throw new Error("the two cards were not drawn");
    await waitFor(() =>
      expect(
        [...part.querySelectorAll("[data-dispatch-ref]")].map((reference) =>
          reference.getAttribute("data-dispatch-ref")
        )
      ).toEqual(["dispatch://CORE-1"])
    );
    await waitFor(() => expect(block.textContent).toContain("to every region on Friday."));
    expect(block.querySelector("[data-dispatch-ref]")).toBeNull();
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
    getReferences.mockRestore();
  }
});

/** The question map the route answers for the body's source: `#q1` is the question block of
 *  CORE-1's spec, settled into `ask-1`. */
const specQuestions: ReferenceQuestions = {
  document: "artifact-1",
  questions: [{ ask: "ask-1", block_id: "q1", reference: "dispatch://CORE-1/ask/ask-1" }],
};

/** The ask `#q1` names, as its own read carries it. */
const blockAsk: IssueAskRow = {
  anchor: null,
  answer: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "alice", kind: "user" },
  block_artifact: { id: "artifact-1", primary: true, slug: "design" },
  block_id: "q1",
  created_at: "2026-09-09T00:00:00Z",
  edited_at: null,
  id: "ask-1",
  issue_key: "CORE-1",
  kind: "question",
  last_reply: null,
  multiple: false,
  opened_event_id: 1,
  options: [],
  question: "Which region do we deploy to?",
  state: "open",
  urgency: "med",
};

/** `blockAsk`'s own read, which the card behind `#q1` shows the question from. */
const blockAskRead: AskRead = {
  answers: [],
  ask: blockAsk,
  claimant: null,
  edits: [],
  followers: [],
  replies: [],
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
};

test("Unfurl cards an issue key written bare, once its issue exists", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(coreSummary);
  const view = renderUnfurl("CORE-1");

  try {
    const card = await within(view.container).findByRole("link", { name: /Design decision/ });
    expect(card.getAttribute("href")).toBe("/issues/CORE-1");
    expect(getIssueSummary).toHaveBeenCalledWith("CORE-1");
  } finally {
    getIssueSummary.mockRestore();
    view.unmount();
  }
});

// A reference may end a sentence. The stop, the comma and the rest of what the reference
// grammar trims (`trimReference`) belong to the word that holds the reference, so each of
// these bodies is one reference and cards as it did before the predicate read them.
test("Unfurl cards a reference that ends in the punctuation the grammar trims", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(coreSummary);
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockResolvedValue(
    specQuestions
  );
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(blockAskRead);
  const address = renderUnfurl("dispatch://CORE-1.");
  const key = renderUnfurl("CORE-1,");
  const question = renderUnfurl("#q1.", { id: "message-1", issue: "CORE-1", kind: "message" });

  try {
    expect(
      (
        await within(address.container).findByRole("link", { name: /Design decision/ })
      ).getAttribute("href")
    ).toBe("/issues/CORE-1");
    await within(key.container).findByRole("link", { name: /Design decision/ });
    await within(question.container).findByRole("link", {
      name: "Which region do we deploy to?",
    });
  } finally {
    getAsk.mockRestore();
    getReferenceQuestions.mockRestore();
    getIssueSummary.mockRestore();
    address.unmount();
    key.unmount();
    question.unmount();
  }
});

test("Unfurl cards a dashboard address of this dashboard", async () => {
  const pageBefore = window.location.href;
  testWindow.happyDOM.setURL("https://dispatch.test/issues/CORE-2");
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(coreSummary);
  const view = renderUnfurl("https://dispatch.test/issues/CORE-1");

  try {
    const card = await within(view.container).findByRole("link", { name: /Design decision/ });
    expect(card.getAttribute("href")).toBe("/issues/CORE-1");
  } finally {
    getIssueSummary.mockRestore();
    view.unmount();
    testWindow.happyDOM.setURL(pageBefore);
  }
});

test("Unfurl cards a #id against the document the body's text belongs to", async () => {
  const getReferenceQuestions = spyOn(api, "getReferenceQuestions").mockResolvedValue(
    specQuestions
  );
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(blockAskRead);
  const view = renderUnfurl("#q1", { id: "message-1", issue: "CORE-1", kind: "message" });

  try {
    const card = await within(view.container).findByRole("link", {
      name: "Which region do we deploy to?",
    });
    expect(card.getAttribute("href")).toBe("/issues/CORE-1/asks/ask-1");
    expect(getReferenceQuestions).toHaveBeenCalledWith("message", "message-1");
  } finally {
    getAsk.mockRestore();
    getReferenceQuestions.mockRestore();
    view.unmount();
  }
});

// A body of two or more references draws each inline and no card, a GitHub one among them, so it
// asks nothing: only a body of exactly one reference is shaped like a card.
test("Unfurl shows no card, and asks nothing, for a body that holds several references", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(coreSummary);
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(blockAskRead);
  const githubRest = spyOn(api, "githubRest");
  const views = [
    renderUnfurl("CORE-1 dispatch://CORE-1/ask/ask-1"),
    renderUnfurl("https://github.com/owner/repository/pull/2 dispatch://CORE-1"),
  ];

  try {
    for (const view of views) {
      expect(view.container.querySelector("section")).toBeNull();
      expect(within(view.container).queryAllByRole("link")).toHaveLength(0);
    }
    expect(getIssueSummary).not.toHaveBeenCalled();
    expect(getAsk).not.toHaveBeenCalled();
    expect(githubRest).not.toHaveBeenCalled();
  } finally {
    githubRest.mockRestore();
    getAsk.mockRestore();
    getIssueSummary.mockRestore();
    for (const view of views) {
      view.unmount();
    }
  }
});

test("Unfurl shows no card for a bare key whose issue does not exist", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockRejectedValue(
    new ApiError(404, { code: "NOT_FOUND", error: "no issue CORE-9" })
  );
  const view = renderUnfurl("CORE-9");

  try {
    await waitFor(() => expect(getIssueSummary).toHaveBeenCalledWith("CORE-9"));
    await waitFor(() => expect(view.container.querySelector("section")).toBeNull());
    expect(within(view.container).queryAllByRole("link")).toHaveLength(0);
  } finally {
    getIssueSummary.mockRestore();
    view.unmount();
  }
});

test("Unfurl shows no card, and asks nothing, for a body with prose beside its reference", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary");
  const githubRest = spyOn(api, "githubRest");
  const views = [
    renderUnfurl("See dispatch://CORE-1"),
    renderUnfurl("CORE-1 for details"),
    // Emphasis opened before a reference is a character no reference covers: the `**` stands
    // outside the word's reference, so the body holds more than its reference.
    renderUnfurl("**https://github.com/owner/repository/pull/2**"),
    // Two references with no whitespace between them are one run to the span reader, and that
    // run names nothing: a word is one reference or none.
    renderUnfurl("dispatch://CORE-1https://dispatch.test/issues/CORE-2"),
    renderUnfurl(""),
  ];

  try {
    for (const view of views) {
      expect(view.container.querySelector("section")).toBeNull();
    }
    expect(getIssueSummary).not.toHaveBeenCalled();
    expect(githubRest).not.toHaveBeenCalled();
  } finally {
    githubRest.mockRestore();
    getIssueSummary.mockRestore();
    for (const view of views) {
      view.unmount();
    }
  }
});

// Every comment body and ask question passes this check as it renders, and one block of a
// comment holds up to DISPATCH_BLOCK_UNITS UTF-16 units. A body of repeated schemes splits into
// references in exponentially many ways, and a pattern that tried them ran for minutes in V8 on
// one of these bodies, hanging every reader's tab; JavaScriptCore, which runs these tests, gives
// up after a second or so per body.
test(`Unfurl reads ${DISPATCH_BLOCK_UNITS}-character bodies of repeated schemes in one pass`, () => {
  const start = performance.now();
  const views = [];
  for (const scheme of ["http://", "https://", "dispatch://"]) {
    // The repeat leaves room for the two units the ` x` and `\nx` cases append, so every body
    // here is at or just under the bound.
    const references = scheme.repeat(Math.floor((DISPATCH_BLOCK_UNITS - 2) / scheme.length));
    views.push(renderUnfurl(`${references} x`), renderUnfurl(`${references}\nx`));
    // The run itself names nothing - no scheme repeated is a reference - so it cards nothing
    // either; what this holds is that reading it costs one pass.
    views.push(renderUnfurl(references));
  }
  try {
    for (const view of views) {
      expect(view.container.querySelector("section")).toBeNull();
    }
    // This row reads 0.03 s idle and 0.16 s loaded on a 2-core pod, and the budget is 12 times
    // that slowest loaded reading, so no loaded pod can fail it by being slow.
    expect(performance.now() - start).toBeLessThan(BACKTRACKING_BUDGET_MS);
  } finally {
    for (const view of views) {
      view.unmount();
    }
  }
});

test("Unfurl links a GitHub pull request's card to the URL the body wrote", async () => {
  const githubRest = spyOn(api, "githubRest").mockResolvedValue(
    new Response(JSON.stringify({ title: "Pull title" }), {
      headers: { "Content-Type": "application/json" },
    })
  );
  const view = renderUnfurl("https://github.com/owner/repository/pull/2");

  try {
    await waitFor(() => {
      expect(githubRest).toHaveBeenCalledWith("/repos/owner/repository/issues/2");
    });
    expect(within(view.container).getByRole("link").getAttribute("href")).toBe(
      "https://github.com/owner/repository/pull/2"
    );
  } finally {
    githubRest.mockRestore();
    view.unmount();
  }
});

// The trim once rescanned the closing run from every position in it, taking seconds on 64 KiB.
test("Unfurl reads a GitHub link trailed by a long closing run in one pass", () => {
  const githubRest = spyOn(api, "githubRest");
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const start = performance.now();
  const view = render(
    <QueryClientProvider client={queryClient}>
      <Unfurl body={`https://github.com/owner/repository/pull/3${")".repeat(1 << 16)}x`} />
    </QueryClientProvider>
  );

  try {
    // This row reads 0.01 s idle and 0.07 s loaded on a 2-core pod.
    expect(performance.now() - start).toBeLessThan(BACKTRACKING_BUDGET_MS);
    expect(view.container.querySelector("section")).toBeNull();
    expect(githubRest).not.toHaveBeenCalled();
  } finally {
    githubRest.mockRestore();
    view.unmount();
  }
});

// LEGION-540. A GitHub issue's body is Markdown its author wrote: the card renders it formatted
// and cut to its lines after rendering, never the raw source with its `**`, backticks and `-`.
test("Unfurl renders a GitHub issue's body formatted, on one run of text, with no syntax", async () => {
  const githubRest = spyOn(api, "githubRest").mockResolvedValue(
    new Response(
      JSON.stringify({
        body: "## Steps\n\n**Crash** on `start` after [upgrading](https://example.com/notes)\n\n- open it\n- wait",
        title: "Crash on start",
      }),
      { headers: { "Content-Type": "application/json" } }
    )
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <Unfurl body="https://github.com/owner/repository/issues/4" />
    </QueryClientProvider>
  );

  try {
    await within(view.container).findByText("Crash on start");
    const body = await waitFor(() => {
      const found = view.container.querySelector<HTMLElement>("[data-markdown-preview]");
      if (found === null || found.querySelector("strong") === null) {
        throw new Error("the issue body has not rendered");
      }
      return found;
    });
    expect(body.querySelector("strong")?.textContent).toBe("Crash");
    expect(body.querySelector("code")?.textContent).toBe("start");
    expect(body.textContent?.replace(/\s+/g, " ").trim()).toBe(
      "Steps Crash on start after upgrading open it wait"
    );
    expect(body.querySelector("h2, ul, li, p")).toBeNull();
  } finally {
    githubRest.mockRestore();
    view.unmount();
  }
});

// Inside an Inbox scope a card's title is a text box of its own, built again for each title it
// shows, so Chromium times the title as it stands; the card's link keeps its element.
test("inside an Inbox scope a GitHub card's title is a text box built again once GitHub's title lands, inside the link it keeps", async () => {
  const href = "https://github.com/acme/widgets/issues/7";
  const answer = Promise.withResolvers<Response>();
  const githubRest = spyOn(api, "githubRest").mockImplementation(() => answer.promise);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <InboxOpenPaintScope threadId="row-1">
        <Unfurl body={href} />
      </InboxOpenPaintScope>
    </QueryClientProvider>
  );
  const title = () => view.container.querySelector(`a > [${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`);

  try {
    const first = await waitFor(() => {
      const found = title();
      if (found === null) throw new Error("the card's title has no text box");
      return found;
    });
    const link = view.container.querySelector("a");
    expect(first.textContent).toBe(href);
    expect(first.getAttribute("elementtiming")).toStartWith(inboxOpenPrefix("0", "row-1"));
    await act(async () =>
      answer.resolve(
        new Response(JSON.stringify({ body: null, title: "The widget crashes" }), {
          headers: { "Content-Type": "application/json" },
        })
      )
    );
    await waitFor(() => expect(title()?.textContent).toBe("The widget crashes"));
    expect(title() === first).toBe(false);
    expect(view.container.querySelector("a") === link).toBe(true);
  } finally {
    githubRest.mockRestore();
    view.unmount();
  }
});

// A card is a link to what its reference opens, and nothing shows a person (R5): a body that
// is one person's mention shows no card, where before it drew one whose href was the empty
// path, so a click on it reloaded the page.
test("a body that is only a person's mention shows no card", async () => {
  const view = renderUnfurl("dispatch://person/alice@example.com");
  try {
    await waitFor(() => expect(view.container.querySelector("a")).toBeNull());
    expect(view.container.textContent).toBe("");
  } finally {
    view.unmount();
  }
});

// A reference a code context holds is the author's own text and is linked nowhere, so it is no
// card either: an indented line is a code block, whatever it holds.
test("a reference inside code shows no card", async () => {
  const view = renderUnfurl("    dispatch://agent/01a1058e-f14f-7684-87eb-3dc885955551");
  try {
    await waitFor(() => expect(view.container.querySelector("a")).toBeNull());
    expect(view.container.textContent).toBe("");
  } finally {
    view.unmount();
  }
});

// A card whose target has no title - a role nobody holds and no record's collaborators name -
// names it by the reference as the body wrote it: one address, which holds no markdown, drawn as
// the characters it is, so nothing on the page is parsed for it (the reading list's
// `reference-card-words`).
test("a card for a target with no title shows the reference as written and parses nothing", async () => {
  await warmMarkdownRenderer();
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const parses = countEngineParses();
  try {
    const view = renderUnfurl("dispatch://role/surveyor");
    try {
      const card = await within(view.container).findByRole("link", {
        name: "dispatch://role/surveyor",
      });
      expect(card).toHaveAttribute("href", "/agents?role=surveyor");
      expect(parses.count()).toBe(0);
    } finally {
      view.unmount();
    }
  } finally {
    listAgents.mockRestore();
    parses.restore();
  }
});

test("Unfurl says a referenced comment was deleted and gives no part of its body", async () => {
  const commentRead: CommentRead = {
    comment: {
      id: "comment-1",
      issue_key: "CORE-1",
      author: { id: "alice", kind: "user" },
      body: "",
      anchor: null,
      reply_to: null,
      ask_id: null,
      turn: null,
      resolved: false,
      resolved_by: null,
      resolved_at: null,
      edited_at: null,
      suggestion: null,
      created_at: "2026-09-09T00:00:00Z",
      ...commentDeliveryFields(),
      deleted_at: "2026-09-09T01:00:00Z",
      deleted_by: { id: "alice", kind: "user" },
    },
    replies: [],
  };
  const getComment = spyOn(api, "getComment").mockResolvedValue(commentRead);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });

  const view = render(
    <QueryClientProvider client={queryClient}>
      <Unfurl body="dispatch://CORE-1/comment/comment-1" />
    </QueryClientProvider>
  );

  try {
    await within(view.container).findByText(/Deleted by/);
  } finally {
    getComment.mockRestore();
    view.unmount();
  }
});

// A card for a post prints the post, so an edited one carries ` · edited` after its title, as
// its byline does, and one nobody edited carries none. A deleted one has no title left: the
// deleted line is its title, and the card never falls back to the reference the body wrote.
test("Unfurl marks an edited comment, and a deleted one's title is the deleted line, not the body's words", async () => {
  const read = (overrides: Partial<CommentRead["comment"]>): CommentRead => ({
    comment: {
      id: "comment-1",
      issue_key: "CORE-1",
      author: { id: "alice", kind: "user" },
      body: "Looks good.",
      anchor: null,
      reply_to: null,
      ask_id: null,
      turn: null,
      resolved: false,
      resolved_by: null,
      resolved_at: null,
      edited_at: null,
      suggestion: null,
      created_at: "2026-09-09T00:00:00Z",
      ...commentDeliveryFields(),
      ...overrides,
    },
    replies: [],
  });
  const card = async (answer: CommentRead, settled: string) => {
    const getComment = spyOn(api, "getComment").mockResolvedValue(answer);
    const view = renderUnfurl("dispatch://CORE-1/comment/comment-1");
    try {
      const link = await waitFor(() => {
        const found = view.container.querySelector("a");
        if (found?.textContent?.includes(settled) !== true) throw new Error("not read yet");
        return found;
      });
      return link.textContent;
    } finally {
      view.unmount();
      getComment.mockRestore();
    }
  };
  /** The read with no `body` key: the one answer whose card has no title, so it falls back to
   *  the reference the body wrote. */
  const bodiless = (overrides: Partial<CommentRead["comment"]>): CommentRead => {
    const { body: _body, ...comment } = read(overrides).comment;
    return { comment, replies: [] } as unknown as CommentRead;
  };

  expect(await card(read({ edited_at: "2026-09-09T01:00:00Z" }), "Looks good.")).toBe(
    "Looks good. · edited"
  );
  expect(await card(read({}), "Looks good.")).toBe("Looks good.");
  // The positive control of the last two lines: that answer of a comment that stands, with no
  // body and an edit, settles on the reference the body wrote and ` · edited`.
  const edit = { edited_at: "2026-09-09T01:00:00Z" };
  expect(await card(bodiless(edit), "· edited")).toBe(
    "dispatch://CORE-1/comment/comment-1 · edited"
  );
  const deleted = await card(
    bodiless({
      ...edit,
      deleted_at: "2026-09-09T02:00:00Z",
      deleted_by: { id: "alice", kind: "user" },
    }),
    "Deleted by alice"
  );
  expect(deleted).not.toContain("dispatch://");
  expect(deleted).not.toContain("edited");
});

// Inside an Inbox scope a deleted target's card draws its deleted line as a post's deleted line is
// drawn in a result, a text box built with the open's identifier, here inside the card's link;
// outside one it draws the line as a block of the link's own, with no identifier.
test("a deleted target's card draws its deleted line as a tagged text box inside its link in an Inbox scope, and untagged outside one", async () => {
  const commentRead: CommentRead = {
    comment: {
      id: "comment-1",
      issue_key: "CORE-1",
      author: { id: "alice", kind: "user" },
      body: "",
      anchor: null,
      reply_to: null,
      ask_id: null,
      turn: null,
      resolved: false,
      resolved_by: null,
      resolved_at: null,
      edited_at: null,
      suggestion: null,
      created_at: "2026-09-09T00:00:00Z",
      ...commentDeliveryFields(),
      deleted_at: "2026-09-09T01:00:00Z",
      deleted_by: { id: "alice", kind: "user" },
    },
    replies: [],
  };
  const getComment = spyOn(api, "getComment").mockResolvedValue(commentRead);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <section aria-label="In the result">
        <InboxOpenPaintScope threadId="row-1">
          <Unfurl body="dispatch://CORE-1/comment/comment-1" />
        </InboxOpenPaintScope>
      </section>
      <section aria-label="Elsewhere">
        <Unfurl body="dispatch://CORE-1/comment/comment-1" />
      </section>
    </QueryClientProvider>
  );
  try {
    const scoped = view.getByRole("region", { name: "In the result" });
    const elsewhere = view.getByRole("region", { name: "Elsewhere" });
    await waitFor(() => {
      for (const card of [scoped, elsewhere]) {
        expect(card.querySelector("a [data-post-deleted]")).toHaveTextContent("Deleted by alice");
      }
    });
    const line = scoped.querySelector(
      `a > [data-inbox-open-body] > [data-post-deleted][${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`
    );
    expect(line?.getAttribute("elementtiming")).toStartWith(inboxOpenPrefix("0", "row-1"));
    expect(elsewhere.querySelector("a > span[data-post-deleted]")?.className).toEndWith(
      " block font-medium"
    );
    expect(
      elsewhere.querySelector(
        `[elementtiming], [data-inbox-open-body], [${INBOX_OPEN_TEXT_BOX_ATTRIBUTE}]`
      )
    ).toBeNull();
  } finally {
    getComment.mockRestore();
    view.unmount();
  }
});

// The page keeps a GitHub answer fresh for its 30 s (`APP_QUERY_DEFAULTS`), as long as the
// interval it is read again on, so a card remounted inside it asks GitHub nothing.
test("a remounted GitHub card reuses its fresh answer", async () => {
  jest.useFakeTimers();
  let reads = 0;
  const githubRest = spyOn(api, "githubRest").mockImplementation(async () => {
    reads += 1;
    return new Response(JSON.stringify({ title: "Shared GitHub card" }));
  });
  const client = appQueryClient();
  const card = (
    <QueryClientProvider client={client}>
      <Unfurl body="https://github.com/acme/widgets/issues/7" />
    </QueryClientProvider>
  );
  let view = render(card);
  try {
    await within(view.container).findByText("Shared GitHub card");
    view.unmount();
    await tick(29_000);
    view = render(card);
    await within(view.container).findByText("Shared GitHub card");
    expect(reads).toBe(1);
  } finally {
    view.unmount();
    client.clear();
    githubRest.mockRestore();
    realClock();
  }
});

// GitHub changes without a Dispatch event, so a mounted card reads its issue again on its own
// 30 s interval; a hidden page reads nothing, and catches up when it is shown again.
test("a mounted GitHub card refreshes changed content on its own visible interval", () =>
  inABrowser(async () => {
    jest.useFakeTimers();
    let title = "Before the update";
    let reads = 0;
    const githubRest = spyOn(api, "githubRest").mockImplementation(async () => {
      reads += 1;
      return new Response(JSON.stringify({ title }));
    });
    const client = appQueryClient();
    const view = render(
      <QueryClientProvider client={client}>
        <Unfurl body="https://github.com/acme/widgets/issues/7" />
      </QueryClientProvider>
    );
    try {
      await within(view.container).findByText("Before the update");
      title = "After the update";
      await tick(29_000);
      expect(within(view.container).queryByText("After the update")).toBeNull();
      expect(reads).toBe(1);
      await tick(1_000);
      await within(view.container).findByText("After the update");
      expect(reads).toBe(2);
      setPageHidden(true);
      title = "Updated while hidden";
      await tick(60_000);
      expect(within(view.container).queryByText("Updated while hidden")).toBeNull();
      expect(reads).toBe(2);
      setPageHidden(false);
      await within(view.container).findByText("Updated while hidden");
    } finally {
      restorePageVisibility();
      view.unmount();
      client.clear();
      githubRest.mockRestore();
      realClock();
    }
  }));

// Without an installation or an App key, a shown card asks once: no retry and no interval read.
// A transient GitHub outage is retried and asked again on the interval.
for (const [code, status, asksAgain] of [
  ["GITHUB_APP_NOT_INSTALLED", 404, false],
  ["GITHUB_TOKEN_UNAVAILABLE", 503, false],
  ["GITHUB_UPSTREAM", 502, true],
] as const) {
  test(`a shown GitHub card answered ${code} ${asksAgain ? "asks again" : "asks once"}`, () =>
    inABrowser(async () => {
      jest.useFakeTimers();
      const githubRest = spyOn(api, "githubRest").mockRejectedValue(
        new ApiError(status, { code, error: "GitHub could not be read" })
      );
      const client = appQueryClient();
      const view = render(
        <QueryClientProvider client={client}>
          <Unfurl body="https://github.com/acme/widgets/issues/7" />
        </QueryClientProvider>
      );
      try {
        await tick(90_000);
        expect(client.getQueryState(["github", "/repos/acme/widgets/issues/7"])?.status).toBe(
          "error"
        );
        if (asksAgain) {
          // The first read, its two retries (`queryRetry`), and a read on each interval since.
          expect(githubRest.mock.calls.length).toBeGreaterThan(3);
        } else {
          expect(githubRest).toHaveBeenCalledTimes(1);
        }
      } finally {
        view.unmount();
        client.clear();
        githubRest.mockRestore();
        realClock();
      }
    }));
}
