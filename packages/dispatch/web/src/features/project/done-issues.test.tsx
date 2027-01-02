import { afterEach, beforeEach, expect, setSystemTime } from "bun:test";
import type { DispatchEvent } from "@legion/contracts";
import { focusManager, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter, type NavigateFunction, useLocation, useNavigate } from "react-router-dom";
import { appQueryClient, inABrowser } from "../../__tests__/app-query-client";
import { answerBoardReads } from "../../__tests__/board-reads";
import {
  answerDoneReads,
  CORE,
  doneIssue,
  doneIssues,
  pagesWithFacts,
  planFacts,
} from "../../__tests__/done-reads";
import { onFakeClock, onRealTurns, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pickNamed } from "../../__tests__/list-picks";
import { answerRequests } from "../../__tests__/network";
import { answerStatesRequests } from "../../__tests__/registry-states";
import { runningPage } from "../../__tests__/running-page";
import { test } from "../../__tests__/unmounting-test";
import { userOnFakeClock } from "../../__tests__/user";
import { doneIssuesKey, issueCountQuery } from "../../api/done-issues";
import { eventRefreshTargets, lostConnectionReads, readsAfterGap } from "../../api/event-refresh";
import { projectsQuery } from "../../api/queries";
import type { DispatchQueryClient } from "../../api/query-client";
import {
  forgetUndrawnReads,
  MIN_REFETCH_INTERVAL_MS,
  refreshQueries,
} from "../../api/query-refresh";
import { KeymapProvider } from "../../components/KeymapProvider";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { openIssueStatuses } from "../../lib/issue-status";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { listed } from "../refs/agent-name-fixture";
import { AgentRegistryPoller } from "../refs/agent-registry";
import { ProjectPage } from "./ProjectPage";

const VIEW_PREFERENCE = userPreferenceStorageKey("alice", "project.issue-view");

const ROW_PX = 48;
const measured = (["clientHeight", "offsetHeight"] as const).map(
  (name) => [name, Object.getOwnPropertyDescriptor(HTMLElement.prototype, name)] as const
);
beforeEach(() => {
  Object.defineProperties(HTMLElement.prototype, {
    clientHeight: {
      configurable: true,
      get() {
        return this.dataset.testid === "issues-table-scroll" ? 600 : 0;
      },
    },
    offsetHeight: {
      configurable: true,
      get() {
        return this.dataset.issueRow === undefined ? 0 : ROW_PX;
      },
    },
  });
});
afterEach(() => {
  for (const [name, descriptor] of measured) {
    if (descriptor === undefined) Reflect.deleteProperty(HTMLElement.prototype, name);
    else Object.defineProperty(HTMLElement.prototype, name, descriptor);
  }
});

let goTo: NavigateFunction;

function LocationProbe() {
  const { pathname, search } = useLocation();
  goTo = useNavigate();
  return <output data-testid="location">{`${pathname}${search}`}</output>;
}

function openProject(
  path = "/projects/CORE/issues?view=done",
  before?: (client: DispatchQueryClient) => void
) {
  const client = appQueryClient();
  client.setDefaultOptions({
    queries: { ...client.getDefaultOptions().queries, retryDelay: 1 },
  });
  before?.(client);
  render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <ProjectPage />
          <AgentRegistryPoller />
          <LocationProbe />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>,
    { container: document.body.appendChild(document.createElement("main")) }
  );
  return client;
}

const doneTable = () => screen.findByRole("table", { name: "Done issues table" });
const keysShown = () =>
  [...document.querySelectorAll("tr[data-issue-row]")].map((row) =>
    row.getAttribute("data-issue-row")
  );
const rowOf = (key: string) => {
  const row = document.querySelector<HTMLElement>(`tr[data-issue-row="${key}"]`);
  if (row === null) throw new Error(`${key} has no row`);
  return row;
};
const rowShown = (key: string) => waitFor(() => rowOf(key));
const daysAgo = (days: number) => new Date(Date.now() - days * 86_400_000).toISOString();
const pagesAsked = (server: ReturnType<typeof answerDoneReads>) =>
  pagesWithFacts(server).map((params) => [params.get("offset"), params.get("limit")]);

test("one page of Done is one request that brings the facts, and the next page is one more", async () => {
  const server = answerDoneReads({ issues: doneIssues(60) });
  openProject();
  const user = userEvent.setup();

  await doneTable();
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-60"));
  expect(within(rowOf("CORE-60")).getByText("30m")).toBeVisible();
  expect(pagesAsked(server)).toEqual([["0", "50"]]);
  expect(server.wholes).toEqual([]);
  expect(await screen.findByRole("tab", { name: "Done 60" })).toHaveAttribute(
    "aria-selected",
    "true"
  );

  const held = Promise.withResolvers<void>();
  server.hold = { pages: held.promise };
  await user.click(screen.getByRole("button", { name: /Next/ }));
  await waitFor(() => expect(pagesAsked(server)).toHaveLength(2));
  expect(keysShown()[0], "the last page stays while the next one loads").toBe("CORE-60");
  held.resolve();
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-10"));
  expect(pagesAsked(server)).toEqual([
    ["0", "50"],
    ["50", "50"],
  ]);
  expect(new Set(server.trees), "no read of Done asks for trees").toEqual(new Set([null]));
});

test("a page of 100 is read in parts of 50", async () => {
  const server = answerDoneReads({ issues: doneIssues(120) });
  openProject("/projects/CORE/issues?view=done&size=100");

  await waitFor(() => expect(keysShown()[0]).toBe("CORE-120"));
  expect(pagesAsked(server).sort()).toEqual([
    ["0", "50"],
    ["50", "50"],
  ]);
});

test("every fact of a done issue can be read in its row and in what its cells open", async () => {
  answerDoneReads({
    facts: (key) =>
      key === "CORE-1"
        ? planFacts(key)
        : planFacts(key, { attempts: 9, ended_at: null, plans: [], ratings: [] }),
    issues: [doneIssue(1, { parent: "CORE-9" }), doneIssue(2)],
  });
  openProject();
  const user = userEvent.setup();

  await doneTable();
  await waitFor(() => expect(keysShown()).toEqual(["CORE-2", "CORE-1"]));
  const cell = (key: string, column: string) => {
    const at = screen
      .getAllByRole("columnheader")
      .findIndex((header) => header.dataset.column === column);
    return within(rowOf(key)).getAllByRole("cell")[at];
  };
  const cells = (key: string) =>
    ["duration", "attempts", "failures", "fixes"].map((column) => cell(key, column)?.textContent);
  expect(cells("CORE-1")).toEqual(["30m", "4", "1", "2"]);
  expect(cells("CORE-2")).toEqual(["n/a", "9", "1", "2"]);
  expect(within(rowOf("CORE-2")).queryByRole("button", { name: /The/ })).toBeNull();
  expect(cell("CORE-1", "plan")).toHaveTextContent("Owner, 1 task, 2 runs");
  expect(cell("CORE-1", "closed")?.querySelector("time")).toHaveAttribute(
    "datetime",
    doneIssue(1).closed_at
  );
  expect(within(rowOf("CORE-1")).getByRole("link", { name: "CORE-9" })).toHaveAttribute(
    "href",
    "/issues/CORE-9"
  );

  await user.click(within(rowOf("CORE-1")).getByRole("button", { name: "The plan of CORE-1" }));
  const plan = await screen.findByRole("dialog", { name: "The plan of CORE-1" });
  expect(plan).toHaveTextContent("Owner plan · run 2 · version 1");
  expect(plan).toHaveTextContent("Default plan · run 1");
  expect(plan).toHaveTextContent("verify: implementer, tester");
  await user.keyboard("{Escape}");

  await user.click(within(rowOf("CORE-1")).getByRole("button", { name: "The rating of CORE-1" }));
  expect(await screen.findByRole("dialog", { name: "The rating of CORE-1" })).toHaveTextContent(
    "4/5 The steps were clear."
  );
});

test("another order reads the whole list once, and then the facts of the rows on screen", async () => {
  const server = answerDoneReads({ issues: doneIssues(60) });
  openProject("/projects/CORE/issues?view=done&sort=title&size=25");

  await waitFor(() => expect(keysShown()[0]).toBe("CORE-1"));
  await waitFor(() => expect(pagesWithFacts(server)).toHaveLength(1));
  expect(server.wholes.map((params) => params.getAll("status"))).toEqual([["done"]]);
  const asked = pagesWithFacts(server)[0]?.getAll("key");
  expect(asked).toHaveLength(25);
  expect(asked).toEqual(expect.arrayContaining(keysShown()));
  expect(await within(rowOf("CORE-1")).findByText("30m")).toBeVisible();
});

const agentOf = (number: number) => ({ id: `agent-of-${number}`, kind: "session" }) as const;
const byAgents = (
  count: number,
  {
    held,
    overrides = (number) => ({ created_by: agentOf(number) }),
  }: {
    held?: Promise<void>;
    overrides?: (number: number) => Parameters<typeof doneIssue>[1];
  } = {}
) => {
  const issues = Array.from({ length: count }, (_, index) =>
    doneIssue(index + 1, overrides(index + 1))
  );
  const agents = issues.map((_, index) =>
    listed(`agent-of-${index + 1}`, index === 2 ? "Aardvark" : `Worker ${index + 1}`)
  );
  return { issues, named: answerStatesRequests(agents, held).named };
};

test("another order reads the names of the agents on screen, not of every issue", async () => {
  const { issues, named } = byAgents(120);
  const server = answerDoneReads({ issues });
  openProject();
  const user = userEvent.setup();
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-120"));
  const drawn = new Set(keysShown());

  await user.click(screen.getByRole("button", { name: /^Title/ }));
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-1"));
  expect(server.wholes).toHaveLength(1);
  expect(await within(rowOf("CORE-1")).findByText("Worker 1")).toBeVisible();
  for (const key of keysShown()) drawn.add(key);
  expect(drawn.size).toBeLessThan(120);
  expect(
    [...named].filter((id) => !drawn.has(id.replace("agent-of-", "CORE-"))),
    "the agents named for an issue that no row drew"
  ).toEqual([]);
});

test.each([
  ["a filter", "f.author=Aardvark"],
  ["a search", "q=aardvark"],
  ["an order", "sort=author"],
  ["a group", "group=author"],
])("%s by the name of its creator finds an issue that is not on screen", async (_, params) => {
  const { issues } = byAgents(120);
  answerDoneReads({ issues });
  openProject();
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-120"));
  expect(keysShown()).not.toContain("CORE-3");

  act(() => goTo(`/projects/CORE/issues?view=done&${params}`));
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-3"));
});

test.each([
  ["a filter", "f.claim=Aardvark"],
  ["a search", "q=aardvark"],
  ["an order", "sort=claim"],
  ["a group", "group=claim"],
])(
  "%s of Open by the name of the holder finds an issue that is not on screen",
  async (_, params) => {
    const { issues } = byAgents(120, {
      overrides: (number) => ({
        claim: { actor: agentOf(number), at: "2026-12-01T10:00:00Z" },
        closed_at: null,
        rank: String(121 - number).padStart(3, "0"),
        status: "in_progress",
      }),
    });
    answerDoneReads({ issues });
    openProject("/projects/CORE/issues?view=list");
    await waitFor(() => expect(keysShown()).toContain("CORE-120"));
    expect(keysShown()).not.toContain("CORE-3");

    act(() => goTo(`/projects/CORE/issues?view=list&${params}`));
    await waitFor(() => expect(keysShown()[0]).toBe("CORE-3"));
  }
);

test("a search for the name of an agent says that the names are still being read", async () => {
  const answer = Promise.withResolvers<void>();
  const { issues } = byAgents(120, { held: answer.promise });
  answerDoneReads({ issues });
  openProject("/projects/CORE/issues?view=done&q=aardvark");
  expect(await screen.findByText("Reading the agents' names…")).toBeVisible();

  answer.resolve();
  await waitFor(() => expect(keysShown()).toEqual(["CORE-3"]));

  act(() => goTo("/projects/CORE/issues?view=done&q=zebra"));
  expect(await screen.findByText("No issues match these filters.")).toBeVisible();
});

test("a search says that nothing matches once the read of the agents' names has failed", async () => {
  const answer = Promise.withResolvers<void>();
  answerDoneReads({ issues: [doneIssue(1, { created_by: agentOf(1) })] });
  answerRequests(
    http.get("/api/v2/agents/states", async () => {
      await answer.promise;
      return Response.json({ code: "INVALID_QUERY", error: "no names" }, { status: 400 });
    })
  );
  openProject("/projects/CORE/issues?view=done&q=aardvark");
  expect(await screen.findByText("Reading the agents' names…")).toBeVisible();

  answer.resolve();
  expect(await screen.findByText("No issues match these filters.")).toBeVisible();
  expect(screen.queryByText("Reading the agents' names…")).toBeNull();
});

test("the list of creators to filter by names an agent whose issue is not on screen", async () => {
  const { issues } = byAgents(120);
  answerDoneReads({ issues });
  openProject();
  const user = userEvent.setup();
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-120"));

  await user.click(screen.getByRole("button", { name: /Created by/, expanded: false }));
  await user.click(await screen.findByRole("option", { name: /Aardvark/ }));
  await waitFor(() => expect(keysShown()).toEqual(["CORE-3"]));
});

test("Done draws two labels and the number of the others, whose names are on hover", async () => {
  answerDoneReads({ issues: [doneIssue(1, { labels: ["legion", "type:proof", "infra", "ui"] })] });
  openProject();
  const row = within(await rowShown("CORE-1"));
  const more = row.getByRole("button", { name: "+2, show all 4 labels" });
  expect(more).toHaveAccessibleDescription("legion, type:proof, infra, ui");
  expect(row.getByText("type:proof").closest("[title]")).toHaveAttribute(
    "title",
    "legion, type:proof, infra, ui"
  );
  expect(row.getByText("legion")).toBeVisible();
  expect(row.queryByText("infra")).toBeNull();

  await userEvent.click(more);
  expect(row.getByText("infra")).toBeVisible();
  expect(row.getByText("ui")).toBeVisible();
});

test("Done does not mark an issue whose route has no holder", async () => {
  const unheld = { route: "notifications.agent.ses_gone", route_status: "no_holder" } as const;
  answerDoneReads({ issues: [doneIssue(1, unheld)] });
  openProject();
  await rowShown("CORE-1");
  expect(screen.queryByTestId("issue-route-unreachable")).toBeNull();
});

test("Done names the level of an inherited priority alone, and its source on hover", async () => {
  answerDoneReads({
    issues: [doneIssue(1, { priority: null, priority_from: "CORE-9", resolved_priority: 1 })],
  });
  openProject();
  const row = within(await rowShown("CORE-1"));
  const priority = row.getByRole("button", { name: /^Priority of CORE-1/ });
  expect(priority).toHaveTextContent(/^P1$/);
  expect(priority).toHaveAccessibleDescription(/^P1, from CORE-9\. /);
  expect(priority.closest("[data-list-part=priority]")).toHaveAttribute("title", "P1, from CORE-9");
  expect(row.queryByRole("link", { name: "CORE-9" })).toBeNull();
});

test.each([
  ["a server that does not know the new values", { older: true }],
  ["two builds that serve at once", { builds: ["/assets/index-a.js", "/assets/index-b.js"] }],
] as const)("%s gives the done issues newest close first, and no error", async (_, server) => {
  answerDoneReads({ issues: doneIssues(3), ...server });
  openProject();

  await doneTable();
  await waitFor(() => expect(keysShown()).toEqual(["CORE-3", "CORE-2", "CORE-1"]));
  expect(screen.getByRole("columnheader", { name: /Closed/ })).toBeVisible();
  expect(screen.queryByRole("alert")).toBeNull();
});

test("Finished's address opens Done's table for a reader of the Board, who keeps the Board", async () => {
  localStorage.setItem(VIEW_PREFERENCE, "board");
  answerDoneReads({ issues: doneIssues(1) });
  openProject("/projects/CORE/finished");

  await doneTable();
  expect(screen.getByTestId("location")).toHaveTextContent("/projects/CORE/issues?view=done");
  expect(localStorage.getItem(VIEW_PREFERENCE)).toBe("board");
});

const noWordOfTheProject = () => {
  expect(screen.queryByText(/Work \d/)).toBeNull();
  expect(screen.queryByText("This project has no done issues.")).toBeNull();
};

test.each([403, 404] as const)(
  "a %i of a read of Done shows Page not found, and nothing of the project",
  async (status) => {
    const server = answerDoneReads({
      issues: [...doneIssues(2), doneIssue(1, { key: "OPS-1" })],
    });
    const client = openProject();
    await waitFor(() => expect(keysShown()).toEqual(["CORE-2", "CORE-1"]));

    server.access = { status };
    act(() => void client.invalidateQueries({ queryKey: doneIssuesKey("CORE") }));
    await screen.findByRole("heading", { name: "Page not found" });
    noWordOfTheProject();
    expect(screen.queryByRole("heading", { name: "Core" })).toBeNull();
    expect(document.title).not.toContain("Core");

    act(() => goTo("/projects/OPS/issues?view=done"));
    await waitFor(() => expect(keysShown()).toEqual(["OPS-1"]));
  }
);

test("a project that went out of reach is never said to have no done issues", async () => {
  const server = answerDoneReads({ issues: doneIssues(2) });
  const client = openProject();
  await waitFor(() => expect(keysShown()).toEqual(["CORE-2", "CORE-1"]));

  const projects = Promise.withResolvers<void>();
  const asked = server.projectReads.length;
  server.access = "hidden";
  server.hold = { projects: projects.promise };
  act(() => refreshQueries(client, lostConnectionReads));
  await waitFor(() => expect(server.projectReads.length).toBeGreaterThan(asked));
  await afterFrameAndTasks();
  expect(screen.queryByText("This project has no done issues.")).toBeNull();
  expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("Core");
  projects.resolve();
  await screen.findByRole("heading", { name: "Page not found" });
  noWordOfTheProject();
  expect(document.title).toBe("Not found · Dispatch");
});

const pastTheRefetchInterval = () => setSystemTime(Date.now() + MIN_REFETCH_INTERVAL_MS);

test("after a lost connection Done keeps its project's name while the list of projects is read again", async () => {
  const server = answerDoneReads({ issues: doneIssues(1) });
  const client = openProject();
  try {
    await waitFor(() => expect(keysShown()).toEqual(["CORE-1"]));
    const heading = screen.getByRole("heading", { level: 1, name: "Core" });
    expect(document.title).toBe("CORE · Core · Dispatch");
    const asked = server.projectReads.length;
    const list = Promise.withResolvers<void>();
    server.hold = { projects: list.promise };

    pastTheRefetchInterval();
    act(() => refreshQueries(client, readsAfterGap));
    await waitFor(() => expect(server.projectReads.length).toBe(asked + 1));
    await afterFrameAndTasks();
    expect(heading.textContent).toBe("Core");
    expect(heading).toHaveAttribute("title", "Core");
    expect(document.title).toBe("CORE · Core · Dispatch");
    expect(keysShown()).toEqual(["CORE-1"]);

    await act(async () => list.resolve());
    await afterFrameAndTasks();
    expect(screen.getByRole("heading", { level: 1 })).toBe(heading);
    expect(heading.textContent).toBe("Core");
  } finally {
    setSystemTime();
  }
});

test("a read of the projects begun before the lost connection is asked for once more, and Done keeps the name", async () => {
  const server = answerDoneReads({ issues: doneIssues(1) });
  const client = openProject();
  try {
    await waitFor(() => expect(keysShown()).toEqual(["CORE-1"]));
    const heading = screen.getByRole("heading", { level: 1, name: "Core" });
    const asked = server.projectReads.length;
    const before = Promise.withResolvers<void>();
    server.hold = { projects: before.promise };
    pastTheRefetchInterval();
    act(() => refreshQueries(client, [{ queryKey: projectsQuery().queryKey }]));
    await waitFor(() => expect(server.projectReads.length).toBe(asked + 1));
    expect(heading.textContent).toBe("Core");

    const after = Promise.withResolvers<void>();
    server.hold = { projects: after.promise };
    act(() => refreshQueries(client, readsAfterGap));
    await afterFrameAndTasks();
    pastTheRefetchInterval();
    await act(async () => before.resolve());
    await waitFor(() => expect(server.projectReads.length).toBe(asked + 2));
    expect(heading.textContent).toBe("Core");

    await act(async () => after.resolve());
    await afterFrameAndTasks();
    expect(server.projectReads.length).toBe(asked + 2);
    expect(heading.textContent).toBe("Core");
  } finally {
    setSystemTime();
  }
});

test("a project with no done issue says so", async () => {
  answerDoneReads();
  openProject();
  expect(await screen.findByText("This project has no done issues.")).toBeVisible();
  expect(screen.getByRole("tab", { name: "Done 0" })).toHaveAttribute("aria-selected", "true");
});

test("a project that became readable opens from a directory that lacks it", async () => {
  answerDoneReads({ issues: doneIssues(1) });
  openProject("/projects/CORE/issues?view=done", (client) => client.setQueryData(["projects"], []));
  await waitFor(() => expect(keysShown()).toEqual(["CORE-1"]));
});

test("a failed read of Done says so, and a retry that succeeds clears it", async () => {
  const server = answerDoneReads({ failing: true, issues: doneIssues(1) });
  openProject();
  const user = userEvent.setup();
  expect(await screen.findByRole("alert")).toHaveTextContent("Could not load");

  server.failing = false;
  await user.click(screen.getByRole("button", { name: "Retry loading issues" }));
  await waitFor(() => expect(keysShown()).toEqual(["CORE-1"]));
  expect(screen.queryByRole("alert")).toBeNull();
});

const withOneOlderLabel = () =>
  [...doneIssues(60), doneIssue(61, { labels: ["bug"] })].map((issue) =>
    issue.key === "CORE-1" ? { ...issue, labels: ["docs"] } : issue
  );

test("a filter menu whose count could not be read says so, and one retry reads it again", async () => {
  const server = answerDoneReads({ issues: withOneOlderLabel() });
  openProject();
  const user = userEvent.setup();
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-61"));
  server.failing = true;
  await user.click(screen.getByRole("button", { name: "Filter Labels" }));
  expect(await screen.findByRole("option", { name: /^bug/ })).toBeVisible();
  expect(await screen.findByRole("alert")).toHaveTextContent("Could not load issues.");
  expect(keysShown()[0], "the page that was read stays").toBe("CORE-61");

  await user.click(screen.getByRole("button", { name: /Next/ }));
  expect(await screen.findByText(DONE_OLD)).toBeVisible();
  expect(screen.getAllByRole("button", { name: /^Retry/ })).toHaveLength(1);
  expect(keysShown()[0], "the page that was read stays").toBe("CORE-61");
  server.failing = false;
  const counts = server.wholes.length;
  await user.click(screen.getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-11"));
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
  expect(server.wholes).toHaveLength(counts + 1);
  await user.click(screen.getByRole("button", { name: "Filter Labels" }));
  expect(await screen.findByRole("option", { name: /^docs/ })).toBeVisible();
});

test("a count that fails after its filter menu closed says nothing", async () => {
  const count = Promise.withResolvers<void>();
  const server = answerDoneReads({ hold: { wholes: count.promise }, issues: withOneOlderLabel() });
  const client = openProject();
  const user = userEvent.setup();
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-61"));
  await user.click(screen.getByRole("button", { name: "Filter Labels" }));
  await waitFor(() => expect(server.wholes).toHaveLength(1));
  await user.keyboard("{Escape}");
  server.failing = true;
  count.resolve();
  await waitFor(() => expect(client.isFetching({ queryKey: doneIssuesKey("CORE") })).toBe(0));
  expect(screen.queryByRole("alert")).toBeNull();
  expect(keysShown()[0]).toBe("CORE-61");
});

test("a filter menu opened on the last page keeps it while an older, shorter list stands", async () => {
  const server = answerDoneReads({ issues: doneIssues(50) });
  const client = openProject();
  const user = userEvent.setup();
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-50"));
  await user.click(screen.getByRole("button", { name: "Filter Labels" }));
  await waitFor(() => expect(server.wholes).toHaveLength(1));
  await user.keyboard("{Escape}");
  server.issues = doneIssues(51);
  act(() => void client.invalidateQueries({ queryKey: doneIssuesKey("CORE") }));
  await user.click(await screen.findByRole("button", { name: /Next/ }));
  await waitFor(() => expect(keysShown()).toEqual(["CORE-1"]));

  const count = Promise.withResolvers<void>();
  server.hold = { wholes: count.promise };
  await user.click(screen.getByRole("button", { name: "Filter Labels" }));
  await waitFor(() => expect(server.wholes).toHaveLength(2));
  expect(keysShown()).toEqual(["CORE-1"]);
  count.resolve();
  await waitFor(() => expect(client.isFetching({ queryKey: doneIssuesKey("CORE") })).toBe(0));
  expect(keysShown()).toEqual(["CORE-1"]);
});

test("a filter menu of a list with no done issue stays open", async () => {
  const server = answerDoneReads();
  const client = openProject();
  const user = userEvent.setup();
  await screen.findByText("This project has no done issues.");
  await user.click(screen.getByRole("button", { name: "Filter Labels" }));
  await waitFor(() => expect(server.wholes).toHaveLength(1));
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(screen.getByRole("button", { name: "Filter Labels" })).toHaveAttribute(
    "aria-expanded",
    "true"
  );
});

test("a search that could not be read leaves no error over the page once it is cleared", async () => {
  const server = answerDoneReads({ issues: doneIssues(2) });
  openProject();
  const user = userEvent.setup();
  await waitFor(() => expect(keysShown()).toEqual(["CORE-2", "CORE-1"]));
  server.failing = true;
  await user.type(screen.getByRole("searchbox"), "Work 1");
  await screen.findByRole("alert");

  server.failing = false;
  await user.clear(screen.getByRole("searchbox"));
  await waitFor(() => expect(keysShown()).toEqual(["CORE-2", "CORE-1"]));
  expect(screen.queryByRole("alert")).toBeNull();
});

test("an address past the last page opens the last page", async () => {
  answerDoneReads({ issues: doneIssues(30) });
  openProject("/projects/CORE/issues?view=done&size=25&page=9");
  await waitFor(() => expect(keysShown()).toHaveLength(5));
  expect(screen.getByTestId("location")).toHaveTextContent("page=2");
});

test("the tabs change the view, and an unknown view is the open issues", async () => {
  answerDoneReads({
    issues: [doneIssue(1), doneIssue(2, { closed_at: null, status: "todo" })],
  });
  openProject("/projects/CORE/issues?view=closed");
  const user = userEvent.setup();

  await screen.findByRole("table", { name: "Project issues table" });
  await waitFor(() => expect(keysShown()).toEqual(["CORE-2"]));
  await user.click(await screen.findByRole("tab", { name: "Done 1" }));
  await waitFor(() => expect(keysShown()).toEqual(["CORE-1"]));
  expect(screen.getByTestId("location")).toHaveTextContent(/^\/projects\/CORE\/issues\?view=done$/);
  expect(screen.getByRole("tab", { name: "Done 1" })).toHaveFocus();
  await user.click(await screen.findByRole("tab", { name: "Open 1" }));
  await waitFor(() => expect(keysShown()).toEqual(["CORE-2"]));
  expect(screen.getByTestId("location")).toHaveTextContent(/^\/projects\/CORE\/issues$/);
});

test("the tab Open pressed in Done lists the open issues for a reader who prefers the Board", async () => {
  answerDoneReads({
    issues: [doneIssue(1), doneIssue(2, { closed_at: null, status: "todo" })],
  });
  localStorage.setItem(VIEW_PREFERENCE, "board");
  openProject("/projects/CORE/issues?view=done", (client) =>
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" })
  );
  const user = userEvent.setup();
  await rowShown("CORE-1");
  await user.click(await screen.findByRole("tab", { name: "Open 1" }));
  await waitFor(() => expect(keysShown()).toEqual(["CORE-2"]));
  expect(screen.getByRole("tab", { name: "Open 1" })).toHaveFocus();
});

const openTab = () => screen.findByRole("tab", { name: /^Open/ });
const doneTab = () => screen.findByRole("tab", { name: /^Done/ });
const pressKeyOn = async (user: UserEvent, control: HTMLElement) => {
  act(() => control.focus());
  await user.keyboard("{Enter}");
};
const sortByTitle = () =>
  within(screen.getByRole("columnheader", { name: /^Title/ })).getByRole("button", {
    name: /^Title/,
  });

test.each([
  {
    from: "/projects/CORE/issues",
    name: "the tab Done by key",
    press: async (user: UserEvent) => pressKeyOn(user, await doneTab()),
  },
  {
    from: "/projects/CORE/issues",
    name: "the tab Done by mouse",
    press: async (user: UserEvent) => user.click(await doneTab()),
  },
  {
    before: async (user: UserEvent, client: DispatchQueryClient) => {
      await user.click(await openTab());
      await rowShown("CORE-99");
      await client.invalidateQueries({ queryKey: doneIssuesKey("CORE"), refetchType: "none" });
    },
    from: "/projects/CORE/issues?view=done",
    name: "the tab Done by key, for rows that were read before",
    press: async (user: UserEvent) => pressKeyOn(user, await doneTab()),
  },
  {
    from: "/projects/CORE/issues?view=done",
    name: "a sort by key",
    press: async (user: UserEvent) => pressKeyOn(user, sortByTitle()),
  },
  {
    from: "/projects/CORE/issues?view=done",
    name: "a sort by mouse",
    press: async (user: UserEvent) => user.click(sortByTitle()),
  },
  {
    from: "/projects/CORE/issues?view=done",
    name: "a page size",
    press: async (user: UserEvent) => {
      await user.click(screen.getByRole("button", { name: pickNamed("Rows per page") }));
      await user.click(await screen.findByRole("option", { name: "100 per page" }));
    },
  },
  {
    from: "/projects/CORE/issues?view=done&page=2",
    name: "Previous page",
    press: async (user: UserEvent) =>
      pressKeyOn(user, screen.getByRole("button", { name: /Previous/ })),
  },
  {
    from: "/projects/CORE/issues?view=done",
    name: "a pick in the filter Closed",
    press: async (user: UserEvent) => {
      await user.click(screen.getByRole("button", { name: "Filter Closed" }));
      await user.click(await screen.findByRole("button", { name: "7 days" }));
    },
  },
  {
    from: "/projects/CORE/issues?view=done",
    name: "the filter Labels, opened",
    press: async (user: UserEvent) =>
      pressKeyOn(user, screen.getByRole("button", { name: "Filter Labels" })),
  },
])(
  "a page of Done that a press asked for, refused long after it, gives the focus to Back to inbox: $name",
  async ({ before, from, press }) => {
    const server = answerDoneReads({
      issues: [...doneIssues(60), doneIssue(99, { closed_at: null, status: "todo" })],
    });
    const stopFixup = emulateChromiumFocusFixup();
    const deployment = Promise.withResolvers<void>();
    const answer = Promise.withResolvers<void>();
    const client = openProject(from);
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(keysShown()).not.toEqual([]));
      await before?.(user, client);
      server.access = { status: 403 };
      server.hold = {
        builds: deployment.promise,
        pages: answer.promise,
        wholes: answer.promise,
      };
      await press(user);
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      deployment.resolve();
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      expect(screen.queryByRole("heading", { name: "Page not found" })).toBeNull();
      expect(document.body, "the focus stays in the page while the read is out").not.toHaveFocus();
      answer.resolve();
      const back = await screen.findByRole("link", { name: "Back to inbox" });
      await afterFrameAndTasks();
      expect(back).toHaveFocus();
    } finally {
      deployment.resolve();
      answer.resolve();
      stopFixup();
    }
  }
);

test.each([
  { focused: () => screen.getByRole("tab", { name: /^Done/ }), name: "a tab" },
  { focused: () => within(rowOf("CORE-60")).getAllByRole("link")[0], name: "a row" },
])(
  "a page of Done refused when it is read again by itself does not move the focus from $name",
  async ({ focused }) => {
    const server = answerDoneReads({ issues: doneIssues(60) });
    const stopFixup = emulateChromiumFocusFixup();
    const client = openProject();
    try {
      await rowShown("CORE-60");
      await openCountAnswered(client);
      act(() => focused()?.focus());
      expect(document.body).not.toHaveFocus();
      await afterFrameAndTasks();
      server.access = { status: 403 };
      await act(() => client.invalidateQueries({ queryKey: doneIssuesKey("CORE") }));
      await screen.findByRole("heading", { name: "Page not found" });
      await afterFrameAndTasks();
      expect(screen.getByRole("link", { name: "Back to inbox" })).not.toHaveFocus();
    } finally {
      stopFixup();
    }
  }
);

test("a first read of the facts that is refused by itself does not move the focus from a row of Done", async () => {
  const server = answerDoneReads({ issues: doneIssues(3) });
  const answer = Promise.withResolvers<void>();
  const stopFixup = emulateChromiumFocusFixup();
  server.hold = { pages: answer.promise };
  openProject("/projects/CORE/issues?view=done&sort=title");
  try {
    await rowShown("CORE-3");
    await waitFor(() => expect(pagesWithFacts(server)).toHaveLength(1));
    act(() => within(rowOf("CORE-3")).getAllByRole("link")[0]?.focus());
    await afterFrameAndTasks();
    server.access = { status: 403 };
    answer.resolve();
    const back = await screen.findByRole("link", { name: "Back to inbox" });
    await afterFrameAndTasks();
    expect(back).not.toHaveFocus();
  } finally {
    answer.resolve();
    stopFixup();
  }
});

test("a refusal does not take the focus of a reader who types in the box of a filter of Done", async () => {
  const server = answerDoneReads({ issues: doneIssues(60) });
  const answer = Promise.withResolvers<void>();
  const stopFixup = emulateChromiumFocusFixup();
  openProject();
  const user = userEvent.setup();
  try {
    await rowShown("CORE-60");
    server.access = { status: 403 };
    server.hold = { wholes: answer.promise };
    await user.click(screen.getByRole("button", { name: "Filter Labels" }));
    await user.type(await screen.findByRole("combobox", { name: /labels/i }), "ba");
    answer.resolve();
    const back = await screen.findByRole("link", { name: "Back to inbox" });
    await afterFrameAndTasks();
    expect(back).not.toHaveFocus();
  } finally {
    answer.resolve();
    stopFixup();
  }
});

test("the tab Open keeps the focus when the first read of the open issues is refused", async () => {
  const server = answerDoneReads({
    issues: [doneIssue(1), doneIssue(2, { closed_at: null, status: "todo" })],
  });
  openProject();
  const user = userEvent.setup();
  await rowShown("CORE-1");
  const tab = await screen.findByRole("tab", { name: "Open 1" });
  server.access = { status: 403 };
  await user.click(tab);
  expect(await screen.findByRole("alert")).toHaveTextContent("Could not load issues.");
  expect(screen.getByRole("tab", { name: /^Open/ })).toHaveFocus();
});

const openCountAnswered = (client: DispatchQueryClient) =>
  waitFor(() =>
    expect(client.getQueryData(issueCountQuery("CORE", openIssueStatuses).queryKey)).toBeDefined()
  );

test("the tab that is not open shows its 0 once a later read of the projects still lists the project", async () => {
  const projects = Promise.withResolvers<void>();
  answerDoneReads({ hold: { projects: projects.promise }, issues: doneIssues(1) });
  const client = openProject("/projects/CORE/issues?view=done", (before) =>
    before.setQueryData(projectsQuery().queryKey, [CORE])
  );
  await rowShown("CORE-1");
  await openCountAnswered(client);
  expect(screen.getByRole("tab", { name: "Open" })).toBeVisible();
  projects.resolve();
  expect(await screen.findByRole("tab", { name: "Open 0" })).toBeVisible();
});

test("a project that went out of reach shows no 0 on the tab that is not open", async () => {
  const server = answerDoneReads({
    issues: [doneIssue(1), doneIssue(2, { closed_at: null, status: "todo" })],
  });
  const client = openProject();
  await screen.findByRole("tab", { name: "Open 1" });

  const projects = Promise.withResolvers<void>();
  server.access = "hidden";
  server.hold = { projects: projects.promise };
  act(() => refreshQueries(client, lostConnectionReads));
  await openCountAnswered(client);
  expect(screen.getByRole("tab", { name: "Open" })).toBeVisible();
  projects.resolve();
  await screen.findByRole("heading", { name: "Page not found" });
});

test.each([
  { read: "waits", says: "Loading closed issues…" },
  { read: "fails", says: /Could not load closed issues/ },
])(
  "the open tab shows no number from before its table's own when a filter's read $read",
  async ({ read, says }) => {
    const server = answerDoneReads();
    const client = openProject();
    const user = userEvent.setup();
    await user.click(await screen.findByRole("tab", { name: "Open 0" }));
    server.issues = [doneIssue(1, { closed_at: null, status: "todo" })];
    act(() => void client.invalidateQueries());
    expect(await screen.findByRole("tab", { name: "Open 1" })).toBeVisible();

    const whole = Promise.withResolvers<void>();
    if (read === "fails") server.failing = true;
    else server.hold = { wholes: whole.promise };
    await user.click(screen.getByRole("button", { name: /^Filter Status/ }));
    await user.click(screen.getByRole("option", { name: /^Done/ }));
    expect(await screen.findByText(says)).toBeVisible();
    expect(keysShown()).toEqual(["CORE-1"]);
    expect(screen.getByRole("tab", { name: "Open" })).toBeVisible();
    whole.resolve();
  }
);

test("a later read of the projects that fails leaves the page and its list", async () => {
  const server = answerDoneReads({
    issues: [doneIssue(1), doneIssue(2, { closed_at: null, status: "todo" })],
  });
  const client = openProject();
  await screen.findByRole("tab", { name: "Open 1" });
  await rowShown("CORE-1");

  server.failingProjects = true;
  server.issues = [doneIssue(1)];
  act(() => void client.invalidateQueries({ queryKey: ["issues"] }));
  await waitFor(() => expect(client.getQueryState(projectsQuery().queryKey)?.status).toBe("error"));
  expect(screen.getByRole("heading", { level: 1, name: "Core" })).toBeVisible();
  expect(keysShown()).toEqual(["CORE-1"]);
  expect(screen.getByRole("tab", { name: "Open" })).toBeVisible();
});

test("a list of projects without the project, whose next read fails, says that it could not load", async () => {
  answerDoneReads({ failingProjects: true, issues: doneIssues(1) });
  openProject("/projects/CORE/issues?view=done", (client) =>
    client.setQueryData(projectsQuery().queryKey, [])
  );
  expect(await screen.findByText("Could not load this project.")).toBeVisible();
});

test("a project page whose projects were never read says that it could not load", async () => {
  answerDoneReads({ failingProjects: true, issues: doneIssues(1) });
  openProject();
  expect(await screen.findByText("Could not load this project.")).toBeVisible();
});

test("the Board picked in Done opens the Board of the open issues", async () => {
  answerBoardReads([]);
  answerDoneReads({ issues: doneIssues(1) });
  openProject("/projects/CORE/issues?view=done", (client) =>
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" })
  );
  const user = userEvent.setup();
  await doneTable();
  await user.click(screen.getByRole("button", { name: "Board" }));
  await waitFor(() =>
    expect(screen.getByTestId("location")).toHaveTextContent(/^\/projects\/CORE\/issues$/)
  );
  expect(localStorage.getItem(VIEW_PREFERENCE)).toBe("board");
  expect(screen.queryByRole("table", { name: "Done issues table" })).toBeNull();
});

test("Clear filters in Done leaves every done issue, newest close first", async () => {
  answerDoneReads({ issues: doneIssues(3) });
  openProject("/projects/CORE/issues?view=done&q=Work+2");
  const user = userEvent.setup();
  await waitFor(() => expect(keysShown()).toEqual(["CORE-2"]));
  await user.click(screen.getByRole("button", { name: "Clear filters" }));
  await waitFor(() => expect(keysShown()).toEqual(["CORE-3", "CORE-2", "CORE-1"]));
  expect(screen.getByTestId("location")).toHaveTextContent(/^\/projects\/CORE\/issues\?view=done$/);
});

test("Done draws none of the List's own filters, and the tab Open brings them back", async () => {
  answerDoneReads({
    issues: [doneIssue(1), doneIssue(2, { closed_at: null, status: "todo" })],
  });
  openProject();
  const user = userEvent.setup();
  const filter = () => screen.getByRole("button", { name: /^Filter( · \d+)?$/ });
  await rowShown("CORE-1");
  expect(filter()).toHaveAccessibleName("Filter");
  expect(screen.queryByRole("button", { name: "Clear filters" })).toBeNull();
  expect(screen.queryByRole("button", { name: /^Filter Status/ })).toBeNull();
  await user.click(filter());
  const panel = await screen.findByRole("dialog", { name: "Filter" });
  expect(within(panel).queryAllByRole("button", { name: /^Remove / })).toEqual([]);
  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("dialog", { name: "Filter" })).toBeNull());

  await user.click(screen.getByRole("tab", { name: "Open 1" }));
  await waitFor(() => expect(keysShown()).toEqual(["CORE-2"]));
  expect(screen.getByRole("button", { name: /^Filter Status: \d+ picked$/ })).toBeVisible();
  expect(filter()).toHaveAccessibleName("Filter");
  expect(screen.queryByRole("button", { name: "Clear filters" })).toBeNull();
});

test.each(["step.recorded", "plan.recorded"] as const)(
  "a %s reads the facts of Done again",
  async (type) => {
    const server = answerDoneReads({ issues: doneIssues(1) });
    const client = openProject();
    await waitFor(() => expect(keysShown()).toEqual(["CORE-1"]));
    server.facts = (key) => planFacts(key, { attempts: 77 });
    const recorded = {
      issue_key: null,
      payload: { issue: "CORE-1" },
      project: "CORE",
      type,
    } as unknown as DispatchEvent;
    act(() => refreshQueries(client, eventRefreshTargets(recorded, "alice")));
    expect(await within(rowOf("CORE-1")).findByText("77")).toBeVisible();
  }
);

test("the facts come when the deployment has one build again", async () => {
  await inABrowser(() =>
    onFakeClock(async () => {
      const server = answerDoneReads({
        builds: ["/assets/index-a.js", "/assets/index-b.js"],
        issues: doneIssues(1),
      });
      openProject();
      await onRealTurns(() => keysShown().length === 1, "the issue is listed");
      expect(pagesWithFacts(server)).toEqual([]);

      server.builds = ["/assets/index-a.js"];
      await tick(60_000);
      await onRealTurns(
        () => within(rowOf("CORE-1")).queryByText("30m") !== null,
        "the duration is shown"
      );
    })
  );
});

async function afterADeploy(body: () => Promise<void>): Promise<void> {
  const entry = runningPage("/assets/index-current.js");
  try {
    await body();
  } finally {
    entry.remove();
  }
}

test("a tab that a deploy left behind asks the one build that serves for the facts", () =>
  afterADeploy(async () => {
    const server = answerDoneReads({
      builds: ["/assets/index-next.js"],
      issues: doneIssues(1),
    });
    openProject();

    expect(await within(await rowShown("CORE-1")).findByText("30m")).toBeVisible();
    expect(pagesAsked(server)).toEqual([["0", "50"]]);
    expect(server.wholes).toEqual([]);
  }));

test("a tab that a rollback left ahead keeps its rows, and does not ask for the facts again", () =>
  afterADeploy(() =>
    inABrowser(() =>
      onFakeClock(async () => {
        const server = answerDoneReads({
          builds: ["/assets/index-before.js"],
          issues: doneIssues(2),
          older: true,
        });
        openProject();
        await onRealTurns(() => keysShown().length === 2, "the issues are listed");
        expect(pagesAsked(server)).toEqual([["0", "50"]]);

        await tick(60_000);
        const wholes = server.wholes.length;
        try {
          act(() => focusManager.setFocused(false));
          await act(async () => focusManager.setFocused(true));
          await onRealTurns(() => server.wholes.length > wholes, "the issues are read again");
          await tick(1_000);
        } finally {
          await act(async () => focusManager.setFocused(undefined));
        }
        expect(pagesAsked(server)).toEqual([["0", "50"]]);
        expect(keysShown()).toEqual(["CORE-2", "CORE-1"]);
        expect(screen.queryByRole("alert")).toBeNull();
      })
    )
  ));

const DONE_OLD = "Could not refresh the issues. Showing what was last loaded.";
const nextPage = () => screen.getByRole("button", { name: /Next/ });
const loseConnection = (client: DispatchQueryClient) =>
  act(async () => {
    forgetUndrawnReads(client, lostConnectionReads);
    refreshQueries(client, lostConnectionReads);
  });
const readDoneAgain = (client: DispatchQueryClient) =>
  act(async () => client.invalidateQueries({ queryKey: doneIssuesKey("CORE") }));

test("a lost connection keeps the rows of Done and the focus until they are read again", async () => {
  const server = answerDoneReads({ issues: doneIssues(60) });
  const client = openProject();
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-60"));
  for (const control of [
    within(rowOf("CORE-60")).getByRole("link", { name: /Work 60/ }),
    nextPage(),
    screen.getByRole("tab", { name: /^Done/ }),
  ]) {
    act(() => control.focus());
    const held = Promise.withResolvers<void>();
    server.hold = { pages: held.promise };
    const asked = server.pages.length;
    await loseConnection(client);
    await waitFor(() => expect(server.pages.length).toBeGreaterThan(asked));
    await afterFrameAndTasks();
    expect(keysShown()[0]).toBe("CORE-60");
    expect(control).toHaveFocus();
    await act(async () => held.resolve());
    await afterFrameAndTasks();
    expect(keysShown()[0]).toBe("CORE-60");
    expect(control).toHaveFocus();
  }
});

test("Next page of Done is held, says that it loads and keeps the rows, their numbers and the focus while its read is out, and when that read gets no answer", async () => {
  const server = answerDoneReads({ issues: doneIssues(60) });
  const stopFixup = emulateChromiumFocusFixup();
  const user = userEvent.setup();
  openProject();
  try {
    await waitFor(() => expect(keysShown()[0]).toBe("CORE-60"));
    const next = nextPage();
    const pager = within(screen.getByTestId("issues-table-pager"));
    act(() => next.focus());
    server.failing = true;
    for (const press of ["the first press", "a press after no answer"]) {
      const answer = Promise.withResolvers<void>();
      server.hold = { pages: answer.promise };
      const asked = pagesAsked(server).length;
      await user.keyboard("{Enter}{Enter}");
      await waitFor(() => expect(next, press).toHaveTextContent(/^Loading next page…$/));
      await afterFrameAndTasks();
      expect(next).toHaveAttribute("aria-disabled", "true");
      expect(next).toHaveFocus();
      expect(pagesAsked(server).slice(asked)).toEqual([["50", "50"]]);
      expect(keysShown()[0]).toBe("CORE-60");
      expect(pager.getByText("Rows 1–50")).toBeVisible();
      expect(pager.getByText("Page 1 of 2")).toBeVisible();

      await act(async () => answer.resolve());
      await waitFor(() => expect(next).toHaveTextContent(/^Next ›$/));
      expect(screen.getByText(DONE_OLD)).toBeVisible();
      expect(next).not.toHaveAttribute("aria-disabled");
      expect(next).toHaveFocus();
      expect(keysShown()[0]).toBe("CORE-60");
      expect(pager.getByText("Rows 1–50")).toBeVisible();
    }

    server.failing = false;
    await user.click(screen.getByRole("button", { name: /^Retry/ }));
    await waitFor(() => expect(keysShown()[0]).toBe("CORE-10"));
    expect(pager.getByText("Rows 51–60")).toBeVisible();
    expect(pager.getByText("Page 2 of 2")).toBeVisible();
    expect(screen.queryByText(DONE_OLD)).toBeNull();
    expect(document.body).not.toHaveFocus();
  } finally {
    stopFixup();
  }
});

test("Previous page and a page size of Done say that they load", async () => {
  const server = answerDoneReads({ issues: doneIssues(60) });
  openProject("/projects/CORE/issues?view=done&page=2");
  const user = userEvent.setup();
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-10"));
  const pager = within(screen.getByTestId("issues-table-pager"));
  const first = Promise.withResolvers<void>();
  server.hold = { pages: first.promise };
  const previous = screen.getByRole("button", { name: "‹ Previous" });
  await user.click(previous);
  await waitFor(() => expect(previous).toHaveTextContent("Loading previous page…"));
  expect(pager.getByText("Page 2 of 2")).toBeVisible();
  first.resolve();
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-60"));
  expect(previous).toHaveFocus();

  await user.click(nextPage());
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-10"));
  const wider = Promise.withResolvers<void>();
  server.hold = { pages: wider.promise };
  await user.click(screen.getByRole("button", { name: pickNamed("Rows per page") }));
  await user.click(await screen.findByRole("option", { name: "100 per page" }));
  expect(await pager.findByText("Loading page…")).toBeVisible();
  expect(previous).toHaveTextContent(/^‹ Previous$/);
  expect(previous).toHaveAttribute("aria-disabled", "true");
  expect(pager.getByText("Rows 51–60")).toBeVisible();
  wider.resolve();
  expect(await pager.findByText("Page 1 of 1")).toBeVisible();
  expect(pager.getByText("Rows 1–60")).toBeVisible();
});

test("Page not found for a count that a closed filter menu started goes once a later read of it succeeds", async () => {
  const server = answerDoneReads({ issues: withOneOlderLabel() });
  const client = openProject();
  const user = userEvent.setup();
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-61"));
  server.failing = true;
  await user.click(screen.getByRole("button", { name: "Filter Labels" }));
  const retry = await screen.findByRole("button", { name: "Retry loading issues" });
  await user.keyboard("{Escape}");
  server.failing = false;
  server.access = { status: 403 };
  await user.click(retry);
  await screen.findByRole("heading", { name: "Page not found" });

  server.access = "granted";
  act(() => void client.refetchQueries({ queryKey: doneIssuesKey("CORE") }));
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-61"));
});

test("a refused page of Done stays Page not found when the reader comes back to Done, until a read of it succeeds", async () => {
  const server = answerDoneReads({ issues: doneIssues(60) });
  openProject();
  const user = userEvent.setup();
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-60"));
  server.access = { status: 403 };
  await user.click(screen.getByRole("button", { name: "Next ›" }));
  await screen.findByRole("heading", { name: "Page not found" });

  act(() => goTo("/projects/CORE/issues"));
  await screen.findByRole("tab", { name: /^Open/ });
  const held = Promise.withResolvers<void>();
  server.access = "granted";
  server.hold = { pages: held.promise };
  act(() => goTo("/projects/CORE/issues?view=done"));
  await screen.findByRole("heading", { name: "Page not found" });
  noWordOfTheProject();
  held.resolve();
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-60"));
});

test.each([403, 404] as const)(
  "the rows of Done stay under one line when a later read gets no answer, and go at a %i",
  async (status) => {
    const server = answerDoneReads({ issues: doneIssues(60) });
    const client = openProject();
    await waitFor(() => expect(keysShown()[0]).toBe("CORE-60"));
    const next = nextPage();
    act(() => next.focus());
    server.failing = true;
    await readDoneAgain(client);
    expect(await screen.findByText(DONE_OLD)).toBeVisible();
    expect(screen.getAllByRole("button", { name: /^Retry/ })).toHaveLength(1);
    expect(keysShown()[0]).toBe("CORE-60");
    expect(next).toHaveFocus();

    server.failing = false;
    server.access = { status };
    await userEvent.setup().click(screen.getByRole("button", { name: /^Retry/ }));
    await screen.findByRole("heading", { name: "Page not found" });
    expect(keysShown()).toEqual([]);
    await waitFor(() => expect(screen.getByRole("link", { name: "Back to inbox" })).toHaveFocus());
  }
);

test.each([
  [403, 2],
  [404, 2],
  [403, 90],
] as const)(
  "Next page of Done, refused with %d after %d s, gives the focus to Back to inbox",
  async (status, seconds) => {
    const server = answerDoneReads({ issues: doneIssues(60) });
    const stopFixup = emulateChromiumFocusFixup();
    const answer = Promise.withResolvers<void>();
    openProject();
    try {
      await waitFor(() => expect(keysShown()[0]).toBe("CORE-60"));
      act(() => nextPage().focus());
      server.hold = { pages: answer.promise };
      server.access = { status };
      await onFakeClock(async () => {
        await userOnFakeClock().keyboard("{Enter}");
        await tick(seconds * 1_000, 1_000);
      });
      answer.resolve();
      const back = await screen.findByRole("link", { name: "Back to inbox" });
      await afterFrameAndTasks();
      expect(back).toHaveFocus();
      expect(keysShown()).toEqual([]);
    } finally {
      answer.resolve();
      stopFixup();
    }
  }
);

test("a lost connection keeps the last page of Done while the next page is read", async () => {
  const server = answerDoneReads({ issues: doneIssues(60) });
  const client = openProject();
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-60"));
  const answer = Promise.withResolvers<void>();
  server.hold = { pages: answer.promise };
  await userEvent.setup().click(nextPage());
  await loseConnection(client);
  await afterFrameAndTasks();
  expect(keysShown()[0]).toBe("CORE-60");
  await act(async () => answer.resolve());
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-10"));
});

test("leaving Done aborts its pending read, and its late answer draws nothing", async () => {
  const held = Promise.withResolvers<void>();
  const server = answerDoneReads({ hold: { pages: held.promise }, issues: doneIssues(1) });
  openProject();
  await waitFor(() => expect(server.signals).toHaveLength(1));
  act(() => goTo("/projects/CORE/issues"));
  await waitFor(() => expect(server.signals[0]?.aborted).toBe(true));
  server.access = { status: 404 };
  act(() => goTo("/projects/CORE/issues?view=done"));
  await act(async () => held.resolve());
  await screen.findByRole("heading", { name: "Page not found" });
  expect(keysShown()).toEqual([]);
});

test("the focus stays in the page when Done is read again under a Retry that nobody pressed", async () => {
  const server = answerDoneReads({ failing: true, issues: doneIssues(1) });
  const client = openProject();
  const retry = await screen.findByRole("button", { name: "Retry loading issues" });
  act(() => retry.focus());
  const held = Promise.withResolvers<void>();
  server.failing = false;
  server.hold = { pages: held.promise };

  const asked = server.pages.length;
  act(() => refreshQueries(client, lostConnectionReads));
  await waitFor(() => expect(server.pages.length).toBeGreaterThan(asked));
  await afterFrameAndTasks();
  expect(retry).toHaveFocus();

  held.resolve();
  await waitFor(() => expect(keysShown()).toEqual(["CORE-1"]));
  expect(screen.getByRole("region", { name: "Done issues" })).toHaveFocus();
});

test("a list of done issues that Dispatch refuses says so and offers no Retry", async () => {
  answerDoneReads({ failing: "refused", issues: doneIssues(1) });
  openProject();
  expect(await screen.findByRole("alert")).toHaveTextContent(/^Could not load/);
  expect(screen.queryByRole("button", { name: /^Retry/ })).toBeNull();
});

test("the focus stays in the page when a failed refresh over standing rows is made good by the next one", async () => {
  const server = answerDoneReads({ issues: doneIssues(30) });
  const client = openProject("/projects/CORE/issues?view=done&sort=title&size=25");
  expect(await within(await rowShown("CORE-1")).findByText("30m")).toBeVisible();
  const refresh = () =>
    act(() => void client.invalidateQueries({ queryKey: doneIssuesKey("CORE") }));

  server.failing = true;
  refresh();
  const retry = await screen.findByRole("button", { name: "Retry" });
  act(() => retry.focus());
  server.failing = false;
  refresh();
  await waitFor(() => expect(retry).not.toBeInTheDocument());
  expect(screen.getByRole("region", { name: "Done issues" })).toHaveFocus();
});

test("a failed read of the facts leaves the rows, and a retry that succeeds clears it", async () => {
  const server = answerDoneReads({ issues: doneIssues(30) });
  openProject("/projects/CORE/issues?view=done&sort=title&size=25");
  const user = userEvent.setup();
  expect(await within(await rowShown("CORE-1")).findByText("30m")).toBeVisible();

  server.failing = true;
  await user.click(screen.getByRole("button", { name: /Next/ }));
  expect(await screen.findByRole("alert")).toHaveTextContent("Could not load plans and ratings.");
  await rowShown("CORE-30");
  server.failing = false;
  await user.click(screen.getByRole("button", { name: "Retry loading plans and ratings" }));
  expect(await within(rowOf("CORE-30")).findByText("30m")).toBeVisible();
  expect(screen.queryByRole("alert")).toBeNull();
});

test("the last 7 days are one instant for as long as the page shows them", async () => {
  const server = answerDoneReads({ issues: [doneIssue(1, { closed_at: daysAgo(3) })] });
  const client = openProject("/projects/CORE/issues?view=done&f.closed=7d");
  await rowShown("CORE-1");
  act(() => void client.invalidateQueries({ queryKey: doneIssuesKey("CORE") }));
  await waitFor(() => expect(pagesWithFacts(server)).toHaveLength(2));
  const [first, second] = pagesWithFacts(server).map((params) => params.get("closed_from"));
  expect(second).toBe(first);
  expect(first?.slice(0, 10)).toBe(daysAgo(7).slice(0, 10));
});

test("a range of days that ends before it starts lists nothing and asks nothing", async () => {
  const server = answerDoneReads({ issues: doneIssues(1) });
  openProject("/projects/CORE/issues?view=done&f.closed=2026-12-20..2026-12-01");
  expect(await screen.findByText("No issues match these filters.")).toBeVisible();
  expect(screen.getByRole("tab", { name: "Done 0" })).toBeVisible();
  expect(pagesWithFacts(server)).toEqual([]);
  expect(server.wholes).toEqual([]);
});

const everyKey = [...doneIssuesKey("CORE"), "every"];
const pageKey = [...doneIssuesKey("CORE"), "page"];
const factsKey = [...doneIssuesKey("CORE"), "facts"];
const again = (client: DispatchQueryClient, queryKey: readonly unknown[]) =>
  act(() => client.refetchQueries({ queryKey }));

interface InDone {
  readonly client: DispatchQueryClient;
  readonly user: UserEvent;
}

const openLabels = ({ user }: InDone) =>
  user.click(screen.getByRole("button", { name: "Filter Labels" }));
const openLabelsCounted = async (done: InDone) => {
  await openLabels(done);
  await screen.findByRole("option", { name: /^docs/ });
};
const turnThePage = async ({ client, user }: InDone) => {
  await user.click(nextPage());
  await waitFor(() => expect(client.isFetching({ queryKey: doneIssuesKey("CORE") })).toBe(0));
};

test.each([
  { fails: turnThePage, name: "a page, then the count of a filter", refuses: openLabels },
  {
    fails: async (done: InDone) => {
      await openLabels(done);
      await screen.findByRole("button", { name: "Retry loading issues" });
    },
    name: "the count of a filter, then a page",
    refuses: turnThePage,
  },
  {
    before: openLabelsCounted,
    fails: ({ client }: InDone) => again(client, everyKey),
    name: "the count of an open filter, then the page behind it",
    refuses: ({ client }: InDone) => again(client, pageKey),
  },
  {
    before: openLabelsCounted,
    fails: ({ client }: InDone) => again(client, pageKey),
    name: "the page behind an open filter, then its count",
    refuses: ({ client }: InDone) => again(client, everyKey),
  },
  {
    fails: ({ client }: InDone) => again(client, factsKey),
    from: "&sort=title",
    name: "the plans and ratings, then the whole list",
    refuses: ({ client }: InDone) => again(client, everyKey),
  },
  {
    fails: ({ client }: InDone) => again(client, everyKey),
    from: "&sort=title",
    name: "the whole list, then the plans and ratings",
    refuses: ({ client }: InDone) => again(client, factsKey),
  },
])(
  "a refused read of Done takes the project away after another got no answer: $name",
  async ({ before, fails, from = "", refuses }) => {
    const server = answerDoneReads({ issues: withOneOlderLabel() });
    const client = openProject(`/projects/CORE/issues?view=done${from}`);
    const done = { client, user: userEvent.setup() };
    await waitFor(() => expect(keysShown()).not.toEqual([]));
    await waitFor(() => expect(client.isFetching({ queryKey: doneIssuesKey("CORE") })).toBe(0));
    await before?.(done);
    server.failing = true;
    await fails(done);
    expect(keysShown(), "the rows stay").not.toEqual([]);

    server.failing = false;
    server.access = { status: 403 };
    await refuses(done);
    await screen.findByRole("heading", { name: "Page not found" });
    expect(keysShown()).toEqual([]);
    noWordOfTheProject();

    server.access = "granted";
    await again(client, doneIssuesKey("CORE"));
    await waitFor(() => expect(keysShown()).not.toEqual([]));
  }
);

test("a count that is refused after its filter menu closed takes the project away", async () => {
  const count = Promise.withResolvers<void>();
  const server = answerDoneReads({ hold: { wholes: count.promise }, issues: withOneOlderLabel() });
  openProject();
  const user = userEvent.setup();
  await rowShown("CORE-61");
  await user.click(screen.getByRole("button", { name: "Filter Labels" }));
  await waitFor(() => expect(server.wholes).toHaveLength(1));
  await user.keyboard("{Escape}");
  server.access = { status: 403 };
  count.resolve();
  await screen.findByRole("heading", { name: "Page not found" });
  noWordOfTheProject();
});

test("Retry of a page of Done and the count of a filter waits for both", async () => {
  const count = Promise.withResolvers<void>();
  const server = answerDoneReads({ issues: withOneOlderLabel() });
  const client = openProject();
  const user = userEvent.setup();
  await rowShown("CORE-61");
  server.failing = true;
  await user.click(screen.getByRole("button", { name: "Filter Labels" }));
  await screen.findByRole("button", { name: "Retry loading issues" });
  await turnThePage({ client, user });
  const retry = await screen.findByRole("button", { name: "Retry" });
  const pages = pagesAsked(server).length;
  const counts = server.wholes.length;
  server.hold = { wholes: count.promise };
  await user.click(retry);
  await waitFor(() => expect(client.isFetching({ queryKey: pageKey })).toBe(0));
  await afterFrameAndTasks();
  const sent = pagesAsked(server).length;
  expect(sent).toBeGreaterThan(pages);
  expect(retry).toHaveAttribute("aria-disabled", "true");
  await user.click(retry);
  await afterFrameAndTasks();
  expect(pagesAsked(server)).toHaveLength(sent);
  expect(server.wholes).toHaveLength(counts + 1);
  count.resolve();
  await waitFor(() => expect(client.isFetching({ queryKey: everyKey })).toBe(0));
});

test("a sort of Done has the focus on Back to inbox when the plans and ratings it reads last are refused late", async () => {
  const server = answerDoneReads({ issues: doneIssues(60) });
  const answer = Promise.withResolvers<void>();
  const stopFixup = emulateChromiumFocusFixup();
  const client = openProject();
  const user = userEvent.setup();
  try {
    await rowShown("CORE-60");
    await waitFor(() => expect(client.isFetching({ queryKey: doneIssuesKey("CORE") })).toBe(0));
    const asked = pagesWithFacts(server).length;
    server.hold = { pages: answer.promise };
    await user.click(screen.getByRole("button", { name: /^(Sort by )?Title/ }));
    await waitFor(() => expect(pagesWithFacts(server)).toHaveLength(asked + 1));
    await act(() => new Promise((resolve) => setTimeout(resolve, 1_100)));
    expect(document.body).not.toHaveFocus();
    server.access = { status: 403 };
    answer.resolve();
    const back = await screen.findByRole("link", { name: "Back to inbox" });
    await afterFrameAndTasks();
    expect(back).toHaveFocus();
  } finally {
    answer.resolve();
    stopFixup();
  }
});

test.each([
  { name: "opened by its address", path: "/projects/CORE/issues?view=done", pressed: false },
  { name: "opened by its tab", path: "/projects/CORE/issues", pressed: true },
])(
  "the first page of Done, $name, refused once the reader has gone on to another tab",
  async ({ path, pressed }) => {
    const answer = Promise.withResolvers<void>();
    const server = answerDoneReads({
      issues: [doneIssue(1), doneIssue(2, { closed_at: null, status: "todo" })],
    });
    const stopFixup = emulateChromiumFocusFixup();
    server.hold = { pages: answer.promise };
    openProject(path);
    const user = userEvent.setup();
    try {
      const tab = await screen.findByRole("tab", { name: /^Done/ });
      if (pressed) {
        await rowShown("CORE-2");
        await user.click(tab);
      }
      await waitFor(() => expect(pagesWithFacts(server)).toHaveLength(1));
      for (let frame = 0; frame < 3; frame += 1) await afterFrameAndTasks();
      act(() => screen.getByRole("tab", { name: /^Open/ }).focus());
      await afterFrameAndTasks();
      server.access = { status: 403 };
      answer.resolve();
      const back = await screen.findByRole("link", { name: "Back to inbox" });
      await afterFrameAndTasks();
      expect(document.activeElement === back).toBe(pressed);
    } finally {
      answer.resolve();
      stopFixup();
    }
  }
);

test("the first page of Done that starts by itself once a deploy has ended, refused, does not move the focus", async () => {
  const server = answerDoneReads({
    builds: ["/assets/index-current.js", "/assets/index-next.js"],
    issues: doneIssues(3),
  });
  const stopFixup = emulateChromiumFocusFixup();
  const client = openProject();
  try {
    await rowShown("CORE-3");
    await afterFrameAndTasks();
    expect(pagesWithFacts(server)).toHaveLength(0);
    act(() => within(rowOf("CORE-3")).getAllByRole("link")[0]?.focus());
    for (let frame = 0; frame < 3; frame += 1) await afterFrameAndTasks();
    server.access = { status: 403 };
    server.builds = ["/assets/index-current.js"];
    await again(client, ["done-parts"]);
    const back = await screen.findByRole("link", { name: "Back to inbox" });
    await afterFrameAndTasks();
    expect(back).not.toHaveFocus();
  } finally {
    stopFixup();
  }
});
