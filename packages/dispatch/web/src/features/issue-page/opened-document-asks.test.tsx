import { afterEach, expect, spyOn, test } from "bun:test";
import type { Artifact, IssueDetails } from "@legion/contracts";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { cleanup, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { ApiError, api } from "../../api/client";
import { issueDocumentAsksQuery, issueQuery, whoAmIQuery } from "../../api/queries";
import { issue, specArtifact } from "../margin/margin-fixture";
import { useOpenedDocumentAsks } from "./opened-document-asks";

const notes: Artifact = {
  ...specArtifact,
  id: "artifact-2",
  name: "notes.md",
  primary: false,
  slug: "notes",
};

const spies: { mockRestore: () => void }[] = [];

afterEach(() => {
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
});

function opened(path: string, answer: () => Promise<IssueDetails>, whole = false) {
  const getIssue = spyOn(api, "getIssue").mockImplementation(answer);
  const listIssueAsks = spyOn(api, "listIssueAsks").mockImplementation(() => Promise.resolve([]));
  spies.push(getIssue, listIssueAsks);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 30_000 } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>{children}</MemoryRouter>
    </QueryClientProvider>
  );
  const { result } = renderHook(
    () => {
      useOpenedDocumentAsks();
      return useQuery({ ...issueQuery("CORE-1", whole), enabled: path.startsWith("/issues/") });
    },
    { wrapper }
  );
  return { getIssue, listIssueAsks, result, wrapper };
}

const withDocuments = () => Promise.resolve({ ...issue, artifacts: [specArtifact, notes] });

test("the opened issue's spec has its questions read once the issue read names it, and a later reader of that read sends none", async () => {
  const { getIssue, listIssueAsks, wrapper } = opened("/issues/CORE-1", withDocuments);
  await waitFor(() => expect(listIssueAsks).toHaveBeenCalledTimes(1));
  expect(getIssue).toHaveBeenCalledTimes(1);
  expect(listIssueAsks.mock.calls[0]).toEqual(["CORE-1", "all", specArtifact.id, true]);
  const later = renderHook(() => useQuery(issueDocumentAsksQuery("CORE-1", specArtifact.id)), {
    wrapper,
  });
  await waitFor(() => expect(later.result.current.isSuccess).toBe(true));
  expect(listIssueAsks).toHaveBeenCalledTimes(1);
});

test("the new page's reader has the opened spec's questions read too, from the page's one read of the issue", async () => {
  const { getIssue, listIssueAsks } = opened("/issues/CORE-1?issue_page=new", withDocuments, true);
  await waitFor(() => expect(listIssueAsks).toHaveBeenCalledTimes(1));
  expect(listIssueAsks.mock.calls[0]).toEqual(["CORE-1", "all", specArtifact.id, true]);
  expect(getIssue.mock.calls).toEqual([["CORE-1", { referenced_by_count: "none" }]]);
});

test("a document named in the address has its questions read, not the spec's", async () => {
  const { listIssueAsks } = opened("/issues/CORE-1/artifacts/notes", withDocuments);
  await waitFor(() => expect(listIssueAsks).toHaveBeenCalledTimes(1));
  expect(listIssueAsks.mock.calls[0]).toEqual(["CORE-1", "all", notes.id, true]);
});

test("no questions read goes out early for an issue without the opened document, one the reader cannot see, or a page that opens no document", async () => {
  const cases: [string, () => Promise<IssueDetails>][] = [
    ["/issues/CORE-1", () => Promise.resolve({ ...issue, artifacts: [], primary_artifact_id: "" })],
    ["/issues/CORE-1/artifacts/missing", withDocuments],
    [
      "/issues/CORE-1",
      () => Promise.reject(new ApiError(404, { code: "NOT_FOUND", error: "no issue" })),
    ],
    ["/issues/CORE-1/conversation", withDocuments],
    ["/issues/CORE-1/threads", withDocuments],
    ["/projects/CORE", withDocuments],
  ];
  for (const [path, answer] of cases) {
    const { getIssue, listIssueAsks, result } = opened(path, answer);
    if (path.startsWith("/issues/")) {
      await waitFor(() =>
        expect({ fetched: result.current?.isFetched, path }).toEqual({ fetched: true, path })
      );
    } else {
      expect({ issueReads: getIssue.mock.calls.length, path }).toEqual({ issueReads: 0, path });
    }
    expect({ asks: listIssueAsks.mock.calls.length, path }).toEqual({ asks: 0, path });
    cleanup();
    for (const spy of spies.splice(0)) spy.mockRestore();
  }
});
