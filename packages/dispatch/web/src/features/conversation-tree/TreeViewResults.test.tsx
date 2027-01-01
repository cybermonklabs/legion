import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";

import { api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import type { IssueCheckResults } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { conversationTreeKey } from "./conversation-tree-key";
import TreeViewTab from "./TreeViewTab";
import { conversationPage, KEY } from "./tree-fixtures";
import { viewNodes } from "./views/view-fixtures";
import { VIEW_WORDS } from "./views/view-words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function drawVerification(results: () => Promise<IssueCheckResults>) {
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const read = spyOn(api, "getIssueResults").mockImplementation(results as never);
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(conversationTreeKey(KEY), {
    pageParams: [null],
    pages: [conversationPage(viewNodes())],
  });
  const page = render(
    <QueryClientProvider client={client}>
      <TreeViewTab
        hrefOf={(id) => `#${id}`}
        isClosed={false}
        issueKey={KEY}
        onOpen={() => {}}
        view="verification"
        visible
      />
    </QueryClientProvider>
  );
  return {
    page,
    restore: () => {
      page.unmount();
      read.mockRestore();
      asks.mockRestore();
    },
    view: () => page.container.querySelector<HTMLElement>('[data-tree-view="verification"]'),
  };
}

test("Verification draws nothing until the results read answers, and then draws with each statement's state", async () => {
  const { promise, resolve: answer } = Promise.withResolvers<IssueCheckResults>();
  const drawn = drawVerification(() => promise);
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
  const drawn = drawVerification(() => Promise.reject(new Error("the results read failed")));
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
