import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { api } from "../api/client";
import { liveSocketFor } from "../api/live-socket";
import { AuthGate } from "../app";
import { CONTROL } from "../components/control-names";
import { inboxIssue, mockIssueReads, setInboxViewport } from "../features/inbox/inbox-page-fixture";
import { answerBoardReads } from "./board-reads";
import { controlBar } from "./chips-line";
import { issue } from "./issue-picks";
import { installFakeLiveSockets } from "./live-socket-harness";
import { answerRegistry } from "./registry-states";
import { plannerAgent } from "./search-fixture";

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
    controls: [
      "Filter by label",
      "Filter by needs you",
      "Filter by unread",
      "Filter by unclaimed",
      "Filter by roots",
    ],
  },
  {
    name: "Agents page",
    path: "/agents",
    ready: "[data-agent-row]",
    controls: ["Filter by group", "Filter by machine", "Filter by role"],
  },
] as const;

test("every narrowing that is no column opens from its page's one filter trigger", async () => {
  for (const { name, path, ready, controls } of pages) {
    const user = userEvent.setup();
    const restoreViewport = setInboxViewport({ height: 900, width: 1440 });
    const sockets = installFakeLiveSockets();
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const projectViewKey = "dispatch.project.issue-view:alice";
    const previousProjectView = window.localStorage.getItem(projectViewKey);
    const registry = answerRegistry([plannerAgent({ session_id: "s1" })]);
    const listed = {
      ...issue,
      labels: ["frontend"],
      open_asks: 1,
      progress: { tasks: null, children: null },
      route_holder: null,
      route_status: null,
      route_status_reason: null,
    };
    answerBoardReads([listed]);
    const reads = [
      ...Object.values(registry),
      spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
      spyOn(api, "getInbox").mockResolvedValue([
        inboxIssue("ask-1", "CORE-1", "Which handover is next?"),
      ]),
      spyOn(api, "listIssues").mockResolvedValue([listed]),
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
      spyOn(api, "listAgentPods").mockResolvedValue([]),
      mockIssueReads(),
      spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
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
      await waitFor(() =>
        expect(main.querySelector(ready), `${name}: no seeded row was drawn`).not.toBeNull()
      );
      const row = await waitFor(() => controlBar(name, main));
      const triggers = row.querySelectorAll<HTMLElement>(
        `[data-control="${CONTROL.panelTrigger}"]`
      );
      expect(triggers, `${name} draws more than one filter trigger in its row`).toHaveLength(1);
      const trigger = triggers[0];
      if (trigger === undefined) throw new Error(`${name}: missing Filter trigger`);
      await user.click(trigger);
      const panel = within(await screen.findByRole("dialog", { name: "Filter" }));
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
