import { beforeAll, expect, test } from "bun:test";
import type { AuthenticatedUser, Project } from "@legion/contracts";
import type { ProjectV2 } from "@legion/contracts/dispatch-api-v2";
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

beforeAll(async () => {
  await warmMarkdownRenderer();
});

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
const OPEN = { ...issueSummary, key: "CORE-2", title: "Ship the widgets" };
const DONE = { ...issueSummary, key: "CORE-3", status: "done" as const, title: "Draw the widgets" };
const VIEWS = [
  ["/projects/CORE/issues", OPEN.title],
  ["/projects/CORE/issues?view=done&sort=key", DONE.title],
  ["/settings", REPOSITORY],
] as const;

function answerLists(): { asked: string[]; signIn: PromiseWithResolvers<AuthenticatedUser> } {
  const asked: string[] = [];
  const signIn = Promise.withResolvers<AuthenticatedUser>();
  const ask = ({ request }: { request: Request }) => {
    const { pathname, searchParams } = new URL(request.url);
    searchParams.sort();
    asked.push(`${pathname}?${searchParams}`);
    return searchParams;
  };
  const issuesFor = (query: URLSearchParams) => [
    query.has("pinned") ? PINNED : query.get("status") === "done" ? DONE : OPEN,
  ];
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
    http.get("/api/v1/projects/:key/architecture-sources", () => Response.json([]))
  );
  return { asked, signIn };
}

async function listsAskedBy(kind: "full" | "restricted"): Promise<ReadonlySet<string>> {
  const { asked, signIn } = answerLists();
  for (const [path, drawn] of VIEWS) {
    const queryClient = appQueryClient();
    render(
      <MemoryRouter initialEntries={[path]}>
        <QueryClientProvider client={queryClient}>
          <App />
        </QueryClientProvider>
      </MemoryRouter>
    );
    if (path === VIEWS[0][0]) {
      await waitFor(() => expect(queryClient.isFetching()).toBe(1));
      expect(asked, "a list asked before the member is known").toEqual([]);
      signIn.resolve({ event_head: "0", kind: "user", login: "alice", member_kind: kind });
    }
    expect((await screen.findAllByText(PINNED.title)).length).toBeGreaterThan(0);
    expect((await screen.findAllByText(drawn)).length).toBeGreaterThan(0);
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    cleanup();
    queryClient.clear();
  }
  return new Set(asked);
}

test("a limited member's page asks /api/v1 for no list", async () => {
  const asked = [...(await listsAskedBy("restricted"))].sort();
  expect(asked.filter((each) => each.startsWith("/api/v1/"))).toEqual([]);
  expect(asked).toEqual([]);
});

test("a full member's page asks /api/v1 for its projects and its issues", async () => {
  expect([...(await listsAskedBy("full"))].sort()).toEqual([]);
});
