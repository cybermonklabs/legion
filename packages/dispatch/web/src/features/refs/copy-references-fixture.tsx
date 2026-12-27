import { afterEach, beforeAll, beforeEach, expect, spyOn } from "bun:test";
import { type ProseMirrorNode, Y } from "@legion/proof-editor/testing";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { TEST_ORIGIN } from "../../__tests__/register-dom";
import { ApiError, api } from "../../api/client";
import type { CommentRead, IssueReferenceSummary } from "../../api/types";
import { colorForLogin } from "../doc/connection";
import { createEditor } from "../doc/editor";
import { compiledBlockSchema } from "../doc/schema";
import { MarkdownBody } from "./MarkdownBody";
import { loadedEngine, warmMarkdownRenderer } from "./markdown-engine";
import { WHOLE_TEXT } from "./task-comments";

export const COMMENT_ID = "3c4d5e6f-7a8b-4c9d-8e0f-1a2b3c4d5e6f";
export const COMMENT = `dispatch://CORE-1/comment/${COMMENT_ID}`;
export const COMMENT_PAGE = `${TEST_ORIGIN}/issues/CORE-1/comments/${COMMENT_ID}`;
export const CITATION = "CORE-1 · comment by alice";
export const PERSON = "dispatch://person/dana@example.test";
export const COMMENT_BODY = "Hold the deploy until the mirror replays the whole ledger.";

export const CORE_1: IssueReferenceSummary = {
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

export function setupCopyReferences() {
  const spies: { mockRestore(): void }[] = [];
  beforeAll(async () => {
    await warmMarkdownRenderer();
  });
  beforeEach(() => {
    spies.push(
      spyOn(api, "getComment").mockResolvedValue(commentRead()),
      spyOn(api, "getIssueSummary").mockResolvedValue(CORE_1),
      spyOn(api, "getReferences").mockRejectedValue(
        new ApiError(404, { code: "NOT_FOUND", error: "no block" })
      ),
      spyOn(api, "listUsers").mockResolvedValue([{ login: "dana@example.test" }])
    );
  });
  afterEach(() => {
    document.getSelection()?.removeAllRanges();
    for (const spy of spies.splice(0)) spy.mockRestore();
  });
  return spies;
}

export function page(content: ReactNode): RenderResult {
  return render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <MemoryRouter>{content}</MemoryRouter>
    </QueryClientProvider>
  );
}

export function body(markdown: string): RenderResult {
  return page(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />);
}

export function paragraph(container: HTMLElement, n = 0): HTMLParagraphElement {
  const found = container.querySelectorAll("p")[n];
  if (found === undefined) throw new Error(`The body drew no paragraph ${n}.`);
  return found;
}

export function copy(range: Range) {
  const selection = document.getSelection();
  if (selection === null) throw new Error("The page has no selection.");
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

export function whole(node: Node): Range {
  const range = document.createRange();
  range.selectNodeContents(node);
  return range;
}

export function markup(html: string): HTMLElement {
  const element = document.createElement("div");
  element.innerHTML = html;
  return element;
}

export async function pasteCopied(copied: { html: string; text: string }) {
  const root = document.body.appendChild(document.createElement("div"));
  const ydoc = new Y.Doc();
  const editor = await createEditor(root, {
    blockSchema: compiledBlockSchema,
    onAskBlockHosts: () => {},
    user: { color: colorForLogin("alice"), name: "alice" },
    watchPicture: () => () => {},
    ydoc,
  });
  try {
    editor.reveal();
    const clipboardData = new DataTransfer();
    clipboardData.setData("text/html", copied.html);
    clipboardData.setData("text/plain", copied.text);
    const event = new ClipboardEvent("paste", { cancelable: true, clipboardData });
    act(() => editor.view.dispatchEvent(event));
    expect(event.defaultPrevented).toBe(true);
    const written = editor.getMarkdown();
    const reparsed = loadedEngine()?.parse(written);
    if (reparsed === undefined) throw new Error("the pasted document did not parse again");
    return { document: editor.view.state.doc, reparsed };
  } finally {
    await editor.destroy();
    ydoc.destroy();
    root.remove();
  }
}

export function picturesIn(doc: ProseMirrorNode) {
  const pictures: { attrs: ProseMirrorNode["attrs"]; marks: string[] }[] = [];
  doc.descendants((node) => {
    if (node.type.name === "image") {
      pictures.push({ attrs: node.attrs, marks: node.marks.map((mark) => mark.type.name) });
    }
  });
  return pictures;
}
