import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  render,
  screen,
  waitFor,
  waitForElementToBeRemoved,
  within,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";

import { answerBoardReads, installBoardViewport } from "../../__tests__/board-reads";
import { controlBar } from "../../__tests__/chips-line";
import { heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import { answerRequests } from "../../__tests__/network";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { ApiError, api, notOfferedYetError } from "../../api/client";
import { membersQuery, projectAsksWaitingCountQuery } from "../../api/queries";
import { APP_QUERY_DEFAULTS, queryRetry } from "../../api/query-client";
import type { ArchitectureSource, IssueSummary } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { ProjectPage } from "./ProjectPage";

beforeAll(async () => {
  await warmMarkdownRenderer();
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
  const view = render(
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

test("returning to a warm Finished offset checks project access", async () => {
  let allowed = true;
  const offsets: string[] = [];
  answerRequests(
    http.get("/api/v2/projects/CORE/plans", ({ request }) => {
      const offset = new URL(request.url).searchParams.get("offset") ?? "";
      offsets.push(offset);
      if (!allowed) {
        return Response.json({ code: "PROJECT_NOT_FOUND" }, { status: 404 });
      }
      return Response.json({ items: [], total: 2, limit: 1, offset: Number(offset) });
    })
  );
  const page = renderPage("/projects/CORE/finished");
  page.queryClient.setQueryDefaults(["project-plans", "CORE"], { staleTime: Infinity });
  const user = userEvent.setup();
  try {
    const firstPrevious = await screen.findByRole<HTMLButtonElement>("button", {
      name: "Previous page",
    });
    expect(heldNotDisabled(firstPrevious, "Previous page")).toBe(true);
    await user.click(firstPrevious);
    expect(offsets).toEqual(["0"]);
    await user.click(await screen.findByRole("button", { name: "Next page" }));
    const previous = await waitFor(() => {
      const button = screen.getByRole("button", { name: "Previous page" });
      expect(button).not.toHaveAttribute("aria-disabled", "true");
      return button;
    });
    const lastNext = screen.getByRole<HTMLButtonElement>("button", { name: "Next page" });
    expect(heldNotDisabled(lastNext, "Next page")).toBe(true);
    await user.click(lastNext);
    expect(offsets).toEqual(["0", "1"]);
    await user.click(previous);
    const next = await waitFor(() => {
      const button = screen.getByRole("button", { name: "Next page" });
      expect(button).not.toHaveAttribute("aria-disabled", "true");
      return button;
    });
    allowed = false;
    await user.click(next);
    const heading = await screen.findByRole("heading", { name: /^(Core|Page not found)$/u });
    expect(heading).toHaveTextContent("Page not found");
    expect(screen.queryByRole("table", { name: "Finished issues" })).not.toBeInTheDocument();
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
      /private projects are not available yet/i
    );
    expect(visibility).not.toBeChecked();
    expect(attempted).toEqual([{ visibility: "private" }]);
  } finally {
    page.restore();
  }
});

test("an administrator opens a private project's access record without seeing its content tabs", async () => {
  answerRequests(
    http.get("/api/v2/projects/CORE/access", () =>
      Response.json({ ...coreAccess, visibility: "private" })
    )
  );
  const page = renderPage("/projects/CORE/access", [], "admin@example.com");
  try {
    expect(await screen.findByRole("switch", { name: "Private project" })).toBeChecked();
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

test.each([403, 500])("Access retries an identity read returning %i", async (status) => {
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

test.each([
  { status: 403, error: new ApiError(403, { code: "FORBIDDEN", error: "Forbidden" }) },
  { status: 404, error: notOfferedYetError() },
])("Access explains why the list is hidden when identity returns $status", async ({ error }) => {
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
    const people = within(await screen.findByRole("region", { name: "People on the access list" }));
    identity.reject(error);
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not check project access permissions.");
    expect(within(alert).getByRole("button", { name: "Retry" })).toBeInTheDocument();
    expect(people.queryByRole("listitem")).not.toBeInTheDocument();
  } finally {
    identity.resolve();
    page.restore();
  }
});

test("removing a person gives focus to the access list heading", async () => {
  answerRequests(
    http.get("/api/v2/projects/CORE/access", () => Response.json(coreAccess)),
    http.delete("/api/v2/projects/CORE/access/persons/:email", () =>
      Response.json({ ...coreAccess, people: [] })
    )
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
  const change = async ({ request }: { request: Request }) => {
    sent.push(`${request.method} ${new URL(request.url).pathname}`);
    await saved.promise;
    return Response.json({ ...coreAccess, people: [] });
  };
  answerRequests(
    http.get("/api/v2/projects/CORE/access", () => Response.json(coreAccess)),
    http.delete("/api/v2/projects/CORE/access/persons/:email", change),
    http.put("/api/v2/projects/CORE/access/persons/:email", change)
  );
  const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
  try {
    const remove = await screen.findByRole("button", { name: "Remove guest@example.com" });
    await user.type(screen.getByLabelText("Email to add"), "new@example.com");
    await user.type(screen.getByLabelText("New owner's email"), "new@example.com");
    await pressHeld(user, remove, { name: "Remove", sent: () => sent.length });
    expect(remove).toHaveAttribute("aria-busy", "true");
    for (const name of ["Add person", "Transfer ownership"]) {
      const submit = screen.getByRole<HTMLButtonElement>("button", { name });
      expect(heldNotDisabled(submit, name), `${name} is held`).toBe(true);
      await user.click(submit);
    }
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(sent).toHaveLength(1);
    saved.resolve();
    await screen.findByText("No people on the access list.");
  } finally {
    saved.resolve();
    page.restore();
  }
});

test("transferring ownership moves focus back to the Access heading", async () => {
  const user = userEvent.setup();
  const saved = Promise.withResolvers<void>();
  answerRequests(
    http.get("/api/v2/projects/CORE/access", () => Response.json(coreAccess)),
    http.put("/api/v2/projects/CORE/access", async () => {
      await saved.promise;
      return Response.json({ ...coreAccess, owner: "new@example.com" });
    })
  );
  const page = renderPage("/projects/CORE/access", undefined, coreAccess.owner);
  try {
    await user.type(await screen.findByLabelText("New owner's email"), "new@example.com");
    await user.click(screen.getByRole("button", { name: "Transfer ownership" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(within(dialog).getByRole("button", { name: "Transfer ownership" }));
    saved.resolve();
    await screen.findByText("new@example.com");
    expect(screen.getByRole("heading", { name: "Project access" })).toHaveFocus();
  } finally {
    saved.resolve();
    page.restore();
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
});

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
    expect(toggle).toHaveClass("min-h-11");
    await user.click(toggle);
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
    expect(toggle).toHaveClass("min-h-11");
    await user.click(toggle);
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
