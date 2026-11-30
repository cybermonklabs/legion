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

/** A browser window `widthPx` wide whose reader set a default font of `fontPx`: every `rem` of a
 *  media query is that many pixels, as it is in a real browser, and a `px` bound is a pixel. It
 *  answers the bounds and the range form the app writes its queries in, and throws on any other,
 *  so a row cannot pass on a query it misread. */
function stubReader(widthPx: number, fontPx: number): () => void {
  const original = window.matchMedia;
  const clientWidth = Object.getOwnPropertyDescriptor(document.documentElement, "clientWidth");
  Object.defineProperty(document.documentElement, "clientWidth", {
    configurable: true,
    value: widthPx,
  });
  const clause = /^\(\s*(?:(min|max)-width\s*:|width\s*(<=?|>=?))\s*(\d*\.?\d+)(px|rem)\s*\)$/;
  window.matchMedia = ((query: string) => {
    const matches = query.split(/\s+and\s+/i).every((part) => {
      const read = clause.exec(part.trim());
      if (read === null) throw new Error(`stubReader cannot read the media query "${query}"`);
      const [, bound, range, value, unit] = read;
      const px = Number(value) * (unit === "rem" ? fontPx : 1);
      const operator = range ?? (bound === "min" ? ">=" : "<=");
      if (operator === "<") return widthPx < px;
      if (operator === "<=") return widthPx <= px;
      if (operator === ">") return widthPx > px;
      return widthPx >= px;
    });
    return {
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    } as MediaQueryList;
  }) as typeof window.matchMedia;
  return () => {
    window.matchMedia = original;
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
