import { beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { answerRequests } from "../../__tests__/network";
import {
  artifact,
  createQueryClient,
  documentSurfaceHandlers,
} from "../../__tests__/proof-document";
import { api } from "../../api/client";
import { MarginProvider } from "../margin/margin-context";
import { stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { COMPACT_VIEWPORT_QUERY } from "../shell/useDialog";
import { ProofDocument } from "./ProofDocument";
import { DocumentRuntime } from "./runtime";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  answerRequests(...documentSurfaceHandlers());
});

test("ProofDocument keeps transport active without cursor decorations in the compact layout", async () => {
  const clientWidth = Object.getOwnPropertyDescriptor(document.documentElement, "clientWidth");
  Object.defineProperty(document.documentElement, "clientWidth", {
    configurable: true,
    value: 390,
  });
  const runtime = fakeDocumentRuntime();
  const queryClient = createQueryClient();
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "",
    token: "sha256:empty-spec",
    version: null,
    unsettled: true,
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <DocumentRuntime.Provider value={runtime.runtime}>
          <MarginProvider>
            <ProofDocument
              artifact={artifact}
              highlight={undefined}
              isClosed={false}
              owner={{ key: "CORE-1", kind: "issue" }}
              onVersionChange={() => {}}
              showDiff={false}
              user={{ event_head: "0", kind: "user", login: "alice" }}
            />
          </MarginProvider>
        </DocumentRuntime.Provider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await waitFor(() => expect(runtime.connections).toHaveLength(1));
    runtime.sync();
    await waitFor(() => expect(runtime.editors).toHaveLength(1));
    expect(runtime.editors[0]?.options.awareness).toBeNull();
  } finally {
    view.unmount();
    getArtifactText.mockRestore();
    if (clientWidth === undefined) {
      Reflect.deleteProperty(document.documentElement, "clientWidth");
    } else {
      Object.defineProperty(document.documentElement, "clientWidth", clientWidth);
    }
  }
});

function stubReader(widthPx: number, fontPx: number): () => void {
  const clientWidth = Object.getOwnPropertyDescriptor(document.documentElement, "clientWidth");
  Object.defineProperty(document.documentElement, "clientWidth", {
    configurable: true,
    value: widthPx,
  });
  const restoreViewport = stubViewport(widthPx, { remPx: fontPx });
  return () => {
    restoreViewport();
    if (clientWidth === undefined) {
      Reflect.deleteProperty(document.documentElement, "clientWidth");
    } else {
      Object.defineProperty(document.documentElement, "clientWidth", clientWidth);
    }
  };
}

for (const { awareness, fontPx, layout, widthPx } of [
  { awareness: "none", fontPx: 20, layout: "compact", widthPx: 1440 },
  { awareness: "the connection's", fontPx: 12, layout: "desktop", widthPx: 1100 },
] as const) {
  test(`ProofDocument publishes ${awareness} presence in the ${layout} layout of a ${widthPx} px window at a ${fontPx} px default font`, async () => {
    const restore = stubReader(widthPx, fontPx);
    const runtime = fakeDocumentRuntime();
    const queryClient = createQueryClient();
    const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "",
      token: "sha256:empty-spec",
      version: null,
      unsettled: true,
    });
    try {
      expect(window.matchMedia(COMPACT_VIEWPORT_QUERY).matches).toBe(layout === "compact");
      const view = render(
        <MemoryRouter>
          <QueryClientProvider client={queryClient}>
            <DocumentRuntime.Provider value={runtime.runtime}>
              <MarginProvider>
                <ProofDocument
                  artifact={artifact}
                  highlight={undefined}
                  isClosed={false}
                  owner={{ key: "CORE-1", kind: "issue" }}
                  onVersionChange={() => {}}
                  showDiff={false}
                  user={{ event_head: "0", kind: "user", login: "alice" }}
                />
              </MarginProvider>
            </DocumentRuntime.Provider>
          </QueryClientProvider>
        </MemoryRouter>
      );
      try {
        await waitFor(() => expect(runtime.connections).toHaveLength(1));
        runtime.sync();
        await waitFor(() => expect(runtime.editors).toHaveLength(1));
        const published = runtime.editors[0]?.options.awareness;
        if (layout === "compact") {
          expect(published).toBeNull();
        } else {
          expect(published).toBe(runtime.connections[0]?.awareness);
        }
      } finally {
        view.unmount();
      }
    } finally {
      getArtifactText.mockRestore();
      restore();
    }
  });
}
