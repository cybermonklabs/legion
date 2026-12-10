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
import { frameAt } from "../issue-page/frame-width-fixture";
import { MarginProvider } from "../margin/margin-context";
import { stubViewport } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { COMPACT_VIEWPORT_QUERY } from "../shell/useDialog";
import { ProofDocument } from "./ProofDocument";
import { DocumentRuntime } from "./runtime";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  answerRequests(...documentSurfaceHandlers());
});

// The presence rule is the device's (the comment over `awareness` in `ProofDocument.tsx`): it
// reads the window and never the frame the document stands in. Beside the issue page's property
// sidebar a 1280 px window leaves a 928 px body frame, narrower than 80rem, and that page still
// publishes its presence; a frame as wide as a desktop's inside a phone's window publishes none.
// Each row first holds the stub to the window it says it reads.
test.each([
  { compact: true, frame: undefined, windowWidth: 390 },
  { compact: true, frame: 1440, windowWidth: 390 },
  { compact: false, frame: 928, windowWidth: 1280 },
])(
  "ProofDocument chooses cursor decorations by the window's width, whatever its frame: %o",
  async (row) => {
    const { compact, frame, windowWidth } = row;
    const restore = stubReader(windowWidth, 16);
    const runtime = fakeDocumentRuntime();
    const queryClient = createQueryClient();
    const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "",
      token: "sha256:empty-spec",
      version: null,
      unsettled: true,
    });
    try {
      expect(window.matchMedia(COMPACT_VIEWPORT_QUERY).matches).toBe(compact);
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
        </MemoryRouter>,
        frame === undefined ? undefined : frameAt(frame)
      );
      try {
        await waitFor(() => expect(runtime.connections).toHaveLength(1));
        runtime.sync();
        await waitFor(() => expect(runtime.editors).toHaveLength(1));
        expect(runtime.editors[0]?.options.awareness).toBe(
          compact ? null : runtime.connections[0]?.awareness
        );
      } finally {
        view.unmount();
      }
    } finally {
      getArtifactText.mockRestore();
      restore();
    }
  }
);

/** A browser window `widthPx` wide whose reader set a default font of `fontPx`: every media
 *  query is answered as that window and that font answer it (`stubViewport`), and the page's
 *  `clientWidth` is the window's width. */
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

// The presence rule pairs with the compact layout (the comment over `awareness` in
// `ProofDocument.tsx`), and the compact layout is `COMPACT_VIEWPORT_QUERY`, which is in rem: a
// reader whose default font is not 16 px meets the compact layout at another window width than
// 1280 px. So the rule follows that query, not the window's pixels. A 20 px reader in a 1440 px
// window has the compact layout (80rem is 1600 px), and a 12 px reader in a 1100 px window the
// desktop one (80rem is 960 px); each row first holds the stub to the layout it says it reads.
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
