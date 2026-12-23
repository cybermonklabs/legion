import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { api } from "../api/client";
import { liveSocketFor } from "../api/live-socket";
import type { DeliveryTimelineWithMeasures } from "../api/types";
import { AuthGate } from "../app";
import { CONTROL } from "../components/control-names";
import { inboxIssue, setInboxViewport } from "../features/inbox/inbox-page-fixture";
import { controlBar } from "./chips-line";
import { issue } from "./issue-picks";
import { installFakeLiveSockets, snapshotFrame } from "./live-socket-harness";
import { answerRegistry } from "./registry-states";
import { plannerAgent } from "./search-fixture";

function deliverySnapshot(): DeliveryTimelineWithMeasures {
  const now = Date.now();
  const to = new Date(now).toISOString();
  const merged = new Date(now - 3_600_000).toISOString();
  const window = { from: new Date(now - 7 * 86_400_000).toISOString(), to };
  const freshness = {
    last_error: null,
    last_event_at: null,
    last_reconcile_at: null,
    unfetchable_count: 0,
  };
  return {
    color_counts: { author: {}, component: {}, parent_agent: {}, priority: {}, repo: {} },
    components: { "CORE/api": { parent: null, title: "Public API" } },
    facet_counts: {
      author: { octocat: 1 },
      component: { "CORE/api": 1 },
      deployed: { waiting: 1 },
      issue: { "CORE-1": 1 },
      parent_agent: {},
      priority: { P0: 1 },
      repo: { "acme/widgets": 1 },
      rework: {},
      session: { s1: 1 },
    },
    freshness,
    issue_titles: { "CORE-1": "Ship widgets" },
    measures: {
      computed_at: to,
      flags_source: "none",
      freshness,
      measures: {
        change_failure_rate: {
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
          per_pr: { confirmed: 0, pending: 0, rate: 0, rejected: 0, reverts: 0, total: 0 },
        },
        daily: [],
        deploy_frequency: {
          deploys_with_prs: 0,
          per_day: 0,
          successful_deploys: 0,
          with_prs_per_day: 0,
        },
        deploy_run_success: { cancelled: 0, concluded: 0, rate: null, reached_production: 0 },
        lead_time: {
          first_commit_to_production: {
            max_minutes: null,
            median_minutes: null,
            p90_minutes: null,
          },
          merge_to_production: { max_minutes: null, median_minutes: null, p90_minutes: null },
          opened_to_merge: { max_minutes: null, median_minutes: null, p90_minutes: null },
          opened_to_production: { max_minutes: null, median_minutes: null, p90_minutes: null },
        },
        rework_share: 0,
        time_to_restore: { median_minutes: null },
      },
      status: {
        change_failure_rate: null,
        change_failure_rate_upper_bound: null,
        deploy_run_success: null,
        deploys_per_day: false,
        merge_to_production: null,
        merge_to_production_median: null,
        opened_to_merge: null,
        unowned_p0: true,
      },
      targets: {
        change_failure_rate: 0.05,
        deploy_run_success_rate: 0.9,
        deploys_per_day: 20,
        merge_to_production_minutes: 45,
        opened_to_merge_median_minutes: 60,
        unowned_p0: 0,
      },
      unowned_p0: [],
      window,
    },
    prs: [
      {
        additions: 12,
        author: "octocat",
        components: ["CORE/api"],
        created_at: merged,
        deletions: 3,
        deploy_run: null,
        deployed_at: null,
        deployed_status: "waiting",
        first_commit_at: null,
        id: "acme/widgets#1",
        issue: "CORE-1",
        issue_title: "Ship widgets",
        merged_at: merged,
        number: 1,
        parent_agent: null,
        partial: false,
        priority: "P0",
        priority_from: null,
        repo: "acme/widgets",
        rework: false,
        sessions: ["s1"],
        title: "feat: a waiting widget",
        unfetchable_reason: null,
        url: "https://github.com/acme/widgets/pull/1",
      },
    ],
    runs: [],
    session_groups: [],
    session_pr_counts: { s1: 1 },
    session_titles: { s1: "Planner" },
    waiting: [],
    window,
  };
}

const pages = [
  {
    name: "Inbox",
    path: "/",
    ready: "[data-inbox-row]",
    controls: [
      "Filter by priority",
      "Filter by urgency",
      "Filter by type",
      "Filter by project",
      "Filter by assignee",
    ],
  },
  {
    name: "project Board",
    path: "/projects/CORE/issues",
    ready: "[data-board-card]",
    controls: ["Labels", "Needs you", "Unread", "Unclaimed", "Roots only"],
  },
  {
    name: "Agents page",
    path: "/agents",
    ready: "[data-agent-row]",
    controls: ["Filter by group", "Filter by machine", "Filter by role"],
  },
  {
    name: "Delivery page",
    path: "/delivery?mode=list",
    ready: null,
    controls: ["Repository", "Session", "Priority", "Component"],
  },
] as const;

// From e2e/table-controls-interactions.e2e.ts, “every narrowing that is no column opens from its
// page's one filter trigger”. The real routes and portalled panels are the same; Dispatch's reads
// are fixed responses. No assertion depended on browser layout or on the server ordering rows.
test("every narrowing that is no column opens from its page's one filter trigger", async () => {
  for (const { name, path, ready, controls } of pages) {
    const user = userEvent.setup();
    const restoreViewport = setInboxViewport({ height: 900, width: 1440 });
    const sockets = installFakeLiveSockets();
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const projectViewKey = "dispatch.project.issue-view:alice";
    const previousProjectView = window.localStorage.getItem(projectViewKey);
    const registry = answerRegistry([plannerAgent({ session_id: "s1" })]);
    const reads = [
      ...Object.values(registry),
      spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
      spyOn(api, "getInbox").mockResolvedValue([
        inboxIssue("ask-1", "CORE-1", "Which handover is next?"),
      ]),
      spyOn(api, "listIssues").mockResolvedValue([
        {
          ...issue,
          labels: ["frontend"],
          open_asks: 1,
          progress: { tasks: null, children: null },
          route_holder: null,
          route_status: null,
          route_status_reason: null,
        },
      ]),
      spyOn(api, "listProjects").mockResolvedValue([
        {
          created_at: issue.created_at,
          gated_steps: [],
          key: "CORE",
          name: "Core",
          open_asks: 0,
          proven_sessions: false,
        },
      ]),
      spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
      spyOn(api, "getMyState").mockResolvedValue({}),
      spyOn(api, "listAgentMessages").mockResolvedValue([]),
    ];
    const view = render(
      <MemoryRouter initialEntries={[path]}>
        <QueryClientProvider client={queryClient}>
          <AuthGate />
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      const main = await screen.findByTestId("main-content");
      if (name === "project Board") {
        const board = await within(main).findByRole("button", { name: "Board" });
        if (board.getAttribute("aria-pressed") !== "true") await user.click(board);
        expect(board).toHaveAttribute("aria-pressed", "true");
      }
      if (ready !== null) {
        await waitFor(() =>
          expect(main.querySelector(ready), `${name}: no seeded row was drawn`).not.toBeNull()
        );
      } else {
        // Delivery draws the List/Timeline switch only after its first window answers.
        await waitFor(() => expect(sockets.sockets.length).toBeGreaterThan(0));
        const socket = sockets.latest();
        act(() => socket.open());
        const { sub } = await waitFor(() => socket.subscribed("timeline"));
        act(() => socket.receive(snapshotFrame(sub, deliverySnapshot())));
        const list = await within(main).findByRole("button", { name: "List" });
        expect(list).toHaveAttribute("aria-pressed", "true");
        await within(main).findByText("1 PR in current filter/window");
      }
      const row = await waitFor(() => controlBar(name, main));
      const triggers = row.querySelectorAll<HTMLElement>(
        `[data-control="${CONTROL.panelTrigger}"]`
      );
      expect(triggers, `${name} draws more than one filter trigger in its row`).toHaveLength(1);
      const trigger = triggers[0];
      if (trigger === undefined) throw new Error(`${name}: missing Filter trigger`);
      await user.click(trigger);
      const panel = within(await screen.findByRole("dialog", { name: "Filter" }));
      if (name === "Delivery page") await panel.findByRole("button", { name: "Edit groups" });
      for (const label of controls) {
        const buttons = panel.queryAllByRole("button", { name: new RegExp(`^${label}`) });
        const labels = panel.queryAllByText(label, { exact: true });
        expect(
          buttons.length + labels.length,
          `${name}: its panel holds no ${label}`
        ).toBeGreaterThan(0);
      }
    } finally {
      view.unmount();
      liveSocketFor(queryClient).close();
      queryClient.clear();
      sockets.restore();
      restoreViewport();
      if (previousProjectView === null) window.localStorage.removeItem(projectViewKey);
      else window.localStorage.setItem(projectViewKey, previousProjectView);
      for (const read of reads) read.mockRestore();
    }
  }
});
