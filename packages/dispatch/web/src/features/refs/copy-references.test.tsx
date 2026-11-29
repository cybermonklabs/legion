import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { TEST_ORIGIN } from "../../__tests__/register-dom";
import { ApiError, api } from "../../api/client";
import type { CommentRead, IssueReferenceSummary } from "../../api/types";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";

/**
 * R3 of dispatch://INFRA-6289: a copy of a selection of a body that holds a reference writes the
 * reference's address into the plain text, so a person who pastes it into Dispatch gets a
 * reference that opens, and keeps the reference's link in the rich text. The rows copy out of the
 * shared body renderer, as a reader's copy does, and read what the copy event was given.
 *
 * Everything here is made up: this repository is public, so nothing names a real person or
 * project.
 */

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const COMMENT_ID = "3c4d5e6f-7a8b-4c9d-8e0f-1a2b3c4d5e6f";
const COMMENT = `dispatch://CORE-1/comment/${COMMENT_ID}`;
/** The page the comment opens on this Dispatch, as the copy's rich text links it. */
const COMMENT_PAGE = `${TEST_ORIGIN}/issues/CORE-1/comments/${COMMENT_ID}`;
/** What a bare address of the comment reads as (R2). */
const CITATION = "CORE-1 · comment by alice";
const PERSON = "dispatch://person/dana@example.test";

const COMMENT_BODY = "Hold the deploy until the mirror replays the whole ledger.";

const CORE_1: IssueReferenceSummary = {
  documents: [],
  key: "CORE-1",
  project: "CORE",
  status: "in_progress",
  title: "Replay the mirror",
};

function commentRead(): CommentRead {
  return {
    comment: {
      anchor: null,
      answers: null,
      artifact_id: null,
      ask_id: null,
      author: { id: "alice", kind: "user" },
      body: COMMENT_BODY,
      body_tree: displayTree(COMMENT_BODY),
      created_at: "2026-11-01T00:00:00Z",
      deleted_at: null,
      deleted_by: null,
      deliveries: [],
      edited_at: null,
      id: COMMENT_ID,
      issue_key: "CORE-1",
      mentions: [],
      reply_block: null,
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
      turn: null,
    },
    replies: [],
  } as unknown as CommentRead;
}

/** The spies a row put on the API client, taken off again once it ends. */
const spies: { mockRestore(): void }[] = [];

beforeEach(() => {
  spies.push(
    spyOn(api, "getComment").mockResolvedValue(commentRead()),
    spyOn(api, "getIssueSummary").mockResolvedValue(CORE_1),
    spyOn(api, "getReferences").mockRejectedValue(
      new ApiError(404, { code: "NOT_FOUND", error: "no block" })
    ),
    // Dispatch knows the person, so their reference reads as their login.
    spyOn(api, "listUsers").mockResolvedValue([{ login: "dana@example.test" }])
  );
});

afterEach(() => {
  document.getSelection()?.removeAllRanges();
  for (const spy of spies.splice(0)) {
    spy.mockRestore();
  }
});

/** `markdown` drawn by the body renderer, as a comment, a message or a document's body is. */
function body(markdown: string) {
  return render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <MemoryRouter>
        <MarkdownBody markdown={markdown} />
      </MemoryRouter>
    </QueryClientProvider>
  );
}

/** The `n`th paragraph the body drew. */
function paragraph(container: HTMLElement, n = 0): HTMLParagraphElement {
  const found = container.querySelectorAll("p")[n];
  if (found === undefined) {
    throw new Error(`The body drew no paragraph ${n}.`);
  }
  return found;
}

/** What a reader's copy of `range` gives the clipboard: the event, sent where the browser sends
 *  it (the element the selection starts in), and what it was given in each format. */
function copy(range: Range) {
  const selection = document.getSelection();
  if (selection === null) {
    throw new Error("The page has no selection.");
  }
  selection.removeAllRanges();
  selection.addRange(range);
  const start =
    range.startContainer instanceof Element
      ? range.startContainer
      : range.startContainer.parentElement;
  const clipboardData = new DataTransfer();
  const event = new ClipboardEvent("copy", { bubbles: true, cancelable: true, clipboardData });
  start?.dispatchEvent(event);
  return {
    html: clipboardData.getData("text/html"),
    prevented: event.defaultPrevented,
    text: clipboardData.getData("text/plain"),
    types: [...clipboardData.types],
  };
}

/** A range over the whole of `node`'s contents. */
function whole(node: Node): Range {
  const range = document.createRange();
  range.selectNodeContents(node);
  return range;
}

/** The markup a copy wrote, read back as elements. */
function markup(html: string): HTMLElement {
  const element = document.createElement("div");
  element.innerHTML = html;
  return element;
}

test("a bare address of a comment is copied as its address in the text, and as a link to its page drawn as its citation in the rich text", async () => {
  const view = body(`See ${COMMENT} first.`);
  try {
    await waitFor(() => expect(view.container.textContent).toBe(`See ${CITATION} first.`));
    const copied = copy(whole(paragraph(view.container)));
    expect(copied.prevented).toBe(true);
    expect(copied.text).toBe(`See ${COMMENT} first.`);
    const links = markup(copied.html).querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute("href")).toBe(COMMENT_PAGE);
    expect(links[0]?.textContent).toBe(CITATION);
    expect(markup(copied.html).textContent).toBe(`See ${CITATION} first.`);
  } finally {
    view.unmount();
  }
});

test("a link whose words its author wrote is copied as those words and its address", async () => {
  const view = body(`See [the hold on the deploy](${COMMENT}) first.`);
  try {
    await waitFor(() =>
      expect(view.container.querySelector("a")?.getAttribute("href")).toBe(
        `/issues/CORE-1/comments/${COMMENT_ID}`
      )
    );
    const copied = copy(whole(paragraph(view.container)));
    expect(copied.text).toBe(`See the hold on the deploy (${COMMENT}) first.`);
    const links = markup(copied.html).querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute("href")).toBe(COMMENT_PAGE);
    expect(links[0]?.textContent).toBe("the hold on the deploy");
  } finally {
    view.unmount();
  }
});

test("a person, drawn as their login with no link, is copied as their address", async () => {
  const view = body(`Ask ${PERSON} about the mirror.`);
  try {
    await waitFor(() =>
      expect(view.container.textContent).toBe("Ask dana@example.test about the mirror.")
    );
    expect(view.container.querySelector("a")).toBeNull();
    const copied = copy(whole(paragraph(view.container)));
    expect(copied.prevented).toBe(true);
    expect(copied.text).toBe(`Ask ${PERSON} about the mirror.`);
    // No page shows a person, so the rich text holds their login as it is drawn, with no link.
    expect(markup(copied.html).querySelector("a")).toBeNull();
    expect(markup(copied.html).textContent).toBe("Ask dana@example.test about the mirror.");
  } finally {
    view.unmount();
  }
});

test("a selection that holds no reference is left to the browser's own copy", async () => {
  const view = body(`See ${COMMENT} first.\n\nNothing is cited here.`);
  try {
    await waitFor(() =>
      expect(paragraph(view.container).textContent).toBe(`See ${CITATION} first.`)
    );
    // The same body's paragraph that holds the reference is copied by the handler, so the row
    // below reads the selection, not the body.
    expect(copy(whole(paragraph(view.container))).prevented).toBe(true);
    const copied = copy(whole(paragraph(view.container, 1)));
    expect(copied.prevented).toBe(false);
    expect(copied.types).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a selection that starts inside a reference's words copies the whole reference", async () => {
  const view = body(`See ${COMMENT} first.`);
  try {
    await waitFor(() => expect(view.container.textContent).toBe(`See ${CITATION} first.`));
    const link = view.container.querySelector(`a[data-dispatch-ref="${COMMENT}"]`);
    const words = link?.firstChild;
    if (!(words instanceof Text) || words.data !== CITATION) {
      throw new Error("The citation is not one run of words inside its link.");
    }
    const range = document.createRange();
    range.setStart(words, "CORE-1 · ".length);
    range.setEnd(paragraph(view.container), paragraph(view.container).childNodes.length);
    expect(range.toString()).toBe("comment by alice first.");
    const copied = copy(range);
    expect(copied.text).toBe(`${COMMENT} first.`);
    const links = markup(copied.html).querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute("href")).toBe(COMMENT_PAGE);
    expect(links[0]?.textContent).toBe(CITATION);
  } finally {
    view.unmount();
  }
});
