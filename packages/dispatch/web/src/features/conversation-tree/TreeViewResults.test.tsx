import { beforeAll, expect, spyOn, test } from "bun:test";
import type { CheckBlock, CheckResult, DispatchEvent, IssueCheckResults } from "@legion/contracts";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { issueSummary, pictureDocument } from "../../__tests__/document-rows";
import { ApiError, api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { conversationTreeKey } from "./conversation-tree-key";
import TreeViewTab from "./TreeViewTab";
import { conversationPage, KEY } from "./tree-fixtures";
import { TREE_WORDS } from "./tree-words";
import type { TreeViewName } from "./views/TreeView";
import { VIEW_IDS, VIEW_ROWS, viewNodes } from "./views/view-fixtures";
import { VIEW_WORDS } from "./views/view-words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function drawTab(
  results: () => Promise<IssueCheckResults>,
  queries: object = { retry: false, staleTime: Number.POSITIVE_INFINITY },
  view: TreeViewName = "verification"
) {
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const read = spyOn(api, "getIssueResults").mockImplementation(results as never);
  const client = new DispatchQueryClient({ defaultOptions: { queries } });
  client.setQueryData(conversationTreeKey(KEY), {
    pageParams: [null],
    pages: [conversationPage(viewNodes())],
  });
  const page = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <TreeViewTab
          hrefOf={(id) => `#${id}`}
          isClosed={false}
          issueKey={KEY}
          onOpen={() => {}}
          view={view}
          visible
        />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    client,
    page,
    read,
    restore: () => {
      page.unmount();
      read.mockRestore();
      asks.mockRestore();
    },
    view: () => page.container.querySelector<HTMLElement>(`[data-tree-view="${view}"]`),
  };
}

test("Verification draws nothing until the results read answers, and then draws with each statement's state", async () => {
  const { promise, resolve: answer } = Promise.withResolvers<IssueCheckResults>();
  const drawn = drawTab(() => promise);
  try {
    expect(drawn.view(), "the view was drawn before its results were read").toBeNull();
    await act(async () => {
      answer({ checks: [], issue: KEY, verification_artifact_id: "" });
    });
    await waitFor(() => expect(drawn.view()).not.toBeNull());
    expect(drawn.view()?.querySelector("[data-view-state]")).not.toBeNull();
    expect(drawn.view()?.querySelector("[data-view-results-failed]")).toBeNull();
  } finally {
    drawn.restore();
  }
});

test("a results read that fails draws the view with one line and Retry, and no state words", async () => {
  const drawn = drawTab(() => Promise.reject(new Error("the results read failed")));
  try {
    await waitFor(() => expect(drawn.view()).not.toBeNull());
    const line = drawn.view()?.querySelector<HTMLElement>("[data-view-results-failed]");
    expect(line?.textContent).toContain(VIEW_WORDS.resultsFailed);
    expect(screen.getByRole("button", { name: "Retry" })).not.toBeNull();
    expect(drawn.view()?.querySelector("[data-view-requirement]")).not.toBeNull();
    expect(drawn.view()?.querySelector("[data-view-state]")).toBeNull();
    expect(drawn.view()?.querySelector("[data-view-filter]")).toBeNull();
  } finally {
    drawn.restore();
  }
});

test("a results read the server refuses draws the same line with no Retry, since a second try cannot help", async () => {
  const drawn = drawTab(() =>
    Promise.reject(new ApiError(403, { code: "FORBIDDEN", error: "no reads of this issue" }))
  );
  try {
    await waitFor(() => expect(drawn.view()).not.toBeNull());
    const line = drawn.view()?.querySelector<HTMLElement>("[data-view-results-failed]");
    expect(line?.textContent).toContain(VIEW_WORDS.resultsFailed);
    expect(screen.queryByRole("button", { name: "Retry" }), "Retry for a refusal").toBeNull();
  } finally {
    drawn.restore();
  }
});

const COMMIT = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678";

function checkBlock(results: readonly CheckResult[]): CheckBlock {
  const ref = `dispatch://check/${VIEW_IDS.c1}`;
  return {
    artifact_id: "",
    block_id: ref,
    pass_stands: { answer: results.length === 0 ? "no" : "yes" },
    ref,
    result_count: results.length,
    results: [...results],
    when: "before_merge",
  } as CheckBlock;
}

const PASSED = {
  actor: { id: "tester-1", kind: "agent" },
  commit_sha: COMMIT,
  commit_stands: { answer: "at_basis" },
  created_at: "2026-12-22T10:00:00Z",
  id: "r1",
  observed: "The rows stand in order.",
  verdict: "pass",
} as CheckResult;

const RECORDED_ELSEWHERE = {
  actor: { id: "tester-1", kind: "session" },
  created_at: "2026-12-22T10:00:00Z",
  id: 12,
  issue_key: KEY,
  notify: true,
  payload: {
    check_block_id: `dispatch://check/${VIEW_IDS.c1}`,
    check_issue: KEY,
    commit_sha: COMMIT,
    issue: KEY,
    role: "tester",
    verdict: "pass",
  },
  project: KEY.split("-")[0],
  seq: 4,
  type: "result.recorded",
} as DispatchEvent;

test("an open Verification takes a result recorded elsewhere from the live feed, with no press, no focus change and no polling", async () => {
  let answer: IssueCheckResults = {
    checks: [checkBlock([])],
    issue: KEY,
    verification_artifact_id: "",
  };
  const drawn = drawTab(async () => answer, { ...APP_QUERY_DEFAULTS, retry: false });
  const word = () =>
    drawn.view()?.querySelector(`[data-view-check="${VIEW_ROWS.c1}"] [data-view-check-state]`)
      ?.textContent;
  try {
    await waitFor(() => expect(word()).toBe("No result"));
    answer = { checks: [checkBlock([PASSED])], issue: KEY, verification_artifact_id: "" };
    await act(async () => {
      await new Promise((settle) => setTimeout(settle, 300));
    });
    expect(word(), "the view read the results again with no event").toBe("No result");
    await act(async () => {
      refreshQueries(drawn.client, eventRefreshTargets(RECORDED_ELSEWHERE, "alice"));
    });
    await waitFor(() => expect(word()).toBe("Passed"));
    expect(drawn.read).toHaveBeenCalledTimes(2);
  } finally {
    drawn.restore();
  }
});

test("a check's newest result draws its screenshot as its picture, in a frame whose height does not wait for the picture", async () => {
  const summary = spyOn(api, "getIssueSummary").mockResolvedValue(
    issueSummary([pictureDocument("shot-png")])
  );
  const shot = `dispatch://${KEY}/artifact/shot-png`;
  const drawn = drawTab(async () => ({
    checks: [checkBlock([{ ...PASSED, screenshots: [shot] }])],
    issue: KEY,
    verification_artifact_id: "",
  }));
  const frame = () =>
    drawn.view()?.querySelector(`[data-view-check="${VIEW_ROWS.c1}"] [data-view-screenshot]`);
  try {
    await waitFor(() => {
      expect(
        frame()?.querySelector("img") ?? null,
        "the result draws no picture of its screenshot"
      ).not.toBeNull();
      expect(
        frame()?.querySelector(".h-48 img") ?? null,
        "the picture's frame has no height of its own, so the view moves when the picture loads"
      ).not.toBeNull();
    });
  } finally {
    drawn.restore();
    summary.mockRestore();
  }
});

test("Spec draws its statements while the results read is out; each count line takes its state and wait words at the end when the read answers", async () => {
  const { promise, resolve: answer } = Promise.withResolvers<IssueCheckResults>();
  const drawn = drawTab(() => promise, undefined, "spec");
  const line = (row: string) =>
    drawn.view()?.querySelector(`[data-view-requirement="${row}"] [data-view-check-count]`)
      ?.textContent;
  try {
    await waitFor(() => expect(drawn.read).toHaveBeenCalledTimes(1));
    expect(drawn.view(), "Spec waited for the results to draw its statements").not.toBeNull();
    expect(line(VIEW_ROWS.r1)).toBe(VIEW_WORDS.checkCount(1));
    expect(line(VIEW_ROWS.r3)).toBe(VIEW_WORDS.checkCount(0));
    expect(drawn.view()?.querySelector("[data-view-state], [data-view-waits]")).toBeNull();
    await act(async () => {
      answer({ checks: [checkBlock([PASSED])], issue: KEY, verification_artifact_id: "" });
    });
    await waitFor(() =>
      expect(line(VIEW_ROWS.r1)).toBe(
        `${VIEW_WORDS.checkCount(1)} · ${VIEW_WORDS.statementStates.met} · ${TREE_WORDS.waits}`
      )
    );
    expect(line(VIEW_ROWS.r2)).toBe(
      `${VIEW_WORDS.checkCount(1)} · ${VIEW_WORDS.statementStates.met}`
    );
  } finally {
    drawn.restore();
  }
});

test("a results read that fails again after a retraction says so over the cached answer, and no state from that answer stands, in Verification and in Spec", async () => {
  for (const view of ["verification", "spec"] as const) {
    let fail = false;
    const drawn = drawTab(
      async () => {
        if (fail) throw new Error("the results read failed after a retraction");
        return { checks: [checkBlock([PASSED])], issue: KEY, verification_artifact_id: "" };
      },
      { ...APP_QUERY_DEFAULTS, retry: false },
      view
    );
    const passed = () =>
      drawn.view()?.querySelector('[data-view-check-state="passed"], [data-view-state="met"]') ??
      null;
    try {
      await waitFor(() => expect(passed(), view).not.toBeNull());
      fail = true;
      await act(async () => {
        refreshQueries(
          drawn.client,
          eventRefreshTargets(
            { ...RECORDED_ELSEWHERE, type: "result.retracted" } as DispatchEvent,
            "alice"
          )
        );
      });
      await waitFor(() => expect(drawn.read, view).toHaveBeenCalledTimes(2));
      await waitFor(() =>
        expect(
          drawn.view()?.querySelector("[data-view-results-failed]")?.textContent,
          `${view}: the failed read is not said`
        ).toContain(VIEW_WORDS.resultsFailed)
      );
      expect(passed(), `${view}: the cached state stands over a failed read`).toBeNull();
    } finally {
      drawn.restore();
    }
  }
});
