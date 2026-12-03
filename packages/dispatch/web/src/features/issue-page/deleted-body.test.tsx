import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { graphNodeFields } from "../../__tests__/graph-fixture";
import { api } from "../../api/client";
import { textMutedOnSurface } from "../../theme/shell-classes";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { PostPreview } from "../refs/PostBody";
import { ReferencedBy } from "../refs/ReferencedBy";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(cleanup);

const DELETED = { at: "2026-10-20T11:00:00Z", by: { id: "alice", kind: "user" as const } };

// `DeletedBody`'s colour (`tone`, part N's R13): the new issue page's ask thread hands its own,
// and every host that hands none keeps today's muted grey, the class `main`'s line set, beside the
// layout class that host hands. Referenced by's deleted excerpt and a deleted post's preview are
// two such hosts.
test("a deleted line keeps today's colour where no colour is given", async () => {
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [
      {
        created_at: "2026-10-20T10:00:00Z",
        direction: "in",
        kind: "mentions",
        node: {
          ...graphNodeFields(),
          deleted_at: DELETED.at,
          deleted_by: DELETED.by,
          id: "11111111-1111-4111-8111-111111111111",
          issue_key: "OPS-1",
          kind: "comment",
          project: "OPS",
          ref: "dispatch://OPS-1/comment/11111111-1111-4111-8111-111111111111",
        },
        source_seq: 11,
      },
    ],
    node: {
      ...graphNodeFields(),
      id: "CORE-1",
      issue_key: "CORE-1",
      kind: "issue",
      ref: "dispatch://CORE-1",
    },
  });
  try {
    render(
      <MemoryRouter>
        <QueryClientProvider client={new QueryClient()}>
          <ReferencedBy reference="dispatch://CORE-1" />
          <PostPreview
            className="min-w-0 flex-1"
            deleted={DELETED}
            lines={1}
            markdown=""
            surface="margin-thread-preview"
          />
        </QueryClientProvider>
      </MemoryRouter>
    );
    const panel = await screen.findByRole("region", { name: "Referenced by" });
    const excerpt = await within(panel).findByText(/^Deleted by/u);
    expect(excerpt.closest("[data-post-deleted]")?.className).toBe(
      `italic ${textMutedOnSurface} mt-1 block text-sm`
    );
    const preview = [...document.querySelectorAll("[data-post-deleted]")].find(
      (line) => !panel.contains(line)
    );
    expect(preview?.className).toBe(`italic ${textMutedOnSurface} min-w-0 flex-1`);
  } finally {
    getReferences.mockRestore();
  }
});
