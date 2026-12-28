/** @stack stub
 *  What the machine pages draw from one fixed answer: the servers, strips and pane boxes of a
 *  seeded tmux layout, the lines the page writes when it has nothing to draw, the addresses a
 *  window pick writes, and the reads the page makes. Every row here asserts the drawing and
 *  nothing the server decides, so each runs against a recording of `GET /api/v1/agents` rather
 *  than against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
 *
 *  What is not here is what the clock decides: a pane's state and a drawing's age are read from
 *  `Date.now()` against the `last_seen` the registry reported, so a recording of either answers
 *  differently an hour after it was taken. Those rows, and the phone-width case the `iphone`
 *  project alone runs, stay in `machines.e2e.ts`.
 *
 *  Two seeds, because one of these rows counts the machines the list names. Every row but that
 *  one reads one machine's own page, so they share a seeding of five machines; the list row
 *  takes a seeding of one.
 */
import { expect, type Page } from "@playwright/test";

import type { TmuxPlace } from "../web/src/api/types";
import { agentFilter, openAgentFilters, setLiveSessions } from "./agents";
import {
  assertPaneProportions,
  DAEMON_SOCKET,
  DRAW_HOST,
  drawnMachineSessions,
  FOUR_PANE_LAYOUT,
  honestyIds,
  lonePlace,
  machineSession,
  onePaneLayout,
  openMachine,
  PERSON_SOCKET,
  stripIsOneRow,
  stripScrolls,
  THREE_PANE_SIZE,
  THREE_PANES,
  tmuxPlace,
  WIDE,
  WIDE_SIZE,
  WIDTH_HOST,
  widthMachineSessions,
} from "./machines";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";

const abortsUnanswered = knownMisses({
  project: "stub",
  request:
    "GET //stub/api/v1/agents/pods?id=019a1c31-6d4b-7e8a-bf39-4a1b5c8d9e31&id=019a1c32-7e5c-7f9b-8a4a-5b2c6d9e0f32&id=019a1c34-9a7e-7b1d-8c6c-7d4e8f1a2b34&id=019a1c35-ab8f-7c2e-9d7d-8e5f9a2b3c35&id=019a1c36-bc9a-7d3f-ae8e-9f6a0b3c4d36&id=019a1c51-6d4b-7e8a-bf39-4a1b5c8d9e51&id=019a1c52-7e5c-7f9b-8a4a-5b2c6d9e0f52&id=019a1c53-8f6d-7a0c-9b5b-6c3d7e0f1a53&id=019a1c54-9a7e-7b1d-8c6c-7d4e8f1a2b54&id=019a1c55-ab8f-7c2e-9d7d-8e5f9a2b3c55&id=019a1c56-bc9a-7d3f-ae8e-9f6a0b3c4d56&id=019a1c57-cdab-7e40-bf9f-0a7b1c4d5e57&id=019a1c58-dbac-7f51-8a0a-1b8c2d5e6f58&id=019a1d11-0000-7000-8000-000000000001&id=019a1d11-0000-7000-8000-000000000002&id=019a1d11-0000-7000-8000-000000000003&id=019a1d11-0000-7000-8000-000000000004&id=019a1d11-0000-7000-8000-000000000005&id=019a1e11-0000-7000-8000-000000000001&id=019a1e11-0000-7000-8000-000000000002&id=019a1e11-0000-7000-8000-000000000003&id=019a1e11-0000-7000-8000-000000000004",
  row: "@machines-honesty \u203a a machine whose sessions are all outside tmux lists each by its title and draws no server",
});

const CLUSTER_HOST = "cluster-pool";
const SHARED_NAME_HOST = "legion-infra";
const UNDRAWN_HOST = "example-host-split";
const REPEATED_HOST = "sand-twoservers";

const FIVE_PANE_LAYOUT =
  "c8d2,200x50,0,0[200x24,0,0{100x24,0,0,0,99x24,101,0,1}," +
  "200x25,0,25{100x25,0,25,2,99x25,101,25[99x12,101,25,3,99x12,101,38,7]}]";

const undrawnIds = {
  builder: "019a1d11-0000-7000-8000-000000000002",
  planner: "019a1d11-0000-7000-8000-000000000001",
  reviewer: "019a1d11-0000-7000-8000-000000000004",
  split: "019a1d11-0000-7000-8000-000000000005",
  tester: "019a1d11-0000-7000-8000-000000000003",
} as const;

const repeatedIds = {
  builds: "019a1e11-0000-7000-8000-000000000004",
  daemon: "019a1e11-0000-7000-8000-000000000003",
  editor: "019a1e11-0000-7000-8000-000000000002",
  shell: "019a1e11-0000-7000-8000-000000000001",
} as const;

function undrawnMachineSessions(now: number) {
  const place = (overrides: Partial<TmuxPlace>): TmuxPlace =>
    tmuxPlace({ layout: FOUR_PANE_LAYOUT, window_id: "@1", window_index: 1, ...overrides });
  return [
    machineSession(undrawnIds.planner, "Planner", {
      host: UNDRAWN_HOST,
      lastSeen: now,
      place: place({ pane_id: "%0", pane_index: 0 }),
    }),
    machineSession(undrawnIds.builder, "Builder", {
      host: UNDRAWN_HOST,
      lastSeen: now - 20_000,
      place: place({ pane_id: "%1", pane_index: 1 }),
    }),
    machineSession(undrawnIds.tester, "Tester", {
      host: UNDRAWN_HOST,
      lastSeen: now - 20_000,
      place: place({ pane_id: "%2", pane_index: 2 }),
    }),
    machineSession(undrawnIds.reviewer, "Reviewer", {
      host: UNDRAWN_HOST,
      lastSeen: now - 20_000,
      place: place({ pane_id: "%3", pane_index: 3 }),
    }),
    machineSession(undrawnIds.split, "Just split", {
      host: UNDRAWN_HOST,
      lastSeen: now - 1_000,
      place: place({
        layout: FIVE_PANE_LAYOUT,
        pane_id: "%7",
        pane_index: 4,
      }),
    }),
  ];
}

function twoServerSessions(now: number) {
  return [
    machineSession(repeatedIds.shell, "Shell", {
      host: REPEATED_HOST,
      lastSeen: now - 30_000,
      place: tmuxPlace({
        layout: onePaneLayout(0),
        pane_id: "%0",
        pane_index: 0,
        window_id: "@0",
        window_index: 0,
        window_name: "shell",
      }),
    }),
    machineSession(repeatedIds.editor, "Editor", {
      host: REPEATED_HOST,
      lastSeen: now - 30_000,
      place: tmuxPlace({
        layout: onePaneLayout(1),
        pane_id: "%1",
        pane_index: 0,
        window_id: "@1",
        window_index: 1,
        window_name: "agents",
      }),
    }),
    machineSession(repeatedIds.daemon, "Legion daemon", {
      host: REPEATED_HOST,
      lastSeen: now - 30_000,
      place: tmuxPlace({
        layout: onePaneLayout(9),
        pane_id: "%9",
        pane_index: 0,
        server_pid: "9001",
        session_name: "legion",
        socket: DAEMON_SOCKET,
        window_id: "@0",
        window_index: 0,
        window_name: "daemon",
      }),
    }),
    machineSession(repeatedIds.builds, "Builds", {
      host: REPEATED_HOST,
      lastSeen: now - 30_000,
      place: tmuxPlace({
        layout: onePaneLayout(8),
        pane_id: "%8",
        pane_index: 0,
        server_pid: "9001",
        session_name: "legion",
        socket: DAEMON_SOCKET,
        window_id: "@1",
        window_index: 1,
        window_name: "builds",
      }),
    }),
  ];
}

const test = stubbed(async () => {
  const now = Date.now();
  await setLiveSessions([
    machineSession(honestyIds.kubeOne, "Runner one", {
      host: CLUSTER_HOST,
      lastSeen: now - 30_000,
    }),
    machineSession(honestyIds.kubeTwo, "Runner two", {
      host: CLUSTER_HOST,
      lastSeen: now - 30_000,
    }),
    machineSession(honestyIds.elsewhere, "Devbox planner", {
      host: "some-devbox",
      lastSeen: now - 30_000,
    }),
    machineSession(honestyIds.here, "Planner", {
      dir: "/workspaces/cybermonklabs/legion/infra-883",
      host: SHARED_NAME_HOST,
      lastSeen: now - 30_000,
      place: lonePlace(3),
    }),
    machineSession(honestyIds.reviewer, "Reviewer", {
      dir: "/workspaces/cybermonklabs/legion/infra-812",
      host: SHARED_NAME_HOST,
      lastSeen: now - 30_000,
      place: lonePlace(4),
    }),
    ...widthMachineSessions(now),
    ...undrawnMachineSessions(now),
    ...twoServerSessions(now),
  ]);
  return {
    clusterHost: CLUSTER_HOST,
    elsewhere: honestyIds.elsewhere,
    kubeOne: honestyIds.kubeOne,
    repeated: repeatedIds,
    repeatedHost: REPEATED_HOST,
    sharedNameHost: SHARED_NAME_HOST,
    undrawn: undrawnIds,
    undrawnHost: UNDRAWN_HOST,
    widthHost: WIDTH_HOST,
  };
});

test.use({ abortsUnanswered });

const oneMachine = stubbed(async () => {
  await setLiveSessions(drawnMachineSessions(Date.now()));
  return { drawHost: DRAW_HOST };
});

test.describe("@machines-draw", () => {
  oneMachine(
    "the machines list names the machine with its session count and how many of those are in a pane",
    async ({ page, scene }) => {
      await page.goto("/machines");
      await expect(page.locator('[data-testid="machines-page"]')).toBeVisible();

      const rows = page.locator('[data-testid="machine-row"]');
      await expect(rows).toHaveCount(1);
      const row = rows.first();
      await expect(row).toHaveAttribute("data-machine", scene.drawHost);
      await expect(row).toHaveAttribute("data-sessions", "7");
      await expect(row).toHaveAttribute("data-in-tmux", "6");
      await expect(row).toContainText("7 sessions · 6 in a pane");
      await expect(row.getByRole("link", { name: scene.drawHost })).toHaveAttribute(
        "href",
        `/machines/${scene.drawHost}`
      );

      await row.getByRole("link", { name: scene.drawHost }).click();
      await expect(page.locator('[data-testid="machine-page"]')).toHaveAttribute(
        "data-machine",
        scene.drawHost
      );
    }
  );
});

test.describe("@machines-honesty", () => {
  test("a machine whose sessions are all outside tmux lists each by its title and draws no server", async ({
    page,
    scene,
  }) => {
    const host = scene.clusterHost;
    const markedAt = "2026-12-22T08:09:10.123456789Z";
    const now = Date.now();
    const running = {
      ...machineSession(honestyIds.kubeOne, "Runner one", { host, lastSeen: now - 30_000 }),
      last_activity: null,
      open_asks: 0,
      state: "live",
    };
    const other = {
      ...machineSession(scene.elsewhere, "Devbox planner", {
        host: "some-devbox",
        lastSeen: now - 30_000,
      }),
      last_activity: null,
      open_asks: 0,
      state: "live",
    };
    const marked = {
      ...machineSession(honestyIds.kubeTwo, "Runner two", {
        host,
        lastSeen: now - 2 * 60 * 60_000,
      }),
      last_activity: null,
      open_asks: 0,
      state: "suspended",
      suspended_since: markedAt,
    };
    let markStands = true;
    await page.route(
      (url) => url.pathname === "/api/v1/agents",
      (route) => route.fulfill({ json: markStands ? [running, other, marked] : [running, other] })
    );
    await openMachine(page, host);

    const outside = page.locator('[data-testid="machine-outside-tmux"]');
    await expect(outside.getByRole("heading", { name: "Not in tmux" })).toBeVisible();
    const rows = outside.locator('[data-testid="machine-outside-session"]');
    await expect(rows).toHaveCount(2);
    await expect(rows.nth(0)).toHaveAttribute("data-agent", scene.kubeOne);
    await expect(rows.nth(0).getByRole("link", { name: "Runner one" })).toBeVisible();
    await expect(rows.nth(1)).toHaveAttribute("data-agent", honestyIds.kubeTwo);
    await expect(rows.nth(1).getByRole("link", { name: "Runner two" })).toBeVisible();
    await expect(rows.nth(0).getByTestId("machine-outside-session-state")).toHaveText("Idle");
    await expect(rows.nth(1).getByTestId("machine-outside-session-state")).toContainText(
      "Suspended since"
    );
    await expect(rows.nth(1).locator("time")).toHaveAttribute("datetime", markedAt);
    await expect(page.locator('[data-testid="machine-server"]')).toHaveCount(0);
    await expect(page.locator('[data-testid="window-drawing"]')).toHaveCount(0);

    const toAgents = page
      .locator('[data-testid="machine-page"]')
      .getByRole("link", { name: "Agents on this machine" });
    await expect(toAgents).toHaveAttribute("href", `/agents?machine=${host}`);
    await toAgents.click();
    await expect(page).toHaveURL(/\/agents\?machine=cluster-pool$/);
    await openAgentFilters(page);
    await expect(agentFilter(page, "machine")).toContainText("1");
    await expect(page.locator(`[data-agent-row="${scene.elsewhere}"]`)).toBeHidden();
    await expect(page.locator(`[data-agent-row="${scene.kubeOne}"]`)).toBeAttached();
    const suspendedAgent = page.locator(`[data-agent-row="${honestyIds.kubeTwo}"]`);
    await expect(suspendedAgent.getByTestId("agent-suspended")).toHaveText("Suspended");
    await expect(suspendedAgent.locator('[data-agent-state="running"]')).toHaveCount(0);

    markStands = false;
    await openMachine(page, host);
    await expect(rows).toHaveCount(1);
    await expect(rows.nth(0)).toHaveAttribute("data-agent", scene.kubeOne);
  });

  test("a suspended session whose registration keeps its tmux pane shows there since when it suspended", async ({
    page,
    scene,
  }) => {
    const host = scene.clusterHost;
    const markedAt = "2026-12-22T08:09:10.123456789Z";
    const now = Date.now();
    const running = {
      ...machineSession(honestyIds.kubeOne, "Runner one", {
        host,
        lastSeen: now - 30_000,
        place: tmuxPlace({ pane_id: "%0", pane_index: 0 }),
      }),
      last_activity: null,
      open_asks: 0,
      state: "live",
    };
    const marked = {
      ...machineSession(honestyIds.kubeTwo, "Runner two", {
        host,
        lastSeen: now - 2 * 60 * 60_000,
        place: tmuxPlace({ pane_id: "%1", pane_index: 1 }),
      }),
      last_activity: null,
      open_asks: 0,
      state: "suspended",
      suspended_since: markedAt,
    };
    await page.route(
      (url) => url.pathname === "/api/v1/agents",
      (route) => route.fulfill({ json: [running, marked] })
    );
    await openMachine(page, host);

    const drawing = page.locator('[data-testid="window-drawing"]');
    const awake = drawing.locator('[data-testid="window-pane"][data-pane="%0"]');
    const asleep = drawing.locator('[data-testid="window-pane"][data-pane="%1"]');
    await expect(asleep).toHaveAttribute("data-agent", honestyIds.kubeTwo);
    await expect(awake.getByTestId("window-pane-state")).toHaveText("Idle");
    await expect(asleep.getByTestId("window-pane-state")).toHaveAttribute(
      "data-state",
      "suspended"
    );
    await expect(asleep.getByTestId("window-pane-state")).toContainText("Suspended since");
    await expect(asleep.getByTestId("window-pane-state").locator("time")).toHaveAttribute(
      "datetime",
      markedAt
    );
  });

  test("a machine name several sessions share with different directories is marked a logical name", async ({
    page,
    scene,
  }) => {
    await openMachine(page, scene.sharedNameHost);

    await expect(page.locator('[data-testid="machine-shared-name"]')).toHaveText(
      "This machine name is one a deployment chose, not one host: its sessions report more than one directory."
    );
  });
});

interface Recorded {
  readonly method: string;
  readonly path: string;
}

function recordRequests(page: Page): Recorded[] {
  const made: Recorded[] = [];
  page.on("request", (request) => {
    made.push({ method: request.method(), path: new URL(request.url()).pathname });
  });
  return made;
}

const APP_PAGE_PATH = /^\/machines(\/[^/]+)?$|^\/agents$|^\/agents\/[^/]+\/live$/;

const OWN_ROUTE = /machine|tmux|pane|window/i;

test.describe("@machines-readonly", () => {
  oneMachine(
    "every control on a drawn machine page is a link to a page of the app, and every request it makes is a read",
    async ({ page, scene }) => {
      const made = recordRequests(page);
      await openMachine(page, scene.drawHost);
      await expect(page.locator('[data-testid="window-layout"]').first()).toBeVisible();

      const picks = page.locator('[data-testid="window-pick"]');
      await expect(picks).toHaveCount(3);
      const windows = await picks.evaluateAll((nodes) =>
        nodes.map((node) => node.dataset.window ?? "")
      );
      expect(windows.length).toBeGreaterThan(1);
      for (const window of windows) {
        await page.locator(`[data-testid="window-pick"][data-window="${window}"]`).click();
        await expect(
          page.locator(`[data-testid="window-drawing"][data-window="${window}"]`)
        ).toBeVisible();
      }

      const controls = await page
        .locator('[data-testid="machine-page"]')
        .locator("a, button")
        .evaluateAll((nodes) =>
          nodes.map((node) => ({
            href: node instanceof HTMLAnchorElement ? node.href : null,
            tag: node.tagName.toLowerCase(),
          }))
        );
      expect(controls.length).toBeGreaterThan(0);
      const origin = new URL(page.url()).origin;
      const notPages = controls.filter(
        (control) =>
          control.href === null ||
          new URL(control.href).origin !== origin ||
          !APP_PAGE_PATH.test(new URL(control.href).pathname)
      );
      expect(notPages, "every control is a link to a page of this app").toEqual([]);

      expect(
        made.filter((request) => request.method !== "GET"),
        "the page made a request that is not a GET"
      ).toEqual([]);
      const read = [
        ...new Set(made.filter((r) => r.path.startsWith("/api/")).map((r) => r.path)),
      ].sort();
      expect(read).toContain("/api/v1/agents");
      expect(
        read.filter((path) => OWN_ROUTE.test(path)),
        "the page asked for a route of its own"
      ).toEqual([]);
    }
  );
});

test.describe("@machines-width", () => {
  test("at 1440 pixels the strip is one row, the drawing fills the width of the page, and every pane keeps its proportion", async ({
    page,
    scene,
  }) => {
    expect(WIDE.cells.length, "the seeded window holds 22 panes").toBe(22);
    await page.setViewportSize({ height: 900, width: 1440 });
    await openMachine(page, scene.widthHost);

    await expect(page.locator('[data-testid="window-pick"]')).toHaveCount(4);
    expect(await stripIsOneRow(page), "the strip is one row").toBe(true);
    expect(await stripScrolls(page), "the strip scrolls sideways").toBe(false);

    const drawn = page.locator('[data-testid="window-drawing"]');
    const pageWidth = await page
      .locator('[data-testid="machine-page"]')
      .evaluate((section) => section.clientWidth);
    const layout = page.locator('[data-testid="window-layout"]');
    await expect(layout).toBeVisible();
    const whole = await layout.boundingBox();
    if (whole === null) throw new Error("the drawing has no box");
    expect(Math.abs(whole.width - pageWidth), "the drawing fills the page").toBeLessThan(1);

    await expect(drawn).toHaveAttribute("data-drawn", "layout");
    await assertPaneProportions(drawn, THREE_PANES, THREE_PANE_SIZE);

    await page.locator('[data-testid="window-pick"][data-window="@3"]').click();
    await expect(drawn).toHaveAttribute("data-window", "@3");
    await expect(drawn).toHaveAttribute("data-drawn", "layout");
    await assertPaneProportions(drawn, WIDE.cells, WIDE_SIZE);
  });
});

test.describe("@machines-accounts-for-every-session", () => {
  test("a session in a pane the drawn layout does not name is still accounted for", async ({
    page,
    scene,
  }) => {
    await page.setViewportSize({ height: 900, width: 1440 });
    await openMachine(page, scene.undrawnHost);
    await expect(page.locator('[data-testid="machine-server"]')).toHaveCount(1);

    await expect(page.locator('[data-testid="machine-page"] header')).toContainText(
      "5 sessions · 5 in a pane"
    );

    const accounted = await page
      .locator('[data-testid="machine-page"] [data-agent]')
      .evaluateAll((nodes) => [
        ...new Set(nodes.map((node) => node.getAttribute("data-agent") ?? "")),
      ]);
    expect(
      accounted.sort(),
      "the page counts five sessions in a pane and must account for all five"
    ).toEqual([...Object.values(scene.undrawn)].sort());
  });
});

test.describe("@machines-two-servers-one-window-id", () => {
  test("picking a window id two servers share draws the window of the server it was picked on, and leaves the other server where it was", async ({
    page,
    scene,
  }) => {
    await openMachine(page, scene.repeatedHost);

    const servers = page.locator('[data-testid="machine-server"]');
    await expect(servers).toHaveCount(2);
    const person = servers.nth(0);
    const daemon = servers.nth(1);
    await expect(person).toHaveAttribute("data-socket", PERSON_SOCKET);
    await expect(person.getByRole("heading", { level: 2 })).toHaveText(PERSON_SOCKET);
    await expect(daemon).toHaveAttribute("data-socket", DAEMON_SOCKET);
    await expect(daemon.getByRole("heading", { level: 2 })).toHaveText(DAEMON_SOCKET);

    const personPicks = person.locator('[data-testid="window-pick"]');
    const daemonPicks = daemon.locator('[data-testid="window-pick"]');
    for (const picks of [personPicks, daemonPicks]) {
      expect(await picks.evaluateAll((all) => all.map((pick) => pick.dataset.window))).toEqual([
        "@0",
        "@1",
      ]);
    }
    expect(await personPicks.nth(1).getAttribute("href")).not.toBe(
      await daemonPicks.nth(1).getAttribute("href")
    );

    const personDrawing = person.locator('[data-testid="window-drawing"]');
    const daemonDrawing = daemon.locator('[data-testid="window-drawing"]');
    await expect(personDrawing).toHaveAttribute("data-window", "@0");
    await expect(daemonDrawing).toHaveAttribute("data-window", "@0");

    await personPicks.nth(1).click();

    await expect
      .poll(() => new URL(page.url()).searchParams.get("window"))
      .toBe(`${[scene.repeatedHost, PERSON_SOCKET, "4242"].map(encodeURIComponent).join(":")}:@1`);

    await expect(personDrawing).toHaveAttribute("data-window", "@1");
    await expect(personDrawing).toHaveAttribute("data-window-name", "agents");
    const personPanes = personDrawing.locator('[data-testid="window-pane"]');
    await expect(personPanes).toHaveCount(1);
    await expect(personPanes.first()).toHaveAttribute("data-pane", "%1");
    await expect(personPanes.first()).toHaveAttribute("data-agent", scene.repeated.editor);
    await expect(personPicks.nth(1)).toHaveAttribute("data-picked", "true");

    await expect(daemonDrawing).toHaveAttribute("data-window", "@0");
    await expect(daemonDrawing).toHaveAttribute("data-window-name", "daemon");
    const daemonPanes = daemonDrawing.locator('[data-testid="window-pane"]');
    await expect(daemonPanes).toHaveCount(1);
    await expect(daemonPanes.first()).toHaveAttribute("data-agent", scene.repeated.daemon);
    await expect(daemonPicks.nth(0)).toHaveAttribute("data-picked", "true");
    await expect(daemonPicks.nth(1)).toHaveAttribute("data-picked", "false");
  });

  test("a deep link to one server's window draws that window and leaves the other server at its first", async ({
    page,
    scene,
  }) => {
    const parts = [scene.repeatedHost, DAEMON_SOCKET, "9001"].map(encodeURIComponent);
    const choice = encodeURIComponent(`${parts.join(":")}:@1`);
    await page.goto(`/machines/${encodeURIComponent(scene.repeatedHost)}?window=${choice}`);
    await expect(page.getByRole("heading", { level: 1, name: scene.repeatedHost })).toBeVisible();

    const servers = page.locator('[data-testid="machine-server"]');
    await expect(servers.nth(1).locator('[data-testid="window-drawing"]')).toHaveAttribute(
      "data-window",
      "@1"
    );
    await expect(
      servers.nth(1).locator('[data-testid="window-drawing"] [data-testid="window-pane"]')
    ).toHaveAttribute("data-agent", scene.repeated.builds);
    await expect(servers.nth(0).locator('[data-testid="window-drawing"]')).toHaveAttribute(
      "data-window",
      "@0"
    );
    await expect(
      servers.nth(0).locator('[data-testid="window-drawing"] [data-testid="window-pane"]')
    ).toHaveAttribute("data-agent", scene.repeated.shell);
  });
});
