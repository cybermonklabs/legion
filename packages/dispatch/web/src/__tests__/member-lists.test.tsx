import { afterAll, beforeAll, expect, test } from "bun:test";
import type { AuthenticatedUser, Project } from "@legion/contracts";
import type { PageOfDashboardBuildV2, ProjectV2 } from "@legion/contracts/dispatch-api-v2";
import { QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";
import { App } from "../app";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";
import "../features/project/IssuesTable";
import "../features/project/ProjectPage";
import "../features/settings/SettingsPage";
import { appQueryClient } from "./app-query-client";
import { issueSummary } from "./issue-picks";
import { answerRequests } from "./network";

const { happyDOM, innerWidth } = window as unknown as {
  readonly happyDOM: { setViewport(size: { readonly width: number }): void };
  readonly innerWidth: number;
};

beforeAll(async () => {
  happyDOM.setViewport({ width: 1300 });
  await warmMarkdownRenderer();
});

afterAll(() => happyDOM.setViewport({ width: innerWidth }));

const CORE: Project = {
  created_at: "2026-09-01T00:00:00Z",
  gated_steps: [],
  key: "CORE",
  name: "Core",
  open_asks: 0,
  proven_sessions: false,
};
const REPOSITORY = "example-org/widgets";
const PINNED = { ...issueSummary, key: "CORE-1", title: "Keep the widgets" };
const OPEN_VIEW = "/projects/CORE/issues";
const DONE_VIEW = "/projects/CORE/issues?view=done&sort=key";
const SETTINGS = "/settings";
const OPEN_COUNT =
  "/api/v2/issues?limit=1&project=CORE&status=triage&status=icebox&status=backlog&status=todo" +
  "&status=in_progress&status=testing&status=needs_review&status=retro";
type Reads = Readonly<Record<typeof OPEN_VIEW | typeof DONE_VIEW | typeof SETTINGS, string[]>>;

function answerLists(): { asked: string[]; signIn: PromiseWithResolvers<AuthenticatedUser> } {
  const asked: string[] = [];
  const signIn = Promise.withResolvers<AuthenticatedUser>();
  const ask = ({ request }: { request: Request }) => {
    const { pathname, searchParams } = new URL(request.url);
    searchParams.sort();
    asked.push(`${pathname}?${searchParams}`);
    return searchParams;
  };
  const issuesFor = (query: URLSearchParams) => (query.has("pinned") ? [PINNED] : []);
  const pageOf = <Row,>(query: URLSearchParams, items: readonly Row[]) =>
    Response.json({
      items,
      limit: Number(query.get("limit")),
      next: null,
      offset: Number(query.get("offset")),
      total: items.length,
    });
  answerRequests(
    http.get("/auth/whoami", async () => Response.json(await signIn.promise)),
    http.get("/api/v1/projects", (read) => {
      ask(read);
      return Response.json([{ ...CORE, default_repo: REPOSITORY }]);
    }),
    http.get("/api/v1/issues", (read) => Response.json(issuesFor(ask(read)))),
    http.get("/api/v2/projects", (read) =>
      pageOf(ask(read), [{ ...CORE, default_repository: REPOSITORY } satisfies ProjectV2])
    ),
    http.get("/api/v2/issues", (read) => {
      const query = ask(read);
      return pageOf(query, issuesFor(query));
    }),
    http.get("/api/v1/projects/:key/architecture-sources", () => Response.json([])),
    http.get("/api/v1/me/state", () => Response.json({})),
    http.get("/api/v2/dashboard-builds", () =>
      Response.json({ items: [], limit: 50, offset: 0, total: 0 } satisfies PageOfDashboardBuildV2)
    )
  );
  return { asked, signIn };
}

async function expectLists(kind: "full" | "restricted", reads: Reads): Promise<void> {
  const { asked, signIn } = answerLists();
  const wanted = new Set<string>();
  for (const [path, views] of Object.entries(reads)) {
    for (const read of views) wanted.add(read);
    const queryClient = appQueryClient();
    render(
      <MemoryRouter initialEntries={[path]}>
        <QueryClientProvider client={queryClient}>
          <App />
        </QueryClientProvider>
      </MemoryRouter>
    );
    if (path === OPEN_VIEW) {
      await waitFor(() => expect(queryClient.isFetching()).toBe(1));
      expect(asked, "the lists asked before the member is known").toEqual([]);
      signIn.resolve({ event_head: "0", kind: "user", login: "alice", member_kind: kind });
    }
    expect(await screen.findByText(PINNED.title)).toBeDefined();
    if (path === SETTINGS) expect(await screen.findByText(REPOSITORY)).toBeDefined();
    await waitFor(() => {
      expect([...new Set(asked)].sort()).toEqual([...wanted].sort());
      expect(queryClient.isFetching()).toBe(0);
    });
    cleanup();
    queryClient.clear();
  }
}

test("a limited member's page asks /api/v1 for no list", async () => {
  const shell = [
    "/api/v2/projects?limit=200&offset=0",
    "/api/v2/issues?limit=250&offset=0&pinned=true",
  ];
  const reads: Reads = {
    [OPEN_VIEW]: [
      ...shell,
      "/api/v2/issues?limit=1&project=CORE&status=done",
      "/api/v2/issues?limit=250&offset=0&open=true&project=CORE",
    ],
    [DONE_VIEW]: ["/api/v2/issues?limit=250&offset=0&project=CORE&status=done", OPEN_COUNT],
    [SETTINGS]: ["/api/v2/projects?include=default_assignee&limit=200&offset=0"],
  };
  await expectLists("restricted", reads);
});

test("a full member's page asks /api/v1 for its projects and its issues, each in one request", async () => {
  await expectLists("full", {
    [OPEN_VIEW]: [
      "/api/v1/projects?",
      "/api/v1/issues?pinned=true",
      "/api/v2/issues?limit=1&project=CORE&status=done",
      "/api/v1/issues?open=true&project=CORE",
    ],
    [DONE_VIEW]: ["/api/v1/issues?project=CORE&status=done", OPEN_COUNT],
    [SETTINGS]: ["/api/v2/projects?include=default_assignee&limit=200&offset=0"],
  });
});
