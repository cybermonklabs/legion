import { afterEach, beforeEach, expect, spyOn } from "bun:test";
import type {
  Artifact,
  ArtifactText,
  DocumentRead,
  IssueAskRow,
  IssueDecisions,
} from "@legion/contracts";
import type { PageOfDashboardBuildV2 } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor } from "@testing-library/react";
import { http, type RequestHandler } from "msw";
import type { ComponentProps, ReactNode } from "react";
import { BrowserRouter, useLocation } from "react-router-dom";
import { api } from "../api/client";
import type { ComposerAnchor } from "../features/conversation/composer-model";
import { type DocumentToolbar, ProofDocument } from "../features/doc/ProofDocument";
import { DocumentRuntime } from "../features/doc/runtime";
import {
  type DocumentCompose,
  MarginProvider,
  useMargin,
  useMarginHover,
} from "../features/margin/margin-context";
import type { MarginOwner, MarkPlacement } from "../features/margin/useMarginItems";
import { RefPreviewHost } from "../features/refs/RefPreview";
import { documentReadHandler } from "./document-rows";
import { type FakeDocumentRuntime, fakeDocumentRuntime } from "./document-runtime";
import { onRealTurns } from "./fake-clock";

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

export function documentSurfaceHandlers({
  asks = () => [],
}: {
  asks?: () => IssueAskRow[];
} = {}): RequestHandler[] {
  const recordOf = (id: string) => (id === artifact.id ? artifact : undefined);
  return [
    artifactRecordHandler(recordOf),
    documentReadHandler(recordOf),
    http.get("/api/v2/dashboard-builds", () =>
      Response.json({ items: [], limit: 50, offset: 0, total: 0 } satisfies PageOfDashboardBuildV2)
    ),
    http.get("/api/v1/issues/:key/asks", () => Response.json(asks())),
    ...decisionsAndReadMarkHandlers(),
  ];
}

let defaultText: Pick<ArtifactText, "markdown" | "asks"> = { markdown: "" };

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

interface ProbedMargin {
  blockFilterId: string | undefined;
  focusBlock(blockId: string): void;
  documentBridge:
    | {
        focusComment?(anchor: ComposerAnchor): void;
        focusMark(markId: string): void;
        setActiveMarks(markIds: string[]): void;
        whenSent(timeoutMs: number): Promise<void>;
      }
    | undefined;
  focusRequest: { markId: string; seq: number } | undefined;
  hoveredMarkId: string | undefined;
  markPlacements: ReadonlyMap<string, MarkPlacement>;
  placementsReported: boolean;
  composes: ReadonlyMap<
    string,
    {
      open: DocumentCompose["open"];
      seq: number;
    }
  >;
  cancelCompose(artifact: string, seq: number): void;
}

interface RenderedProofDocument extends FakeDocumentRuntime {
  margin: { current: ProbedMargin | undefined };
  placed(): Promise<void>;
  rerender(next: {
    document?: Artifact;
    highlightTerm?: string;
    isClosed?: boolean;
    showDiff?: boolean;
    version?: number;
  }): void;
  sync(): Promise<void>;
  toolbar: { current: DocumentToolbar | undefined };
  toolbarChanges: (DocumentToolbar | undefined)[];
  view: RenderResult;
}

export function renderProofDocument({
  anchoredThread,
  document = artifact,
  fake = fakeDocumentRuntime({ text: "The live document" }),
  hasConnectionDot,
  highlightTerm,
  isClosed = false,
  onAskAnswered,
  onBusy,
  onUnavailable,
  owner = { key: "CORE-1", kind: "issue" },
  queryClient = createQueryClient(),
  showDiff = false,
  surface,
  version,
  wrapPage = (page) => page,
}: {
  anchoredThread?: ComponentProps<typeof ProofDocument>["anchoredThread"];
  document?: Artifact;
  fake?: FakeDocumentRuntime;
  hasConnectionDot?: boolean;
  highlightTerm?: string;
  isClosed?: boolean;
  onAskAnswered?(askId: string): void;
  onBusy?(): void;
  onUnavailable?(reason: string): void;
  owner?: MarginOwner;
  queryClient?: QueryClient;
  showDiff?: boolean;
  surface?: "page" | "pane";
  version?: number;
  wrapPage?: (page: ReactNode) => ReactNode;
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
    margin.current = { ...useMargin(), ...useMarginHover() };
    return null;
  };
  const renderDocument = (
    next: {
      document?: Artifact;
      highlightTerm?: string;
      isClosed?: boolean;
      showDiff?: boolean;
      version?: number;
    } = {}
  ) => (
    <BrowserRouter>
      <QueryClientProvider client={queryClient}>
        <DocumentRuntime.Provider value={fake.runtime}>
          <MarginProvider>
            <CurrentRoute />
            <MarginProbe />
            {wrapPage(
              <ProofDocument
                anchoredThread={anchoredThread}
                artifact={next.document ?? document}
                hasConnectionDot={hasConnectionDot}
                highlight={undefined}
                highlightTerm={next.highlightTerm ?? highlightTerm}
                isClosed={next.isClosed ?? isClosed}
                onAskAnswered={onAskAnswered}
                onBusy={onBusy}
                onToolbarChange={onToolbarChange}
                onUnavailable={onUnavailable}
                owner={owner}
                onVersionChange={onVersionChange}
                showDiff={next.showDiff ?? showDiff}
                surface={surface}
                user={{ kind: "user", login: "alice" }}
                version={next.version ?? version}
              />
            )}
            <RefPreviewHost />
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </BrowserRouter>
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
    placed: () =>
      onRealTurns(
        () => margin.current?.placementsReported === true,
        "the margin's initial placement report"
      ),
    rerender(next: {
      document?: Artifact;
      highlightTerm?: string;
      isClosed?: boolean;
      showDiff?: boolean;
      version?: number;
    }) {
      view.rerender(renderDocument(next));
    },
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

export async function flushLoadFailure(rejection: Promise<unknown>): Promise<void> {
  await act(async () => {
    await rejection.then(() => undefined).catch(() => undefined);
  });
}
