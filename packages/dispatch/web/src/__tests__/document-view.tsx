import type { DocumentJSON, DocumentMarkJSON } from "@legion/proof-editor/display";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render } from "@testing-library/react";
import { http } from "msw";
import { MemoryRouter, useLocation } from "react-router-dom";
import type { Ask, AskRead, AskWithTrees } from "../api/types";
import { TextAskBlockCard } from "../features/doc/AskBlockCard";
import { DocumentView, type DocumentViewProps } from "../features/doc/DocumentView";
import { DocumentRuntime } from "../features/doc/runtime";
import { MarginProvider, useMargin } from "../features/margin/margin-context";
import { TextAskCard } from "../features/refs/markdown-cards";
import { RefPreviewHost } from "../features/refs/RefPreview";
import { type FakeDocumentRuntime, fakeDocumentRuntime } from "./document-runtime";
import { answerRequests } from "./network";
import { artifact, createQueryClient } from "./proof-document";

// The rows of `DocumentView` share these (`features/doc/DocumentView*.test.tsx`): the drawn
// document, its blocks and marks, and an open ask its decision block reads.

const none = { sockets: 0, ydocs: 0, editors: 0 };
const markedText = (text: string, ...marks: DocumentMarkJSON[]): DocumentJSON => ({
  type: "text",
  text,
  marks,
});
const paragraph = (id: string | undefined, ...content: DocumentJSON[]): DocumentJSON => ({
  attrs: id === undefined ? undefined : { blockId: id },
  content,
  type: "paragraph",
});
const tree = (...content: DocumentJSON[]): DocumentJSON => ({ type: "doc", content });
const comment = (id: string, resolved = false): DocumentMarkJSON => ({
  type: "proofComment",
  attrs: { id, resolved },
});
const suggestion = (
  id: string,
  kind: string,
  content?: string,
  createdAt?: string
): DocumentMarkJSON => ({
  attrs: { id, kind, status: "pending", content, createdAt },
  type: "proofSuggestion",
});
const askMarkdown = (id: string, question = "Should we ship?") =>
  `:::ask{#${id} urgency="high"}\n${question}\n\n- Ship: Release it\n- Hold\n:::\n`;

const openAsk: Ask = {
  anchor: null,
  answer: null,
  artifact_id: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  author: { id: "alice", kind: "user" },
  block_artifact: { id: artifact.id, primary: true, slug: "spec" },
  block_id: "q1",
  created_at: "2026-09-01T00:00:00Z",
  edited_at: null,
  id: "ask-1",
  issue_key: "CORE-1",
  kind: "question",
  multiple: false,
  opened_event_id: 1,
  options: [{ description: "Release it", label: "Ship" }, { label: "Hold" }],
  question: "Should we ship?",
  state: "open",
  urgency: "high",
};

function serveAsks(...asks: AskWithTrees[]): void {
  answerRequests(
    http.get("/api/v1/asks/:id", ({ params }) =>
      Response.json({
        ask: asks.find(({ id }) => id === params.id),
        answers: [],
        edits: [],
        claimant: null,
        followers: [],
        replies: [],
        route: null,
        route_holder: null,
        route_status: null,
        route_status_reason: null,
      } as AskRead)
    )
  );
}

function Route() {
  return <output aria-label="Current location">{useLocation().pathname}</output>;
}

/** A drawn `DocumentView`: the render's result, the margin it registered with, and a rerender
 *  that keeps the props it was drawn with under `next`. */
type DisplayView = Omit<RenderResult, "rerender"> & {
  margin: { current?: { blockFilterId?: string; documentBridge?: unknown } };
  rerender(next: Partial<DocumentViewProps>): void;
};

function renderDisplay(
  props: Partial<DocumentViewProps> = {},
  {
    client = createQueryClient(),
    container,
    fake = fakeDocumentRuntime(),
  }: { client?: QueryClient; container?: HTMLElement; fake?: FakeDocumentRuntime } = {}
): DisplayView {
  const margin: DisplayView["margin"] = {};
  function ObserveMargin() {
    margin.current = useMargin();
    return null;
  }
  function make(next: Partial<DocumentViewProps> = {}) {
    return (
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <DocumentRuntime.Provider value={fake.runtime}>
            <MarginProvider>
              <TextAskCard.Provider value={TextAskBlockCard}>
                <ObserveMargin />
                <Route />
                <DocumentView
                  artifactId={artifact.id}
                  blockAsks={[]}
                  issueKey="CORE-1"
                  readOnly={false}
                  rowResolution={false}
                  surface="document-version-body"
                  text={{
                    markdown: "Display words",
                    tree: tree(paragraph("intro", markedText("Display words"))),
                  }}
                  {...props}
                  {...next}
                />
                <RefPreviewHost />
              </TextAskCard.Provider>
            </MarginProvider>
          </DocumentRuntime.Provider>
        </QueryClientProvider>
      </MemoryRouter>
    );
  }
  const view = render(make(), container === undefined ? undefined : { container });
  return {
    ...view,
    margin,
    rerender: (next: Partial<DocumentViewProps>) => view.rerender(make(next)),
  };
}

function block(article: HTMLElement, id: string): HTMLElement {
  const element = article.querySelector<HTMLElement>(`[data-block-id="${id}"]`);
  if (element === null) throw new Error(`No block ${id}`);
  return element;
}

export {
  askMarkdown,
  block,
  comment,
  markedText,
  none,
  openAsk,
  paragraph,
  renderDisplay,
  serveAsks,
  suggestion,
  tree,
};
