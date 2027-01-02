import { beforeAll, expect, spyOn, test } from "bun:test";
import type { CheckBlock, CheckResult, DispatchEvent, IssueCheckResults } from "@legion/contracts";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ApiError, api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { conversationTreeKey } from "./conversation-tree-key";
import type { ConversationNode } from "./conversation-wire";
import { rowIdOf } from "./row-id";
import TreeViewTab from "./TreeViewTab";
import { conversationPage, KEY, treeNode } from "./tree-fixtures";
import { TREE_WORDS } from "./tree-words";
import type { TreeViewName } from "./views/TreeView";
import { stepHref, VIEW_IDS, VIEW_ROWS, viewNodes, viewStep } from "./views/view-fixtures";
import { VIEW_WORDS } from "./views/view-words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function drawTab(
  results: (key: string) => Promise<IssueCheckResults>,
  queries: object = { retry: false, staleTime: Number.POSITIVE_INFINITY },
  view: TreeViewName = "verification",
  nodes: readonly ConversationNode[] = viewNodes()
) {
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const read = spyOn(api, "getIssueResults").mockImplementation(results as never);
  const client = new DispatchQueryClient({ defaultOptions: { queries } });
  client.setQueryData(conversationTreeKey(KEY), {
    pageParams: [null],
    pages: [conversationPage(nodes)],
  });
  const page = render(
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

const CHILD = "CORE-2";

const CHILD_CHECK = "6b1e4d27-9c35-4a80-b2f6-3d8e1c5a7f94";

const CHILD_ROW = rowIdOf("check", CHILD_CHECK);

function childCheckNode(issue: string, id: string): ConversationNode {
  const served = viewNodes().find((node) => node.id === VIEW_IDS.r3) ?? null;
  return treeNode(
    {
      attributes: { negative_control: "the rows stand at the root.", when: "before_merge" },
      id,
      issue,
      kind: "check",
      made_at: "2026-12-22T11:00:00Z",
      serves: [`dispatch://requirement/${VIEW_IDS.r3}`],
      state: "settled",
      text: "The child issue's row test reads the outline at 800 px.",
    },
    served
  );
}

function withChildCheck(): ConversationNode[] {
  return [...viewNodes(), childCheckNode(CHILD, CHILD_CHECK)];
}

function childAnswer(
  results: readonly CheckResult[],
  issue = CHILD,
  id = CHILD_CHECK
): IssueCheckResults {
  const ref = `dispatch://check/${id}`;
  return {
    checks: [{ ...checkBlock(results), artifact_id: "", block_id: ref, issue_key: issue, ref }],
    issue,
    verification_artifact_id: "",
  };
}

function answers(child: () => Promise<IssueCheckResults>) {
  return async (key: string): Promise<IssueCheckResults> =>
    key === CHILD
      ? child()
      : { checks: [checkBlock([PASSED])], issue: KEY, verification_artifact_id: "" };
}

function keysRead(read: { readonly mock: { readonly calls: readonly unknown[][] } }): unknown[] {
  return read.mock.calls.map((call) => call[0]).sort();
}

function checkStateIn(view: HTMLElement | null, row: string): string | null | undefined {
  return view
    ?.querySelector(`[data-view-check="${row}"] [data-view-check-state]`)
    ?.getAttribute("data-view-check-state");
}

test("Verification draws nothing until the standing of a child issue's check is read from that issue, once, and then draws the check's state and result from it", async () => {
  const { promise, resolve: answer } = Promise.withResolvers<IssueCheckResults>();
  const drawn = drawTab(
    answers(() => promise),
    undefined,
    "verification",
    withChildCheck()
  );
  try {
    await waitFor(() => expect(keysRead(drawn.read)).toEqual([KEY, CHILD].sort()));
    expect(
      drawn.view(),
      "the view was drawn before the child issue's results were read"
    ).toBeNull();
    await act(async () => {
      answer(childAnswer([PASSED]));
    });
    await waitFor(() => expect(checkStateIn(drawn.view(), CHILD_ROW)).toBe("passed"));
    expect(
      drawn.view()?.querySelector(`[data-view-check="${CHILD_ROW}"] [data-view-result="r1"]`)
    ).not.toBeNull();
    expect(
      drawn
        .view()
        ?.querySelector(`[data-view-requirement="${VIEW_ROWS.r3}"]`)
        ?.getAttribute("data-view-statement-state")
    ).toBe("met");
    expect(keysRead(drawn.read)).toEqual([KEY, CHILD].sort());
  } finally {
    drawn.restore();
  }
});

test("Spec reads the standing of a child issue's check too, and the statement it serves counts it", async () => {
  const drawn = drawTab(
    answers(async () => childAnswer([PASSED])),
    undefined,
    "spec",
    withChildCheck()
  );
  try {
    await waitFor(() =>
      expect(
        drawn
          .view()
          ?.querySelector(`[data-view-requirement="${VIEW_ROWS.r3}"] [data-view-state]`)
          ?.getAttribute("data-view-state")
      ).toBe("met")
    );
    expect(keysRead(drawn.read)).toEqual([KEY, CHILD].sort());
  } finally {
    drawn.restore();
  }
});

const LATER = "CORE-3";

const LATER_CHECK = "0d7c2f9a-41e8-4b6d-9a35-c8e27f1b4d60";

test("once Verification is drawn, a new read of a child issue's standing keeps the view and the check's state while it is out, and a check of another child issue takes its state when that issue answers", async () => {
  let child = Promise.resolve(childAnswer([PASSED]));
  const later = Promise.withResolvers<IssueCheckResults>();
  const drawn = drawTab(
    (key) => (key === LATER ? later.promise : answers(() => child)(key)),
    undefined,
    "verification",
    withChildCheck()
  );
  const statementState = () =>
    drawn
      .view()
      ?.querySelector(`[data-view-requirement="${VIEW_ROWS.r3}"]`)
      ?.getAttribute("data-view-statement-state");
  try {
    await waitFor(() => expect(checkStateIn(drawn.view(), CHILD_ROW)).toBe("passed"));
    const view = drawn.view();
    const again = Promise.withResolvers<IssueCheckResults>();
    child = again.promise;
    await act(async () => {
      void drawn.client.refetchQueries({ queryKey: ["issue", CHILD] });
    });
    await waitFor(() =>
      expect(keysRead(drawn.read).filter((key) => key === CHILD)).toHaveLength(2)
    );
    expect(drawn.view(), "the view was drawn again for a read of what it shows").toBe(view);
    expect(checkStateIn(view, CHILD_ROW)).toBe("passed");
    await act(async () => {
      again.resolve(childAnswer([PASSED]));
    });
    await act(async () => {
      drawn.client.setQueryData(conversationTreeKey(KEY), {
        pageParams: [null],
        pages: [conversationPage([...withChildCheck(), childCheckNode(LATER, LATER_CHECK)])],
      });
    });
    const laterRow = rowIdOf("check", LATER_CHECK);
    await waitFor(() => expect(keysRead(drawn.read)).toContain(LATER));
    expect(drawn.view(), "a check of another child issue blanked the view").toBe(view);
    expect(view?.querySelector(`[data-view-check="${laterRow}"]`)).not.toBeNull();
    expect(checkStateIn(view, laterRow), "a state before its issue answered").toBeUndefined();
    expect(checkStateIn(view, CHILD_ROW)).toBe("passed");
    expect(statementState(), "the statement took a state before every check was read").toBe("");
    await act(async () => {
      later.resolve(childAnswer([PASSED], LATER, LATER_CHECK));
    });
    await waitFor(() => expect(checkStateIn(view, laterRow)).toBe("passed"));
    expect(statementState()).toBe("met");
    expect(drawn.view()).toBe(view);
  } finally {
    drawn.restore();
  }
});

test("Spec draws every statement and its state while a child issue's standing is out; only the statement the child's check serves holds back its state, in the same line, until that read answers", async () => {
  const { promise, resolve: answer } = Promise.withResolvers<IssueCheckResults>();
  const drawn = drawTab(
    answers(() => promise),
    undefined,
    "spec",
    withChildCheck()
  );
  const count = (row: string) =>
    drawn.view()?.querySelector(`[data-view-requirement="${row}"] [data-view-check-count]`);
  try {
    await waitFor(() =>
      expect(count(VIEW_ROWS.r1)?.textContent).toBe(
        `${VIEW_WORDS.checkCount(1)} · ${VIEW_WORDS.statementStates.met} · ${TREE_WORDS.waits}`
      )
    );
    expect(keysRead(drawn.read)).toEqual([KEY, CHILD].sort());
    expect(count(VIEW_ROWS.r2)?.textContent).toBe(
      `${VIEW_WORDS.checkCount(1)} · ${VIEW_WORDS.statementStates.met}`
    );
    const held = count(VIEW_ROWS.r3);
    expect(held?.textContent, "the statement the child's check serves told a state").toBe(
      VIEW_WORDS.checkCount(1)
    );
    await act(async () => {
      answer(childAnswer([PASSED]));
    });
    await waitFor(() =>
      expect(count(VIEW_ROWS.r3)?.textContent).toStartWith(
        `${VIEW_WORDS.checkCount(1)} · ${VIEW_WORDS.statementStates.met}`
      )
    );
    expect(count(VIEW_ROWS.r3), "the count line moved").toBe(held);
  } finally {
    drawn.restore();
  }
});

test("when one results read is refused and another fails, the line offers Retry, and Retry reads again only the read a second try can help", async () => {
  const refused = new ApiError(403, { code: "FORBIDDEN", error: "no reads of this issue" });
  let fail = true;
  const drawn = drawTab(
    async (key) => {
      if (key === KEY) throw refused;
      if (fail) throw new Error("the child issue's results read failed");
      return childAnswer([PASSED]);
    },
    { ...APP_QUERY_DEFAULTS, retry: false },
    "verification",
    withChildCheck()
  );
  try {
    await waitFor(() =>
      expect(drawn.view()?.querySelector("[data-view-results-failed]")?.textContent).toContain(
        VIEW_WORDS.resultsFailed
      )
    );
    const retry = await screen.findByRole("button", { name: "Retry" });
    fail = false;
    await userEvent.setup().click(retry);
    await waitFor(() =>
      expect(keysRead(drawn.read).filter((key) => key === CHILD)).toHaveLength(2)
    );
    expect(
      keysRead(drawn.read).filter((key) => key === KEY),
      "Retry read the refused issue again"
    ).toHaveLength(1);
  } finally {
    drawn.restore();
  }
});

test("a tree whose checks are all this issue's own reads no other issue's standing", async () => {
  const nodes = viewNodes().map((node) =>
    node.id === VIEW_IDS.c1 ? { ...node, issue: KEY } : node
  );
  for (const view of ["verification", "spec"] as const) {
    const drawn = drawTab(
      answers(async () => childAnswer([PASSED])),
      undefined,
      view,
      nodes
    );
    try {
      await waitFor(() => expect(drawn.view()?.querySelector("[data-view-state]")).not.toBeNull());
      expect(keysRead(drawn.read), view).toEqual([KEY]);
    } finally {
      drawn.restore();
    }
  }
});

test("while another view is open no child issue's standing is read, and opening Verification reads it once", async () => {
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const read = spyOn(api, "getIssueResults").mockImplementation(
    answers(async () => childAnswer([PASSED])) as never
  );
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(conversationTreeKey(KEY), {
    pageParams: [null],
    pages: [conversationPage(withChildCheck())],
  });
  const plan = {
    hrefOf: stepHref,
    onOpen: () => {},
    steps: [viewStep("t1", "Draw.", [VIEW_IDS.r3])],
  };
  const draw = (shown: TreeViewName) => (
    <QueryClientProvider client={client}>
      {(["decisions", "plan", "verification"] as const).map((view) => (
        <TreeViewTab
          hrefOf={(id) => `#${id}`}
          isClosed={false}
          issueKey={KEY}
          key={view}
          onOpen={() => {}}
          plan={view === "plan" ? plan : undefined}
          view={view}
          visible={view === shown}
        />
      ))}
    </QueryClientProvider>
  );
  const page = render(draw("decisions"));
  try {
    await act(async () => {
      await new Promise((settle) => setTimeout(settle, 50));
    });
    page.rerender(draw("plan"));
    await act(async () => {
      await new Promise((settle) => setTimeout(settle, 50));
    });
    expect(keysRead(read), "reads while Decisions and Plan were open").toEqual([]);
    page.rerender(draw("verification"));
    await waitFor(() =>
      expect(
        checkStateIn(
          page.container.querySelector<HTMLElement>('[data-tree-view="verification"]'),
          CHILD_ROW
        )
      ).toBe("passed")
    );
    expect(keysRead(read)).toEqual([KEY, CHILD].sort());
  } finally {
    page.unmount();
    read.mockRestore();
    asks.mockRestore();
  }
});

test("a child issue's standing read that fails says so in the results line with Retry, its check reads Could not read and never Passed, this issue's checks keep their states, and Retry reads it again", async () => {
  let fail = true;
  const drawn = drawTab(
    answers(async () => {
      if (fail) throw new Error("the child issue's results read failed");
      return childAnswer([PASSED]);
    }),
    { ...APP_QUERY_DEFAULTS, retry: false },
    "verification",
    withChildCheck()
  );
  const failedLine = () => drawn.view()?.querySelector("[data-view-results-failed]") ?? null;
  const statementState = () =>
    drawn
      .view()
      ?.querySelector(`[data-view-requirement="${VIEW_ROWS.r3}"]`)
      ?.getAttribute("data-view-statement-state");
  try {
    await waitFor(() => expect(failedLine()?.textContent).toContain(VIEW_WORDS.resultsFailed));
    expect(checkStateIn(drawn.view(), CHILD_ROW)).toBe("unreadable");
    expect(checkStateIn(drawn.view(), VIEW_ROWS.c1), "this issue's check lost its state").toBe(
      "passed"
    );
    expect(statementState()).not.toBe("met");
    fail = false;
    await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(checkStateIn(drawn.view(), CHILD_ROW)).toBe("passed"));
    expect(failedLine(), "the line stayed after the read").toBeNull();
    expect(statementState()).toBe("met");
    fail = true;
    await act(async () => {
      await drawn.client.refetchQueries({ queryKey: ["issue", CHILD] });
    });
    await waitFor(() => expect(failedLine()).not.toBeNull());
    expect(checkStateIn(drawn.view(), CHILD_ROW), "the cached pass stands over a failed read").toBe(
      "unreadable"
    );
    expect(statementState()).not.toBe("met");
  } finally {
    drawn.restore();
  }
});
