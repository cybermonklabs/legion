import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { useState } from "react";
import { MemoryRouter, Route, Routes } from "react-router-dom";

import { commentThreadPage } from "../../__tests__/comment-fixture";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { answerIssuePageReads } from "../../__tests__/issue-page-reads";
import { answerRequests } from "../../__tests__/network";
import { api } from "../../api/client";
import { DocumentRuntime } from "../doc/runtime";
import { IssuePage } from "../issue/IssuePage";
import { MarginProvider } from "../margin/margin-context";
import { issue } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { searchAnswer } from "../search/search-fixture";
import { KeymapProvider } from "../shell/KeymapProvider";
import { ShellSearch } from "../shell/ShellDialogs";
import type { ConversationNode } from "./conversation-wire";
import { conversationPage, sampleNodes } from "./tree-fixtures";
import { resetTreeLineStores } from "./tree-line-store";
import { TREE_WORDS } from "./tree-words";

let nodes: ConversationNode[] = [];
let tree = Promise.withResolvers<void>();
let undo: (() => void)[] = [];

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  window.localStorage.removeItem("dispatch.conversation.page:alice");
  tree = Promise.withResolvers();
  answerIssuePageReads((id) => issue.artifacts?.find((artifact) => artifact.id === id));
  answerRequests(
    http.get("/api/v2/issues/:key/tree", async () => {
      await tree.promise;
      return Response.json(conversationPage(nodes));
    })
  );
  const spies = [
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "getMyState").mockResolvedValue({
      [issue.key]: { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
    }),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue([]),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "listIssueAskThreads").mockResolvedValue([]),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([])),
    spyOn(api, "listIssueMessages").mockResolvedValue([]),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "search").mockResolvedValue(searchAnswer([])),
    spyOn(api, "getNewIssueSettings").mockResolvedValue({ label: "", session: "" }),
    spyOn(api, "listAgentStates").mockRejectedValue(new Error("no registry")),
    spyOn(api, "getGoingCapability").mockResolvedValue({
      answer: { configured: false, model: "" },
      can_change: false,
      model_configured: false,
    }),
  ];
  undo = spies.map((spy) => () => spy.mockRestore());
});

afterEach(() => {
  tree.resolve();
  for (const step of undo) step();
  resetTreeLineStores();
  window.localStorage.clear();
});

function Shell() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button onClick={() => setOpen(true)} type="button">
        Search
      </button>
      <ShellSearch onClose={() => setOpen(false)} open={open} />
      <Routes>
        <Route element={<IssuePage />} path="/issues/:key/*" />
      </Routes>
    </>
  );
}

function drawPage(path: string): void {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const { runtime } = fakeDocumentRuntime({ text: "The words" });
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <DocumentRuntime.Provider value={runtime}>
            <MarginProvider>
              <Shell />
            </MarginProvider>
          </DocumentRuntime.Provider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  undo.unshift(view.unmount);
}

async function searchWhileTheTreeLands(
  drawn: ConversationNode[],
  landed: () => Element | null,
  unlanded: string
): Promise<void> {
  nodes = drawn;
  const user = userEvent.setup();
  drawPage(`/issues/${issue.key}/conversation`);
  await user.click(screen.getByRole("button", { name: "Search" }));
  const box = await screen.findByRole("combobox", { name: "Search" });
  await user.type(box, "the rota");
  tree.resolve();
  await waitFor(() => expect(landed(), unlanded).not.toBeNull());
  await afterFrameAndTasks();
  await afterFrameAndTasks();
  expect(document.activeElement, "the tree took the focus from the open Search").toBe(box);
  await user.keyboard("{Escape}");
  await waitFor(() =>
    expect(
      screen.queryByRole("dialog", { name: "Search" }),
      "one Escape left Search open"
    ).toBeNull()
  );
  expect(document.activeElement).toBe(screen.getByRole("button", { name: "Search" }));
  expect(landed(), unlanded).not.toBeNull();
}

test("an empty tree whose first read answers while Search is open opens its first line without the focus, and one Escape closes Search", async () => {
  await searchWhileTheTreeLands(
    [],
    () => document.querySelector(`[role=tree] textarea[aria-label="${TREE_WORDS.fieldLabel}"]`),
    "the empty tree opened no first line"
  );
});

test("a tree whose first read answers while Search is open selects its row without the focus, and one Escape closes Search", async () => {
  await searchWhileTheTreeLands(
    sampleNodes(),
    () => document.querySelector('[role=tree] [aria-selected="true"]'),
    "the tree selected no row"
  );
});
