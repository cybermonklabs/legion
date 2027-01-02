import { afterEach, beforeEach, expect, jest, setSystemTime } from "bun:test";
import type { DispatchEvent } from "@legion/contracts";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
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
import { answerRequests } from "../../__tests__/network";
import { answerStatesRequests } from "../../__tests__/registry-states";
import { test } from "../../__tests__/unmounting-test";
import { doneIssuesKey, issueCountQuery } from "../../api/done-issues";
import { eventRefreshTargets, lostConnectionReads } from "../../api/event-refresh";
import { projectsQuery } from "../../api/queries";
import type { DispatchQueryClient } from "../../api/query-client";
import { MIN_REFETCH_INTERVAL_MS, refreshQueries } from "../../api/query-refresh";
import { KeymapProvider } from "../../components/KeymapProvider";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { openIssueStatuses } from "../../lib/issue-status";
import { listed } from "../refs/agent-name-fixture";
import { AGENT_REGISTRY_POLL_MS, AgentRegistryPoller } from "../refs/agent-registry";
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
  const numbers = Array.from({ length: 60 }, (_, index) => index + 1);
  const titleOf = (number: number) => `Work ${10 + ((number * 7) % 61)}`;
  const server = answerDoneReads({
    issues: numbers.map((number) => doneIssue(number, { title: titleOf(number) })),
  });
  openProject("/projects/CORE/issues?view=done&sort=title&size=25");

  const byTitle = [...numbers]
    .sort((left, right) => titleOf(left).localeCompare(titleOf(right)))
    .map((number) => `CORE-${number}`);
  await waitFor(() => expect(keysShown()[0]).toBe(byTitle[0]));
  expect(keysShown()).toEqual(byTitle.slice(0, keysShown().length));
  await waitFor(() => expect(pagesWithFacts(server)).toHaveLength(1));
  expect(server.wholes.map((params) => params.getAll("status"))).toEqual([["done"]]);
  const asked = pagesWithFacts(server)[0]?.getAll("key");
  expect(asked).toHaveLength(25);
  expect(asked).toEqual(expect.arrayContaining(keysShown()));
  expect(await within(rowOf(byTitle[0] ?? "")).findByText("30m")).toBeVisible();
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
        status: "in_progress",
      }),
    });
    answerDoneReads({ issues: [...issues].reverse() });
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

test("a search that lists issues before the last name is read says so, and counts none of them", async () => {
  const answer = Promise.withResolvers<void>();
  const { issues } = byAgents(120, { held: answer.promise });
  answerDoneReads({ issues });
  openProject("/projects/CORE/issues?view=done&q=work");
  await rowShown("CORE-120");
  expect(screen.getByText("Reading the agents' names…")).toBeVisible();
  expect(screen.getByRole("tab", { name: "Done" })).toBeVisible();

  answer.resolve();
  expect(await screen.findByRole("tab", { name: "Done 120" })).toBeVisible();
  expect(screen.queryByText("Reading the agents' names…")).toBeNull();
});

test("a list of agents to filter by waits for the last name, and the table under it does not", async () => {
  const answer = Promise.withResolvers<void>();
  const { issues } = byAgents(120, { held: answer.promise });
  answerDoneReads({ issues });
  openProject("/projects/CORE/issues?view=done&label=nobody-has-it");
  const user = userEvent.setup();
  expect(await screen.findByText("No issues match these filters.")).toBeVisible();

  await user.click(screen.getByRole("button", { name: /Created by/, expanded: false }));
  const list = await screen.findByRole("listbox", { name: "Created by options" });
  expect(within(list).getByText("Reading the agents' names…")).toBeVisible();
  expect(within(list).queryAllByRole("option")).toEqual([]);
  expect(screen.getByText("No issues match these filters.")).toBeVisible();

  await user.keyboard("{Escape}");
  act(() => goTo("/projects/CORE/issues?view=done"));
  await rowShown("CORE-120");
  await user.click(screen.getByRole("button", { name: /Created by/, expanded: false }));
  answer.resolve();
  expect(await screen.findByRole("option", { name: /Aardvark/ })).toBeVisible();
  expect(screen.queryByText("Reading the agents' names…")).toBeNull();
});

test("once a search by a name is gone, the page asks only for the agents that its rows drew", async () => {
  await inABrowser(() =>
    onFakeClock(async () => {
      const { issues, named } = byAgents(120);
      answerDoneReads({ issues });
      openProject("/projects/CORE/issues?view=done&q=aardvark");
      await onRealTurns(() => keysShown()[0] === "CORE-3", "the search has its issue");
      expect(named.size).toBe(120);

      act(() => goTo("/projects/CORE/issues?view=done"));
      await onRealTurns(() => keysShown()[0] === "CORE-120", "the page is drawn");
      const drawn = keysShown().map((key) => key?.replace("CORE", "agent-of"));
      await tick(AGENT_REGISTRY_POLL_MS);
      named.clear();
      await tick(AGENT_REGISTRY_POLL_MS);
      await onRealTurns(() => named.size > 0, "the agents are read again");
      expect([...named].filter((id) => id !== "agent-of-3" && !drawn.includes(id))).toEqual([]);
    })
  );
});

test("a search still reads names while one of its two reads is out and the other has failed", async () => {
  await inABrowser(() =>
    onFakeClock(async () => {
      const slow = Promise.withResolvers<void>();
      const { issues } = byAgents(120);
      answerDoneReads({ issues });
      let refused = 0;
      answerRequests(
        http.get("/api/v2/agents/states", async ({ request }) => {
          if (!new URL(request.url).searchParams.getAll("id").includes("agent-of-3")) {
            refused += 1;
            return Response.json({ code: "INVALID_QUERY", error: "no names" }, { status: 400 });
          }
          await slow.promise;
          const items = [
            {
              role_state: null,
              roles: [],
              session_id: "agent-of-3",
              state: "live",
              title: "Aardvark",
            },
          ];
          return Response.json({ items, limit: 100, offset: 0, total: 1 });
        })
      );
      openProject("/projects/CORE/issues?view=done&q=aardvark");
      await onRealTurns(() => refused > 0, "the second read is refused");
      await tick(5_000);
      await onRealTurns(() => refused === 3, "the second read has failed for good");
      await tick(1_000);
      expect(screen.getByText("Reading the agents' names…")).toBeVisible();

      slow.resolve();
      await onRealTurns(() => keysShown()[0] === "CORE-3", "the search has its issue");
    })
  );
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

test("Done lists the done issues newest close first, and shows no error", async () => {
  answerDoneReads({ issues: doneIssues(3) });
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
  noWordOfTheProject();
  await waitFor(() => expect(server.projectReads.length).toBeGreaterThan(asked));
  noWordOfTheProject();
  expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("CORE");
  projects.resolve();
  await screen.findByRole("heading", { name: "Page not found" });
  noWordOfTheProject();
  expect(document.title).toBe("Not found · Dispatch");
});

const pastTheRefetchInterval = () => setSystemTime(Date.now() + MIN_REFETCH_INTERVAL_MS);

test("after a lost connection Done names its project by the key until the list of projects is read again", async () => {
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
    act(() => refreshQueries(client, lostConnectionReads));
    await waitFor(() => expect(heading.textContent).toBe("CORE"));
    expect(heading).toHaveAttribute("title", "CORE");
    expect(document.title).toBe("CORE · Dispatch");
    await waitFor(() => expect(keysShown()).toEqual(["CORE-1"]));
    expect(heading.textContent).toBe("CORE");
    expect(server.projectReads.length).toBe(asked + 1);

    await act(async () => list.resolve());
    await waitFor(() => expect(heading.textContent).toBe("Core"));
    expect(heading).toHaveAttribute("title", "Core");
    expect(document.title).toBe("CORE · Core · Dispatch");
  } finally {
    setSystemTime();
  }
});

test("only a read of the projects begun after the lost connection gives Done the name back", async () => {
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
    act(() => refreshQueries(client, lostConnectionReads));
    await waitFor(() => expect(heading.textContent).toBe("CORE"));
    pastTheRefetchInterval();
    await act(async () => before.resolve());
    await waitFor(() => expect(server.projectReads.length).toBe(asked + 2));
    expect(heading.textContent).toBe("CORE");

    await act(async () => after.resolve());
    await waitFor(() => expect(heading.textContent).toBe("Core"));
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

const noDoneIssue = {
  issues: [],
  params: "",
  says: "This project has no done issues.",
  what: "an empty Done",
};
const noneClosedThen = {
  issues: doneIssues(2),
  params: "&f.closed=2026-11-01..2026-11-02",
  says: "No issues match these filters.",
  what: "a Done whose filter Closed matches none of its issues",
};
test.each([
  { ends: "an outage", how: "a Retry", status: 503, ...noDoneIssue },
  { ends: "an outage", how: "a later read", status: 503, ...noDoneIssue },
  { ends: "a refusal", how: "a later read", status: 400, ...noDoneIssue },
  { ends: "an outage", how: "a Retry", status: 503, ...noneClosedThen },
] as const)(
  "$what says that it could not load where the read of the projects ends in $ends, until $how brings them",
  async ({ how, issues, params, says, status }) => {
    await inABrowser(() =>
      onFakeClock(async () => {
        const server = answerDoneReads({ failingProjects: status, issues });
        const client = openProject(`/projects/CORE/issues?view=done${params}`, (before) =>
          before.setQueryData(projectsQuery().queryKey, [CORE])
        );
        const projects = () => client.getQueryState(projectsQuery().queryKey);
        const answered = (queryKey: readonly unknown[]) =>
          client.getQueriesData({ queryKey }).some(([, answer]) => answer !== undefined);
        await onRealTurns(
          () =>
            answered(doneIssuesKey("CORE")) &&
            answered(issueCountQuery("CORE", openIssueStatuses).queryKey),
          "Done and the count of Open have answered"
        );
        await onRealTurns(
          () => projects()?.fetchStatus === "idle" && projects()?.status === "error",
          "the read of the projects has failed for good",
          { each: () => act(() => jest.advanceTimersByTime(10)) }
        );
        expect(screen.getByRole("alert")).toHaveTextContent("Could not load issues.");
        expect(screen.queryAllByRole("button", { name: "Retry loading issues" })).toHaveLength(
          status === 503 ? 1 : 0
        );
        expect(screen.getByRole("tab", { name: "Done" })).toBeVisible();

        server.failingProjects = undefined;
        await tick(1_000);
        if (how === "a Retry") {
          const held = Promise.withResolvers<void>();
          server.hold = { projects: held.promise };
          const retry = screen.getByRole("button", { name: "Retry loading issues" });
          act(() => retry.click());
          await onRealTurns(
            () => client.isFetching({ queryKey: doneIssuesKey("CORE") }) === 0,
            "Done is read"
          );
          expect(retry).toHaveAttribute("aria-busy", "true");
          held.resolve();
        } else {
          act(() => void client.invalidateQueries({ queryKey: projectsQuery().queryKey }));
        }
        await onRealTurns(
          () => screen.queryByText(says) !== null,
          "the table is known to be empty"
        );
        expect(screen.queryByRole("alert")).toBeNull();
        expect(screen.getByRole("tab", { name: "Done 0" })).toBeVisible();
      })
    );
  }
);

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
  await waitFor(() =>
    expect(screen.queryByRole("table", { name: "Done issues table" })).toBeNull()
  );
  server.failing = false;
  await user.click(screen.getByRole("button", { name: "Retry loading issues" }));
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-11"));
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
  expect(server.wholes).toHaveLength(2);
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

test("the tab Open keeps its number from before the press until its table has one", async () => {
  const server = answerDoneReads({
    issues: [doneIssue(1), doneIssue(2, { closed_at: null, status: "todo" })],
  });
  openProject();
  const user = userEvent.setup();
  await rowShown("CORE-1");
  const open = Promise.withResolvers<void>();
  server.hold = { wholes: open.promise };
  await user.click(await screen.findByRole("tab", { name: "Open 1" }));
  await waitFor(() => expect(keysShown()).toEqual([]));
  expect(screen.getByRole("tab", { name: "Open 1" })).toHaveAttribute("aria-selected", "true");

  server.issues = [2, 3].map((number) => doneIssue(number, { closed_at: null, status: "todo" }));
  open.resolve();
  expect(await screen.findByRole("tab", { name: "Open 2" })).toBeVisible();
});

test("the tab Open of another project has that project's number, and never the last project's", async () => {
  const open = (key: string, number: number) =>
    doneIssue(number, { closed_at: null, key: `${key}-${number}`, status: "todo" });
  const server = answerDoneReads({
    issues: [doneIssue(1, { key: "OPS-1" }), open("OPS", 2), open("CORE", 1), open("CORE", 2)],
  });
  openProject("/projects/OPS/issues?view=done");
  await screen.findByRole("tab", { name: "Open 1" });
  act(() => goTo("/projects/CORE/issues"));
  await screen.findByRole("tab", { name: "Open 2" });

  const wholes = Promise.withResolvers<void>();
  server.hold = { wholes: wholes.promise };
  act(() => goTo("/projects/OPS/issues"));
  await waitFor(() => expect(keysShown()).toEqual([]));
  expect(screen.getByRole("tab", { name: "Open 1" })).toHaveAttribute("aria-selected", "true");
  wholes.resolve();
  await rowShown("OPS-2");
});

test("the tab Open shows no number from before over rows whose number is not known", async () => {
  answerBoardReads([]);
  const server = answerDoneReads();
  const client = openProject("/projects/CORE/issues?view=done", (before) =>
    before.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" })
  );
  const user = userEvent.setup();
  await user.click(await screen.findByRole("tab", { name: "Open 0" }));
  server.issues = [doneIssue(1, { closed_at: null, status: "todo" })];
  act(() => void client.invalidateQueries({ queryKey: ["issues"] }));
  await rowShown("CORE-1");
  server.failing = true;
  await user.click(screen.getByRole("button", { name: /^Filter Status/ }));
  await user.click(screen.getByRole("option", { name: /^Done/ }));
  await screen.findByText(/Could not load closed issues/);
  await user.keyboard("{Escape}");

  await user.click(screen.getByRole("button", { name: "Board" }));
  await waitFor(() => expect(screen.queryByRole("table")).toBeNull());
  await user.click(screen.getByRole("button", { name: "List" }));
  await screen.findByText(/Could not load closed issues/);
  expect(keysShown()).toEqual(["CORE-1"]);
  expect(screen.getByRole("tab", { name: "Open" })).toBeVisible();
});

test("a later read of the projects that fails leaves the page and its list", async () => {
  const server = answerDoneReads({
    issues: [doneIssue(1), doneIssue(2, { closed_at: null, status: "todo" })],
  });
  const client = openProject();
  await screen.findByRole("tab", { name: "Open 1" });
  await rowShown("CORE-1");

  server.failingProjects = 400;
  server.issues = [doneIssue(1)];
  act(() => void client.invalidateQueries({ queryKey: ["issues"] }));
  await waitFor(() => expect(client.getQueryState(projectsQuery().queryKey)?.status).toBe("error"));
  expect(screen.getByRole("heading", { level: 1, name: "Core" })).toBeVisible();
  expect(keysShown()).toEqual(["CORE-1"]);
  expect(screen.getByRole("tab", { name: "Open" })).toBeVisible();
});

test("a list of projects without the project, whose next read fails, says that it could not load", async () => {
  answerDoneReads({ failingProjects: 400, issues: doneIssues(1) });
  openProject("/projects/CORE/issues?view=done", (client) =>
    client.setQueryData(projectsQuery().queryKey, [])
  );
  expect(await screen.findByText("Could not load this project.")).toBeVisible();
});

test("a project page whose projects were never read says that it could not load", async () => {
  answerDoneReads({ failingProjects: 400, issues: doneIssues(1) });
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

test("the focus stays in the page when a lost connection clears the rows under it", async () => {
  const server = answerDoneReads({ issues: doneIssues(60) });
  const client = openProject();
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-60"));
  const held = Promise.withResolvers<void>();
  server.hold = { pages: held.promise };
  act(() => screen.getByRole("button", { name: /Next/ }).focus());

  act(() => refreshQueries(client, lostConnectionReads));
  await waitFor(() => expect(keysShown()).toEqual([]));
  expect(screen.getByRole("region", { name: "Done issues" })).toHaveFocus();

  act(() => screen.getByRole("tab", { name: /^Done/ }).focus());
  held.resolve();
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-60"));
  act(() => refreshQueries(client, lostConnectionReads));
  await waitFor(() => expect(keysShown()).toEqual([]));
  expect(screen.getByRole("tab", { name: /^Done/ })).toHaveFocus();
  await waitFor(() => expect(keysShown()[0]).toBe("CORE-60"));
});

test("the focus stays in the page when Done is read again under a Retry that nobody pressed", async () => {
  const server = answerDoneReads({ failing: true, issues: doneIssues(1) });
  const client = openProject();
  const retry = await screen.findByRole("button", { name: "Retry loading issues" });
  act(() => retry.focus());
  const held = Promise.withResolvers<void>();
  server.failing = false;
  server.hold = { pages: held.promise };

  act(() => refreshQueries(client, lostConnectionReads));
  await waitFor(() => expect(retry).not.toBeInTheDocument());
  expect(screen.getByRole("region", { name: "Done issues" })).toHaveFocus();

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

  for (const name of ["Retry loading issues", "Retry loading plans and ratings"]) {
    server.failing = true;
    refresh();
    const retry = await screen.findByRole("button", { name });
    act(() => retry.focus());
    server.failing = false;
    refresh();
    await waitFor(() => expect(retry).not.toBeInTheDocument());
    expect(screen.getByRole("region", { name: "Done issues" })).toHaveFocus();
  }
});

test("the focus stays in the page when both lines with a Retry leave at once", async () => {
  const server = answerDoneReads({ issues: doneIssues(30) });
  const client = openProject("/projects/CORE/issues?view=done&sort=title&size=25");
  expect(await within(await rowShown("CORE-1")).findByText("30m")).toBeVisible();
  server.failing = true;
  act(() => void client.invalidateQueries({ queryKey: doneIssuesKey("CORE") }));
  const first = await screen.findByRole("button", { name: "Retry loading issues" });
  const second = await screen.findByRole("button", { name: "Retry loading plans and ratings" });
  act(() => first.focus());

  const held = Promise.withResolvers<void>();
  server.failing = false;
  server.hold = { wholes: held.promise };
  act(() => refreshQueries(client, lostConnectionReads));
  await waitFor(() => expect(first).not.toBeInTheDocument());
  expect(second).not.toBeInTheDocument();
  expect(screen.getByRole("region", { name: "Done issues" })).toHaveFocus();
  held.resolve();
  await rowShown("CORE-1");
});

test("the focus stays on a Retry over standing rows that fails again", async () => {
  const server = answerDoneReads({ issues: doneIssues(30) });
  const client = openProject("/projects/CORE/issues?view=done&sort=title&size=25");
  expect(await within(await rowShown("CORE-1")).findByText("30m")).toBeVisible();
  server.failing = true;
  act(() => void client.invalidateQueries({ queryKey: doneIssuesKey("CORE") }));
  const user = userEvent.setup();

  for (const [name, asked] of [
    ["Retry loading issues", () => server.wholes.length],
    ["Retry loading plans and ratings", () => pagesWithFacts(server).length],
  ] as const) {
    const retry = await screen.findByRole("button", { name });
    const before = asked();
    await user.click(retry);
    await waitFor(() => expect(asked()).toBeGreaterThan(before));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(retry).toHaveFocus();
  }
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
  const opened = Date.parse("2027-01-15T12:00:00Z");
  const afterTheStart = (ms: number) => new Date(opened - 7 * 86_400_000 + ms).toISOString();
  setSystemTime(opened);
  try {
    const atTheStart = doneIssue(1, { closed_at: afterTheStart(60_000) });
    const server = answerDoneReads({ issues: [atTheStart] });
    const client = openProject("/projects/CORE/issues?view=done&sort=key&f.closed=7d");
    await rowShown("CORE-1");

    setSystemTime(opened + 3_600_000);
    server.issues = [atTheStart, doneIssue(2, { closed_at: afterTheStart(7_200_000) })];
    act(() => void client.invalidateQueries({ queryKey: doneIssuesKey("CORE") }));
    await rowShown("CORE-2");
    expect(keysShown()).toEqual(["CORE-1", "CORE-2"]);
    expect(server.wholes.map((params) => params.get("closed_since"))).toEqual([
      afterTheStart(0),
      afterTheStart(0),
    ]);
  } finally {
    setSystemTime();
  }
});

test("a range of days that ends before it starts lists nothing and asks nothing", async () => {
  const server = answerDoneReads({ issues: doneIssues(1) });
  openProject("/projects/CORE/issues?view=done&f.closed=2026-12-20..2026-12-01");
  expect(await screen.findByText("No issues match these filters.")).toBeVisible();
  expect(screen.getByRole("tab", { name: "Done 0" })).toBeVisible();
  expect(pagesWithFacts(server)).toEqual([]);
  expect(server.wholes).toEqual([]);
});
