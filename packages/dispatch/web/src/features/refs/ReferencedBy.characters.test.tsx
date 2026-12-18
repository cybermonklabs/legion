import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { graphNode } from "../../__tests__/graph-fixture";
import { READING_MATH_LINE } from "../../__tests__/reading-math";
import { api } from "../../api/client";
import { ReferencedBy } from "./ReferencedBy";

test("referenced-by-title: citing titles keep their math as characters in both panel layouts", async () => {
  for (const page of [false, true]) {
    const getReferences = spyOn(api, "getReferences").mockResolvedValue({
      edges: (
        [
          ["issue", "CORE-2", "dispatch://CORE-2"],
          ["artifact", "artifact-1", "dispatch://CORE/artifact/notes"],
          ["component", "component-1", "dispatch://CORE/component/editor"],
          ["session", "session-1", "dispatch://agent/session-1"],
        ] as const
      ).map(([kind, id, ref]) => ({
        created_at: "2026-10-20T10:00:00Z",
        direction: "in" as const,
        excerpt: { text: READING_MATH_LINE },
        kind: "mentions" as const,
        node: graphNode({
          id,
          issue_key: kind === "issue" ? "CORE-2" : undefined,
          kind,
          project: "CORE",
          ref,
        }),
        source_seq: 1,
      })),
      node: graphNode({
        id: "CORE-1",
        issue_key: "CORE-1",
        kind: "issue",
        ref: "dispatch://CORE-1",
      }),
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <ReferencedBy page={page} reference="dispatch://CORE-1" />
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      const titles = await screen.findAllByText(READING_MATH_LINE);
      expect(titles.map((title) => title.textContent)).toEqual([
        READING_MATH_LINE,
        READING_MATH_LINE,
        READING_MATH_LINE,
        READING_MATH_LINE,
      ]);
      expect(view.container.querySelector("[data-math]")).toBeNull();
    } finally {
      view.unmount();
      getReferences.mockRestore();
    }
  }
});
