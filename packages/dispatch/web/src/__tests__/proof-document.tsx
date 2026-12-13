import { afterEach, beforeEach, expect, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor } from "@testing-library/react";
import { http, type RequestHandler } from "msw";
import { Profiler, type ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { api } from "../api/client";
import type {
  Artifact,
  ArtifactText,
  DocumentRead,
  IssueAskRow,
  IssueDecisions,
} from "../api/types";
import type { ComposerAnchor } from "../features/conversation/composer-model";
import {
  type DocumentToolbar,
  ProofDocument,
  type ProofDocumentProps,
} from "../features/doc/ProofDocument";
import { DocumentRuntime } from "../features/doc/runtime";
import { MarginProvider, useMargin } from "../features/margin/margin-context";
import type { MarginOwner, MarkPlacement } from "../features/margin/useMarginItems";
import { RefPreviewHost } from "../features/refs/RefPreview";
import { type FakeDocumentRuntime, fakeDocumentRuntime } from "./document-runtime";

/** The ProofDocument suites' shared page: an issue's spec, rendered with a fake document runtime,
 * the margin, and the reference preview host, as the issue page renders it. */

export const artifact: Artifact = {
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  project: "CORE",
  kind: "doc",
  name: "spec.md",
  primary: true,
  ref_key: "CORE-1/spec",
  session_id: null,
  slug: "spec",
  versions: [],
};

export function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
}

/**
 * The issue's decisions and the viewer's read mark on a document, answered with the API's empty
 * shape so the page renders its loaded-empty state rather than its error state. A test that
 * asserts one of these spies the `api` method that fetches it and never reaches these handlers.
 *
 * Built afresh on each call rather than held in a module constant: an msw `RequestHandler`
 * carries the state of its own run, and `answerRequests` registers the instance it is handed.
 */
export function decisionsAndReadMarkHandlers(): RequestHandler[] {
  return [
    http.get("/api/v1/issues/:key/decisions", () =>
      Response.json({
        decisions: [],
        document: null,
        entries: [],
        open_questions: [],
      } satisfies IssueDecisions)
    ),
    http.get("/api/v1/me/documents/:id/read", ({ params }) =>
      Response.json({
        artifact_id: String(params.id),
        read_at: null,
        version: null,
      } satisfies DocumentRead)
    ),
    // Opening a document the viewer has never read records the version they are looking at: the
    // page's own write of the route above.
    http.put("/api/v1/me/documents/:id/read", async ({ params, request }) => {
      const { version } = (await request.json()) as { version: number };
      return Response.json({
        artifact_id: String(params.id),
        read_at: "2026-09-09T00:00:00Z",
        version,
      } satisfies DocumentRead);
    }),
  ];
}

/**
 * `GET /api/v1/artifacts/:id` answered from `recordOf`, with the API's own answer for an artifact
 * nobody has where that finds none. Each file keeps its own lookup - this module's one artifact,
 * or the set a stubbed issue carries - and the not-found answer stays in one place.
 */
export function artifactRecordHandler(
  recordOf: (id: string) => Artifact | undefined
): RequestHandler {
  return http.get("/api/v1/artifacts/:id", ({ params }) => {
    const record = recordOf(String(params.id));
    return record === undefined
      ? Response.json(
          { code: "ARTIFACT_NOT_FOUND", error: `no artifact ${String(params.id)}` },
          { status: 404 }
        )
      : Response.json(record);
  });
}

/**
 * The reads the document surface makes of its own record, blocks and read mark, and of the
 * issue's asks and decisions: the three handlers above, and the three this adds to them. An id
 * this module's artifact does not carry is answered as the API answers an artifact nobody has.
 *
 * `asks` is read on each request, so a file that reassigns the rows it seeds between tests is
 * answered the rows it holds then. A caller that answers one of these routes itself passes its
 * own handler before the spread of these: `answerRequests` prepends, so of one call's handlers
 * the first given a path wins it.
 */
export function documentSurfaceHandlers({
  asks = () => [],
}: {
  asks?: () => IssueAskRow[];
} = {}): RequestHandler[] {
  return [
    artifactRecordHandler((id) => (id === artifact.id ? artifact : undefined)),
    http.get("/api/v1/artifacts/:id/blocks", () => Response.json([])),
    http.get("/api/v1/issues/:key/asks", () => Response.json(asks())),
    ...decisionsAndReadMarkHandlers(),
  ];
}

let defaultText: Pick<ArtifactText, "markdown" | "asks"> = { markdown: "" };

/** Each test of the calling file starts with the server's text read answering the text its render
 * seeded, its asks among it. A test's own `spyOn(api, "getArtifactText")` returns this same mock
 * and replaces what it answers. */
export function answerTextReadsWithTheSeededText(): void {
  let restore: (() => void) | undefined;
  beforeEach(() => {
    const getArtifactText = spyOn(api, "getArtifactText").mockImplementation(async () => ({
      ...defaultText,
      delete_count: 0,
      token: "sha256:spec-text",
      version: null,
      unsettled: true,
    }));
    restore = () => getArtifactText.mockRestore();
  });
  afterEach(() => restore?.());
}

function CurrentRoute() {
  const location = useLocation();
  return <div data-testid="current-route">{location.pathname}</div>;
}

/** The margin as the probe beside the document last read it (`useMargin`). */
interface ProbedMargin {
  blockFilterId: string | undefined;
  focusBlock(blockId: string): void;
  documentBridge:
    | {
        focusMark(markId: string): void;
        setActiveMarks(markIds: string[]): void;
        whenSent(timeoutMs: number): Promise<void>;
      }
    | undefined;
  focusRequest: { markId: string; seq: number } | undefined;
  hoveredMarkId: string | undefined;
  markPlacements: ReadonlyMap<string, MarkPlacement>;
  composes: ReadonlyMap<
    string,
    {
      open: { anchor: ComposerAnchor; kind: "ask" | "comment" | "suggestion" } | undefined;
      seq: number;
    }
  >;
  cancelCompose(artifact: string, seq: number): void;
}

type HostOptions = Pick<
  ProofDocumentProps,
  "freshness" | "hostedBlockId" | "onBlockLanded" | "onEditorConstructed" | "onEditorHandle"
>;
type RenderOptions = HostOptions & {
  highlightTerm?: string;
  isClosed?: boolean;
  showDiff?: boolean;
  version?: number;
};

/** The page `renderProofDocument` drew, as a suite drives it: the fake runtime it runs on, the
 *  margin, the toolbar the document reports upward, and the render. Written out, since the type
 *  the returned object infers names `@testing-library/dom`, which this package does not depend
 *  on, and the fake's connection, which `document-runtime` does not export, so the declaration
 *  could not be written (TS2742, TS4058). */
interface RenderedProofDocument extends FakeDocumentRuntime {
  margin: { current: ProbedMargin | undefined };
  /** Draws the document again, with `next` in place of the props it was drawn with. */
  rerender(next: RenderOptions): void;
  /** Syncs the server's document into the page's connection, once the lazy transport has
   *  resolved and opened it. */
  sync(): Promise<void>;
  toolbar: { current: DocumentToolbar | undefined };
  /** Every value the document reported upward, so a suite can assert it reported none at all. */
  toolbarChanges: (DocumentToolbar | undefined)[];
  view: RenderResult;
}

export function renderProofDocument({
  beside,
  document = artifact,
  fake = fakeDocumentRuntime({ text: "The live document" }),
  highlightTerm,
  isClosed = false,
  onAskAnswered,
  onCommit,
  owner = { key: "CORE-1", kind: "issue" },
  queryClient = createQueryClient(),
  showDiff = false,
  version,
  ...hostOptions
}: HostOptions & {
  /** What the page draws inside the margin's provider beside the document, as a page draws the
   *  margin's regions. */
  beside?: ReactNode;
  document?: Artifact;
  fake?: FakeDocumentRuntime;
  highlightTerm?: string;
  isClosed?: boolean;
  onAskAnswered?(askId: string): void;
  onCommit?(): void;
  /** The document's owner: the issue CORE-1 unless given, or a project for a project document. */
  owner?: MarginOwner;
  queryClient?: QueryClient;
  showDiff?: boolean;
  version?: number;
} = {}): RenderedProofDocument {
  const margin: { current: ProbedMargin | undefined } = { current: undefined };
  const toolbar: { current: DocumentToolbar | undefined } = { current: undefined };
  const toolbarChanges: (DocumentToolbar | undefined)[] = [];
  const onToolbarChange = (next: DocumentToolbar | undefined) => {
    toolbarChanges.push(next);
    toolbar.current = next;
  };
  const onVersionChange = (_version: number | null) => {};
  const MarginProbe = () => {
    margin.current = useMargin();
    return null;
  };
  let shownVersion = version;
  const renderDocument = (next: RenderOptions = {}) => {
    const content: ReactNode = (
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
          <DocumentRuntime.Provider value={fake.runtime}>
            <MarginProvider>
              <CurrentRoute />
              <MarginProbe />
              <ProofDocument
                {...hostOptions}
                {...next}
                artifact={document}
                highlight={undefined}
                highlightTerm={next.highlightTerm ?? highlightTerm}
                isClosed={next.isClosed ?? isClosed}
                onAskAnswered={onAskAnswered}
                onToolbarChange={onToolbarChange}
                owner={owner}
                onVersionChange={onVersionChange}
                showDiff={next.showDiff ?? showDiff}
                user={{ event_head: "0", kind: "user", login: "alice" }}
                version={shownVersion}
              />
              <RefPreviewHost />
              {beside}
            </MarginProvider>
          </DocumentRuntime.Provider>
        </QueryClientProvider>
      </MemoryRouter>
    );
    return onCommit === undefined ? (
      content
    ) : (
      <Profiler id="document-page" onRender={onCommit}>
        {content}
      </Profiler>
    );
  };
  const cachedText = queryClient.getQueryData<Partial<ArtifactText>>([
    "artifact",
    document.id,
    "text",
  ]);
  defaultText =
    cachedText?.markdown === undefined
      ? { markdown: fake.text }
      : {
          markdown: cachedText.markdown,
          ...(cachedText.asks === undefined ? {} : { asks: cachedText.asks }),
        };
  const view = render(renderDocument());
  return {
    ...fake,
    margin,
    rerender(next: RenderOptions) {
      if ("version" in next) shownVersion = next.version;
      view.rerender(renderDocument(next));
    },
    // The server's sync can only follow the connection, which exists once the lazy transport
    // has resolved.
    async sync() {
      if (shownVersion !== undefined) return;
      await waitFor(() => expect(fake.connections).toHaveLength(1));
      await act(async () => {
        fake.sync();
      });
    },
    toolbar,
    toolbarChanges,
    view,
  };
}

// `reportLoadFailure`'s `setConnection`/`setLoadError` land through a passive effect
// (`onToolbarChange`, ProofDocument.tsx) that React flushes on its own schedule, one tick behind
// the DOM commit that shows the alert. Under load, a bare `findByRole` can observe the alert
// once it commits without that effect having run yet, so `toolbar.current` still reads
// "connecting" ("expected failed, received connecting" -- a real flake on this box, not a wall-
// clock timeout). Mirroring the component's own `<promise>.then(...).catch(reportLoadFailure)`
// chain shape here, inside `act`, drives React to the same state the component reaches and
// flushes the resulting effect before either assertion below runs -- no retry, no widened
// timeout, no relaxed assertion.
export async function flushLoadFailure(rejection: Promise<unknown>): Promise<void> {
  await act(async () => {
    await rejection.then(() => undefined).catch(() => undefined);
  });
}
