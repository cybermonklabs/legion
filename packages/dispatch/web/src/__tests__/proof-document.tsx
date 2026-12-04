import { afterEach, beforeEach, expect, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { api } from "../api/client";
import type { ArtifactText, ArtifactV2, AskV2 } from "../api/types";
import type { ComposerAnchor } from "../features/conversation/composer-model";
import { type DocumentToolbar, ProofDocument } from "../features/doc/ProofDocument";
import { DocumentRuntime } from "../features/doc/runtime";
import { MarginProvider, useMargin } from "../features/margin/margin-context";
import type { MarginOwner, MarkPlacement } from "../features/margin/useMarginItems";
import { RefPreviewHost } from "../features/refs/RefPreview";
import { type FakeDocumentRuntime, fakeDocumentRuntime } from "./document-runtime";
import { issueDecisions } from "./fake-answers/issues";
import { serve, serveError } from "./fake-server";
import { emptyPage } from "./network";

/** The ProofDocument suites' shared page: an issue's spec, rendered with a fake document runtime,
 * the margin, and the reference preview host, as the issue page renders it. */

export const artifact: ArtifactV2 = {
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  project: "CORE",
  kind: "doc",
  latest_version: null,
  latest_version_at: null,
  latest_version_size: null,
  name: "spec.md",
  primary: true,
  ref_key: "CORE-1/spec",
  session_id: null,
  slug: "spec",
  unsettled: null,
  version_count: 0,
};

export function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
}

/**
 * The issue's decisions and the viewer's read mark on a document, answered by the fake server
 * with the API's empty shape so the page renders its loaded-empty state rather than its error
 * state. A test that asserts one of these spies the `api` method that fetches it, or serves its
 * own answer after these, which takes the route from them.
 */
export function serveDecisionsAndReadMarks(): void {
  serve("get", "/api/v2/issues/{key}/decisions", issueDecisions());
  // A document the viewer has never read: its mark names no version.
  serve(
    "get",
    "/api/v2/me/marks/{kind}/{id}",
    ({ params }) => ({ id: params.id, kind: "document" as const }),
    { when: ({ params }) => params.kind === "document" }
  );
  // Opening a document the viewer has never read records the version they are looking at: the
  // page's own write of the mark above.
  serve(
    "patch",
    "/api/v2/me/marks/{kind}/{id}",
    ({ body, params }) => ({
      id: params.id,
      kind: "document" as const,
      read_at: "2026-09-09T00:00:00Z",
      // A document's mark is written with the version read (`documentReadRequest`); a mark with
      // no version read answers none.
      read_version: "read_version" in body ? (body.read_version ?? undefined) : undefined,
    }),
    { when: ({ params }) => params.kind === "document" }
  );
}

/**
 * `GET /api/v2/artifacts/{id}` answered from `recordOf`, with the API's own refusal of an id that
 * names no document where that finds none. A read that asks for the document's blocks
 * (`include=blocks`) is answered with none. Each file keeps its own lookup - this module's one
 * artifact, or the set a stubbed issue carries - and the not-found answer stays in one place.
 */
export function serveArtifactRecords(recordOf: (id: string) => ArtifactV2 | undefined): void {
  serveError(
    "get",
    "/api/v2/artifacts/{id}",
    404,
    { code: "ARTIFACT_NOT_FOUND", error: "no artifact holds that id" },
    { when: ({ params }) => recordOf(params.id) === undefined }
  );
  serve(
    "get",
    "/api/v2/artifacts/{id}",
    ({ params, query }) => {
      // `when` takes only an id `recordOf` holds.
      const record = recordOf(params.id) as ArtifactV2;
      const include = [query.include ?? []].flat().flatMap((value) => value.split(","));
      return include.includes("blocks") ? { ...record, blocks: [] } : record;
    },
    { when: ({ params }) => recordOf(params.id) !== undefined }
  );
}

/**
 * The reads the document surface makes of its own record, blocks, versions and read mark, and of
 * the issue's asks and decisions, answered by the fake server: the records and the read marks
 * and decisions above, with the versions and the asks beside them. An id this module's artifact
 * does not carry is answered as the API answers an artifact nobody has, and a document's
 * versions as a document that holds none.
 *
 * `asks` is read on each request, so a file that reassigns the rows it seeds between tests is
 * answered the rows it holds then. A caller that answers one of these routes itself serves its
 * own answer after this: the answer served last takes each request it fits (`fake-server.ts`).
 */
export function serveDocumentSurface({ asks = () => [] }: { asks?: () => AskV2[] } = {}): void {
  serveArtifactRecords((id) => (id === artifact.id ? artifact : undefined));
  serve("get", "/api/v2/artifacts/{id}/versions", emptyPage);
  serve("get", "/api/v2/issues/{key}/asks", () => {
    const rows = asks();
    return { ...emptyPage, items: rows, total: rows.length };
  });
  serveDecisionsAndReadMarks();
}

let defaultText: Pick<ArtifactText, "markdown" | "asks"> = { markdown: "" };

/** Each test of the calling file starts with the server's text read answering the text its render
 * seeded, its asks among it. A test's own `spyOn(api, "getArtifactText")` returns this same mock
 * and replaces what it answers. */
export function answerTextReadsWithTheSeededText(): void {
  let restore: (() => void) | undefined;
  beforeEach(() => {
    const getArtifactText = spyOn(api, "getArtifactText").mockImplementation(async () => ({
      ...artifact,
      ...defaultText,
      token: "sha256:spec-text",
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

export function renderProofDocument({
  document = artifact,
  fake = fakeDocumentRuntime({ text: "The live document" }),
  highlightTerm,
  isClosed = false,
  onAskAnswered,
  onUnavailable,
  owner = { key: "CORE-1", kind: "issue" },
  queryClient = createQueryClient(),
  showDiff = false,
  surface,
  version,
}: {
  document?: ArtifactV2;
  fake?: FakeDocumentRuntime;
  highlightTerm?: string;
  isClosed?: boolean;
  onAskAnswered?(askId: string): void;
  onUnavailable?(reason: string): void;
  /** The document's owner: the issue CORE-1 unless given, or a project for a project document. */
  owner?: MarginOwner;
  queryClient?: QueryClient;
  showDiff?: boolean;
  surface?: "page" | "pane";
  version?: number;
} = {}) {
  const margin = {
    current: undefined as
      | {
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
      | undefined,
  };
  const toolbar: { current: DocumentToolbar | undefined } = { current: undefined };
  /** Every value the document reported upward, so a suite can assert it reported none at all. */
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
  const renderDocument = (
    next: { highlightTerm?: string; isClosed?: boolean; showDiff?: boolean; version?: number } = {}
  ) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <DocumentRuntime.Provider value={fake.runtime}>
          <MarginProvider>
            <CurrentRoute />
            <MarginProbe />
            <ProofDocument
              artifact={document}
              highlight={undefined}
              highlightTerm={next.highlightTerm ?? highlightTerm}
              isClosed={next.isClosed ?? isClosed}
              onAskAnswered={onAskAnswered}
              onToolbarChange={onToolbarChange}
              onUnavailable={onUnavailable}
              owner={owner}
              onVersionChange={onVersionChange}
              showDiff={next.showDiff ?? showDiff}
              surface={surface}
              user={{ event_head: "0", kind: "user", login: "alice" }}
              version={next.version ?? version}
            />
            <RefPreviewHost />
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );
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
    rerender(next: {
      highlightTerm?: string;
      isClosed?: boolean;
      showDiff?: boolean;
      version?: number;
    }) {
      view.rerender(renderDocument(next));
    },
    // The server's sync can only follow the connection, which exists once the lazy transport
    // has resolved.
    async sync() {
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
