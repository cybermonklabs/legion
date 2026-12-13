import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { realClock, tick } from "../../__tests__/fake-clock";
import { api } from "../../api/client";
import type { IssueDetails, IssueReferenceSummary, MyReplyThreadRow } from "../../api/types";
import { DocumentRuntime } from "../doc/runtime";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { installInboxApiMocks } from "./inbox-fixture";
import { DOCUMENT_SETTLE_MS } from "./PaneDocument";
import { ThreadPane } from "./ThreadPane";
import { ThreadTitle } from "./ThreadTitle";

/**
 * The reading pane over a comment on document text whose anchor it cannot place
 * (the in-document pane, R3): it draws the thread with its quote, and reads no
 * document. Only an orphaned anchor's text is gone, so only it also gets the
 * document page's sentence that the text changed; an anchor across top-level
 * blocks names no block of its own, and its text still exists.
 */

// The thread's subject draws through the shared renderer, whose Markdown engine loads lazily,
// and the rows run in random order, so the file loads the engine before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

installInboxApiMocks();

let getArtifact: Mock<typeof api.getArtifact>;
let getIssue: Mock<typeof api.getIssue>;
let listComments: Mock<typeof api.listComments>;

beforeEach(() => {
  getArtifact = spyOn(api, "getArtifact").mockRejectedValue(new Error("no document is read"));
  // The thread's own body reads its issue and the issue's comments, as the Conversation does.
  getIssue = spyOn(api, "getIssue").mockResolvedValue({
    closed_at: null,
  } as unknown as IssueDetails);
  listComments = spyOn(api, "listComments").mockResolvedValue([]);
});

afterEach(() => {
  getArtifact.mockRestore();
  getIssue.mockRestore();
  listComments.mockRestore();
});

/** The document page's words for text that changed, as the pane draws them. */
const CHANGED_TEXT = "Text changed. The selected range no longer exists in this document.";

/** A comment on issue CORE-1's spec whose anchor names no block of it, orphaned or not. */
function threadNamingNoBlock(orphaned: boolean): MyReplyThreadRow {
  return {
    anchor: {
      artifact_id: "artifact-1",
      block_id: null,
      mark_id: "mark-1",
      orphaned,
      quote: "three attempts",
      version: 1,
    },
    issue: { key: "CORE-1", title: "Retry budget" },
    kind: "comment",
    priority_from: null,
    read_through: "2026-10-12T00:30:00Z",
    ref: "/issues/CORE-1/comments/comment-1",
    reply: {
      author: { id: "bob", kind: "user" },
      created_at: "2026-10-12T01:00:00Z",
      first_line: "Agreed.",
      id: "comment-2",
      kind: "reply",
    },
    resolved_priority: null,
    subject: "The retry budget",
    thread_id: "comment-1",
    unread: true,
    unread_count: 1,
    version: 1,
  };
}

/** Draws the pane over `thread`, hands `check` the document body's fall-back once it has drawn
 *  the quote, as a card draws it, and holds that nothing read the document or opened it. */
async function drawFallback(
  thread: MyReplyThreadRow,
  check: (body: HTMLElement) => void
): Promise<void> {
  // On the fake clock from before the first render, so the settle the pane would wait out
  // before a document read is a timer this row moves the clock past.
  jest.useFakeTimers();
  const fake = fakeDocumentRuntime({ text: "The live document" });
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <DocumentRuntime.Provider value={fake.runtime}>
          <MarginProvider>
            <ThreadPane thread={thread} />
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await tick(DOCUMENT_SETTLE_MS * 2);
    const pane = screen.getByTestId("inbox-pane");
    const body = pane.querySelector<HTMLElement>('[data-inbox-pane-body="document"]');
    if (body === null) throw new Error("the pane drew no document body");
    expect(body.hasAttribute("data-inbox-pane-fallback")).toBe(true);
    expect(body.querySelector("[data-inbox-thread-quote]")?.textContent).toBe("three attempts");
    check(body);
    // Nothing read the document, and nothing opened it.
    expect(getArtifact).not.toHaveBeenCalled();
    expect(fake.connections).toHaveLength(0);
  } finally {
    realClock();
    view.unmount();
  }
}

test("an orphaned anchor draws the quote and the changed-text sentence", async () => {
  await drawFallback(threadNamingNoBlock(true), (body) => {
    expect(body).toHaveTextContent(CHANGED_TEXT);
  });
});

test("an anchor across top-level blocks draws the quote and no changed-text sentence", async () => {
  // Not orphaned: the selection still exists, though no one block holds it.
  await drawFallback(threadNamingNoBlock(false), (body) => {
    expect(body).not.toHaveTextContent(CHANGED_TEXT);
  });
});

/** CORE-1's summary read, which a reference to it reads. */
const core1: IssueReferenceSummary = {
  documents: [],
  key: "CORE-1",
  project: "CORE",
  status: "in_progress",
  title: "Cut the release",
};

/** A comment thread whose subject is `\ufeffCORE-1 ships Friday.`, as the replies read answers
 *  it under `Dispatch-Trees: 1`: a line at its root's first byte drops the byte order mark, and
 *  a line after a blank line keeps it as text and says so. */
function subjectThread(piece: boolean): MyReplyThreadRow {
  return {
    issue: { key: "CORE-7", title: "Release notes" },
    kind: "comment",
    priority_from: null,
    read_through: "2026-10-12T00:30:00Z",
    ref: "/issues/CORE-7/comments/comment-1",
    reply: {
      author: { id: "bob", kind: "user" },
      created_at: "2026-10-12T01:00:00Z",
      first_line: "Agreed.",
      id: "comment-2",
      kind: "reply",
    },
    resolved_priority: null,
    subject: "\ufeffCORE-1 ships Friday.",
    ...(piece
      ? { subject_piece: true, subject_tree: displayTree("\n\ufeffCORE-1 ships Friday.") }
      : { subject_tree: displayTree("CORE-1 ships Friday.") }),
    thread_id: "comment-1",
    unread: true,
    unread_count: 1,
    version: 1,
  };
}

const subjectReaders: readonly {
  readonly draw: (thread: MyReplyThreadRow) => ReactNode;
  readonly line: (container: HTMLElement) => HTMLElement | null;
  readonly name: string;
}[] = [
  {
    draw: (thread) => <ThreadTitle className="" thread={thread} />,
    line: (container) => container,
    name: "thread title",
  },
  {
    draw: (thread) => <ThreadPane thread={thread} />,
    line: (container) => container.querySelector<HTMLElement>("[data-inbox-thread-subject]"),
    name: "reading pane subject",
  },
];

function drawSubject(reader: (typeof subjectReaders)[number], thread: MyReplyThreadRow) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const fake = fakeDocumentRuntime({ text: "The live document" });
  return render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <DocumentRuntime.Provider value={fake.runtime}>
          <MarginProvider>{reader.draw(thread)}</MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

for (const reader of subjectReaders) {
  test(`the ${reader.name} reads a subject's references by the extent its row names`, async () => {
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(core1);
    try {
      const piece = drawSubject(reader, subjectThread(true));
      try {
        await waitFor(() =>
          expect(reader.line(piece.container)?.textContent).toContain("ships Friday.")
        );
        expect(getIssueSummary.mock.calls.map(([key]) => key)).not.toContain("CORE-1");
        expect(reader.line(piece.container)?.querySelector("[data-dispatch-ref]")).toBeNull();
      } finally {
        piece.unmount();
      }

      const whole = drawSubject(reader, subjectThread(false));
      try {
        await waitFor(() => {
          const line = reader.line(whole.container);
          if (line === null) throw new Error(`the ${reader.name} drew no subject line`);
          expect(
            within(line).getByRole("link", { name: "CORE-1, In progress, Cut the release" })
          ).toHaveAttribute("href", "/issues/CORE-1");
        });
        expect(getIssueSummary).toHaveBeenCalledWith("CORE-1");
      } finally {
        whole.unmount();
      }
    } finally {
      getIssueSummary.mockRestore();
    }
  });
}
