/** @stack stub
 *  The machine pages draw server, window and pane layouts from a fixed session roster. The
 *  read-only row uses one machine, and the other rows use a roster with several machines. The
 *  rows that test pane state, drawing age and the `iphone` project stay on the real stack in
 *  `machines.e2e.ts`.
 */

import type { TmuxPlace } from "@legion/contracts";
import { expect, type Locator, type Page } from "@playwright/test";
import { agentFilter, openAgentFilters } from "./agents";
import { agentEndpoints } from "./fake/endpoints/agents";
import { shellEndpoints } from "./fake/endpoints/shell";
import { agentSession } from "./fake/world";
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
import { expectClearPresses } from "./press-areas";
import { fixtured } from "./stub/fixtures/fixtured";

const CLUSTER_HOST = "cluster-pool";
const SHARED_NAME_HOST = "legion-infra";
const UNDRAWN_HOST = "example-host-split";
const REPEATED_HOST = "sand-twoservers";
const LONG_HOST = "agent-session-01a2b4e5-cb63-7cad-a644-8d8b84b78535";
const LONG_HOST_SESSION = "01a2b4e5-cb63-7cad-a644-8d8b84b78535";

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

const scene = {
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

const endpoints = [...shellEndpoints, ...agentEndpoints];
const test = fixtured(endpoints, () => {
  const now = Date.now();
  const sessions = [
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
    machineSession(LONG_HOST_SESSION, "Lone pod", { host: LONG_HOST, lastSeen: now - 30_000 }),
  ];
  const needsReader = (session_id: string) => ({
    issue_keys: ["CORE-1"],
    session_id,
    waiting_on_agent: 0,
    waiting_on_you: 1,
  });
  return {
    agentSessions: sessions.map(agentSession),
    asksBySession: [needsReader(LONG_HOST_SESSION), needsReader(repeatedIds.editor)],
  };
});

const MACHINE_COUNTS = [
  [LONG_HOST, "1 session · 0 in a pane 1 needs you"],
  [CLUSTER_HOST, "2 sessions · 0 in a pane"],
  [UNDRAWN_HOST, "5 sessions · 5 in a pane"],
  [SHARED_NAME_HOST, "2 sessions · 2 in a pane"],
  [WIDTH_HOST, "8 sessions · 8 in a pane"],
  [REPEATED_HOST, "4 sessions · 4 in a pane 1 needs you"],
  ["some-devbox", "1 session · 0 in a pane"],
] as const;

const oneMachine = fixtured(endpoints, () => ({
  agentSessions: drawnMachineSessions(Date.now()).map(agentSession),
}));

const SLEEP_GROUP = "example-devpods";
const SLEEP_POD = "example-pod-a";
const SUSPENDED_AT = "2026-12-22T08:09:10.123456789Z";

const sleepIds = {
  awake: "019a1f11-0000-7000-8000-000000000001",
  inPane: "019a1f11-0000-7000-8000-000000000002",
  recorded: "019a1f11-0000-7000-8000-000000000003",
} as const;

const sleepingMachine = fixtured(endpoints, () => {
  const now = Date.now();
  return {
    agentSessions: [
      agentSession({
        ...machineSession(sleepIds.awake, "Runner one", {
          host: SLEEP_POD,
          lastSeen: now - 30_000,
          place: tmuxPlace({ pane_id: "%0", pane_index: 0 }),
        }),
        machine_label: SLEEP_GROUP,
      }),
      agentSession({
        ...machineSession(sleepIds.inPane, "Runner two", {
          host: SLEEP_POD,
          lastSeen: now - 2 * 60 * 60_000,
          place: tmuxPlace({ pane_id: "%1", pane_index: 1 }),
        }),
        machine_label: SLEEP_GROUP,
        state: "suspended",
        suspended_since: SUSPENDED_AT,
      }),
      agentSession({
        capabilities: [],
        dir: "",
        from_record: true,
        host: SLEEP_GROUP,
        last_seen: 0,
        machine_id: SLEEP_GROUP,
        machine_label: SLEEP_GROUP,
        session_id: sleepIds.recorded,
        state: "suspended",
        suspended_since: SUSPENDED_AT,
        title: "Runner three",
      }),
    ],
  };
});

async function headingForm(heading: Locator) {
  const edges = async (part: Locator) => {
    const box = await part.boundingBox();
    if (box === null) throw new Error(`${part} is not drawn`);
    return { ...box, middle: box.y + box.height / 2, right: box.x + box.width };
  };
  const name = heading.getByRole("link").locator("span");
  const nameAt = await edges(name);
  const countsAt = await edges(heading.getByText(/ in a pane$/));
  const triangleAt = await edges(heading.locator("svg"));
  const badge = heading.getByText(/^\d+ needs? you$/);
  const beside = (one: { middle: number }, other: { middle: number }) =>
    Math.abs(one.middle - other.middle) <= 1;
  return {
    badgeBesideCounts: (await badge.count()) === 0 || beside(await edges(badge), countsAt),
    countsBelowName: Math.round(countsAt.y - nameAt.y),
    height: Math.round((await edges(heading)).height),
    nameCut: await name.evaluate((text) => text.scrollWidth > text.clientWidth),
    triangleBeforeCounts: triangleAt.right <= countsAt.x && beside(triangleAt, countsAt),
  };
}

test.describe("@machines-in-agents", () => {
  // SLOW(>=2s): Opens the page, searches it and follows a link at each of two widths.
  test("/machines opens Agents grouped by machine at 1440 and 390 px, each machine in one form with its two counts and a link to its page, and a search opens the machine with the match", async ({
    page,
  }) => {
    const machines = page.getByTestId("agents-machine-heading");
    const fold = (machine: string, counts: string) =>
      page.getByRole("button", { exact: true, name: `${machine} ${counts}` });
    for (const { form, ...viewport } of [
      {
        form: { countsBelowName: 0, height: 44 },
        height: 900,
        width: 1440,
      },
      {
        form: { countsBelowName: 32, height: 88 },
        height: 844,
        width: 390,
      },
    ]) {
      await page.setViewportSize(viewport);
      await page.goto("/machines");
      await expect(page).toHaveURL(/\/agents\?by=machine$/);
      await expect(page.getByRole("heading", { level: 1, name: "Agents" })).toBeVisible();
      await expect(machines.getByRole("link")).toHaveText(MACHINE_COUNTS.map(([name]) => name));
      for (const [name, counts] of MACHINE_COUNTS) {
        await expect(fold(name, counts)).toHaveAttribute("aria-expanded", "false");
      }
      await expect(page.locator("[data-agent-row]")).toHaveCount(0);
      expect(await Promise.all((await machines.all()).map(headingForm))).toEqual(
        MACHINE_COUNTS.map(([name]) => ({
          ...form,
          badgeBesideCounts: true,
          nameCut: name === LONG_HOST,
          triangleBeforeCounts: true,
        }))
      );
      await expect(machines.first().getByTitle(LONG_HOST, { exact: true })).toBeVisible();
      await machines.first().locator("svg").click();
      await expect(machines.first().getByRole("button")).toHaveAttribute("aria-expanded", "true");

      await page.getByRole("searchbox", { name: "Search agents" }).fill("runner one");
      const matched = fold(CLUSTER_HOST, "2 sessions · 0 in a pane · 1 matching");
      await expect(matched).toHaveAttribute("aria-expanded", "true");
      await expect(machines).toHaveCount(1);
      await expect(page.locator("[data-agent-row]")).toHaveCount(1);
      await expect(page.locator(`[data-agent-row="${scene.kubeOne}"]`)).toBeVisible();

      await machines.getByRole("link", { exact: true, name: CLUSTER_HOST }).click();
      await expect(page.getByTestId("machine-page")).toHaveAttribute("data-machine", CLUSTER_HOST);
    }
  });

  test.describe("by touch", () => {
    test.use({ hasTouch: true });
    // SLOW(>=2s): Opens the page at each of two widths and reads the press of every name and fold there.
    test("at 1440 and 390 px, the name of each machine and its fold take a 44 px press that covers no words and meets no other control", async ({
      page,
    }) => {
      const presses = page.getByTestId("agents-machine-heading").locator("a, button");
      for (const viewport of [
        { height: 900, width: 1440 },
        { height: 844, width: 390 },
      ]) {
        await page.setViewportSize(viewport);
        await page.goto("/agents?by=machine");
        await expect(presses).toHaveCount(2 * MACHINE_COUNTS.length);
        await expectClearPresses(presses, `at ${viewport.width} px`);
      }
    });
  });

  test("in a low phone window, k brings the name of each machine into sight with its counts", async ({
    page,
  }) => {
    await page.setViewportSize({ height: 400, width: 390 });
    await page.goto("/machines");
    await expect(page.getByRole("link", { exact: true, name: LONG_HOST })).toBeVisible();
    for (const [name, counts] of [...MACHINE_COUNTS].reverse()) {
      await page.keyboard.press("k");
      await expect(
        page.getByRole("button", { exact: true, name: `${name} ${counts}` })
      ).toBeFocused();
      await expect(page.getByRole("link", { exact: true, name })).toBeInViewport({ ratio: 1 });
    }
  });
});

test.describe("@machines-honesty", () => {
  test("a machine whose sessions are all outside tmux lists each by its title and draws no server", async ({
    page,
  }) => {
    const host = scene.clusterHost;
    await openMachine(page, host);

    const outside = page.locator('[data-testid="machine-outside-tmux"]');
    await expect(outside.getByRole("heading", { name: "Not in tmux" })).toBeVisible();
    const rows = outside.locator('[data-testid="machine-outside-session"]');
    await expect(rows).toHaveCount(2);
    await expect(rows.nth(0)).toHaveAttribute("data-agent", scene.kubeOne);
    await expect(rows.nth(0).getByRole("link", { name: "Runner one" })).toBeVisible();
    await expect(rows.nth(1)).toHaveAttribute("data-agent", honestyIds.kubeTwo);
    await expect(rows.nth(1).getByRole("link", { name: "Runner two" })).toBeVisible();
    await expect(page.locator('[data-testid="machine-server"]')).toHaveCount(0);
    await expect(page.locator('[data-testid="window-drawing"]')).toHaveCount(0);

    const toAgents = page
      .locator('[data-testid="machine-page"]')
      .getByRole("link", { name: "Agents on this machine" });
    await expect(toAgents).toHaveAttribute("href", `/agents?machine=${host}`);
    await toAgents.click();
    await expect(page).toHaveURL(/\/agents\?machine=cluster-pool$/);
    await openAgentFilters(page);
    await expect(agentFilter(page, "machine")).toHaveText(`Machine${host}`);
    await expect(page.locator(`[data-agent-row="${scene.elsewhere}"]`)).toBeHidden();
    await expect(page.locator(`[data-agent-row="${scene.kubeOne}"]`)).toBeAttached();
  });

  test("a machine name several sessions share with different directories is marked a logical name", async ({
    page,
  }) => {
    const sharedName = page.getByTestId("machine-shared-name");
    await openMachine(page, scene.clusterHost);
    await expect(page.getByTestId("machine-outside-session")).toHaveCount(2);
    await expect(sharedName).toHaveCount(0);

    await openMachine(page, scene.sharedNameHost);
    await expect(sharedName).toBeVisible();
  });

  sleepingMachine(
    "a suspended session whose registration keeps its tmux pane shows there since when it suspended",
    async ({ page }) => {
      await openMachine(page, SLEEP_GROUP);

      const drawing = page.locator('[data-testid="window-drawing"]');
      const awake = drawing.locator('[data-testid="window-pane"][data-pane="%0"]');
      const asleep = drawing.locator('[data-testid="window-pane"][data-pane="%1"]');
      await expect(awake).toHaveAttribute("data-agent", sleepIds.awake);
      await expect(asleep).toHaveAttribute("data-agent", sleepIds.inPane);
      await expect(awake.getByTestId("window-pane-state")).toHaveText("Idle");
      const asleepState = asleep.getByTestId("window-pane-state");
      await expect(asleepState).toHaveAttribute("data-state", "suspended");
      await expect(asleepState).toContainText("Suspended since");
      await expect(asleepState.locator("time")).toHaveAttribute("datetime", SUSPENDED_AT);
    }
  );

  sleepingMachine(
    "a suspended session known by its owner's record alone is listed outside tmux under its machine group, since when it suspended, and on the Agents page as suspended",
    async ({ page }) => {
      await openMachine(page, SLEEP_GROUP);

      await expect(page.locator('[data-testid="machine-page"] header')).toContainText(
        "3 sessions · 2 in a pane"
      );
      await expect(page.getByTestId("machine-shared-name")).toHaveCount(0);
      const rows = page.locator(
        '[data-testid="machine-outside-tmux"] [data-testid="machine-outside-session"]'
      );
      await expect(rows).toHaveCount(1);
      await expect(rows.nth(0)).toHaveAttribute("data-agent", sleepIds.recorded);
      await expect(rows.nth(0).getByRole("link", { name: "Runner three" })).toBeVisible();
      const state = rows.nth(0).getByTestId("machine-outside-session-state");
      await expect(state).toHaveAttribute("data-state", "suspended");
      await expect(state).toContainText("Suspended since");
      await expect(state.locator("time")).toHaveAttribute("datetime", SUSPENDED_AT);
      await expect(rows.nth(0).getByTestId("agent-suspended")).toHaveCount(0);

      await page
        .locator('[data-testid="machine-page"]')
        .getByRole("link", { name: "Agents on this machine" })
        .click();
      await expect(page).toHaveURL(new RegExp(`/agents\\?machine=${SLEEP_GROUP}$`));
      const listed = page.locator(`[data-agent-row="${sleepIds.recorded}"]`);
      await expect(listed.getByTestId("agent-suspended")).toHaveText("Suspended");
      await expect(listed.locator('[data-agent-state="running"]')).toHaveCount(0);
    }
  );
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

const APP_PAGE_PATH = /^\/machines\/[^/]+$|^\/agents$|^\/agents\/[^/]+\/live$/;

const OWN_ROUTE = /machine|tmux|pane|window/i;

test.describe("@machines-readonly", () => {
  oneMachine(
    "every control on a drawn machine page is a link to a page of the app, and every request it makes is a read",
    async ({ page }) => {
      const made = recordRequests(page);
      await openMachine(page, DRAW_HOST);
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
      .toBe("sand-twoservers:%2Ftmp%2Ftmux-1000%2Fdefault:4242:@1");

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
  }) => {
    await page.goto(
      "/machines/sand-twoservers?window=sand-twoservers%3A%252Fvar%252Frun%252Flegion%252Ftmux-daemon.sock%3A9001%3A%401"
    );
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
