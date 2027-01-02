import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter, Route, Routes } from "react-router-dom";

import { commentThreadPage } from "../../__tests__/comment-fixture";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { answerIssuePageReads } from "../../__tests__/issue-page-reads";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { issueQuery } from "../../api/queries";
import type { IssueDetails } from "../../api/types";
import { KeymapProvider } from "../../components/KeymapProvider";
import { PageWordsProvider } from "../../components/tooltips";
import { conversationPage } from "../conversation-tree/tree-fixtures";
import { DocumentRuntime } from "../doc/runtime";
import { NEW_FRAME, PAGE_WORDS } from "../issue-page/NewIssueFrame";
import { MarginProvider } from "../margin/margin-context";
import { issue } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { IssuePage } from "./IssuePage";

const LINE = "Could not refresh this issue. Showing what was last loaded.";

let readIssue: () => Promise<IssueDetails> = async () => issue;
let undo: (() => void)[] = [];

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  readIssue = async () => issue;
  answerIssuePageReads((id) => issue.artifacts?.find((artifact) => artifact.id === id));
  answerRequests(http.get("/api/v2/issues/:key/tree", () => Response.json(conversationPage([]))));
  const spies = [
    spyOn(api, "getIssue").mockImplementation(() => readIssue()),
    spyOn(api, "getMyState").mockResolvedValue({
      [issue.key]: { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
    }),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "listIssueAskThreads").mockResolvedValue([]),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([])),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
  ];
  undo = spies.map((spy) => () => spy.mockRestore());
});

afterEach(() => {
  for (const step of undo) step();
});

function drawPage() {
  const client = new QueryClient({
    defaultOptions: {
      queries: { retry: false, retryDelay: 0, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  client.setQueryData(["whoami"], { kind: "user", login: "alice" });
  const { runtime } = fakeDocumentRuntime({ text: "The words" });
  const view = render(
    <MemoryRouter initialEntries={[`/issues/${issue.key}`]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <DocumentRuntime.Provider value={runtime}>
            <MarginProvider>
              <Routes>
                <Route
                  element={
                    <PageWordsProvider words={PAGE_WORDS}>
                      <IssuePage {...NEW_FRAME} />
                    </PageWordsProvider>
                  }
                  path="/issues/:key/*"
                />
              </Routes>
            </MarginProvider>
          </DocumentRuntime.Provider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  undo.unshift(view.unmount);
  return client;
}

test("Retry on the line of a failed refresh reads Retrying… while the issue is read again", async () => {
  const user = userEvent.setup();
  const client = drawPage();
  await screen.findByRole("tablist", { name: "Issue detail" });
  await waitFor(() => expect(document.querySelector("[data-dashboard]")).not.toBeNull());
  expect(screen.queryByText(LINE)).not.toBeInTheDocument();

  readIssue = () =>
    Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" }));
  await act(() => client.refetchQueries({ queryKey: issueQuery(issue.key, true).queryKey }));
  const said = await screen.findByText(LINE);
  expect(said).toHaveAttribute("role", "alert");
  const line = said.parentElement;
  if (line === null) throw new Error("the refresh line stands in no box");

  const retry = await within(line).findByRole("button", { name: "Retry" });
  const reread = Promise.withResolvers<IssueDetails>();
  readIssue = () => reread.promise;
  await user.click(retry);
  const busy = await within(line).findByRole("button", { name: "Retrying…" });
  expect(busy).toHaveAttribute("aria-busy", "true");

  await act(async () => reread.resolve(issue));
  await waitFor(() => expect(screen.queryByText(LINE)).not.toBeInTheDocument());
});
