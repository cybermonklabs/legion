import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import type { CheckBlock } from "@legion/contracts";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { shortCommit } from "../../lib/commits";
import { COMMIT, check, result } from "../issue-page/check-fixtures";
import { NODE_STATE_WORDS } from "../issue-page/page-words";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import type { ConversationNode } from "./conversation-wire";
import GraphTab from "./GraphTab";
import { conversationPage, IDS, KEY, nodeId, READ_MARK_ANSWERS, treeNode } from "./tree-fixtures";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const ROOT = treeNode({ id: KEY, kind: "issue", text: "" });

const requirement = treeNode({ id: IDS.r1, kind: "requirement", text: "Keep each write." }, ROOT);

const ownCheck = treeNode(
  { id: IDS.c1, kind: "check", text: "Two writes read back." },
  requirement
);

const passed = result({ created_at: "2026-11-15T09:00:00Z", id: nodeId(402) });

const BLOCK = check({
  block_id: IDS.c1,
  issue_key: KEY,
  ref: `dispatch://check/${IDS.c1}`,
  results: [passed],
});

async function drawGraph(
  plain: readonly ConversationNode[],
  body: (view: {
    readonly row: (id: string) => HTMLElement;
    readonly reads: Mock<typeof api.getIssueResults>;
  }) => Promise<void>
): Promise<void> {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  answerRequests(
    ...READ_MARK_ANSWERS,
    http.get("/api/v1/issues/:key/asks", () => Response.json([]))
  );
  const get = spyOn(api, "get").mockImplementation((async (
    path: string,
    _params: unknown,
    query?: { readonly kind?: string; readonly view?: string }
  ) => {
    if (path !== "/api/v2/issues/{key}/tree") throw new ApiError(404, { code: "NOT_FOUND" });
    if (query?.view === "conversation") return conversationPage([]);
    return conversationPage(query?.kind === "issue" ? [] : plain);
  }) as never);
  const reads = spyOn(api, "getIssueResults").mockImplementation((async () => ({
    checks: [BLOCK] satisfies CheckBlock[],
    issue: KEY,
    verification_artifact_id: "",
  })) as never);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <GraphTab issueKey={KEY} route={{ key: KEY, kind: "graph" }} search="" visible />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const row = (id: string): HTMLElement => {
    const found = view.container.querySelector<HTMLElement>(`[data-tree-row="${id}"]`);
    if (found === null) throw new Error(`Graph draws no row ${id}`);
    return found;
  };
  try {
    await waitFor(() => expect(view.container.querySelector("[role=tree]")).not.toBeNull());
    await body({ reads, row });
  } finally {
    view.unmount();
    await act(() => Bun.sleep(0));
    get.mockRestore();
    reads.mockRestore();
  }
}

const stateOf = (row: HTMLElement) =>
  row.querySelector("[data-tree-label] [data-node-state]")?.getAttribute("data-node-state");

test("Graph reads the standing results of its checks' issue once, draws each result under its check and the standing on the check", async () => {
  await drawGraph([requirement, ownCheck], async ({ reads, row }) => {
    await waitFor(() => expect(stateOf(row(`graph/check/${IDS.c1}`))).toBe("passed"));
    expect(reads).toHaveBeenCalledTimes(1);
    expect(reads).toHaveBeenLastCalledWith(
      KEY,
      { comparisons: "none", results: "standing" },
      false
    );
    const words = row(`graph/result/${passed.id}`).querySelector("[data-tree-analysis=result]");
    expect(words?.textContent).toContain(NODE_STATE_WORDS.check.passed);
    expect(words?.textContent).toContain(shortCommit(COMMIT));
    expect(words?.querySelector("time")).not.toBeNull();
  });
});

test("Graph with no check reads no results", async () => {
  await drawGraph([requirement], async ({ reads, row }) => {
    expect(row(`graph/requirement/${IDS.r1}`)).toBeDefined();
    await act(() => Bun.sleep(20));
    expect(reads).not.toHaveBeenCalled();
  });
});

test("a constraint row draws its words and each of its fields whole", async () => {
  const standard = treeNode(
    {
      attributes: { reference: "RFC 3339, section 5.6", standard: "Dates follow ISO 8601." },
      id: IDS.constraint,
      kind: "constraint",
      text: "",
    },
    ROOT
  );
  const measured = treeNode(
    {
      attributes: {
        measurement: "p99 write latency",
        taken_where: "The staging run of 2 January",
        value: "41 ms",
      },
      id: nodeId(600),
      kind: "constraint",
      text: "",
    },
    ROOT
  );
  await drawGraph([standard, measured], async ({ row }) => {
    const first = row(`graph/constraint/${IDS.constraint}`);
    expect(first.querySelector("[data-tree-words]")?.textContent).toBe("Dates follow ISO 8601.");
    expect(first.querySelector("[data-tree-field=Reference]")?.textContent).toContain(
      "RFC 3339, section 5.6"
    );
    const second = row(`graph/constraint/${nodeId(600)}`);
    expect(second.querySelector("[data-tree-words]")?.textContent).toBe("p99 write latency");
    expect(second.querySelector("[data-tree-field=Value]")?.textContent).toContain("41 ms");
    expect(second.querySelector('[data-tree-field="Taken where"]')?.textContent).toContain(
      "The staging run of 2 January"
    );
  });
});
