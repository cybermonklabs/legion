import { beforeAll, expect, spyOn, test } from "bun:test";
import type { Agent, TmuxPlace } from "@legion/contracts";
import type { SessionAskCount } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";
import { answerRegistry } from "../../__tests__/registry-states";
import { api } from "../../api/client";
import { AuthGate } from "../../app";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import "./AgentsPage";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const PLACE: TmuxPlace = {
  layout: "b262,80x24,0,0,5",
  pane_id: "%5",
  pane_index: 0,
  server_pid: "4242",
  session_name: "legion",
  socket: "/tmp/tmux-1000/default",
  window_id: "@1",
  window_index: 0,
  window_name: "agents",
  zoomed: false,
};

function session(title: string, host: string, overrides: Partial<Agent> = {}): Agent {
  return {
    capabilities: ["aside"],
    dir: "/w",
    host,
    last_activity: null,
    last_seen: Date.now() - 30_000,
    machine_id: host,
    open_asks: 0,
    roles: [],
    session_id: `${title.toLowerCase()}-session`,
    state: "live",
    title,
    ...overrides,
  };
}

const QUIET = { last_seen: Date.now() - 60 * 60_000 };

const roster = () => [
  session("Quill", "devbox", QUIET),
  session("Ada", "devbox", { tmux_place: PLACE }),
  session("Bea", "devbox", { tmux_place: { ...PLACE, pane_id: "%6", pane_index: 1 } }),
  session("Cal", "relay"),
  session("Dot", "box one/two"),
];

function asksOf(title: string): SessionAskCount {
  return {
    issue_keys: ["CORE-1"],
    session_id: `${title.toLowerCase()}-session`,
    waiting_on_agent: 0,
    waiting_on_you: 1,
  };
}

function Address() {
  const { pathname, search } = useLocation();
  return <output data-testid="address">{`${pathname}${search}`}</output>;
}

async function openAgents(
  address: string,
  {
    asks = [],
    listed = roster(),
    unread = [],
  }: { asks?: SessionAskCount[] | "failed"; listed?: Agent[]; unread?: string[] } = {}
) {
  const registry = answerRegistry(listed);
  const spies = [
    registry.listAgents,
    registry.listAgentStates,
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    asks === "failed"
      ? spyOn(api, "getSessionAskCounts").mockRejectedValue(new Error("no counts"))
      : spyOn(api, "getSessionAskCounts").mockResolvedValue({ sessions: asks }),
    spyOn(api, "getMyAgentState").mockResolvedValue(
      Object.fromEntries(
        unread.map((title) => [`${title.toLowerCase()}-session`, { unread_replies: 1 }])
      )
    ),
    spyOn(api, "listAgentComments").mockResolvedValue([]),
    spyOn(api, "listAgentPods").mockResolvedValue([]),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "listUsers").mockResolvedValue([{ login: "alice" }]),
  ];
  const view = render(
    <MemoryRouter initialEntries={[address]}>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <AuthGate />
        <Address />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const close = () => {
    view.unmount();
    for (const spy of spies) spy.mockRestore();
  };
  try {
    return { close, region: await screen.findByRole("region", { name: "Agents" }) };
  } catch (error) {
    close();
    throw error;
  }
}

function machineHeadings(region: HTMLElement): HTMLElement[] {
  return within(region).getAllByTestId("agents-machine-heading");
}

function machinesDrawn(region: HTMLElement) {
  return machineHeadings(region).map((heading) => ({
    link: within(heading).getByRole("link").getAttribute("href"),
    open: within(heading).getByRole("button").getAttribute("aria-expanded") === "true",
    says: within(heading).getByRole("button").textContent,
  }));
}

function foldOf(region: HTMLElement, machine: string): HTMLElement {
  return within(region).getByRole("button", { name: new RegExp(`^${machine} `) });
}

function rowsDrawn(region: HTMLElement): (string | undefined)[] {
  return [...region.querySelectorAll<HTMLElement>("[data-agent-row]:not([hidden])")].map((row) =>
    row.dataset.agentRow?.replace("-session", "")
  );
}

async function groupBy(
  user: ReturnType<typeof userEvent.setup>,
  region: HTMLElement,
  choice: string
): Promise<void> {
  const view = within(region).getByRole("button", { name: "View" });
  if (view.getAttribute("aria-expanded") !== "true") await user.click(view);
  await user.click(
    within(screen.getByRole("dialog", { name: "View" })).getByRole("button", { name: "Group by" })
  );
  await user.click(
    within(screen.getByRole("listbox", { name: "Group by options" })).getByRole("option", {
      name: choice,
    })
  );
}

test("/machines opens Agents with each machine closed, in the order of the names, with its two counts, who waits for the reader, and a link to its page", async () => {
  const { close, region } = await openAgents("/machines", { asks: [asksOf("Ada"), asksOf("Bea")] });
  try {
    expect(screen.getByTestId("address")).toHaveTextContent("/agents?by=machine");
    expect(machinesDrawn(region)).toEqual([
      { link: "/machines/box%20one%2Ftwo", open: false, says: "1 session · 0 in a pane" },
      { link: "/machines/devbox", open: false, says: "3 sessions · 2 in a pane2 need you" },
      { link: "/machines/relay", open: false, says: "1 session · 0 in a pane" },
    ]);
    expect(rowsDrawn(region)).toEqual([]);
  } finally {
    close();
  }
});

test("a machine the reader opens lists its agents in the order of their states, and closes again with the row last in focus kept", async () => {
  const user = userEvent.setup();
  const { close, region } = await openAgents("/agents?by=machine", { asks: [asksOf("Bea")] });
  try {
    await user.click(foldOf(region, "devbox"));
    expect(rowsDrawn(region)).toEqual(["bea", "ada", "quill"]);
    await user.click(within(region).getByRole("checkbox", { name: "Select Bea for broadcast" }));
    await user.click(foldOf(region, "devbox"));
    expect(rowsDrawn(region)).toEqual([]);
    expect(region.querySelectorAll('[data-agent-row="bea-session"]')).toHaveLength(1);
  } finally {
    close();
  }
});

for (const [narrowing, address] of [
  ["a search", "/agents?by=machine&q=ada"],
  ["a role", "/agents?by=machine&role=planner"],
  ["a group", "/agents?by=machine&group=needs-you"],
] as const) {
  test(`${narrowing} opens the machine with the match, hides the others and leaves the counts of the whole machine`, async () => {
    const listed = roster().map((agent) =>
      agent.title === "Ada" ? { ...agent, roles: ["planner"] } : agent
    );
    const { close, region } = await openAgents(address, { asks: [asksOf("Ada")], listed });
    try {
      expect(machinesDrawn(region)).toEqual([
        {
          link: "/machines/devbox",
          open: true,
          says: "3 sessions · 2 in a pane · 1 matching1 needs you",
        },
      ]);
      expect(rowsDrawn(region)).toEqual(["ada"]);
    } finally {
      close();
    }
  });
}

test("a machine says how many match and who needs the reader only once the reads that decide it have answered", async () => {
  const { close, region } = await openAgents("/agents?by=machine&q=ada", {
    asks: "failed",
    unread: ["Ada"],
  });
  try {
    expect(machinesDrawn(region)).toEqual([
      { link: "/machines/devbox", open: true, says: "3 sessions · 2 in a pane" },
    ]);
  } finally {
    close();
  }
});

test("the machines go back to how the reader left them when the search is emptied", async () => {
  const user = userEvent.setup();
  const { close, region } = await openAgents("/agents?by=machine");
  try {
    await user.click(foldOf(region, "relay"));
    const search = within(region).getByRole("searchbox", { name: "Search agents" });
    await user.type(search, "ada");
    await waitFor(() => expect(rowsDrawn(region)).toEqual(["ada"]));
    await user.clear(search);
    await waitFor(() => expect(rowsDrawn(region)).toEqual(["cal"]));
    expect(machinesDrawn(region).map(({ open }) => open)).toEqual([false, false, true]);
  } finally {
    close();
  }
});

test("a half-written message outlives a search that hides its machine and a change of the grouping", async () => {
  const user = userEvent.setup();
  const { close, region } = await openAgents("/agents?by=machine");
  try {
    await user.click(foldOf(region, "relay"));
    await user.click(within(region).getByRole("button", { name: "Cal" }));
    const row = region.querySelector<HTMLElement>('[data-agent-row="cal-session"]');
    if (row === null) throw new Error("Cal has no row");
    const field = within(row).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });
    await user.type(field, "Half a thought");

    const search = within(region).getByRole("searchbox", { name: "Search agents" });
    await user.type(search, "ada");
    await waitFor(() => expect(rowsDrawn(region)).toEqual(["ada"]));
    expect(machineHeadings(region)).toHaveLength(1);
    await user.clear(search);
    await waitFor(() => expect(rowsDrawn(region)).toEqual(["cal"]));
    expect(field.isConnected).toBe(true);

    await groupBy(user, region, "State");
    expect(rowsDrawn(region)).toContain("cal");
    expect(field.isConnected).toBe(true);
    expect(field.value).toBe("Half a thought");
  } finally {
    close();
  }
});

test("View groups the agents by machine and by state, and the address says which", async () => {
  const user = userEvent.setup();
  const { close, region } = await openAgents("/agents?q=w");
  try {
    expect(within(region).queryAllByTestId("agents-machine-heading")).toEqual([]);
    await groupBy(user, region, "Machine");
    expect(machineHeadings(region)).toHaveLength(3);
    expect(screen.getByTestId("address")).toHaveTextContent("/agents?q=w&by=machine");
    await groupBy(user, region, "State");
    expect(within(region).queryAllByTestId("agents-machine-heading")).toEqual([]);
    expect(screen.getByTestId("address")).toHaveTextContent(/^\/agents\?q=w$/);
  } finally {
    close();
  }
});

test("Select all marks the agents machine by machine, in the order the page shows them", async () => {
  const user = userEvent.setup();
  const { close, region } = await openAgents("/agents?by=machine", { asks: [asksOf("Cal")] });
  try {
    await user.click(within(region).getByRole("checkbox", { name: "Select all matching agents" }));
    const chosen = within(region).getByRole("list", { name: "Selected agents" });
    expect(
      within(chosen)
        .getAllByRole("listitem")
        .map((agent) => agent.textContent)
    ).toEqual(["Dot", "Ada", "Bea", "Quill", "Cal"]);
  } finally {
    close();
  }
});

test("j and k step through the closed machines and the agents of an open one, and Enter opens a machine", async () => {
  const user = userEvent.setup();
  const { close, region } = await openAgents("/agents?by=machine");
  try {
    await user.keyboard("j");
    expect(foldOf(region, "box one/two")).toHaveFocus();
    await user.keyboard("jj");
    expect(foldOf(region, "relay")).toHaveFocus();
    await user.keyboard("k");
    expect(foldOf(region, "devbox")).toHaveFocus();

    await user.keyboard("{Enter}");
    expect(rowsDrawn(region)).toEqual(["ada", "bea", "quill"]);
    await user.keyboard("j");
    expect(document.activeElement).toHaveAttribute("data-agent-row", "ada-session");
    await user.keyboard("jjj");
    expect(foldOf(region, "relay")).toHaveFocus();
    await user.keyboard("kkkk");
    expect(foldOf(region, "box one/two")).toHaveFocus();
  } finally {
    close();
  }
});
