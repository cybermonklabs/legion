import { afterEach, expect, test } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { asksPage } from "../../__tests__/fake-answers/asks";
import { commentsPage, issueDecisions } from "../../__tests__/fake-answers/issues";
import { received, serve } from "../../__tests__/fake-server";
import { graphNode } from "../../__tests__/graph-fixture";
import { emptyPage } from "../../__tests__/network";
import type { ArtifactV2 } from "../../api/types";
import { decision } from "../decision-card/decision-fixture";
import { specArtifact } from "../margin/margin-fixture";
import { type MarginOwner, type MarkPlacement, useMarginItems } from "../margin/useMarginItems";
import { ReferencedBy } from "../refs/ReferencedBy";
import { askRow, referencesRead } from "../refs/reference-fixture";
import { buildDispatchReference } from "../refs/routes";
import { type MarginDrawer, MarginSlotProvider } from "./margin-slot";
import { appClient, focusPastStaleness, restoreWindowFocus } from "./window-focus-fixture";

const OWNER: MarginOwner = { key: "CORE-1", kind: "issue" };

/** No card of the margin is placed: what is asked here is which reads go out, not where a card
 *  stands. */
const NO_PLACEMENTS: ReadonlyMap<string, MarkPlacement> = new Map();

/** The Details drawer, which the new issue page's shell hands the margin and no other page does. */
const drawer: MarginDrawer = { open: true, setOpen: () => {}, setPage: () => {} };

afterEach(() => {
  restoreWindowFocus();
});

/** How many reads of `route` the fake server received. */
function readsOf(route: string): number {
  return received({ method: "get", route }).length;
}

function askQuestions(
  items: readonly { readonly ask?: { readonly question: string }; readonly kind: string }[]
): string[] {
  return items.flatMap((item) =>
    item.kind === "ask" && item.ask !== undefined ? [item.ask.question] : []
  );
}

/** Serves one comment, one answered ask and (when `spec` is shown) one decision beside it, whose
 *  text distinguishes `round` (`"first"` vs `"second"`), so the margin's items show whether a
 *  focus past 30 s kept the first read or fetched the second. */
function serveMarginReads(round: "first" | "second", spec?: ArtifactV2): void {
  const anchor =
    spec === undefined
      ? null
      : {
          artifact_id: spec.id,
          block_id: null,
          mark_id: "m-1",
          orphaned: false,
          quote: "spec text",
          version: 1,
        };
  serve("get", "/api/v2/asks", asksPage());
  serve("get", "/api/v2/me/marks", emptyPage);
  const [baseComment] = commentsPage().items ?? [];
  if (baseComment === undefined) throw new Error("commentsPage has no default comment");
  serve("get", "/api/v2/issues/{key}/comments", () =>
    commentsPage({
      items: [
        {
          ...baseComment,
          anchor,
          body: `Comment ${round}`,
          id: `comment-${round}`,
        },
      ],
      total: 1,
    })
  );
  serve("get", "/api/v2/issues/{key}/asks", () => ({
    ...emptyPage,
    items: [
      askRow({
        anchor,
        id: `ask-${round}`,
        issue_key: "CORE-1",
        question: `Question ${round}?`,
        state: "answered",
      }),
    ],
    total: 1,
  }));
  if (spec !== undefined) {
    serve("get", "/api/v2/issues/{key}/decisions", () =>
      issueDecisions({
        items: [
          decision(`d-${round}`, {
            heading: `Decision ${round}`,
            links: [
              {
                created_at: "2026-11-10T00:00:00Z",
                created_version: 1,
                from_block: `d-${round}`,
                stale: false,
                to: graphNode({
                  block_id: "b-1",
                  id: "dispatch://CORE-1/spec#b-1",
                  kind: "block",
                  ref: "dispatch://CORE-1/spec#b-1",
                }),
              },
            ],
          }),
        ],
        total: 1,
      })
    );
  }
}

/** The margin's reads of the issue (`useMarginItems`, which reads the asks through
 *  `useAnsweredAsks`): in the Details drawer where `inDrawer` is given, as the new page's shell
 *  draws the margin, and with no drawer otherwise, as every other page draws it. Where `spec` is
 *  given, the margin is beside that document, shown, and so reads its decisions too. */
function renderMargin(client: QueryClient, inDrawer: MarginDrawer | undefined, spec?: ArtifactV2) {
  return renderHook(
    () =>
      useMarginItems(OWNER, "comments", spec, NO_PLACEMENTS, NO_PLACEMENTS, undefined, {
        documentShown: spec !== undefined,
      }),
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>
          <MarginSlotProvider drawer={inDrawer}>{children}</MarginSlotProvider>
        </QueryClientProvider>
      ),
    }
  );
}

/** Waits until each read, and the decisions' read where `spec` is shown, has gone out once and
 *  every one has answered. */
async function firstAnswers(client: QueryClient, spec?: ArtifactV2): Promise<void> {
  await waitFor(() => {
    expect(readsOf("/api/v2/asks")).toBe(1);
    expect(readsOf("/api/v2/me/marks")).toBe(1);
    expect(readsOf("/api/v2/issues/{key}/comments")).toBe(1);
    expect(readsOf("/api/v2/issues/{key}/asks")).toBe(1);
    if (spec !== undefined) expect(readsOf("/api/v2/issues/{key}/decisions")).toBe(1);
    expect(client.isFetching()).toBe(0);
  });
}

/** What the margin is beside in the cases below: no document, and the issue's spec, shown, beside
 *  which it reads the spec's decisions too. */
const BESIDE = [
  ["no document", undefined],
  ["the shown spec", specArtifact],
] as const;

// On the new issue page the outline reads the issue's asks and comments under the margin's keys
// and keeps them fresh by events (`useIssueTree.ts`), so the margin in the Details drawer holds
// them the same way: a window focus past the app's 30 s staleness reads neither again. Beside the
// shown spec it reads the decisions too, which the outline also reads under this key and keeps
// fresh by events, and the same focus reads them again no more than it reads the asks and the
// comments. The inbox and the reader's state keep the app's defaults there too, so their second
// read shows the focus was handled.
test.each(BESIDE)(
  "in Details beside %s, a focus past 30 s sends no read of the margin's asks, comments or decisions",
  async (_beside, spec) => {
    serveMarginReads("first", spec);
    const client = appClient();
    const view = renderMargin(client, drawer, spec);
    try {
      await firstAnswers(client, spec);
      expect(view.result.current.commentRecords.map((c) => c.body)).toEqual(["Comment first"]);
      expect(askQuestions(view.result.current.items)).toEqual(["Question first?"]);
      if (spec !== undefined) {
        expect(view.result.current.decisions.map((d) => d.decision.heading)).toEqual([
          "Decision first",
        ]);
      }

      serveMarginReads("second", spec);
      await focusPastStaleness(client);
      await waitFor(() => {
        expect(readsOf("/api/v2/asks")).toBe(2);
        expect(readsOf("/api/v2/me/marks")).toBe(2);
      });
      expect(readsOf("/api/v2/issues/{key}/asks")).toBe(1);
      expect(readsOf("/api/v2/issues/{key}/comments")).toBe(1);
      if (spec !== undefined) expect(readsOf("/api/v2/issues/{key}/decisions")).toBe(1);
      expect(view.result.current.commentRecords.map((c) => c.body)).toEqual(["Comment first"]);
      expect(askQuestions(view.result.current.items)).toEqual(["Question first?"]);
      if (spec !== undefined) {
        expect(view.result.current.decisions.map((d) => d.decision.heading)).toEqual([
          "Decision first",
        ]);
      }
    } finally {
      view.unmount();
    }
  }
);

// Every other page has no drawer, and there the margin keeps the app's defaults: the same focus
// reads the asks and the comments again, and the decisions beside the shown spec too.
test.each(BESIDE)(
  "with no drawer beside %s, a focus past 30 s reads the margin's asks, comments and decisions again",
  async (_beside, spec) => {
    serveMarginReads("first", spec);
    const client = appClient();
    const view = renderMargin(client, undefined, spec);
    try {
      await firstAnswers(client, spec);
      expect(view.result.current.commentRecords.map((c) => c.body)).toEqual(["Comment first"]);
      expect(askQuestions(view.result.current.items)).toEqual(["Question first?"]);
      if (spec !== undefined) {
        expect(view.result.current.decisions.map((d) => d.decision.heading)).toEqual([
          "Decision first",
        ]);
      }

      serveMarginReads("second", spec);
      await focusPastStaleness(client);
      await waitFor(() => {
        expect(readsOf("/api/v2/asks")).toBe(2);
        expect(readsOf("/api/v2/me/marks")).toBe(2);
        expect(readsOf("/api/v2/issues/{key}/asks")).toBe(2);
        expect(readsOf("/api/v2/issues/{key}/comments")).toBe(2);
        if (spec !== undefined) expect(readsOf("/api/v2/issues/{key}/decisions")).toBe(2);
      });
      await waitFor(() => {
        expect(view.result.current.commentRecords.map((c) => c.body)).toEqual(["Comment second"]);
        expect(askQuestions(view.result.current.items)).toEqual(["Question second?"]);
        if (spec !== undefined) {
          expect(view.result.current.decisions.map((d) => d.decision.heading)).toEqual([
            "Decision second",
          ]);
        }
      });
    } finally {
      view.unmount();
    }
  }
);

// Referenced by takes the new page's freshness from the drawer as the margin does
// (`useNewIssuePageFreshness`), so a page with no drawer keeps the app's defaults for it too: the
// same focus reads what references the record again. In Details it reads it no second time
// (`IssueMargin.test.tsx`'s window-focus case).
test("with no drawer, a focus past 30 s reads Referenced by's list again", async () => {
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const target = graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference });
  const edgeFrom = (key: string) => ({
    created_at: "2026-10-01T00:00:00Z",
    direction: "in" as const,
    excerpt: { text: `Mentions ${reference}` },
    kind: "mentions" as const,
    node: graphNode({ id: key, issue_key: key, kind: "issue", ref: `dispatch://${key}` }),
    source_seq: 4,
  });
  serve("get", "/api/v2/references", referencesRead(target, [edgeFrom("CORE-2")]));
  const client = appClient();
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <MarginSlotProvider drawer={undefined}>
          <ReferencedBy reference={reference} />
        </MarginSlotProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    expect(await view.findByRole("link", { name: "Issue · CORE-2" })).toBeInTheDocument();
    await waitFor(() => {
      expect(readsOf("/api/v2/references")).toBe(1);
      expect(client.isFetching()).toBe(0);
    });
    serve(
      "get",
      "/api/v2/references",
      referencesRead(target, [edgeFrom("CORE-2"), edgeFrom("CORE-3")])
    );
    await focusPastStaleness(client);
    await waitFor(() => expect(readsOf("/api/v2/references")).toBe(2));
    expect(await view.findByRole("link", { name: "Issue · CORE-3" })).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});
