import { afterEach, expect, type Mock, spyOn, test } from "bun:test";
import type { Artifact } from "@legion/contracts";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { graphNode, referencedByPageAt } from "../../__tests__/graph-fixture";
import { api } from "../../api/client";
import { specArtifact } from "../margin/margin-fixture";
import { type MarginOwner, type MarkPlacement, useMarginItems } from "../margin/useMarginItems";
import { IssueReferencedBy } from "../refs/IssueReferencedBy";
import { referencedByWindow } from "../refs/referenced-by-pages";
import { buildDispatchReference } from "../refs/routes";
import { LIST_MORE_WORDS } from "./details-leaves";
import { type MarginDrawer, MarginSlotProvider } from "./margin-slot";
import { appClient, focusPastStaleness, restoreWindowFocus } from "./window-focus-fixture";

const OWNER: MarginOwner = { key: "CORE-1", kind: "issue" };

const NO_PLACEMENTS: ReadonlyMap<string, MarkPlacement> = new Map();

let restore = () => {};

afterEach(() => {
  restore();
  restore = () => {};
  restoreWindowFocus();
});

interface MarginReads {
  readonly getMyState: Mock<typeof api.getMyState>;
  readonly listComments: Mock<typeof api.listComments>;
  readonly listIssueAsks: Mock<typeof api.listIssueAsks>;
}

function stubMarginReads(): MarginReads {
  const reads: MarginReads = {
    getMyState: spyOn(api, "getMyState").mockResolvedValue({}),
    listComments: spyOn(api, "listComments").mockResolvedValue([]),
    listIssueAsks: spyOn(api, "listIssueAsks").mockResolvedValue([]),
  };
  restore = () => {
    for (const read of Object.values(reads)) read.mockRestore();
  };
  return reads;
}

function stubDecisionsRead(): Mock<typeof api.getIssueDecisions> {
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue({
    decisions: [],
    document: null,
    entries: [],
    open_questions: [],
  });
  const before = restore;
  restore = () => {
    before();
    read.mockRestore();
  };
  return read;
}

function renderMargin(client: QueryClient, inDrawer: MarginDrawer | undefined, spec?: Artifact) {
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

async function firstAnswers(
  client: QueryClient,
  reads: MarginReads,
  decisions?: Mock<typeof api.getIssueDecisions>
): Promise<void> {
  await waitFor(() => {
    expect(reads.getMyState).toHaveBeenCalledTimes(1);
    expect(reads.listIssueAsks).toHaveBeenCalledTimes(1);
    expect(reads.listComments).toHaveBeenCalledTimes(1);
    if (decisions !== undefined) expect(decisions).toHaveBeenCalledTimes(1);
    expect(client.isFetching()).toBe(0);
  });
}

const BESIDE = [
  ["no document", undefined],
  ["the shown spec", specArtifact],
] as const;

test.each(BESIDE)(
  "with no drawer beside %s, focus reads only the margin's shown data again",
  async (_beside, spec) => {
    const reads = stubMarginReads();
    const decisions = spec === undefined ? undefined : stubDecisionsRead();
    const client = appClient();
    const view = renderMargin(client, undefined, spec);
    try {
      await firstAnswers(client, reads, decisions);
      await focusPastStaleness(client);
      await waitFor(() => {
        expect(reads.getMyState).toHaveBeenCalledTimes(2);
        expect(reads.listIssueAsks).toHaveBeenCalledTimes(2);
        expect(reads.listComments).toHaveBeenCalledTimes(2);
        if (decisions !== undefined) expect(decisions).toHaveBeenCalledTimes(2);
      });
    } finally {
      view.unmount();
    }
  }
);

test("with no drawer, a focus past 30 s reads Referenced by's list again, and its count after it", async () => {
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const sent: ("page" | "count")[] = [];
  const page = referencedByPageAt(
    graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
    []
  );
  const getReferencedByPage = spyOn(api, "getReferencedByPage").mockImplementation(async () => {
    sent.push("page");
    return page;
  });
  const getReferencedByCount = spyOn(api, "getReferencedByCount").mockImplementation(async () => {
    sent.push("count");
    return { count: 0 };
  });
  restore = () => {
    getReferencedByPage.mockRestore();
    getReferencedByCount.mockRestore();
  };
  const client = appClient();
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <MarginSlotProvider drawer={undefined}>
          <IssueReferencedBy
            pages={{ window: referencedByWindow(), words: LIST_MORE_WORDS }}
            reference={reference}
          />
        </MarginSlotProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await waitFor(() => {
      expect(getReferencedByPage).toHaveBeenCalledTimes(1);
      expect(client.isFetching()).toBe(0);
    });
    await focusPastStaleness(client);
    await waitFor(() => expect(getReferencedByPage).toHaveBeenCalledTimes(2));
    const refreshed = sent.lastIndexOf("page");
    await waitFor(() => expect(sent.slice(refreshed + 1)).toContain("count"));
  } finally {
    view.unmount();
  }
});
