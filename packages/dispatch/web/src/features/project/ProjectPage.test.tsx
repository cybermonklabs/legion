import { beforeAll, expect, setSystemTime, spyOn, test } from "bun:test";
import { IDEMPOTENCY_KEY_COMMITTED } from "@legion/contracts/dispatch-api-constants";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  render,
  screen,
  waitFor,
  waitForElementToBeRemoved,
  within,
} from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";
import { appQueryClient } from "../../__tests__/app-query-client";
import { disarm } from "../../__tests__/armed-press";
import { answerBoardReads, installBoardViewport } from "../../__tests__/board-reads";
import { controlBar } from "../../__tests__/chips-line";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import { reloadKeepingWrites } from "../../__tests__/kept-sends-harness";
import { rows } from "../../__tests__/list-picks";
import { answerRequests } from "../../__tests__/network";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { refusedBeforeKey } from "../../__tests__/refused-before-key";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { ApiError, api, notOfferedYetError } from "../../api/client";
import { accessSensitiveReads } from "../../api/event-refresh";
import {
  membersQuery,
  projectAccessQuery,
  projectArchitectureSourcesQuery,
  projectAsksWaitingCountQuery,
  projectPlansQuery,
  projectsQuery,
} from "../../api/queries";
import { APP_QUERY_DEFAULTS, queryRetry } from "../../api/query-client";
import { MIN_REFETCH_INTERVAL_MS, refreshQueries } from "../../api/query-refresh";
import type { ArchitectureSource, IssueSummary, Project } from "../../api/types";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import * as accessLoader from "./access-panel-loader";
import { loadAccessPanel, resetAccessPanel } from "./access-panel-store";
import { ProjectPage } from "./ProjectPage";

pressEachControlAtItsOwnPlace();

beforeAll(async () => {
  await warmMarkdownRenderer();
  await loadAccessPanel();
});

function LocationProbe() {
  const location = useLocation();
  return (
    <output data-testid="location">
      {location.pathname}
      {location.search}
    </output>
  );
}

function GoBack(): ReactNode {
  const navigate = useNavigate();
  return (
    <button onClick={() => navigate(-1)} type="button">
      Go back
    </button>
  );
}

function renderPage(
  path: string | readonly string[],
  projects = [
    {
      created_at: "2026-09-10T00:00:00Z",
      key: "CORE",
      name: "Core",
      open_asks: 0,
      gated_steps: [],
      proven_sessions: false,
    },
  ],
  login: string | null = "alice",
  blockedOnYou = 0,
  sources: ArchitectureSource[] | ApiError | "pending" = [],
  memberKind: "full" | "restricted" = "full",
  beforeMe?: () => void | Promise<void>,
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  const { list: boardIssues } = answerBoardReads([]);
  answerRequests(http.get("/api/v1/issues", () => Response.json([])));
  const getProjectAsksWaitingCount = spyOn(api, "getProjectAsksWaitingCount").mockResolvedValue({
    count: blockedOnYou,
  });
  const whoAmI = spyOn(api, "whoAmI");
  if (login === null) {
    whoAmI.mockImplementation(() => Promise.withResolvers<never>().promise);
  } else {
    whoAmI.mockResolvedValue({ event_head: "0", kind: "user", login });
  }
  const getMe = spyOn(api, "getMe").mockImplementation(async () => {
    if (beforeMe !== undefined) await beforeMe();
    return {
      admin: login === "admin@example.com",
      kind: "user",
      person: login,
      member_kind: memberKind,
      scopes: [],
      cut: null,
      project: null,
      project_scope: null,
      service: null,
      session: null,
      sign_in_required: false,
    };
  });

  const listProjects = spyOn(api, "listProjects").mockResolvedValue(projects);
  const listIssues = spyOn(api, "listIssues").mockImplementation(boardIssues);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const listProjectArtifacts = spyOn(api, "listProjectArtifacts").mockResolvedValue({
    items: [],
    limit: 200,
    offset: 0,
    total: 0,
  });
  const listProjectArchitectureSources = spyOn(api, "listProjectArchitectureSources");
  if (sources === "pending") {
    listProjectArchitectureSources.mockImplementation(() => Promise.withResolvers<never>().promise);
  } else if (sources instanceof ApiError) {
    listProjectArchitectureSources.mockRejectedValue(sources);
  } else {
    listProjectArchitectureSources.mockResolvedValue(sources);
  }
  const getArchitecture = spyOn(api, "getArchitecture").mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  const entries = typeof path === "string" ? [path] : [...path];
  const tree = () => (
    <MemoryRouter initialEntries={entries} initialIndex={entries.length - 1}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <ProjectPage />
          <LocationProbe />
          {entries.length > 1 ? <GoBack /> : null}
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(), {
    container: document.body.appendChild(document.createElement("main")),
  });
  const restore = () => {
    view.unmount();
    getArchitecture.mockRestore();
    listProjectArchitectureSources.mockRestore();
    getProjectAsksWaitingCount.mockRestore();
    getMyState.mockRestore();
    listIssues.mockRestore();
    listProjectArtifacts.mockRestore();
    listProjects.mockRestore();
    whoAmI.mockRestore();
    getMe.mockRestore();
  };
  return {
    listProjectArchitectureSources,
    getProjectAsksWaitingCount,
    getMyState,
    boardIssues,
    listProjectArtifacts,
    listProjects,
    queryClient,
    redraw: () => view.rerender(tree()),
    restore,
    view,
    whoAmI,
  };
}

test("Finished opens the project only after its Plans request succeeds", async () => {
  const answer = Promise.withResolvers<Response>();
  const requested = Promise.withResolvers<URL>();
  answerRequests(
    http.get("/api/v2/projects/CORE/plans", ({ request }) => {
      requested.resolve(new URL(request.url));
      return answer.promise;
    })
  );
  const page = renderPage("/projects/CORE/finished");
  try {
    await screen.findByText("Loading project…");
    expect(screen.queryByRole("heading", { name: "Core" })).not.toBeInTheDocument();
    expect((await requested.promise).searchParams.get("offset")).toBe("0");
    answer.resolve(Response.json({ items: [], limit: 50, offset: 0, total: 0 }));
    await screen.findByRole("heading", { name: "Core" });
    await screen.findByRole("table", { name: "Finished issues" });
    expect(screen.getByRole("tab", { name: "Finished" })).toHaveAttribute("aria-selected", "true");
  } finally {
    answer.resolve(Response.json({ items: [], limit: 50, offset: 0, total: 0 }));
    page.restore();
  }
});

test("Finished pages keep keyboard focus and a fresh read enforces project access", async () => {
  let allowed = true;
  const offsets: string[] = [];
  answerRequests(
    http.get("/api/v2/projects/CORE/plans", ({ request }) => {
      const offset = new URL(request.url).searchParams.get("offset") ?? "";
      offsets.push(offset);
      if (!allowed) {
        return Response.json({ code: "PROJECT_NOT_FOUND" }, { status: 404 });
      }
      const first = offset === "0";
      return Response.json({
        items: [
          {
            issue: first ? "CORE-2" : "CORE-1",
            title: first ? "Export invoices" : "Import statements",
            plan: null,
            plans: [
              {
                id: "selection-1",
                generation: 1,
                source: "owner",
                version: 3,
                tasks: [{ id: "verify-export" }],
              },
            ],
            attempts: 4,
            duration_seconds: 1200,
            failures: 1,
            fixes: 2,
            ratings: [{ step_id: "run-1", rating: 4, reason: "The steps were clear." }],
          },
        ],
        total: 2,
        limit: 1,
        offset: Number(offset),
      });
    })
  );
  const page = renderPage("/projects/CORE/finished");
  page.queryClient.setQueryDefaults(["project-plans", "CORE"], { staleTime: Infinity });
  const user = userEvent.setup();
  try {
    const newer = await screen.findByRole("link", { name: "CORE-2 Export invoices" });
    expect(newer).toHaveAttribute("href", "/issues/CORE-2");
    const row = screen.getByRole("row", { name: /CORE-2 Export invoices/u });
    expect(
      within(row)
        .getAllByRole("cell")
        .slice(3, 6)
        .map((cell) => cell.textContent)
    ).toEqual(["4", "1", "2"]);
    expect(row).toHaveTextContent("Owner plan · run 1 · version 3");
    expect(row).toHaveTextContent("4/5 The steps were clear.");
    act(() => screen.getByRole("button", { name: "Next page" }).focus());
    await user.keyboard("{Enter}");
    await screen.findByRole("link", { name: "CORE-1 Import statements" });
    expect(screen.getByRole("heading", { name: "Core" })).toHaveFocus();
    const previous = await screen.findByRole("button", { name: "Previous page" });
    await waitFor(() => expect(previous).not.toHaveAttribute("aria-disabled", "true"));
    act(() => previous.focus());
    await user.keyboard("{Enter}");
    await screen.findByRole("link", { name: "CORE-2 Export invoices" });
    expect(screen.getByRole("heading", { name: "Core" })).toHaveFocus();
    const next = await screen.findByRole("button", { name: "Next page" });
    await waitFor(() => expect(next).not.toHaveAttribute("aria-disabled", "true"));
    allowed = false;
    await user.click(next);
    const heading = await screen.findByRole("heading", { name: /^(Core|Page not found)$/u });
    expect(heading).toHaveTextContent("Page not found");
    expect(screen.queryByRole("table", { name: "Finished issues" })).not.toBeInTheDocument();
    expect(
      screen.queryByRole("link", { name: /Export invoices|Import statements/u })
    ).not.toBeInTheDocument();
    expect(offsets).toEqual(["0", "1", "0", "1"]);
  } finally {
    page.restore();
  }
});

test("reopening Finished aborts the pending answer from the previous visit", async () => {
  const releaseFirst = Promise.withResolvers<void>();
  let firstSignal: AbortSignal | undefined;
  let reads = 0;
  answerRequests(
    http.get("/api/v2/projects/CORE/plans", async ({ request }) => {
      reads += 1;
      if (reads === 1) {
        firstSignal = request.signal;
        await releaseFirst.promise;
        return Response.json({ items: [], total: 0, limit: 50, offset: 0 });
      }
      return Response.json({ code: "PROJECT_NOT_FOUND" }, { status: 404 });
    })
  );
  const page = renderPage(["/projects/CORE/issues", "/projects/CORE/finished"]);
  const user = userEvent.setup();
  try {
    await waitFor(() => expect(firstSignal).toBeDefined());
    await user.click(screen.getByRole("button", { name: "Go back" }));
    await waitFor(() => expect(firstSignal?.aborted).toBe(true));
    await user.click(await screen.findByRole("tab", { name: "Finished" }));
    await act(async () => releaseFirst.resolve());
    const heading = await screen.findByRole("heading", { name: /^(Core|Page not found)$/u });
    expect(heading).toHaveTextContent("Page not found");
    expect(screen.queryByRole("table", { name: "Finished issues" })).not.toBeInTheDocument();
    expect(reads).toBe(2);
  } finally {
    releaseFirst.resolve();
    page.restore();
  }
});

test("the tab Finished keeps the focus when Enter opens it and when Enter opens another tab from it", async () => {
  const answer = Promise.withResolvers<void>();
  answerRequests(
    http.get("/api/v2/projects/CORE/plans", async () => {
      await answer.promise;
      return Response.json({ items: [], limit: 50, offset: 0, total: 0 });
    })
  );
  const page = renderPage("/projects/CORE/documents");
  const user = userEvent.setup();
  try {
    const finished = await screen.findByRole("tab", { name: "Finished" });
    act(() => finished.focus());
    await user.keyboard("{Enter}");
    await screen.findByText(/^Loading/u);
    expect(screen.queryByRole("tab", { name: "Finished" })).toHaveFocus();
    await act(async () => answer.resolve());
    await screen.findByRole("table", { name: "Finished issues" });
    expect(screen.getByRole("tab", { name: "Finished" })).toHaveFocus();
    const documents = screen.getByRole("tab", { name: "Documents" });
    act(() => documents.focus());
    await user.keyboard("{Enter}");
    expect(screen.getByTestId("location").textContent).toBe("/projects/CORE/documents");
    expect(screen.getByRole("tab", { name: "Documents" })).toHaveFocus();
  } finally {
    answer.resolve();
    page.restore();
  }
});

test.each([
  [403, "PROJECT_ACCESS_REQUIRED"],
  [404, "PROJECT_NOT_FOUND"],
] as const)("an open Finished page clears its content on the first %i", async (status, code) => {
  let reads = 0;
  const heldRetry = Promise.withResolvers<void>();
  answerRequests(
    http.get("/api/v2/projects/CORE/plans", async () => {
      reads++;
      if (reads === 1) {
        return Response.json({ items: [], limit: 50, offset: 0, total: 0 });
      }
      if (reads > 2) await heldRetry.promise;
      return Response.json({ code, error: "Project not found" }, { status });
    })
  );
  const client = new QueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });
  const page = renderPage(
    "/projects/CORE/finished",
    undefined,
    "alice",
    0,
    [],
    "full",
    undefined,
    client
  );
  try {
    await screen.findByRole("heading", { name: "Core" });
    await screen.findByRole("table", { name: "Finished issues" });
    act(() => {
      void client.invalidateQueries({ queryKey: ["project-plans", "CORE"] });
    });
    await screen.findByRole("heading", { name: "Page not found" }, { timeout: 1500 });
    expect(screen.queryByRole("heading", { name: "Core" })).not.toBeInTheDocument();
    expect(screen.queryByRole("table", { name: "Finished issues" })).not.toBeInTheDocument();
    expect(reads).toBe(2);
  } finally {
    heldRetry.resolve();
    page.restore();
  }
});

test("Finished opens a newly readable project missing from the warm directory", async () => {
  answerRequests(
    http.get("/api/v2/projects/CORE/plans", () =>
      Response.json({ items: [], limit: 50, offset: 0, total: 0 })
    )
  );
  const client = new QueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });
  client.setQueryData(["projects"], []);
  const page = renderPage(
    "/projects/CORE/finished",
    undefined,
    "alice",
    0,
    [],
    "full",
    undefined,
    client
  );
  try {
    await screen.findByRole("heading", { name: "Core" }, { timeout: 1500 });
    await screen.findByRole("table", { name: "Finished issues" });
  } finally {
    page.restore();
  }
});

const coreAccess = {
  project: "CORE",
  owner: "owner@example.com",
  visibility: "public",
  people: ["guest@example.com"],
  groups: [],
  slack_channels: [],
  slack_channels_changed_at: null,
  not_signed_in: [],
};

test.each([
  { login: "owner@example.com", seesSwitch: true },
  { login: "admin@example.com", seesSwitch: true },
  { login: "full@example.com", seesSwitch: false },
  { login: "guest@example.com", seesSwitch: false },
])("Access visibility control for $login", async ({ login, seesSwitch }) => {
  let memberReads = 0;
  answerRequests(
    http.get("/api/v2/projects/CORE/access", () => Response.json(coreAccess)),
    http.get("/api/v2/members", () => {
      memberReads += 1;
      return Response.json(
        { code: "ADMIN_REQUIRED", error: "Administrator required" },
        { status: 403 }
      );
    })
  );
  const page = renderPage("/projects/CORE/issues", undefined, login);
  try {
    const user = userEvent.setup();
    await user.click(await screen.findByRole("tab", { name: "Access" }));
    expect(screen.getByTestId("location").textContent).toBe("/projects/CORE/access");
    await screen.findByText("guest@example.com");
    if (seesSwitch) {
      expect(await screen.findByRole("switch", { name: "Private project" })).not.toBeChecked();
    } else {
      expect(screen.queryByRole("switch", { name: "Private project" })).not.toBeInTheDocument();
    }
    await waitFor(() => expect(page.queryClient.isFetching()).toBe(0));
    expect(memberReads).toBe(0);
  } finally {
    page.restore();
  }
});

test("Access reports the private switch refusal without changing the displayed visibility", async () => {
  const attempted: unknown[] = [];
  answerRequests(
    http.get("/api/v2/projects/CORE/access", () => Response.json(coreAccess)),
    http.put("/api/v2/projects/CORE/access", async ({ request }) => {
      attempted.push(await request.json());
      return Response.json(
        {
          code: "PRIVATE_SWITCH_UNAVAILABLE",
          error: "a switch to private is not yet available in this release",
        },
        { status: 409 }
      );
    })
  );
  const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
  try {
    const user = userEvent.setup();
    const visibility = await screen.findByRole("switch", { name: "Private project" });
    await user.click(visibility);
    expect(await screen.findByRole("alert")).toHaveTextContent(
      /this project cannot be made private yet/i
    );
    expect(visibility).not.toBeChecked();
    expect(attempted).toEqual([{ visibility: "private" }]);
  } finally {
    page.restore();
  }
});

test("the private switch is held while its write is out, and a second press sends nothing", async () => {
  const saved = Promise.withResolvers<void>();
  const sent: unknown[] = [];
  let record = coreAccess;
  answerRequests(
    http.get("/api/v2/projects/CORE/access", () => Response.json(record)),
    http.put("/api/v2/projects/CORE/access", async ({ request }) => {
      sent.push(await request.json());
      await saved.promise;
      record = { ...record, visibility: "private" };
      return Response.json(record);
    })
  );
  const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
  try {
    const visibility = await screen.findByRole("switch", { name: "Private project" });
    expect(screen.getByText("Visibility: Public")).toBeInTheDocument();
    expect(visibility.getAttribute("aria-disabled")).toBeNull();
    await pressHeld(userEvent.setup(), visibility, {
      name: "the private switch",
      sent: () => sent.length,
    });
    saved.resolve();
    expect(await screen.findByText("Visibility: Private")).toBeInTheDocument();
    expect(visibility).toBeChecked();
    expect(visibility.getAttribute("aria-disabled")).toBeNull();
    expect(sent).toEqual([{ visibility: "private" }]);
  } finally {
    saved.resolve();
    page.restore();
  }
});

test.each([
  {
    after: () =>
      Response.json({ code: "UNAVAILABLE", error: "Access could not be read" }, { status: 503 }),
    focused: () => screen.getByRole("button", { name: "Retry" }),
    how: "fails and its error replaces the panel",
    shows: () => screen.findByText("Access could not be read"),
  },
  {
    after: () =>
      Response.json({ code: "READ_REFUSED", error: "Access is not for you" }, { status: 400 }),
    focused: () => screen.getByRole("tab", { name: "Access" }),
    how: "is refused and its error replaces the panel",
    shows: () => screen.findByText("Access is not for you"),
  },
  {
    after: () => Response.json({ ...coreAccess, owner: "new@example.com", visibility: "private" }),
    focused: () => screen.getByRole("tab", { name: "Access" }),
    how: "shows another owner",
    shows: () => screen.findByText("new@example.com"),
  },
])(
  "the private switch hands the focus on when the read after its write $how",
  async ({ after, focused, shows }) => {
    const saved = Promise.withResolvers<void>();
    let written = false;
    answerRequests(
      http.get("/api/v2/projects/CORE/access", () =>
        written ? after() : Response.json(coreAccess)
      ),
      http.put("/api/v2/projects/CORE/access", async () => {
        await saved.promise;
        written = true;
        return Response.json({ ...coreAccess, visibility: "private" });
      })
    );
    const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
    try {
      const user = userEvent.setup();
      const visibility = await screen.findByRole("switch", { name: "Private project" });
      act(() => visibility.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(visibility).toHaveAttribute("aria-disabled", "true"));
      expect(visibility).toHaveFocus();
      saved.resolve();
      expect(await shows()).toBeInTheDocument();
      expect(visibility).not.toBeInTheDocument();
      await waitFor(() => expect(focused()).toHaveFocus());
    } finally {
      saved.resolve();
      page.restore();
    }
  }
);

test("the switch makes a project private and public again", async () => {
  const sent: unknown[] = [];
  let record = coreAccess;
  answerRequests(
    http.get("/api/v2/projects/CORE/access", () => Response.json(record)),
    http.put("/api/v2/projects/CORE/access", async ({ request }) => {
      const change = (await request.json()) as { visibility: string };
      sent.push(change);
      record = { ...record, ...change };
      return Response.json(record);
    })
  );
  const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
  try {
    const user = userEvent.setup();
    const visibility = await screen.findByRole("switch", { name: "Private project" });
    expect(visibility).not.toBeChecked();
    await user.click(visibility);
    expect(await screen.findByText("Visibility: Private")).toBeInTheDocument();
    expect(visibility).toBeChecked();
    await user.click(visibility);
    const question = await screen.findByRole("dialog", { name: "Make CORE public?" });
    expect(question).toHaveTextContent("Everybody can then read it.");
    await waitFor(() =>
      expect(within(question).getByRole("button", { name: "Cancel" })).toHaveFocus()
    );
    expect(sent).toEqual([{ visibility: "private" }]);
    await user.click(within(question).getByRole("button", { name: "Make public" }));
    expect(await screen.findByText("Visibility: Public")).toBeInTheDocument();
    expect(visibility).not.toBeChecked();
    expect(visibility).toHaveFocus();
    expect(sent).toEqual([{ visibility: "private" }, { visibility: "public" }]);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    page.restore();
  }
});

test.each([
  {
    leave: (user: UserEvent) => user.click(screen.getByRole("button", { name: "Cancel" })),
    way: "Cancel",
  },
  { leave: (user: UserEvent) => user.keyboard("{Escape}"), way: "Escape" },
  { leave: (user: UserEvent) => user.keyboard("{Enter}"), way: "a second Enter" },
  { leave: (user: UserEvent) => user.keyboard(" "), way: "a second Space" },
])(
  "$way at the question before public sends nothing and goes back to the switch",
  async ({ leave }) => {
    const sent: unknown[] = [];
    answerRequests(
      http.get("/api/v2/projects/CORE/access", () =>
        Response.json({ ...coreAccess, visibility: "private" })
      ),
      http.put("/api/v2/projects/CORE/access", async ({ request }) => {
        sent.push(await request.json());
        return Response.json({ ...coreAccess, visibility: "public" });
      })
    );
    const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
    try {
      const user = userEvent.setup();
      const visibility = await screen.findByRole("switch", { name: "Private project" });
      act(() => visibility.focus());
      await user.keyboard("{Enter}");
      expect(await screen.findByRole("dialog", { name: "Make CORE public?" })).toBeInTheDocument();
      await afterFrameAndTasks();
      await leave(user);
      await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
      await afterFrameAndTasks();
      expect(visibility).toHaveFocus();
      expect(visibility).toBeChecked();
      expect(visibility).not.toHaveAttribute("aria-disabled");
      expect(sent).toEqual([]);
    } finally {
      page.restore();
    }
  }
);

test("Access says beside Private that Envoy has not confirmed it, for as long as the project is private", async () => {
  const sent: unknown[] = [];
  let record = coreAccess;
  const eventRead = Promise.withResolvers<void>();
  answerRequests(
    http.get("/api/v2/projects/CORE/access", () => Response.json(record)),
    http.put("/api/v2/projects/CORE/access", async ({ request }) => {
      sent.push(await request.json());
      record = { ...record, visibility: "private" };
      await eventRead.promise;
      return Response.json(
        { code: "PRIVATE_LIST_BEHIND", error: "not on the list" },
        { status: 409 }
      );
    })
  );
  const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
  const readAgain = () =>
    act(() =>
      page.queryClient.invalidateQueries({ queryKey: projectAccessQuery("CORE").queryKey })
    );
  try {
    const user = userEvent.setup();
    const visibility = await screen.findByRole("switch", { name: "Private project" });
    const words =
      "The project is private in Dispatch. Envoy has not confirmed yet that it holds the project's messages back. Dispatch keeps trying.";
    await user.click(visibility);
    await waitFor(() => expect(sent).toHaveLength(1));
    await readAgain();
    expect(await screen.findByText("Visibility: Private")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    await act(async () => eventRead.resolve());
    expect(await screen.findByRole("alert")).toHaveTextContent(words);
    expect(visibility).toBeChecked();
    await user.click(visibility);
    const question = await screen.findByRole("dialog", { name: "Make CORE public?" });
    await user.click(within(question).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(sent).toHaveLength(1);
    expect(screen.getByRole("alert")).toHaveTextContent(words);
    record = { ...record, visibility: "public" };
    await readAgain();
    await waitFor(() => expect(screen.queryByRole("alert")).not.toBeInTheDocument());
    expect(visibility).not.toBeChecked();
    await user.click(visibility);
    expect(await screen.findByRole("alert")).toHaveTextContent(words);
    expect(visibility).toBeChecked();
    expect(sent).toEqual([{ visibility: "private" }, { visibility: "private" }]);
  } finally {
    page.restore();
  }
});

interface ResentChange {
  readonly change: string;
  readonly first: () => HTMLElement;
  readonly newer: Partial<typeof coreAccess>;
  readonly shows: () => HTMLElement | null;
  readonly written: Partial<typeof coreAccess>;
}

const resentChanges: ResentChange[] = [
  {
    change: "switch to private",
    first: () => screen.getByRole("switch", { name: "Private project" }),
    newer: { people: ["later@example.com"], visibility: "public" },
    shows: () => screen.queryByText("Visibility: Public"),
    written: { visibility: "private" },
  },
  {
    change: "Remove",
    first: () => screen.getByRole("button", { name: "Remove guest@example.com" }),
    newer: { people: ["guest@example.com", "later@example.com"] },
    shows: () => screen.queryByRole("button", { name: "Remove guest@example.com" }),
    written: { people: [] },
  },
];

test.each(resentChanges)(
  "a $change whose answer was lost goes again under its key, and the page ends on the newer change made since",
  async ({ first, newer, shows, written }) => {
    let record = coreAccess;
    const answers = new Map<string | null, typeof coreAccess>();
    const sent: (string | null)[] = [];
    const write = ({ request }: { request: Request }) => {
      const key = request.headers.get("Idempotency-Key");
      sent.push(key);
      const kept = answers.get(key);
      if (kept !== undefined) return Response.json(kept);
      answers.set(key, { ...record, ...written });
      record = { ...record, ...written, ...newer };
      return Response.error();
    };
    answerRequests(
      http.get("/api/v2/projects/CORE/access", () => Response.json(record)),
      http.put("/api/v2/projects/CORE/access", write),
      http.delete("/api/v2/projects/CORE/access/persons/:email", write)
    );
    const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
    try {
      await screen.findByRole("switch", { name: "Private project" });
      await userEvent.setup().click(first());
      await waitFor(() => expect(sent).toHaveLength(2));
      expect(await screen.findByText("later@example.com")).toBeInTheDocument();
      await waitFor(() => expect(page.queryClient.isMutating()).toBe(0));
      expect(shows()).toBeInTheDocument();
      expect(sent[0]).not.toBeNull();
      expect(sent[1]).toBe(sent[0] ?? null);
    } finally {
      page.restore();
    }
  }
);

test.each([
  { at: "its tab", projects: undefined },
  { at: "a private project's page of its own", projects: [] as never[] },
])(
  "Access on $at says that its script loads, and one that fails offers a Retry that draws it",
  async ({ projects }) => {
    answerRequests(http.get("/api/v2/projects/CORE/access", () => Response.json(coreAccess)));
    const parts = await accessLoader.importAccessPanel();
    resetAccessPanel();
    const asks: ReturnType<typeof Promise.withResolvers<accessLoader.AccessPanelParts>>[] = [];
    const load = spyOn(accessLoader, "importAccessPanel").mockImplementation(() => {
      const ask = Promise.withResolvers<accessLoader.AccessPanelParts>();
      asks.push(ask);
      return ask.promise;
    });
    const page = renderPage("/projects/CORE/access", projects, coreAccess.owner);
    try {
      expect(await screen.findByText("Loading project access…")).toHaveAttribute("role", "status");
      expect(asks).toHaveLength(1);
      await act(async () => asks[0]?.reject(new TypeError("Failed to fetch")));
      const failure = await screen.findByRole("alert");
      expect(failure).toHaveTextContent("Could not load project access.");
      expect(screen.queryByText("Loading project access…")).not.toBeInTheDocument();

      const retry = within(failure).getByRole<HTMLButtonElement>("button", { name: "Retry" });
      await userEvent.setup().click(retry);
      expect(asks).toHaveLength(2);
      expect(heldNotDisabled(retry, "Retry")).toBe(true);
      expect(retry).toHaveFocus();
      await act(async () => asks[1]?.resolve(parts));
      expect(await screen.findByRole("switch", { name: "Private project" })).toBeInTheDocument();
      expect(screen.queryByRole("alert")).not.toBeInTheDocument();
      expect(document.body).not.toHaveFocus();
    } finally {
      page.restore();
      load.mockRestore();
      resetAccessPanel();
      await loadAccessPanel();
    }
  }
);

test("an administrator opens a private project's access record without seeing its content tabs", async () => {
  answerRequests(
    http.get("/api/v2/projects/CORE/access", () =>
      Response.json({ ...coreAccess, visibility: "private" })
    )
  );
  const page = renderPage("/projects/CORE/access", [], "admin@example.com");
  try {
    expect(await screen.findByRole("switch", { name: "Private project" })).toBeChecked();
    expect(screen.getByText("Private project")).toBeInTheDocument();
    expect(screen.getByText("Visibility: Private")).toBeInTheDocument();
    expect(screen.queryByRole("tablist")).not.toBeInTheDocument();
    expect(document.title).toBe("CORE access · Dispatch");
  } finally {
    page.restore();
  }
});

test("a hidden or nonexistent project has the same not-found Access page", async () => {
  const asked: string[] = [];
  answerRequests(
    http.get("/api/v2/projects/:key/access", ({ params }) => {
      const key = String(params.key);
      asked.push(key);
      return Response.json(
        { code: "PROJECT_NOT_FOUND", error: `Access refused for ${key}` },
        { status: 404 }
      );
    })
  );
  const views: string[] = [];
  for (const project of ["CORE", "MISSING"]) {
    const page = renderPage(`/projects/${project}/access`, [], "full@example.com");
    try {
      await waitFor(() => expect(asked).toContain(project));
      const heading = await screen.findByRole("heading", { name: "Page not found" });
      views.push(heading.closest("section")?.textContent ?? "");
      expect(screen.queryByRole("tablist")).not.toBeInTheDocument();
    } finally {
      page.restore();
    }
  }
  expect(views[0]).toBe(views[1]);
});

test.each([429, 500])("Access retries an identity read returning %i", async (status) => {
  let available = false;
  answerRequests(
    http.get("/api/v2/projects/CORE/access", () =>
      Response.json({ ...coreAccess, owner: "", people: [], groups: ["operators"] })
    )
  );
  const page = renderPage(
    "/projects/CORE/access",
    undefined,
    "admin@example.com",
    0,
    [],
    "full",
    () => {
      if (!available) throw new ApiError(status, { code: "UNAVAILABLE", error: "Unavailable" });
    }
  );
  try {
    const error = await screen.findByRole("alert");
    expect(screen.getByText("Owner: No owner")).toBeInTheDocument();
    expect(error).toHaveTextContent("Could not check project access permissions.");
    expect(screen.queryByText("operators")).not.toBeInTheDocument();
    expect(screen.queryByRole("switch")).not.toBeInTheDocument();
    available = true;
    await userEvent.setup().click(within(error).getByRole("button", { name: "Retry" }));
    expect(await screen.findByRole("switch")).toBeInTheDocument();
    expect(await screen.findByText("operators")).toBeInTheDocument();
  } finally {
    page.restore();
  }
});

test("the members query does not retry a membership refusal", async () => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: queryRetry, retryDelay: 0 } },
  });
  const refusal = new ApiError(403, { code: "ADMIN_REQUIRED", error: "Administrator required" });
  const listMembers = spyOn(api, "listMembers").mockRejectedValue(refusal);
  try {
    await expect(client.fetchQuery(membersQuery(1))).rejects.toBe(refusal);
    expect(listMembers).toHaveBeenCalledTimes(1);
  } finally {
    client.clear();
    listMembers.mockRestore();
  }
});

test("a restricted owner does not see project edit controls", async () => {
  answerRequests(http.get("/api/v2/projects/CORE/access", () => Response.json(coreAccess)));
  const page = renderPage(
    "/projects/CORE/access",
    undefined,
    coreAccess.owner,
    0,
    [],
    "restricted"
  );
  try {
    await screen.findByText(coreAccess.owner);
    await waitFor(() => expect(page.queryClient.isFetching()).toBe(0));
    expect(screen.queryByRole("switch")).not.toBeInTheDocument();
    const people = within(screen.getByRole("region", { name: "People on the access list" }));
    expect(people.queryByRole("listitem")).not.toBeInTheDocument();
    expect(people.queryByText("No people on the access list.")).not.toBeInTheDocument();
  } finally {
    page.restore();
  }
});

test("a limited member's Access page lists only themself and the owner", async () => {
  const guest = "guest@example.com";
  const other = "other@example.com";
  const record = {
    ...coreAccess,
    owner: coreAccess.owner.toUpperCase(),
    people: [coreAccess.owner, guest, other],
    groups: ["operators"],
    not_signed_in: [other, guest],
  };
  let memberReads = 0;
  answerRequests(
    http.get("/api/v2/projects/CORE/access", () => Response.json(record)),
    http.get("/api/v2/members", () => {
      memberReads += 1;
      return Response.json(
        { code: "ADMIN_REQUIRED", error: "Administrator required" },
        { status: 403 }
      );
    })
  );
  const identity = Promise.withResolvers<void>();
  const page = renderPage(
    "/projects/CORE/access",
    undefined,
    guest,
    0,
    [],
    "restricted",
    () => identity.promise
  );
  try {
    await screen.findByRole("region", { name: "People on the access list" });
    expect(screen.queryByText(other)).not.toBeInTheDocument();
    expect(screen.queryByText("operators")).not.toBeInTheDocument();
    identity.resolve();
    await screen.findByText(guest);
    await waitFor(() => expect(page.queryClient.isFetching()).toBe(0));
    expect(memberReads).toBe(0);
    const people = within(screen.getByRole("region", { name: "People on the access list" }));
    expect(people.queryByText(other)).not.toBeInTheDocument();
    expect(people.getByText(coreAccess.owner)).toBeInTheDocument();
    expect(people.getByText(guest)).toBeInTheDocument();
    expect(people.queryByText("Not signed in yet")).not.toBeInTheDocument();
    expect(screen.queryByText("operators")).not.toBeInTheDocument();
    expect(
      screen.queryByRole("region", { name: "Groups on the access list" })
    ).not.toBeInTheDocument();
  } finally {
    identity.resolve();
    page.restore();
  }
});

test.each<{ answer: string; error: ApiError; offers: string[] }>([
  {
    answer: "a 403",
    error: new ApiError(403, { code: "FORBIDDEN", error: "Forbidden" }),
    offers: [],
  },
  {
    answer: "the 404 of a route that a release still brings",
    error: notOfferedYetError(),
    offers: ["Retry"],
  },
])(
  "Access explains why the list is hidden when identity returns $answer",
  async ({ error, offers }) => {
    answerRequests(http.get("/api/v2/projects/CORE/access", () => Response.json(coreAccess)));
    const identity = Promise.withResolvers<void>();
    const page = renderPage(
      "/projects/CORE/access",
      undefined,
      coreAccess.owner,
      0,
      [],
      "full",
      () => identity.promise
    );
    try {
      const people = within(
        await screen.findByRole("region", { name: "People on the access list" })
      );
      identity.reject(error);
      const alert = await screen.findByRole("alert");
      expect(alert).toHaveTextContent("Could not check project access permissions.");
      expect(
        within(alert)
          .queryAllByRole("button")
          .map((button) => button.textContent)
      ).toEqual(offers);
      expect(people.queryByRole("listitem")).not.toBeInTheDocument();
    } finally {
      identity.resolve();
      page.restore();
    }
  }
);

test("removing a person gives focus to the access list heading", async () => {
  let record = coreAccess;
  answerRequests(
    http.get("/api/v2/projects/CORE/access", () => Response.json(record)),
    http.delete("/api/v2/projects/CORE/access/persons/:email", () => {
      record = { ...coreAccess, people: [] };
      return Response.json(record);
    })
  );
  const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
  try {
    await userEvent
      .setup()
      .click(await screen.findByRole("button", { name: "Remove guest@example.com" }));
    await screen.findByText("No people on the access list.");
    expect(screen.getByRole("heading", { name: "People on the access list" })).toHaveFocus();
  } finally {
    page.restore();
  }
});

test("while an access change is out, the Remove that sent it keeps the focus and no button of the panel sends another", async () => {
  const user = userEvent.setup();
  const saved = Promise.withResolvers<void>();
  const sent: string[] = [];
  let record = coreAccess;
  answerRequests(
    http.get("/api/v2/projects/CORE/access", () => Response.json(record)),
    http.delete("/api/v2/projects/CORE/access/persons/:email", async ({ request }) => {
      sent.push(`${request.method} ${new URL(request.url).pathname}`);
      await saved.promise;
      record = { ...coreAccess, people: [] };
      return Response.json(record);
    })
  );
  const listUsers = signedIn("new@example.com");
  const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
  try {
    const remove = await screen.findByRole("button", { name: "Remove guest@example.com" });
    await pressHeld(user, remove, { name: "Remove", sent: () => sent.length });
    expect(remove).toHaveAttribute("aria-busy", "true");
    const transfer = screen.getByRole<HTMLButtonElement>("button", { name: "Choose new owner" });
    expect(heldNotDisabled(transfer, "Choose new owner")).toBe(true);
    await user.click(transfer);
    expect(screen.queryByRole("listbox")).toBeNull();
    expect(sent).toHaveLength(1);
    saved.resolve();
    await screen.findByText("No people on the access list.");
  } finally {
    saved.resolve();
    page.restore();
    listUsers.mockRestore();
  }
});

test("an access change that lost its answer and was then refused before Dispatch read its key says that it may have been saved", async () => {
  let tries = 0;
  answerRequests(
    http.get("/api/v2/projects/CORE/access", () => Response.json(coreAccess)),
    http.delete("/api/v2/projects/CORE/access/persons/:email", () => {
      tries += 1;
      if (tries === 1) return Response.error();
      return Response.json(
        { code: "FORBIDDEN", error: "This attempt was forbidden" },
        { status: 403 }
      );
    })
  );
  const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
  try {
    await userEvent
      .setup()
      .click(await screen.findByRole("button", { name: "Remove guest@example.com" }));
    const doubt = stoppedWriteNote("the access change", "saved", {
      anew: "Making the change again is a new write, so check first that nobody has made a newer change.",
      stopped: refusedBeforeKey(),
    });
    expect(
      await screen.findByText(doubt, { exact: false }, { timeout: 5_000 })
    ).toBeInTheDocument();
    expect(tries).toBe(2);
  } finally {
    page.restore();
  }
});

function signedIn(...logins: string[]) {
  return spyOn(api, "listUsers").mockResolvedValue(logins.map((login) => ({ login })));
}

interface Refusal {
  readonly code: string;
  readonly error: string;
  readonly status?: number;
}

interface HeldChange {
  readonly change: string;
  readonly answer: (refusal?: Refusal) => void;
}

interface HeldAccess {
  readonly answer: (at: number, refusal?: Refusal) => Promise<void>;
  readonly answerReads: () => Promise<void>;
  readonly changes: () => string[];
  readonly holdReads: () => void;
  readonly readsOut: () => number;
  readonly release: () => void;
}

function heldAccess(first = coreAccess): HeldAccess {
  let record = first;
  const out: HeldChange[] = [];
  const reads = Promise.withResolvers<void>();
  let holdingReads = false;
  let readsOut = 0;
  const hold =
    (after: (people: string[], email: string) => string[]) =>
    async ({ params, request }: { params: Record<string, unknown>; request: Request }) => {
      const email = String(params.email);
      const answered = Promise.withResolvers<Refusal | undefined>();
      out.push({ answer: answered.resolve, change: `${request.method} ${email}` });
      const refusal = await answered.promise;
      if (refusal !== undefined) {
        const { status = 409, ...body } = refusal;
        return Response.json(body, { status });
      }
      record = { ...record, people: after(record.people, email).sort() };
      return Response.json(record);
    };
  answerRequests(
    http.get("/api/v2/projects/CORE/access", async () => {
      if (holdingReads) {
        readsOut += 1;
        await reads.promise;
      }
      return Response.json(record);
    }),
    http.put(
      "/api/v2/projects/CORE/access/persons/:email",
      hold((people, email) => [...new Set([...people, email])])
    ),
    http.delete(
      "/api/v2/projects/CORE/access/persons/:email",
      hold((people, email) => people.filter((person) => person !== email))
    )
  );
  const answer = async (at: number, refusal?: Refusal) => {
    await waitFor(() => expect(out.length).toBeGreaterThan(at));
    await act(async () => out[at]?.answer(refusal));
  };
  return {
    answer,
    answerReads: () => act(async () => reads.resolve()),
    changes: () => out.map(({ change }) => change),
    holdReads: () => {
      holdingReads = true;
    },
    readsOut: () => readsOut,
    release: () => {
      reads.resolve();
      for (const change of out) change.answer();
    },
  };
}

async function openAddPeople(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByRole("button", { name: "Add people" }));
  const list = await screen.findByRole("listbox", { name: "People on the access list options" });
  await within(list).findAllByRole("option");
  const ticked = () =>
    within(list)
      .queryAllByRole("option", { selected: true })
      .map((row) => row.textContent?.replace("✓", ""));
  const row = (name: string) => within(list).getByRole("option", { name });
  return { list, row, ticked };
}

const onTheList = () =>
  within(screen.getByRole("region", { name: "People on the access list" }))
    .queryAllByRole("listitem")
    .map((row) => row.querySelector("p")?.textContent);

test.each([
  ["with a copy of its first answer", () => Response.json({ ...coreAccess, people: [] })],
  [
    "that it was made",
    () => Response.json({ code: "KEY_COMMITTED", error: "made" }, { status: 409 }),
  ],
] as const)(
  "an access change sent again under its key and answered %s shows the list as it is now",
  async (_answered, answer) => {
    const keys: (string | null)[] = [];
    let record = coreAccess;
    answerRequests(
      http.get("/api/v2/projects/CORE/access", () => Response.json(record)),
      http.delete("/api/v2/projects/CORE/access/persons/:email", ({ request }) => {
        keys.push(request.headers.get("Idempotency-Key"));
        if (keys.length > 1) return answer();
        record = { ...coreAccess, people: ["since@example.com"] };
        return Response.error();
      })
    );
    const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
    try {
      await userEvent
        .setup()
        .click(await screen.findByRole("button", { name: "Remove guest@example.com" }));
      await waitFor(() => expect(keys).toHaveLength(2), { timeout: 5_000 });
      await waitFor(() => expect(onTheList()).toEqual(["since@example.com"]));
      expect(keys).toEqual([expect.any(String), keys[0] ?? null]);
    } finally {
      page.restore();
    }
  }
);

test("a Remove whose answer was lost and whose repeat finds no project says the doubt and that answer, and the person stays listed", async () => {
  const keys: (string | null)[] = [];
  answerRequests(
    http.get("/api/v2/projects/CORE/access", () => Response.json(coreAccess)),
    http.delete("/api/v2/projects/CORE/access/persons/:email", ({ request }) => {
      keys.push(request.headers.get("Idempotency-Key"));
      if (keys.length === 1) return Response.error();
      return Response.json(
        { code: "PROJECT_NOT_FOUND", error: "no project CORE" },
        { status: 404 }
      );
    })
  );
  const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
  try {
    await userEvent
      .setup()
      .click(await screen.findByRole("button", { name: "Remove guest@example.com" }));
    await waitFor(() => expect(keys).toHaveLength(2), { timeout: 5_000 });
    await waitFor(() => expect(page.queryClient.isMutating()).toBe(0));
    expect(screen.queryAllByRole("alert").map(({ textContent }) => textContent)).toEqual([
      "Remove guest@example.com from CORE access: Dispatch has not confirmed the access change: " +
        'it may have been saved. Dispatch\'s last answer: "no project CORE". Making the change ' +
        "again is a new write, so check first that nobody has made a newer change.",
    ]);
    expect(onTheList()).toEqual(["guest@example.com"]);
    expect(keys).toEqual([expect.any(String), keys[0] ?? null]);
  } finally {
    page.restore();
  }
});

test("an access change that nobody confirmed says so, and what making it again does", async () => {
  answerRequests(http.get("/api/v2/projects/CORE/access", () => Response.json(coreAccess)));
  const send = spyOn(api, "send").mockRejectedValue(new SendStoppedError());
  const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
  try {
    await userEvent
      .setup()
      .click(await screen.findByRole("button", { name: "Remove guest@example.com" }));
    expect((await screen.findByRole("alert")).textContent).toBe(
      "Remove guest@example.com from CORE access: Dispatch has not confirmed the access change: " +
        "it may have been saved. Making the change again is a new write, so check first that " +
        "nobody has made a newer change."
    );
  } finally {
    page.restore();
    send.mockRestore();
  }
});

test("people ticked while an access change is out wait their turn, and each stays ticked", async () => {
  const user = userEvent.setup();
  const access = heldAccess();
  const listUsers = signedIn(
    "alan@example.com",
    "barbara@example.com",
    "donald@example.com",
    "guest@example.com",
    coreAccess.owner
  );
  const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
  try {
    const { list, row, ticked } = await openAddPeople(user);
    expect(rows(list)).toEqual([
      "alan@example.com",
      "barbara@example.com",
      "donald@example.com",
      "✓guest@example.com",
    ]);
    for (const name of ["alan@example.com", "donald@example.com", "barbara@example.com"]) {
      await user.click(row(name));
    }
    const everyone = [
      "alan@example.com",
      "barbara@example.com",
      "donald@example.com",
      "guest@example.com",
    ];
    await waitFor(() => expect(ticked()).toEqual(everyone));
    expect(access.changes()).toEqual(["PUT alan@example.com"]);
    await access.answer(0);
    await access.answer(1);
    expect(ticked()).toEqual(everyone);
    await access.answer(2);
    await waitFor(() => expect(onTheList()).toEqual(everyone));
    expect(ticked()).toEqual(everyone);
    expect(access.changes()).toEqual([
      "PUT alan@example.com",
      "PUT donald@example.com",
      "PUT barbara@example.com",
    ]);

    await user.click(row("donald@example.com"));
    await access.answer(3);
    const rest = everyone.filter((email) => email !== "donald@example.com");
    await waitFor(() => expect(onTheList()).toEqual(rest));
    expect(ticked()).toEqual(rest);
    expect(access.changes().slice(3)).toEqual(["DELETE donald@example.com"]);
  } finally {
    access.release();
    page.restore();
    listUsers.mockRestore();
  }
});

test("after a reload the access ticks follow recovered writes in order and a queued tick can be reversed", async () => {
  const user = userEvent.setup();
  const access = heldAccess();
  const listUsers = signedIn("alan@example.com", "barbara@example.com");
  let page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
  try {
    const first = await openAddPeople(user);
    await user.click(first.row("alan@example.com"));
    await user.click(first.row("barbara@example.com"));
    expect(first.ticked()).toEqual([
      "alan@example.com",
      "barbara@example.com",
      "guest@example.com",
    ]);
    const oldWrites = writesOf(page.queryClient);
    reloadKeepingWrites(() => {
      page.restore();
      oldWrites.clear();
    });
    page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
    await act(async () => writesOf(page.queryClient).resume(coreAccess.owner));
    await waitFor(() => expect(access.changes()).toHaveLength(2));
    const again = await openAddPeople(user);
    expect(again.ticked()).toEqual([
      "alan@example.com",
      "barbara@example.com",
      "guest@example.com",
    ]);
    await user.click(again.row("barbara@example.com"));
    expect(again.ticked()).toEqual(["alan@example.com", "guest@example.com"]);
    await access.answer(0);
    await access.answer(1);
    await access.answer(2);
    await access.answer(3);
    await waitFor(() => expect(onTheList()).toEqual(["alan@example.com", "guest@example.com"]));
    expect(again.ticked()).toEqual(["alan@example.com", "guest@example.com"]);
    expect(access.changes()).toEqual([
      "PUT alan@example.com",
      "PUT alan@example.com",
      "PUT barbara@example.com",
      "DELETE barbara@example.com",
    ]);
  } finally {
    access.release();
    page.restore();
    listUsers.mockRestore();
  }
});

interface KeptChange {
  readonly answered?: Refusal;
  readonly change: string;
  readonly closed?: true;
  readonly person: string;
  readonly refusal: Refusal;
  readonly reversed: string;
  readonly saved: string[];
}

const keptAdd: KeptChange = {
  change: "Add",
  person: "alan@example.com",
  refusal: { code: "ACCESS_LIST_FULL", error: "the list holds 500 people" },
  reversed: "DELETE alan@example.com",
  saved: ["alan@example.com", "guest@example.com"],
};

const keptRemove: KeptChange = {
  change: "Remove",
  person: "guest@example.com",
  refusal: { code: "MACHINE_LOGIN_APPROVAL_IN_FLIGHT", error: "an approval is being sent" },
  reversed: "PUT guest@example.com",
  saved: [],
};

const removeAnsweredGone: KeptChange = {
  ...keptRemove,
  answered: { code: IDEMPOTENCY_KEY_COMMITTED, error: "the first request was saved" },
  change: "Remove answered with no record,",
};

const keptChanges = [keptAdd, keptRemove, removeAnsweredGone].flatMap((kept): KeptChange[] => [
  kept,
  { ...kept, change: `${kept.change} saved with Access closed,`, closed: true },
]);

async function landThenReverseBeforeTheRead(
  user: UserEvent,
  access: HeldAccess,
  client: QueryClient,
  { answered, closed, person, reversed, saved }: KeptChange
) {
  const before = await openAddPeople(user);
  const { queryKey } = projectAccessQuery("CORE");
  await waitFor(() => expect(client.isFetching({ queryKey })).toBe(0));
  expect(before.ticked()).toEqual(saved);
  const sent = access.changes().length;
  if (closed) {
    await user.click(screen.getByRole("tab", { name: "Issues" }));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Add people" })).toBeNull());
    await access.answer(sent - 1, answered);
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    access.holdReads();
    await user.click(screen.getByRole("tab", { name: "Access" }));
  } else {
    access.holdReads();
    await access.answer(sent - 1, answered);
  }
  await waitFor(() => expect(access.readsOut()).toBeGreaterThan(0));
  const { row, ticked } = closed ? await openAddPeople(user) : before;
  expect(ticked()).toEqual(saved);

  await user.click(row(person));
  await waitFor(() => expect(access.changes().slice(sent)).toEqual([reversed]));
  expect(ticked()).toEqual(coreAccess.people);
  await access.answer(sent);
  await access.answerReads();
  await waitFor(() => expect(onTheList()).toEqual(coreAccess.people));
  expect(ticked()).toEqual(coreAccess.people);
}

test.each(keptChanges)(
  "$change recovered after a reload stays as saved, and can be reversed, before the next access read answers",
  async (kept) => {
    const user = userEvent.setup();
    const access = heldAccess();
    const listUsers = signedIn("alan@example.com", "guest@example.com");
    let page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
    try {
      const { row } = await openAddPeople(user);
      await user.click(row(kept.person));
      await waitFor(() => expect(access.changes()).toHaveLength(1));
      const oldWrites = writesOf(page.queryClient);
      reloadKeepingWrites(() => {
        page.restore();
        oldWrites.clear();
      });
      page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
      await act(async () => writesOf(page.queryClient).resume(coreAccess.owner));
      await waitFor(() => expect(access.changes()).toHaveLength(2));
      await landThenReverseBeforeTheRead(user, access, page.queryClient, kept);
    } finally {
      access.release();
      page.restore();
      listUsers.mockRestore();
    }
  }
);

test.each(keptChanges.filter(({ answered }) => answered === undefined))(
  "$change retried from Pending changes stays as saved, and can be reversed, before the next access read answers",
  async (kept) => {
    const user = userEvent.setup();
    const access = heldAccess();
    const listUsers = signedIn("alan@example.com", "guest@example.com");
    const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
    const corner = render(
      <QueryClientProvider client={page.queryClient}>
        <PendingWritesIndicator />
      </QueryClientProvider>
    );
    try {
      const { row } = await openAddPeople(user);
      await user.click(row(kept.person));
      await user.click(screen.getByRole("tab", { name: "Issues" }));
      await waitFor(() => expect(screen.queryByRole("button", { name: "Add people" })).toBeNull());
      await access.answer(0, kept.refusal);
      await user.click(await within(corner.container).findByRole("button", { name: "Retry" }));
      await waitFor(() => expect(access.changes()).toHaveLength(2));
      await user.click(screen.getByRole("tab", { name: "Access" }));
      await landThenReverseBeforeTheRead(user, access, page.queryClient, kept);
    } finally {
      access.release();
      corner.unmount();
      page.restore();
      listUsers.mockRestore();
    }
  }
);

test("a direct Remove answered with no record while Access is closed reads again when reopened", async () => {
  const user = userEvent.setup();
  const resent = Promise.withResolvers<void>();
  let reads = 0;
  let sends = 0;
  let missing = false;
  const gone = { code: "PROJECT_NOT_FOUND", error: "project not found" };
  answerRequests(
    http.get("/api/v2/projects/CORE/access", () => {
      reads += 1;
      return missing ? Response.json(gone, { status: 404 }) : Response.json(coreAccess);
    }),
    http.delete("/api/v2/projects/CORE/access/persons/:email", async () => {
      sends += 1;
      if (sends === 1) return Response.error();
      await resent.promise;
      missing = true;
      return Response.json(
        { code: IDEMPOTENCY_KEY_COMMITTED, error: "the first request was saved" },
        { status: 409 }
      );
    })
  );
  const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
  page.queryClient.setQueryDefaults(projectAccessQuery("CORE").queryKey, { staleTime: 30_000 });
  try {
    await user.click(await screen.findByRole("button", { name: "Remove guest@example.com" }));
    await waitFor(() => expect(sends).toBe(2));
    await user.click(screen.getByRole("tab", { name: "Issues" }));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Add people" })).toBeNull());
    await act(async () => resent.resolve());
    await waitFor(() => expect(page.queryClient.isMutating()).toBe(0));
    expect(reads).toBe(1);
    await user.click(screen.getByRole("tab", { name: "Access" }));
    await waitFor(() => expect(reads).toBe(2));
    expect(await screen.findByRole("heading", { name: "Page not found" })).toBeInTheDocument();
  } finally {
    resent.resolve();
    page.restore();
  }
});

test("a tick that Dispatch refuses goes back and says why, while the tick after it lands", async () => {
  const user = userEvent.setup();
  const access = heldAccess();
  const listUsers = signedIn("alan@example.com", "barbara@example.com");
  const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
  try {
    const { row, ticked } = await openAddPeople(user);
    await user.click(row("alan@example.com"));
    await user.click(row("barbara@example.com"));
    await access.answer(0, { code: "ACCESS_LIST_FULL", error: "the list holds 500 people" });
    await waitFor(() => expect(ticked()).toEqual(["barbara@example.com", "guest@example.com"]));
    await access.answer(1);
    await waitFor(() => expect(onTheList()).toEqual(["barbara@example.com", "guest@example.com"]));
    expect(ticked()).toEqual(["barbara@example.com", "guest@example.com"]);
    expect(screen.getByRole("alert")).toHaveTextContent("Add alan@example.com to CORE access");
    expect(screen.getByRole("alert")).toHaveTextContent("the list holds 500 people");

    await user.click(row("alan@example.com"));
    await access.answer(2);
    await waitFor(() => expect(onTheList()).toContain("alan@example.com"));
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    access.release();
    page.restore();
    listUsers.mockRestore();
  }
});

test("ticks that wait their turn are made after the reader leaves the page, where a refused one says so in the corner", async () => {
  const user = userEvent.setup();
  const access = heldAccess();
  const listUsers = signedIn("alan@example.com", "barbara@example.com");
  const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
  const corner = render(
    <QueryClientProvider client={page.queryClient}>
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  try {
    const { row, ticked } = await openAddPeople(user);
    await user.click(row("alan@example.com"));
    await user.click(row("barbara@example.com"));
    await access.answer(0, { code: "ACCESS_LIST_FULL", error: "the list holds 500 people" });
    await access.answer(1, { code: "ACCESS_LIST_FULL", error: "the list holds 500 people" });
    await waitFor(() => expect(ticked()).toEqual(["guest@example.com"]));
    const refusal = screen.getByRole("alert");
    expect(refusal).toHaveTextContent("Add alan@example.com to CORE access");
    expect(refusal).toHaveTextContent("Add barbara@example.com to CORE access");
    await user.click(row("alan@example.com"));
    await user.click(row("barbara@example.com"));
    await user.click(screen.getByRole("tab", { name: "Issues" }));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Add people" })).toBeNull());
    await access.answer(2, { code: "ACCESS_LIST_FULL", error: "the list holds 500 people" });
    await access.answer(3, { code: "ACCESS_LIST_FULL", error: "the list holds 500 people" });
    await within(corner.container).findByText(
      "Not saved: Add alan@example.com to CORE access — the list holds 500 people"
    );
    await within(corner.container).findByText(
      "Not saved: Add barbara@example.com to CORE access — the list holds 500 people"
    );
    const barbara = within(corner.container)
      .getAllByRole("listitem")
      .find((row) => row.textContent?.includes("Add barbara@example.com to CORE access"));
    if (barbara === undefined) throw new Error("The refused Barbara grant has no row.");
    await user.click(within(barbara).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(access.changes()).toHaveLength(5));
    await user.click(screen.getByRole("tab", { name: "Access" }));
    const again = await openAddPeople(user);
    expect(again.ticked()).toEqual(["barbara@example.com", "guest@example.com"]);
    await access.answer(4);
    await waitFor(() => expect(onTheList()).toEqual(["barbara@example.com", "guest@example.com"]));
    expect(access.changes()).toEqual([
      "PUT alan@example.com",
      "PUT barbara@example.com",
      "PUT alan@example.com",
      "PUT barbara@example.com",
      "PUT barbara@example.com",
    ]);
  } finally {
    access.release();
    corner.unmount();
    page.restore();
    listUsers.mockRestore();
  }
});

test("a typed address that is not in the list is added, stays a row when it is unticked, and the owner has no row", async () => {
  const user = userEvent.setup();
  const access = heldAccess();
  const listUsers = signedIn("joann@example.com", coreAccess.owner);
  const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
  try {
    const { list, row, ticked } = await openAddPeople(user);
    const search = screen.getByRole("combobox", { name: "Search people" });
    await user.type(search, coreAccess.owner);
    expect(within(list).queryByRole("option")).toBeNull();
    await user.clear(search);
    await user.type(search, "ann@example.com");
    expect(rows(list)).toEqual(["joann@example.com", "+Add ann@example.com"]);
    await user.click(row("Add ann@example.com"));
    await waitFor(() => expect(ticked()).toEqual(["ann@example.com", "guest@example.com"]));
    await access.answer(0);
    await waitFor(() => expect(onTheList()).toEqual(["ann@example.com", "guest@example.com"]));

    await user.click(row("ann@example.com"));
    await access.answer(1);
    await waitFor(() => expect(onTheList()).toEqual(["guest@example.com"]));
    expect(rows(list)).toEqual(["ann@example.com", "✓guest@example.com", "joann@example.com"]);
    expect(access.changes()).toEqual(["PUT ann@example.com", "DELETE ann@example.com"]);
  } finally {
    access.release();
    page.restore();
    listUsers.mockRestore();
  }
});

test("an owner who is on the access list, as after a transfer, is a row that can be unticked", async () => {
  const user = userEvent.setup();
  const access = heldAccess({ ...coreAccess, people: [coreAccess.owner] });
  const listUsers = signedIn(coreAccess.owner);
  const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
  try {
    const { row } = await openAddPeople(user);
    await user.click(row(coreAccess.owner));
    await access.answer(0);
    await screen.findByText("No people on the access list.");
    expect(access.changes()).toEqual([`DELETE ${coreAccess.owner}`]);
  } finally {
    access.release();
    page.restore();
    listUsers.mockRestore();
  }
});

test("the new owner is chosen from the people who have signed in, and the transfer moves focus back to the Access heading", async () => {
  const user = userEvent.setup();
  const saved = Promise.withResolvers<void>();
  const attempted: unknown[] = [];
  let record = coreAccess;
  answerRequests(
    http.get("/api/v2/projects/CORE/access", () => Response.json(record)),
    http.put("/api/v2/projects/CORE/access", async ({ request }) => {
      attempted.push(await request.json());
      await saved.promise;
      record = { ...coreAccess, owner: "new@example.com" };
      return Response.json(record);
    })
  );
  const listUsers = signedIn("new@example.com", coreAccess.owner);
  const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
  try {
    await user.click(await screen.findByRole("button", { name: "Choose new owner" }));
    const list = await screen.findByRole("listbox", { name: "Choose new owner options" });
    await within(list).findByRole("option");
    expect(rows(list)).toEqual(["new@example.com"]);
    await user.keyboard("nobody@example.com");
    expect(within(list).queryByRole("option")).toBeNull();
    await user.clear(screen.getByRole("combobox", { name: "Search people" }));
    await user.click(within(list).getByRole("option", { name: "new@example.com" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("Give ownership of CORE to new@example.com?");
    await user.click(within(dialog).getByRole("button", { name: "Transfer ownership" }));
    saved.resolve();
    await screen.findByText("new@example.com");
    expect(screen.getByRole("heading", { name: "Project access" })).toHaveFocus();
    expect(attempted).toEqual([{ owner: "new@example.com" }]);
  } finally {
    saved.resolve();
    page.restore();
    listUsers.mockRestore();
  }
});

test("a person is not removed while Dispatch is sending their machine-login approval", async () => {
  answerRequests(
    http.get("/api/v2/projects/CORE/access", () => Response.json(coreAccess)),
    http.delete("/api/v2/projects/CORE/access/persons/:email", () =>
      Response.json(
        {
          code: "MACHINE_LOGIN_APPROVAL_IN_FLIGHT",
          error: "store: another holder has the person's machine-login approval lock",
        },
        { status: 409 }
      )
    )
  );
  const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
  try {
    const remove = await screen.findByRole("button", { name: "Remove guest@example.com" });
    await userEvent.setup().click(remove);
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Dispatch is still sending an approval for this person. Try again in a moment."
    );
    expect(remove).toBeInTheDocument();
  } finally {
    page.restore();
  }
});

const coreSource: ArchitectureSource = {
  branch: "main",
  components: 0,
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  enabled: true,
  last_commit: null,
  last_error: null,
  last_sync_at: null,
  project: "CORE",
  repo: "legion/legion",
};

test("the bare project path opens on Architecture when the project has sources, forwarding nothing, from one read", async () => {
  const user = userEvent.setup();
  const page = renderPage("/projects/CORE", undefined, "alice", 0, [
    coreSource,
    { ...coreSource, repo: "acme/infra" },
  ]);
  try {
    await screen.findByRole("heading", { name: "Core" });
    expect(screen.getByTestId("location").textContent).toBe("/projects/CORE/architecture");
    expect(screen.getByRole("tab", { name: "Architecture" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    expect(screen.getByRole("tab", { name: "Issues" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Board" })).not.toBeInTheDocument();
    await user.keyboard("v");
    expect(window.localStorage.getItem("dispatch.project.issue-view:alice")).toBeNull();
    expect(page.listProjectArchitectureSources).toHaveBeenCalledTimes(1);
    expect(page.listProjectArchitectureSources).toHaveBeenCalledWith("CORE");
  } finally {
    page.restore();
  }
});

test("the bare project path with a query opens on Architecture without it when the project has sources", async () => {
  const page = renderPage("/projects/CORE?label=frontend&q=core", undefined, "alice", 0, [
    coreSource,
  ]);
  try {
    await waitFor(() =>
      expect(screen.getByTestId("location").textContent).toBe("/projects/CORE/architecture")
    );
    expect(screen.getByRole("tab", { name: "Architecture" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
  } finally {
    page.restore();
  }
});

test("the bare project path opens on Issues with the filter parameters forwarded when there is no source, and the tab is absent", async () => {
  const page = renderPage("/projects/CORE?label=frontend&q=core");
  try {
    await screen.findByRole("heading", { name: "Core" });
    await waitFor(() =>
      expect(screen.getByTestId("location").textContent).toBe(
        "/projects/CORE/issues?label=frontend&q=core"
      )
    );
    expect(screen.queryByRole("tab", { name: "Architecture" })).not.toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "Issues" })).toHaveAttribute("aria-selected", "true");
    expect(await screen.findByRole("searchbox", { name: "Search issues" })).toHaveValue("core");
  } finally {
    page.restore();
  }
});

test("an old Delivery or Pipeline tab address opens on Issues, even with an architecture source, and neither tab is offered", async () => {
  for (const tab of ["delivery", "pipeline"]) {
    const page = renderPage(
      `/projects/CORE/${tab}?from=2026-12-01T00%3A00%3A00Z`,
      undefined,
      "alice",
      0,
      [coreSource]
    );
    try {
      await waitFor(() =>
        expect(screen.getByTestId("location").textContent).toBe("/projects/CORE/issues")
      );
      expect(await screen.findByRole("tab", { name: "Issues" })).toHaveAttribute(
        "aria-selected",
        "true"
      );
      expect(screen.queryByRole("heading", { name: "Page not found" })).not.toBeInTheDocument();
      expect(screen.queryByRole("tab", { name: "Delivery" })).not.toBeInTheDocument();
      expect(screen.queryByRole("tab", { name: "Pipeline" })).not.toBeInTheDocument();
    } finally {
      page.restore();
    }
  }
});

test("any other failure of the source lookup is shown, never silently turned into Issues", async () => {
  const page = renderPage("/projects/CORE", undefined, "alice", 0, new ApiError(500, {}));
  try {
    expect(await screen.findByRole("alert")).toHaveProperty(
      "textContent",
      expect.stringContaining("Could not load this project's architecture sources.")
    );
    expect(screen.getByTestId("location").textContent).toBe("/projects/CORE");
    expect(screen.queryByRole("tab", { name: "Issues" })).not.toBeInTheDocument();
  } finally {
    page.restore();
  }
});

test("on Issues, Navigation says the source read is pending, or failed with a Retry that brings the Architecture tab", async () => {
  const user = userEvent.setup();
  const pending = renderPage("/projects/CORE/issues", undefined, "alice", 0, "pending");
  try {
    expect(await screen.findByText("Checking for an architecture…")).toHaveAttribute(
      "role",
      "status"
    );
    expect(screen.queryByRole("tab", { name: "Architecture" })).not.toBeInTheDocument();
  } finally {
    pending.restore();
  }

  const failed = renderPage("/projects/CORE/issues", undefined, "alice", 0, new ApiError(500, {}));
  try {
    const alert = await screen.findByText(/^Could not check for an architecture\./);
    expect(alert).toHaveAttribute("role", "alert");
    failed.listProjectArchitectureSources.mockResolvedValue([coreSource]);
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByRole("tab", { name: "Architecture" })).toBeInTheDocument();
    expect(screen.queryByText("Could not check for an architecture.")).not.toBeInTheDocument();
  } finally {
    failed.restore();
  }

  const refused = renderPage(
    "/projects/CORE/issues",
    undefined,
    "alice",
    0,
    new ApiError(403, {}),
    "full",
    undefined,
    appQueryClient()
  );
  try {
    const alert = await screen.findByText(/^Could not check for an architecture\./);
    expect(within(alert).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    const { queryKey } = projectArchitectureSourcesQuery("CORE");
    refused.listProjectArchitectureSources.mockImplementation(() => new Promise(() => {}));
    await act(async () => {
      void refused.queryClient.refetchQueries({ queryKey });
      await afterFrameAndTasks();
    });
    expect(refused.queryClient.getQueryState(queryKey)?.fetchStatus).toBe("fetching");
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
  } finally {
    refused.restore();
  }
});

test.each([
  "with a connection",
  "without a connection",
  "without a connection, where the read already waits for one",
] as const)(
  "Retry of the check for an architecture keeps the focus until its read has run, and hands it on, %s",
  async (connection) => {
    const stopFocusFixup = emulateChromiumFocusFixup();
    const page = renderPage("/projects/CORE/issues", undefined, "alice", 0, new ApiError(500, {}));
    const online = onlineManager.isOnline();
    try {
      const alert = await screen.findByText(/^Could not check for an architecture\./);
      const retry = within(alert).getByRole("button", { name: "Retry" });
      const answer = Promise.withResolvers<ArchitectureSource[]>();
      page.listProjectArchitectureSources.mockImplementation(() => answer.promise);
      const { queryKey } = projectArchitectureSourcesQuery("CORE");
      act(() => {
        retry.focus();
        onlineManager.setOnline(connection === "with a connection");
        if (connection === "without a connection, where the read already waits for one") {
          void page.queryClient.refetchQueries({ queryKey });
          expect(page.queryClient.getQueryState(queryKey)?.fetchStatus).toBe("paused");
        }
      });
      await userEvent.setup().keyboard("{Enter}");
      await afterFrameAndTasks();
      expect(document.activeElement).toBe(retry);
      expect(alert).toBeInTheDocument();
      expect(page.listProjectArchitectureSources).toHaveBeenCalledTimes(
        connection === "with a connection" ? 2 : 1
      );
      await act(async () => onlineManager.setOnline(true));
      await waitFor(() => expect(retry).toHaveAttribute("aria-disabled", "true"));
      await act(async () => answer.resolve([]));
      await waitFor(() => expect(retry).not.toBeInTheDocument());
      await afterFrameAndTasks();
      expect(document.activeElement).toBe(screen.getByRole("button", { name: "List" }));
    } finally {
      onlineManager.setOnline(online);
      disarm();
      page.restore();
      stopFocusFixup();
    }
  }
);

test.each(["/projects/CORE", "/projects/CORE/architecture"])(
  "Retry of the sources that %s needs keeps the focus until its read has run",
  async (path) => {
    const page = renderPage(path, undefined, "alice", 0, new ApiError(500, {}));
    try {
      const retry = await screen.findByRole("button", { name: "Retry" });
      const answer = Promise.withResolvers<ArchitectureSource[]>();
      page.listProjectArchitectureSources.mockImplementation(() => answer.promise);
      await pressHeld(userEvent.setup(), retry, {
        name: "Retry",
        sent: () => page.listProjectArchitectureSources.mock.calls.length - 1,
      });
      await act(async () => answer.resolve([coreSource]));
      expect(await screen.findByRole("tab", { name: "Architecture" })).toBeInTheDocument();
    } finally {
      disarm();
      page.restore();
    }
  }
);

test("/architecture renders nothing while the source lookup is pending, like the bare path, so the tab strip never shows without its active tab", async () => {
  const page = renderPage("/projects/CORE/architecture", undefined, "alice", 0, "pending");
  try {
    await waitForElementToBeRemoved(() =>
      within(page.view.container).queryByText("Loading project…")
    );
    expect(page.listProjectArchitectureSources).toHaveBeenCalledTimes(1);
    expect(page.view.container.innerHTML).toBe(
      '<output data-testid="location">/projects/CORE/architecture</output>'
    );
  } finally {
    page.restore();
  }
});

test("renders header, tabs, and the Issues panel; /documents selects Documents", async () => {
  const user = userEvent.setup();
  const page = renderPage("/projects/CORE");

  try {
    await screen.findByRole("heading", { name: "Core" });
    expect(screen.getByText("CORE", { exact: true })).toBeTruthy();
    expect(screen.getByRole("tab", { name: "Issues" })).toHaveAttribute("aria-selected", "true");
    expect(screen.getByRole("tabpanel", { name: "Issues" })).toBeTruthy();

    await user.click(screen.getByRole("tab", { name: "Documents" }));
    expect(screen.getByRole("tab", { name: "Documents" })).toHaveAttribute("aria-selected", "true");
    expect(screen.getByRole("tabpanel", { name: "Documents" })).toBeTruthy();
  } finally {
    page.restore();
  }

  const documents = renderPage("/projects/CORE/documents");
  try {
    await screen.findByRole("heading", { name: "Core" });
    expect(screen.getByRole("tab", { name: "Documents" })).toHaveAttribute("aria-selected", "true");
  } finally {
    documents.restore();
  }
});

test("shows a compact blocker link only when asks await the viewer", async () => {
  const waiting = renderPage("/projects/CORE", undefined, "alice", 1);
  try {
    await screen.findByRole("heading", { name: "Core" });
    expect(await screen.findByRole("link", { name: "Blocked on you · 1" })).toHaveAttribute(
      "href",
      "/"
    );
    expect(screen.queryByText(/oldest/)).not.toBeInTheDocument();
    expect(waiting.getProjectAsksWaitingCount).toHaveBeenCalledWith("CORE");
  } finally {
    waiting.restore();
  }

  const clear = renderPage("/projects/CORE", undefined, "alice", 0);
  try {
    await screen.findByRole("heading", { name: "Core" });
    await waitFor(() => expect(clear.getProjectAsksWaitingCount).toHaveBeenCalledWith("CORE"));
    await waitFor(() =>
      expect(
        clear.queryClient.getQueryState(projectAsksWaitingCountQuery("CORE").queryKey)?.status
      ).toBe("success")
    );
    await act(async () => {});
    expect(screen.queryByRole("link", { name: /Blocked on you/ })).not.toBeInTheDocument();
  } finally {
    clear.restore();
  }
});

test("unknown project shows the not-found view", async () => {
  const page = renderPage("/projects/MISSING", []);

  try {
    expect(await screen.findByRole("heading", { name: "Page not found" })).toBeTruthy();
  } finally {
    page.restore();
  }
});

test("keeps the issue view preference separate for each signed-in user", async () => {
  const aliceStorageKey = "dispatch.project.issue-view:alice";
  const bobStorageKey = "dispatch.project.issue-view:bob";
  window.localStorage.setItem(aliceStorageKey, "board");
  window.localStorage.setItem(bobStorageKey, "list");

  const alice = renderPage("/projects/CORE", undefined, "alice");
  try {
    await screen.findByRole("heading", { name: "Core" });
    expect(screen.getByRole("button", { name: "Board" })).toHaveAttribute("aria-pressed", "true");
  } finally {
    alice.restore();
  }

  const bob = renderPage("/projects/CORE", undefined, "bob");
  try {
    await screen.findByRole("heading", { name: "Core" });
    expect(screen.getByRole("button", { name: "List" })).toHaveAttribute("aria-pressed", "true");
  } finally {
    bob.restore();
    window.localStorage.removeItem(aliceStorageKey);
    window.localStorage.removeItem(bobStorageKey);
  }
});

test("the Icebox and Done toggle lives in Board view only and persists per signed-in user", async () => {
  const user = userEvent.setup();
  const viewKey = "dispatch.project.issue-view:alice";
  const edgesKey = "dispatch.project.board-edges:alice";
  window.localStorage.setItem(viewKey, "board");

  const first = renderPage("/projects/CORE", undefined, "alice");
  try {
    await screen.findByRole("heading", { name: "Core" });
    const toggle = await screen.findByRole("button", { name: "Show Icebox and Done" });
    expect(toggle).toHaveAttribute("aria-pressed", "false");
    act(() => toggle.focus());
    await user.keyboard("{Enter>2/}");
    expect(screen.getByRole("button", { name: "Hide Icebox and Done" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    expect(window.localStorage.getItem(edgesKey)).toBe("shown");

    await user.click(screen.getByRole("button", { name: "List" }));
    expect(screen.queryByRole("button", { name: /Icebox and Done/ })).not.toBeInTheDocument();
  } finally {
    first.restore();
  }

  window.localStorage.setItem(viewKey, "board");
  const second = renderPage("/projects/CORE", undefined, "alice");
  try {
    await screen.findByRole("heading", { name: "Core" });
    expect(await screen.findByRole("button", { name: "Hide Icebox and Done" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
  } finally {
    second.restore();
  }

  const bob = renderPage("/projects/CORE", undefined, "bob");
  try {
    window.localStorage.setItem("dispatch.project.issue-view:bob", "board");
    await screen.findByRole("heading", { name: "Core" });
    await user.click(screen.getByRole("button", { name: "Board" }));
    expect(await screen.findByRole("button", { name: "Show Icebox and Done" })).toHaveAttribute(
      "aria-pressed",
      "false"
    );
  } finally {
    bob.restore();
    window.localStorage.removeItem(viewKey);
    window.localStorage.removeItem(edgesKey);
    window.localStorage.removeItem("dispatch.project.issue-view:bob");
    window.localStorage.removeItem("dispatch.project.board-edges:bob");
  }
});

test("v toggles List and Board on the issues tab and writes the preference; it is inert on Documents", async () => {
  const user = userEvent.setup();
  const viewKey = "dispatch.project.issue-view:alice";
  const page = renderPage("/projects/CORE");
  try {
    await screen.findByRole("heading", { name: "Core" });
    expect(screen.getByRole("button", { name: "List" })).toHaveAttribute("aria-pressed", "true");

    await user.keyboard("v");
    expect(screen.getByRole("button", { name: "Board" })).toHaveAttribute("aria-pressed", "true");
    expect(window.localStorage.getItem(viewKey)).toBe("board");

    await user.keyboard("v");
    expect(screen.getByRole("button", { name: "List" })).toHaveAttribute("aria-pressed", "true");
    expect(window.localStorage.getItem(viewKey)).toBe("list");
  } finally {
    page.restore();
    window.localStorage.removeItem(viewKey);
  }

  const documents = renderPage("/projects/CORE/documents");
  try {
    await screen.findByRole("heading", { name: "Core" });
    await user.keyboard("v");
    expect(screen.queryByRole("button", { name: "Board" })).not.toBeInTheDocument();
    expect(window.localStorage.getItem(viewKey)).toBeNull();
  } finally {
    documents.restore();
  }
});

test("keeps an unpersisted List or Board choice while identity is pending", async () => {
  const user = userEvent.setup();
  const pendingKey = "dispatch.project.issue-view:undefined";
  window.localStorage.removeItem(pendingKey);
  const page = renderPage("/projects/CORE", undefined, null);

  try {
    await screen.findByRole("heading", { name: "Core" });
    await user.click(screen.getByRole("button", { name: "Board" }));
    expect(screen.getByRole("button", { name: "Board" })).toHaveAttribute("aria-pressed", "true");
    expect(window.localStorage.getItem(pendingKey)).toBeNull();
  } finally {
    page.restore();
    window.localStorage.removeItem(pendingKey);
  }
});

test("List table and Board control row share the URL's status, labels and search", async () => {
  const user = userEvent.setup();
  const viewKey = "dispatch.project.issue-view:alice";
  const page = renderPage("/projects/CORE?label=frontend&q=core&status=todo");
  try {
    await screen.findByRole("table", { name: "Project issues table" });
    expect(screen.getByRole("button", { name: "Filter Status: 1 picked" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Filter Labels: 1 picked" })).toBeTruthy();
    expect(screen.getByRole("searchbox", { name: "Search issues" })).toHaveValue("core");
    await user.click(screen.getByRole("button", { name: "Board" }));
    expect(await screen.findByRole("button", { name: "Filter · 2" })).toBeTruthy();
    const bar = within(controlBar("the Board", page.view.container));
    expect(bar.getByRole("button", { name: "Remove Label: frontend filter" })).toBeTruthy();
    expect(bar.getByRole("button", { name: "Remove Search: core filter" })).toBeTruthy();
    await user.click(screen.getByRole("button", { name: "List" }));
    expect(await screen.findByRole("button", { name: "Filter Status: 1 picked" })).toBeTruthy();
    expect(screen.getByTestId("location").textContent).toContain("status=todo");
  } finally {
    page.restore();
    window.localStorage.removeItem(viewKey);
    window.localStorage.removeItem("dispatch.project.issue-filters:alice");
  }
});

test("typing v in the control row's search input never toggles the view", async () => {
  const user = userEvent.setup();
  const viewKey = "dispatch.project.issue-view:alice";
  const page = renderPage("/projects/CORE?label=frontend");
  try {
    await screen.findByRole("heading", { name: "Core" });
    const search = await screen.findByRole("searchbox", { name: "Search issues" });
    await user.click(search);
    await user.keyboard("v");
    expect(screen.getByRole("button", { name: "List" })).toHaveAttribute("aria-pressed", "true");
    expect(window.localStorage.getItem(viewKey)).toBeNull();
    await user.click(document.body);
    await user.keyboard("v");
    expect(screen.getByRole("button", { name: "Board" })).toHaveAttribute("aria-pressed", "true");
  } finally {
    page.restore();
    window.localStorage.removeItem(viewKey);
  }
});

test("the Lanes toggle lives in Board view only and persists per signed-in user", async () => {
  const user = userEvent.setup();
  const viewKey = "dispatch.project.issue-view:alice";
  const lanesKey = "dispatch.project.board-lanes:alice";
  window.localStorage.setItem(viewKey, "board");

  const first = renderPage("/projects/CORE", undefined, "alice");
  try {
    await screen.findByRole("heading", { name: "Core" });
    const toggle = await screen.findByRole("button", { name: "Show lanes" });
    expect(toggle).toHaveAttribute("aria-pressed", "false");
    act(() => toggle.focus());
    await user.keyboard("{Enter>2/}");
    expect(screen.getByRole("button", { name: "Hide lanes" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    expect(window.localStorage.getItem(lanesKey)).toBe("shown");

    await user.click(screen.getByRole("button", { name: "List" }));
    expect(screen.queryByRole("button", { name: /lanes/i })).not.toBeInTheDocument();
  } finally {
    first.restore();
  }

  window.localStorage.setItem(viewKey, "board");
  const second = renderPage("/projects/CORE", undefined, "alice");
  try {
    await screen.findByRole("heading", { name: "Core" });
    expect(await screen.findByRole("button", { name: "Hide lanes" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
  } finally {
    second.restore();
  }

  const bob = renderPage("/projects/CORE", undefined, "bob");
  try {
    window.localStorage.setItem("dispatch.project.issue-view:bob", "board");
    await screen.findByRole("heading", { name: "Core" });
    await user.click(screen.getByRole("button", { name: "Board" }));
    expect(await screen.findByRole("button", { name: "Show lanes" })).toHaveAttribute(
      "aria-pressed",
      "false"
    );
  } finally {
    bob.restore();
    window.localStorage.removeItem(viewKey);
    window.localStorage.removeItem(lanesKey);
    window.localStorage.removeItem("dispatch.project.issue-view:bob");
    window.localStorage.removeItem("dispatch.project.board-lanes:bob");
  }
});

function todo(key: string, title: string): IssueSummary {
  return {
    advances: [],
    advances_revision: 0,
    assignee: null,
    blocked_by: [],
    needs: [],
    claim: null,
    closed_at: null,
    components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    created_at: "2026-09-13T00:00:00Z",
    created_by: null,
    due_date: null,
    key,
    labels: [],
    last_seq: 1,
    open_asks: 0,
    parent: null,
    primary_artifact_id: "artifact-1",
    priority: null,
    priority_from: null,
    resolved_priority: null,
    progress: { tasks: null, children: null },
    rank: "a",
    repo: null,
    resolved_repo: null,
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
    status: "todo",
    title,
    updated_at: "2026-09-13T00:00:00Z",
  };
}

test("a move refused on one project's board leaves no refusal above the board the reader goes back to", async () => {
  const user = userEvent.setup();
  const restoreViewport = installBoardViewport().restore;
  const viewKey = "dispatch.project.issue-view:alice";
  window.localStorage.setItem(viewKey, "board");
  const page = renderPage(
    ["/projects/OTHER/issues", "/projects/CORE/issues"],
    [
      {
        created_at: "2026-09-10T00:00:00Z",
        key: "CORE",
        name: "Core",
        open_asks: 0,
        gated_steps: [],
        proven_sessions: false,
      },
      {
        created_at: "2026-09-10T00:00:00Z",
        key: "OTHER",
        name: "Other",
        open_asks: 0,
        gated_steps: [],
        proven_sessions: false,
      },
    ]
  );
  page.boardIssues.mockImplementation(async ({ project } = {}) =>
    project === "OTHER" ? [todo("OTHER-1", "Bravo")] : [todo("CORE-1", "Alpha")]
  );
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new ApiError(409, { code: "CONFLICT", error: "CORE-1 is blocked by CORE-2" })
  );

  try {
    const alpha = await screen.findByRole("article", { name: "CORE-1 Alpha" });
    act(() => alpha.focus());
    await user.keyboard("{Shift>}L{/Shift}");
    expect(await screen.findByRole("alert")).toHaveTextContent("CORE-1 is blocked by CORE-2");

    await user.click(screen.getByRole("button", { name: "Go back" }));
    await screen.findByRole("article", { name: "OTHER-1 Bravo" });
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    patchIssue.mockRestore();
    page.restore();
    restoreViewport();
    window.localStorage.removeItem(viewKey);
  }
});

function finishedAnswer(title: string) {
  return Response.json({
    items: [
      {
        issue: "CORE-2",
        title,
        plan: null,
        plans: [],
        attempts: 1,
        duration_seconds: 10,
        failures: 0,
        fixes: 0,
        ratings: [],
      },
    ],
    limit: 1,
    offset: 0,
    total: 2,
  });
}

test("after the connection is lost, an open Finished page keeps the project, says that its finished issues load with the focus on its heading, and shows only the issues read again", async () => {
  let reads = 0;
  const again = Promise.withResolvers<void>();
  answerRequests(
    http.get("/api/v2/projects/CORE/plans", async () => {
      reads++;
      if (reads === 1) return finishedAnswer("Export invoices");
      await again.promise;
      return finishedAnswer("Export invoices again");
    })
  );
  const client = new QueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });
  const page = renderPage(
    "/projects/CORE/finished",
    undefined,
    "alice",
    0,
    [],
    "full",
    undefined,
    client
  );
  try {
    const link = await screen.findByRole("link", { name: "CORE-2 Export invoices" });
    act(() => link.focus());

    act(() => refreshQueries(client, accessSensitiveReads));
    expect(await screen.findByText("Loading finished issues…")).toBeVisible();
    expect(screen.getByRole("heading", { name: "Core" })).toHaveFocus();
    expect(screen.getByRole("tab", { name: "Finished" })).toHaveAttribute("aria-selected", "true");
    expect(screen.queryByRole("link", { name: /Export invoices/u })).not.toBeInTheDocument();
    expect(reads).toBe(2);

    await act(async () => again.resolve());
    await screen.findByRole("link", { name: "CORE-2 Export invoices again" });
    expect(screen.queryByText("Loading finished issues…")).not.toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Core" })).toHaveFocus();
  } finally {
    again.resolve();
    page.restore();
  }
});

function heldFinishedPage(
  earlier: readonly (string | null)[] = ["Export invoices"],
  later: string | null = "Export invoices again"
) {
  let reads = 0;
  const again = Promise.withResolvers<void>();
  const failed = () => Response.json({ code: "UNAUTHORIZED" }, { status: 401 });
  answerRequests(
    http.get("/api/v2/projects/CORE/plans", async () => {
      const answer = earlier[reads];
      reads++;
      if (answer === null) return failed();
      if (answer !== undefined) return finishedAnswer(answer);
      await again.promise;
      return later === null ? failed() : finishedAnswer(later);
    })
  );
  const client = new QueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });
  const page = renderPage(
    "/projects/CORE/finished",
    undefined,
    "alice",
    0,
    [],
    "full",
    undefined,
    client
  );
  return {
    again,
    gap: async () => {
      act(() => refreshQueries(client, accessSensitiveReads));
      await waitFor(() =>
        expect(screen.queryByRole("link", { name: /Export invoices/u })).not.toBeInTheDocument()
      );
    },
    redraw: page.redraw,
    refresh: () =>
      act(async () => {
        await client.invalidateQueries({ queryKey: projectPlansQuery("CORE", 0).queryKey });
      }),
    restore: () => {
      again.resolve();
      page.restore();
    },
  };
}

test("after the connection is lost, an open Finished page leaves the focus on the page where the reader put it down before the gap", async () => {
  const user = userEvent.setup();
  const finished = heldFinishedPage();
  try {
    const link = await screen.findByRole("link", { name: "CORE-2 Export invoices" });
    act(() => link.focus());
    await user.click(document.body);
    await act(async () => {});
    expect(document.activeElement).toBe(document.body);

    await finished.gap();
    expect(document.activeElement).toBe(document.body);

    await act(async () => finished.again.resolve());
    await screen.findByRole("link", { name: "CORE-2 Export invoices again" });
    expect(document.activeElement).toBe(document.body);
  } finally {
    finished.restore();
  }
});

test("after the connection is lost, an open Finished page gives its heading the focus once, and later renders while the issues load leave the focus where the reader put it", async () => {
  const user = userEvent.setup();
  const finished = heldFinishedPage();
  try {
    const link = await screen.findByRole("link", { name: "CORE-2 Export invoices" });
    act(() => link.focus());
    await finished.gap();
    expect(screen.getByRole("heading", { name: "Core" })).toHaveFocus();

    await user.click(document.body);
    expect(document.activeElement).toBe(document.body);
    act(() => finished.redraw());
    act(() => finished.redraw());
    expect(document.activeElement).toBe(document.body);

    await act(async () => finished.again.resolve());
    await screen.findByRole("link", { name: "CORE-2 Export invoices again" });
    expect(document.activeElement).toBe(document.body);
  } finally {
    finished.restore();
  }
});

const RETRY_CASES = [
  { press: (user: UserEvent, retry: HTMLElement) => user.click(retry), way: "a click" },
  {
    press: async (user: UserEvent, retry: HTMLElement) => {
      act(() => retry.focus());
      await user.keyboard("{Enter}");
    },
    way: "Enter",
  },
].flatMap((retry) => [
  { ...retry, answer: "Export invoices again", outcome: "answers" },
  { ...retry, answer: null, outcome: "fails" },
]);

async function retryAnswered(answer: string | null): Promise<void> {
  if (answer === null) await screen.findByRole("button", { name: "Retry" });
  else await screen.findByRole("link", { name: `CORE-2 ${answer}` });
}

test.each(RETRY_CASES)(
  "a Finished page whose first read failed gives its heading the focus once $way on Retry reads it again, and the focus stays there after the read $outcome",
  async ({ answer, press }) => {
    const user = userEvent.setup();
    const finished = heldFinishedPage([null], answer);
    try {
      await press(user, await screen.findByRole("button", { name: "Retry" }));
      await waitFor(() => expect(screen.queryByRole("button", { name: "Retry" })).toBeNull());
      const heading = screen.getByRole("heading", { name: "Core" });
      expect(heading).toHaveFocus();

      await act(async () => finished.again.resolve());
      await retryAnswered(answer);
      expect(heading).toHaveFocus();
    } finally {
      finished.restore();
    }
  }
);

test("after the connection is lost, a Finished read that fails keeps the heading and its focus, and says so in the Finished tab", async () => {
  const finished = heldFinishedPage(["Export invoices", null]);
  try {
    const link = await screen.findByRole("link", { name: "CORE-2 Export invoices" });
    act(() => link.focus());
    await finished.gap();
    await screen.findByRole("button", { name: "Retry" });
    const tab = screen.getByRole("tabpanel", { name: "Finished" });
    expect(within(tab).getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(screen.getByRole("heading", { name: "Core" })).toHaveFocus();
  } finally {
    finished.restore();
  }
});

test.each(RETRY_CASES)(
  "after the connection is lost and a Finished read fails, $way on its Retry gives the heading the focus while the issues load again, and the focus stays there after the read $outcome",
  async ({ answer, press }) => {
    const user = userEvent.setup();
    const finished = heldFinishedPage(["Export invoices", null], answer);
    try {
      const link = await screen.findByRole("link", { name: "CORE-2 Export invoices" });
      act(() => link.focus());
      await finished.gap();
      await press(user, await screen.findByRole("button", { name: "Retry" }));
      await waitFor(() => expect(screen.queryByRole("button", { name: "Retry" })).toBeNull());
      const heading = screen.getByRole("heading", { name: "Core" });
      expect(heading).toHaveFocus();

      await act(async () => finished.again.resolve());
      await retryAnswered(answer);
      expect(heading).toHaveFocus();
    } finally {
      finished.restore();
    }
  }
);

test.each(RETRY_CASES)(
  "after an ordinary refresh of a Finished page fails, $way on its Retry gives the heading the focus once the read $outcome and Retry leaves, and never before",
  async ({ answer, press }) => {
    const user = userEvent.setup();
    const finished = heldFinishedPage(["Export invoices", null], answer);
    try {
      await screen.findByRole("link", { name: "CORE-2 Export invoices" });
      await finished.refresh();
      const retry = await screen.findByRole("button", { name: "Retry" });
      await press(user, retry);
      await waitFor(() => expect(retry).toHaveAttribute("aria-disabled", "true"));
      expect(retry).toHaveFocus();

      await act(async () => finished.again.resolve());
      await retryAnswered(answer);
      if (answer === null) expect(retry).toHaveFocus();
      else expect(screen.getByRole("heading", { name: "Core" })).toHaveFocus();
    } finally {
      finished.restore();
    }
  }
);

test("after the connection is lost, an open Finished page that the reader may no longer read says that the page is not found", async () => {
  let reads = 0;
  answerRequests(
    http.get("/api/v2/projects/CORE/plans", () => {
      reads++;
      return reads === 1
        ? finishedAnswer("Export invoices")
        : Response.json({ code: "PROJECT_NOT_FOUND" }, { status: 404 });
    })
  );
  const client = new QueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });
  const page = renderPage(
    "/projects/CORE/finished",
    undefined,
    "alice",
    0,
    [],
    "full",
    undefined,
    client
  );
  try {
    await screen.findByRole("link", { name: "CORE-2 Export invoices" });
    act(() => refreshQueries(client, accessSensitiveReads));
    await screen.findByRole("heading", { name: "Page not found" });
    expect(screen.queryByRole("link", { name: /Export invoices/u })).not.toBeInTheDocument();
    expect(screen.queryByText("Loading finished issues…")).not.toBeInTheDocument();
  } finally {
    page.restore();
  }
});

const CORE_PROJECT = {
  created_at: "2026-09-10T00:00:00Z",
  gated_steps: [],
  key: "CORE",
  name: "Core",
  open_asks: 0,
  proven_sessions: false,
};

function finishedPageOverGap(
  laterPlans: () => Promise<Response> = async () => finishedAnswer("Export invoices again")
) {
  let reads = 0;
  answerRequests(
    http.get("/api/v2/projects/CORE/plans", () => {
      reads++;
      return reads === 1 ? finishedAnswer("Export invoices") : laterPlans();
    })
  );
  const client = new QueryClient({ defaultOptions: { queries: APP_QUERY_DEFAULTS } });
  const page = renderPage(
    "/projects/CORE/finished",
    [CORE_PROJECT],
    "alice",
    0,
    [],
    "full",
    undefined,
    client
  );
  const later = () => setSystemTime(Date.now() + MIN_REFETCH_INTERVAL_MS);
  return {
    gap: () => {
      later();
      act(() => refreshQueries(client, accessSensitiveReads));
    },
    holdList: () => {
      const list = Promise.withResolvers<Project[]>();
      page.listProjects.mockImplementation(() => list.promise);
      return list;
    },
    later,
    listReads: () => page.listProjects.mock.calls.length,
    opened: async () => {
      const heading = await screen.findByRole("heading", { level: 1, name: "Core" });
      await screen.findByRole("link", { name: "CORE-2 Export invoices" });
      expect(document.title).toBe("CORE · Core · Dispatch");
      return heading;
    },
    refreshList: () => {
      later();
      act(() => refreshQueries(client, [{ queryKey: projectsQuery().queryKey }]));
    },
    restore: () => {
      page.restore();
      setSystemTime();
    },
  };
}

test("after the connection is lost, the Finished page names its project by the key in the address until the list of projects is read again, and its heading keeps the focus", async () => {
  const finished = finishedPageOverGap();
  try {
    const heading = await finished.opened();
    act(() => heading.focus());
    const list = finished.holdList();

    finished.gap();
    await waitFor(() => expect(heading.textContent).toBe("CORE"));
    expect(heading).toHaveAttribute("title", "CORE");
    await screen.findByRole("link", { name: "CORE-2 Export invoices again" });
    await waitFor(() => expect(document.title).toBe("CORE · Dispatch"));
    expect(heading).toHaveFocus();
    expect(finished.listReads()).toBe(2);

    await act(async () => list.resolve([CORE_PROJECT]));
    await waitFor(() => expect(heading.textContent).toBe("Core"));
    expect(heading).toHaveAttribute("title", "Core");
    expect(document.title).toBe("CORE · Core · Dispatch");
    expect(heading).toHaveFocus();
  } finally {
    finished.restore();
  }
});

test("after the connection is lost, the Finished page says that it is not found when the list of projects is read again without its project", async () => {
  const finished = finishedPageOverGap();
  try {
    const heading = await finished.opened();
    const list = finished.holdList();

    finished.gap();
    await waitFor(() => expect(heading.textContent).toBe("CORE"));
    await act(async () => list.resolve([]));
    await screen.findByRole("heading", { name: "Page not found" });
    expect(document.title).toBe("Not found · Dispatch");
  } finally {
    finished.restore();
  }
});

test("after the connection is lost, the Finished page says that it is not found when its finished issues answer that the project is not found before the list of projects answers", async () => {
  const plans = Promise.withResolvers<void>();
  const finished = finishedPageOverGap(async () => {
    await plans.promise;
    return Response.json({ code: "PROJECT_NOT_FOUND" }, { status: 404 });
  });
  try {
    const heading = await finished.opened();
    const list = finished.holdList();

    finished.gap();
    await waitFor(() => expect(heading.textContent).toBe("CORE"));
    await act(async () => plans.resolve());
    await screen.findByRole("heading", { name: "Page not found" });
    await act(async () => list.resolve([CORE_PROJECT]));
    expect(screen.getByRole("heading", { name: "Page not found" })).toBeVisible();
    expect(screen.queryByRole("heading", { name: "Core" })).not.toBeInTheDocument();
  } finally {
    plans.resolve();
    finished.restore();
  }
});

test("a read of the list of projects that is not a gap keeps the Finished page's name, and the gap after it shows the key until the list is read again", async () => {
  const finished = finishedPageOverGap();
  try {
    const heading = await finished.opened();
    const refresh = finished.holdList();

    finished.refreshList();
    await waitFor(() => expect(finished.listReads()).toBe(2));
    expect(heading.textContent).toBe("Core");
    expect(document.title).toBe("CORE · Core · Dispatch");
    await act(async () => refresh.resolve([CORE_PROJECT]));
    expect(heading.textContent).toBe("Core");

    const list = finished.holdList();
    finished.gap();
    await waitFor(() => expect(heading.textContent).toBe("CORE"));
    await act(async () => list.resolve([CORE_PROJECT]));
    await waitFor(() => expect(heading.textContent).toBe("Core"));
  } finally {
    finished.restore();
  }
});

test("after the connection is lost, a read of the list of projects that began before the gap does not give the Finished page its name back, and the list is read once more", async () => {
  const finished = finishedPageOverGap();
  try {
    const heading = await finished.opened();
    const before = finished.holdList();
    finished.refreshList();
    await waitFor(() => expect(finished.listReads()).toBe(2));
    const after = finished.holdList();

    finished.gap();
    await waitFor(() => expect(heading.textContent).toBe("CORE"));
    finished.later();
    await act(async () => before.resolve([CORE_PROJECT]));
    await waitFor(() => expect(finished.listReads()).toBe(3));
    expect(heading.textContent).toBe("CORE");

    await act(async () => after.resolve([CORE_PROJECT]));
    await waitFor(() => expect(heading.textContent).toBe("Core"));
  } finally {
    finished.restore();
  }
});

test("a summary typed for a file of one project does not go with the reader to another project", async () => {
  const user = userEvent.setup();
  const project = (key: string) => ({
    created_at: "2026-09-10T00:00:00Z",
    gated_steps: [],
    key,
    name: key,
    open_asks: 0,
    proven_sessions: false,
  });
  const page = renderPage(
    ["/projects/OTHER/documents", "/projects/CORE/documents"],
    [project("OTHER"), project("CORE")]
  );
  try {
    await user.type(await screen.findByLabelText("Summary (optional)"), "First draft");
    await user.click(screen.getByRole("button", { name: "Go back" }));
    await waitFor(() =>
      expect(screen.getByTestId("location").textContent).toBe("/projects/OTHER/documents")
    );
    expect(await screen.findByLabelText("Summary (optional)")).toHaveValue("");
  } finally {
    page.restore();
  }
});

test("an upload that Dispatch refuses after the reader went to another project is said in Pending changes", async () => {
  const user = userEvent.setup();
  const project = (key: string) => ({
    created_at: "2026-09-10T00:00:00Z",
    gated_steps: [],
    key,
    name: key,
    open_asks: 0,
    proven_sessions: false,
  });
  const refused = Promise.withResolvers<never>();
  const upload = spyOn(api, "uploadArtifact").mockReturnValue(refused.promise);
  const page = renderPage(
    ["/projects/OTHER/documents", "/projects/CORE/documents"],
    [project("OTHER"), project("CORE")]
  );
  const corner = render(
    <QueryClientProvider client={page.queryClient}>
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  try {
    await screen.findByRole("button", { name: /Choose file/ });
    const picker = page.view.container.querySelector<HTMLInputElement>('input[type="file"]');
    await user.upload(picker as HTMLInputElement, new File(["b"], "chart.png"));
    await waitFor(() => expect(upload).toHaveBeenCalledTimes(1));
    await user.click(screen.getByRole("button", { name: "Go back" }));
    await waitFor(() =>
      expect(screen.getByTestId("location").textContent).toBe("/projects/OTHER/documents")
    );

    await act(async () => {
      refused.reject(new ApiError(413, { code: "TOO_LARGE", error: "the file is too large" }));
    });
    const row = await within(corner.container).findByRole("listitem");
    expect(row.textContent).toContain("Not saved: Upload of chart.png — the file is too large");
  } finally {
    corner.unmount();
    page.restore();
    upload.mockRestore();
  }
});
