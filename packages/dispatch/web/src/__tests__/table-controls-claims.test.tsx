import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { api } from "../api/client";
import type { Agent, DeliveryPR, DeliveryTimelineWithMeasures } from "../api/types";
import { AgentsPage } from "../features/agents/AgentsPage";
import { DeliveryPage } from "../features/delivery/DeliveryPage";
import { KeymapProvider } from "../features/shell/KeymapProvider";
import { layOutLine } from "./chips-line";
import { installFakeLiveSockets, snapshotFrame } from "./live-socket-harness";
import { answerRegistry } from "./registry-states";

function Address() {
  return <output data-testid="address">{useLocation().search}</output>;
}

function renderPage(path: string, page: ReactNode): HTMLElement {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <main>{page}</main>
          <Address />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return screen.getByRole("main");
}

async function pickFromPanel(
  user: UserEvent,
  root: HTMLElement,
  name: string | RegExp,
  list: string,
  option: string | RegExp
): Promise<void> {
  const filter = within(root).getByRole("button", { name: /^Filter$/u });
  await user.click(filter);
  const trigger = screen.getByRole("button", { name });
  await user.click(trigger);
  const options = screen.getByRole("listbox", { name: list });
  await user.click(within(options).getByRole("option", { name: option }));
  await user.click(trigger);
  expect(options).not.toBeInTheDocument();
  await user.click(filter);
  expect(filter).toHaveAttribute("aria-expanded", "false");
}

function expectRoster(root: HTMLElement, page: string, expected: readonly string[]): void {
  const drawn = new Set(
    [...root.querySelectorAll("[data-control]")].map((control) =>
      control.getAttribute("data-control")
    )
  );
  for (const wanted of expected) {
    expect(drawn.has(wanted), `${page} draws no ${wanted}`).toBe(true);
  }
  const unexpected = [...drawn].filter((name) => name === null || !expected.includes(name));
  expect(
    unexpected,
    `${page} draws ${unexpected.sort().join(", ")}, which the design does not give it`
  ).toEqual([]);
}

function fixedAgent(role: "planner" | "reviewer", title: string, at: number): Agent {
  return {
    capabilities: ["aside", "btw"],
    dir: `/srv/${role}`,
    host: "box-1",
    last_activity: new Date(at).toISOString(),
    last_seen: at,
    machine_id: "box-1",
    open_asks: role === "planner" ? 1 : 0,
    roles: [role],
    session_id: `${role}-session`,
    state: "running",
    title,
  };
}

// Agents half of the Chromium row in e2e/table-controls.e2e.ts:
// "the Agents page and the Delivery page draw every shared control their design gives them, and no other".
// Typed registry and viewer replies replace live seeding; the page still handles the machine pick.
test("Agents draws exactly its shared controls after a machine pick", async () => {
  const at = Date.now();
  const planner = fixedAgent("planner", "Planner", at);
  const reviewer = fixedAgent("reviewer", "Reviewer", at);
  const registry = answerRegistry([planner, reviewer]);
  const who = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const asks = spyOn(api, "getSessionAskCounts").mockResolvedValue({
    sessions: [
      {
        issue_keys: ["CORE-1"],
        session_id: planner.session_id,
        waiting_on_agent: 0,
        waiting_on_you: 1,
      },
    ],
  });
  const state = spyOn(api, "getMyAgentState").mockResolvedValue({});
  const restoreLayout = layOutLine({ width: 600 }, { "Machine: box-1": 110 }, { width: 1200 });
  try {
    const root = renderPage("/agents", <AgentsPage />);
    for (const title of ["Planner", "Reviewer"]) {
      expect(
        await within(root).findByRole("checkbox", { name: `Select ${title} for broadcast` })
      ).toBeVisible();
    }
    await pickFromPanel(
      userEvent.setup(),
      root,
      "Filter by machine",
      "Machine options",
      /^box-1\b/u
    );
    expect(screen.getByTestId("address")).toHaveTextContent("?machine=box-1");
    expectRoster(root, "Agents page", ["chip", "control-row", "panel-trigger", "search-box"]);
  } finally {
    cleanup();
    restoreLayout();
    state.mockRestore();
    asks.mockRestore();
    who.mockRestore();
    registry.listAgentStates.mockRestore();
    registry.listAgents.mockRestore();
  }
});

const deliveryWindow = { from: "2024-06-01T00:00:00Z", to: "2024-06-02T00:00:00Z" };
const freshness = {
  last_error: "the GitHub App is not installed on acme/widgets",
  last_event_at: null,
  last_reconcile_at: null,
  unfetchable_count: 0,
};

const shipped: DeliveryPR = {
  additions: 12,
  author: "octocat",
  components: [],
  created_at: "2024-06-01T00:00:00Z",
  deletions: 3,
  deploy_run: null,
  deployed_at: "2024-06-01T01:40:00Z",
  deployed_status: "deployed",
  first_commit_at: null,
  id: "acme/widgets#1",
  issue: "ACME-1",
  issue_title: "Ship the widgets",
  merged_at: "2024-06-01T01:00:00Z",
  number: 1,
  parent_agent: null,
  partial: false,
  priority: "P0",
  priority_from: null,
  repo: "acme/widgets",
  rework: false,
  sessions: [],
  title: "feat: a shipped widget",
  unfetchable_reason: null,
  url: "https://github.com/acme/widgets/pull/1",
};

const waiting: DeliveryPR = {
  ...shipped,
  additions: 4,
  created_at: "2024-06-01T02:00:00Z",
  deletions: 1,
  deployed_at: null,
  deployed_status: "waiting",
  id: "acme/widgets#2",
  issue: null,
  issue_title: null,
  merged_at: "2024-06-01T03:00:00Z",
  number: 2,
  priority: null,
  rework: true,
  title: "fix: a waiting widget",
  url: "https://github.com/acme/widgets/pull/2",
};

const timeline: DeliveryTimelineWithMeasures = {
  color_counts: {
    author: { octocat: 2 },
    component: {},
    parent_agent: {},
    priority: {},
    repo: { "acme/widgets": 2 },
  },
  components: {},
  facet_counts: {
    author: { octocat: 2 },
    component: {},
    deployed: { deployed: 1, waiting: 1 },
    issue: { "ACME-1": 1 },
    parent_agent: {},
    priority: { P0: 1 },
    repo: { "acme/widgets": 2 },
    rework: { rework: 1, value: 1 },
    session: {},
  },
  freshness,
  issue_titles: { "ACME-1": "Ship the widgets" },
  measures: {
    window: deliveryWindow,
    computed_at: deliveryWindow.to,
    measures: {
      deploy_frequency: {
        successful_deploys: 0,
        deploys_with_prs: 0,
        per_day: 0,
        with_prs_per_day: 0,
      },
      lead_time: {
        merge_to_production: { median_minutes: null, p90_minutes: null, max_minutes: null },
        first_commit_to_production: { median_minutes: null, p90_minutes: null, max_minutes: null },
        opened_to_production: { median_minutes: null, p90_minutes: null, max_minutes: null },
        opened_to_merge: { median_minutes: null, p90_minutes: null, max_minutes: null },
      },
      change_failure_rate: {
        per_pr: { confirmed: 0, pending: 0, rejected: 0, reverts: 0, total: 0, rate: 0 },
        per_deploy: {
          confirmed: 0,
          confirmed_or_pending: 0,
          pending: 0,
          rate: 0,
          rejected: 0,
          reverts: 0,
          total: 0,
          upper_bound_rate: 0,
        },
      },
      time_to_restore: { median_minutes: null },
      rework_share: 0,
      deploy_run_success: { concluded: 0, reached_production: 0, cancelled: 0, rate: null },
      daily: [],
    },
    flags_source: "none",
    unowned_p0: [],
    targets: {
      deploys_per_day: 20,
      change_failure_rate: 0.05,
      merge_to_production_minutes: 45,
      opened_to_merge_median_minutes: 60,
      deploy_run_success_rate: 0.9,
      unowned_p0: 0,
    },
    status: {
      deploys_per_day: false,
      change_failure_rate: null,
      change_failure_rate_upper_bound: null,
      merge_to_production_median: null,
      merge_to_production: null,
      opened_to_merge: null,
      deploy_run_success: null,
      unowned_p0: true,
    },
    freshness,
  },
  prs: [shipped, waiting],
  runs: [],
  session_groups: [],
  session_pr_counts: {},
  session_titles: {},
  waiting: [],
  window: deliveryWindow,
};

// Give the virtualizer its desktop list box and row measurements. The roster asserts no pixels.
function measureDeliveryList(): () => void {
  const box = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
  const row = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get() {
      return this.dataset.testid === "delivery-pr-list" ? 600 : (box?.get?.call(this) ?? 0);
    },
  });
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get() {
      return this.dataset.prRow === undefined ? (row?.get?.call(this) ?? 0) : 36;
    },
  });
  return () => {
    if (box === undefined) Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
    else Object.defineProperty(HTMLElement.prototype, "clientHeight", box);
    if (row === undefined) Reflect.deleteProperty(HTMLElement.prototype, "offsetHeight");
    else Object.defineProperty(HTMLElement.prototype, "offsetHeight", row);
  };
}

// Delivery half of the Chromium row in e2e/table-controls.e2e.ts:
// "the Agents page and the Delivery page draw every shared control their design gives them, and no other".
// Typed timeline snapshots replace the live Delivery fixture; the page still subscribes its pick.
test("Delivery draws exactly its shared controls after a repository pick", async () => {
  const sockets = installFakeLiveSockets();
  const restoreLayout = layOutLine(
    { width: 600 },
    { "Repository: acme/widgets": 180 },
    { width: 1200 }
  );
  const restoreList = measureDeliveryList();
  try {
    const root = renderPage(
      "/delivery?mode=list&from=2024-06-01T00%3A00%3A00Z&to=2024-06-02T00%3A00%3A00Z",
      <DeliveryPage />
    );
    const socket = await waitFor(() => sockets.latest());
    act(() => socket.open());
    async function answer(query: string): Promise<void> {
      const { sub } = await waitFor(() => {
        const frame = socket.subscribed("timeline");
        expect(frame.view).toEqual({ kind: "timeline", window: deliveryWindow, query });
        return frame;
      });
      act(() => socket.receive(snapshotFrame(sub, timeline)));
      await within(root).findByText("2 PRs in current filter/window");
    }
    await answer("");
    await within(root).findByText(shipped.title);
    await pickFromPanel(
      userEvent.setup(),
      root,
      /^Repository: /u,
      "Repository options",
      /^acme\/widgets\b/u
    );
    await answer("repo=acme%2Fwidgets");
    expectRoster(root, "Delivery page", [
      "chip",
      "column-filter",
      "control-row",
      "data-table",
      "panel-trigger",
      "search-box",
    ]);
  } finally {
    cleanup();
    restoreList();
    restoreLayout();
    sockets.restore();
  }
});
