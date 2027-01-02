import { beforeEach, expect, test } from "bun:test";
import type { IssueCoverage, IssueDetails } from "@legion/contracts";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import { answerRequests } from "../../__tests__/network";
import {
  artifactRecordHandler,
  decisionsAndReadMarkHandlers,
} from "../../__tests__/proof-document";
import { api } from "../../api/client";
import { issueQuery } from "../../api/queries";
import { KeymapProvider } from "../../components/KeymapProvider";
import { useKeymapScope } from "../../hooks/keymap";
import { issue as marginIssue } from "../margin/margin-fixture";
import { parseIssuePath } from "../refs/page-routes";
import { HeaderSlot } from "./slots/header";
import { IssueWritesProvider } from "./useIssueHeaderWrites";

const NOBODY = "role:nobody-holds-this";

const routed: IssueDetails = {
  ...marginIssue,
  route: NOBODY,
  route_holder: null,
  route_status: "no_holder",
  route_status_reason: null,
};

let stubbedIssue: IssueDetails = routed;

beforeEach(() => {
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
    http.get("/api/v1/issues/:key/asks", () =>
      Response.json((stubbedIssue.open_asks ?? []).filter((ask) => ask.state === "open"))
    ),
    artifactRecordHandler((id) => (stubbedIssue.artifacts ?? []).find((each) => each.id === id)),
    ...decisionsAndReadMarkHandlers()
  );
});

function stubHeader(next: IssueDetails): () => void {
  const originalGetIssue = api.getIssue;
  const originalGetMyState = api.getMyState;
  const originalListComments = api.listComments;
  const originalListProjects = api.listProjects;
  stubbedIssue = next;
  api.getIssue = async () => next;
  api.getMyState = async () => ({
    [next.key]: { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
  });
  api.listComments = async () => [];
  api.listProjects = async () => [];
  return () => {
    api.getIssue = originalGetIssue;
    api.getMyState = originalGetMyState;
    api.listComments = originalListComments;
    api.listProjects = originalListProjects;
    stubbedIssue = routed;
  };
}

function IssueScope(): null {
  useKeymapScope("issue");
  return null;
}

function HeaderAlone(): ReactNode {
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

function renderHeader(key: string) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(["whoami"], { kind: "user", login: "alice" });
  return render(
    <MemoryRouter initialEntries={[`/issues/${key}`]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <IssueScope />
          <Routes>
            <Route path="/issues/:key/*" element={<HeaderAlone />} />
          </Routes>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("with Details shut, the header's state line says that the route reaches nobody, and names the route", async () => {
  const restore = stubHeader(routed);
  const view = renderHeader(routed.key);
  try {
    await screen.findByRole("heading", { level: 1, name: routed.title });
    const line = screen.getByTestId("issue-state-actions");
    const warning = await within(line).findByTestId("issue-route-unreachable");
    expect(warning, "the header's warning does not name the route").toHaveTextContent(NOBODY);
    expect(warning).toHaveTextContent("Nobody holds it right now");
  } finally {
    view.unmount();
    restore();
  }
});

test("the header draws no route warning for an issue whose route is not known to reach nobody", async () => {
  const quiet: IssueDetails = { ...routed, route_status: null };
  const restore = stubHeader(quiet);
  const view = renderHeader(quiet.key);
  try {
    await screen.findByRole("heading", { level: 1, name: quiet.title });
    await waitFor(() => expect(screen.getByTestId("issue-state-actions")).toBeInTheDocument());
    expect(screen.queryByTestId("issue-route-unreachable")).toBeNull();
  } finally {
    view.unmount();
    restore();
  }
});
