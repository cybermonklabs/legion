import { type Mock, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { type RenderResult, render } from "@testing-library/react";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";

import { answerRequests } from "../../__tests__/network";
import { decisionsAndReadMarkHandlers } from "../../__tests__/proof-document";
import { api } from "../../api/client";
import { issueQuery } from "../../api/queries";
import type { IssueCoverage, IssueDetails, UserIssueState } from "../../api/types";
import { KeymapProvider } from "../../components/KeymapProvider";
import { useKeymapScope } from "../../hooks/keymap";
import { parseIssuePath } from "../refs/page-routes";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { HeaderSlot } from "./slots/header";
import { IssueWritesProvider } from "./useIssueHeaderWrites";

export const UNPINNED: UserIssueState = { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 };

export interface RenderedHeader {
  readonly client: QueryClient;
  readonly getIssue: Mock<typeof api.getIssue>;
  readonly getMyState: Mock<typeof api.getMyState>;
  readonly unmount: () => void;
  readonly view: RenderResult;
}

function IssueScope(): null {
  useKeymapScope("issue");
  return null;
}

function CachedHeader(): ReactNode {
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  const read = useQuery(issueQuery(route?.key));
  if (route === undefined || read.data === undefined) return null;
  return (
    <IssueWritesProvider issue={read.data}>
      <HeaderSlot issue={read.data} route={route} />
    </IssueWritesProvider>
  );
}

export function renderIssueHeader(
  shown: IssueDetails,
  {
    children,
    state = UNPINNED,
  }: { readonly children?: ReactNode; readonly state?: UserIssueState } = {}
): RenderedHeader {
  const client = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(issueQuery(shown.key).queryKey, shown);
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(shown);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({ [shown.key]: state });
  const reads = [
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
  ];
  answerRequests(
    http.get("/api/v1/issues/:key/coverage", ({ params }) =>
      Response.json({
        gaps: [],
        has_plan: false,
        issue: String(params.key),
        requirements: [],
        spec_artifact_id: "",
      } satisfies IssueCoverage)
    ),
    ...decisionsAndReadMarkHandlers()
  );
  const view = render(
    <MemoryRouter initialEntries={[`/issues/${shown.key}`]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <IssueScope />
          <main>
            <Routes>
              <Route element={<CachedHeader />} path="/issues/:key/*" />
            </Routes>
            {children}
          </main>
          <PendingWritesIndicator />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    client,
    getIssue,
    getMyState,
    unmount: () => {
      view.unmount();
      client.clear();
      getIssue.mockRestore();
      getMyState.mockRestore();
      for (const read of reads) read.mockRestore();
    },
    view,
  };
}
