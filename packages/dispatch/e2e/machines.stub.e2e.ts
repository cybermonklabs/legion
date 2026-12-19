/** @stack stub
 *  What the machine pages draw from one fixed answer: the servers, strips and pane boxes of a
 *  seeded tmux layout, the lines the page writes when it has nothing to draw, the addresses a
 *  window pick writes, and the reads the page makes. Every row here asserts the drawing and
 *  nothing the server decides, and the one answer a drawing reads, `GET /api/v1/agents`, is a list
 *  of sessions a builder states, so each runs against typed answers from the builders in
 *  `e2e/stub/answers/` rather than against a harness (packages/dispatch/e2e/stub/README.md, "The
 *  stubbed layer").
 *
 *  What is not here is what the clock decides: a pane's state and a drawing's age are read from
 *  `Date.now()` against the `last_seen` the registry reported, so a fixed answer of either reads
 *  differently an hour after it was written. Those rows, and the phone-width case the `iphone`
 *  project alone runs, stay in `machines.e2e.ts`.
 *
 *  Two states (`e2e/stub/answers/states/machines.ts`), because one of these rows counts the
 *  machines the list names: that row, and the row that walks the controls of the machine it
 *  names, read a state of that one machine, and every other row reads a state of five.
 */
import { expect, type Page } from "@playwright/test";

import { agentFilter, openAgentFilters } from "./agents";
import {
  DAEMON_SOCKET,
  PERSON_SOCKET,
  THREE_PANE_SIZE,
  THREE_PANES,
  WIDE,
  WIDE_SIZE,
} from "./machine-sessions";
import { assertPaneProportions, openMachine, stripIsOneRow, stripScrolls } from "./machines";
import type { MachinesOneScene, MachinesScene } from "./stub/answers/states/machines";
import { stubbed } from "./stub/stub-test";

/** The five machines every row below one reads: one whose sessions are all outside tmux, one
 *  whose name several directories share, the one the width case measures, the one holding a
 *  pane its drawn layout does not name, and the one running two tmux servers. */
const test = stubbed<MachinesScene>();

/** One machine and no other, for the row that counts the rows of the machines list. */
const oneMachine = stubbed<MachinesOneScene>();

test.describe("@machines-draw", () => {
  oneMachine(
    "the machines list names the machine with its session count and how many of those are in a pane @pr",
    async ({ page, scene }) => {
      await page.goto("/machines");
      await expect(page.locator('[data-testid="machines-page"]')).toBeVisible();

      const rows = page.locator('[data-testid="machine-row"]');
      await expect(rows).toHaveCount(1);
      const row = rows.first();
      await expect(row).toHaveAttribute("data-machine", scene.drawHost);
      // Seven sessions on the machine, six of them in a pane.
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
  test("a machine whose sessions are all outside tmux draws nothing and sends the reader to its agents @pr", async ({
    page,
    scene,
  }) => {
    const host = scene.clusterHost;
    await openMachine(page, host);

    await expect(page.locator('[data-testid="machine-none-in-tmux"]')).toHaveText(
      "No session on this machine is in tmux, so there is no layout to draw."
    );
    await expect(page.locator('[data-testid="machine-server"]')).toHaveCount(0);
    await expect(page.locator('[data-testid="window-drawing"]')).toHaveCount(0);

    const toAgents = page
      .locator('[data-testid="machine-page"]')
      .getByRole("link", { name: "Agents on this machine" });
    await expect(toAgents).toHaveAttribute("href", `/agents?machine=${host}`);
    await toAgents.click();
    await expect(page).toHaveURL(/\/agents\?machine=cluster-pool$/);
    // The Agents page opens on this machine's filter, so the session on another machine is
    // left out of the list; the windowed list draws a row it excludes only while the reader
    // has it open, so that one is not on the page at all.
    await openAgentFilters(page);
    await expect(agentFilter(page, "machine")).toContainText("1");
    await expect(page.locator(`[data-agent-row="${scene.elsewhere}"]`)).toBeHidden();
    await expect(page.locator(`[data-agent-row="${scene.kubeOne}"]`)).toBeAttached();
  });

  test("a machine name several sessions share with different directories is marked a logical name @pr", async ({
    page,
    scene,
  }) => {
    await openMachine(page, scene.sharedNameHost);

    await expect(page.locator('[data-testid="machine-shared-name"]')).toHaveText(
      "This machine name is one a deployment chose, not one host: its sessions report more than one directory."
    );
  });
});

// ---------------------------------------------------------------------------------------------
// k8: the page reads and never writes.
// ---------------------------------------------------------------------------------------------

/** One request the page made, as this check reads it. */
interface Recorded {
  readonly method: string;
  readonly path: string;
}

/** Every request the page makes from here on. The live stream rides a websocket, which
 *  Playwright reports as neither a request nor a response, so nothing here counts it. */
function recordRequests(page: Page): Recorded[] {
  const made: Recorded[] = [];
  page.on("request", (request) => {
    made.push({ method: request.method(), path: new URL(request.url()).pathname });
  });
  return made;
}

/** Every page of the app a control on these pages may open: the machine list, a machine, the
 *  Agents page and a session's live view. */
const APP_PAGE_PATH = /^\/machines(\/[^/]+)?$|^\/agents$|^\/agents\/[^/]+\/live$/;

/** A path a route of these pages' own would be named by. The pages read the agents list and the
 *  per-person agent state, and a machine's page each session's count of asks too
 *  (`GET /api/v1/me/asks/by-session`, the Agents page's read); what they must not do is ask for a
 *  route of their own. */
const OWN_ROUTE = /machine|tmux|pane|window/i;

test.describe("@machines-readonly", () => {
  oneMachine(
    "every control on a drawn machine page is a link to a page of the app, and every request it makes is a read @pr",
    async ({ page, scene }) => {
      const made = recordRequests(page);
      await openMachine(page, scene.drawHost);
      await expect(page.locator('[data-testid="window-layout"]').first()).toBeVisible();

      // A person picks each window of each server: the person's two and the daemon's one.
      const picks = page.locator('[data-testid="window-pick"]');
      await expect(picks).toHaveCount(3);
      // The count above waited for all three picks, so the read takes every window there is.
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

      // Every control of the page is a link, and every link opens a page of this app.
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

      // Every request the page made while it drew and while the windows were picked is a read.
      expect(
        made.filter((request) => request.method !== "GET"),
        "the page made a request that is not a GET"
      ).toEqual([]);
      const read = [
        ...new Set(made.filter((r) => r.path.startsWith("/api/")).map((r) => r.path)),
      ].sort();
      // The agents list is the one read the drawing itself needs, and it is the shell's own.
      expect(read).toContain("/api/v1/agents");
      expect(
        read.filter((path) => OWN_ROUTE.test(path)),
        "the page asked for a route of its own"
      ).toEqual([]);
    }
  );
});

test.describe("@machines-width", () => {
  // Untagged, and so this project's alone: it sets a laptop viewport of its own, which a phone
  // project would only have to undo.
  test("at 1440 pixels the strip is one row, the drawing fills the width of the page, and every pane keeps its proportion @pr", async ({
    page,
    scene,
  }) => {
    expect(WIDE.cells.length, "the seeded window holds 22 panes").toBe(22);
    await page.setViewportSize({ height: 900, width: 1440 });
    await openMachine(page, scene.widthHost);

    await expect(page.locator('[data-testid="window-pick"]')).toHaveCount(4);
    expect(await stripIsOneRow(page), "the strip is one row").toBe(true);
    expect(await stripScrolls(page), "the strip scrolls sideways").toBe(false);

    // The drawing fills the width of the page: nothing between it and the page takes any of
    // that width.
    const drawn = page.locator('[data-testid="window-drawing"]');
    const pageWidth = await page
      .locator('[data-testid="machine-page"]')
      .evaluate((section) => section.clientWidth);
    const layout = page.locator('[data-testid="window-layout"]');
    await expect(layout).toBeVisible();
    // The wait above drew the layout, and a drawn element has a box, so the box is there.
    const whole = await layout.boundingBox();
    if (whole === null) throw new Error("the drawing has no box");
    expect(Math.abs(whole.width - pageWidth), "the drawing fills the page").toBeLessThan(1);

    await expect(drawn).toHaveAttribute("data-drawn", "layout");
    await assertPaneProportions(drawn, THREE_PANES, THREE_PANE_SIZE);

    // At this width every box of the 22-pane window is wide enough to read, so the window is
    // drawn, and its boxes are in the layout's own order.
    await page.locator('[data-testid="window-pick"][data-window="@3"]').click();
    await expect(drawn).toHaveAttribute("data-window", "@3");
    await expect(drawn).toHaveAttribute("data-drawn", "layout");
    await assertPaneProportions(drawn, WIDE.cells, WIDE_SIZE);
  });
});

test.describe("@machines-accounts-for-every-session", () => {
  test("a session in a pane the drawn layout does not name is still accounted for @pr", async ({
    page,
    scene,
  }) => {
    await page.setViewportSize({ height: 900, width: 1440 });
    await openMachine(page, scene.undrawnHost);
    await expect(page.locator('[data-testid="machine-server"]')).toHaveCount(1);

    // What the page says it holds.
    await expect(page.locator('[data-testid="machine-page"] header')).toContainText(
      "5 sessions · 5 in a pane"
    );

    // What the page shows. Every pane box and every pane row names its session in `data-agent`.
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
  test("picking a window id two servers share draws the window of the server it was picked on, and leaves the other server where it was @pr", async ({
    page,
    scene,
  }) => {
    await openMachine(page, scene.repeatedHost);

    const servers = page.locator('[data-testid="machine-server"]');
    await expect(servers).toHaveCount(2);
    // In socket order: the person's own server first, the Legion daemon's second. Each part
    // names its server by its socket, in its heading and in `data-socket`.
    const person = servers.nth(0);
    const daemon = servers.nth(1);
    await expect(person).toHaveAttribute("data-socket", PERSON_SOCKET);
    await expect(person.getByRole("heading", { level: 2 })).toHaveText(PERSON_SOCKET);
    await expect(daemon).toHaveAttribute("data-socket", DAEMON_SOCKET);
    await expect(daemon.getByRole("heading", { level: 2 })).toHaveText(DAEMON_SOCKET);

    // Both servers hold a `@0` and a `@1`, and the same id in the two strips is two links:
    // each names the server its window is on.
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

    // With nothing in the address, each server draws its own first window.
    const personDrawing = person.locator('[data-testid="window-drawing"]');
    const daemonDrawing = daemon.locator('[data-testid="window-drawing"]');
    await expect(personDrawing).toHaveAttribute("data-window", "@0");
    await expect(daemonDrawing).toHaveAttribute("data-window", "@0");

    await personPicks.nth(1).click();

    // The address names the server and the window together, never the bare `@1`, which on
    // this machine would name a window on each of the two servers.
    await expect
      .poll(() => new URL(page.url()).searchParams.get("window"))
      .toBe(`${PERSON_SOCKET}:4242:@1`);

    // The person's server draws its own `@1`: the one pane that window holds and no other.
    await expect(personDrawing).toHaveAttribute("data-window", "@1");
    await expect(personDrawing).toHaveAttribute("data-window-name", "agents");
    const personPanes = personDrawing.locator('[data-testid="window-pane"]');
    await expect(personPanes).toHaveCount(1);
    await expect(personPanes.first()).toHaveAttribute("data-pane", "%1");
    await expect(personPanes.first()).toHaveAttribute("data-agent", scene.repeated.editor);
    await expect(personPicks.nth(1)).toHaveAttribute("data-picked", "true");

    // The daemon's server is where it was: its drawing is still its own `@0`, holding its own
    // pane, and its strip still highlights that window.
    await expect(daemonDrawing).toHaveAttribute("data-window", "@0");
    await expect(daemonDrawing).toHaveAttribute("data-window-name", "daemon");
    const daemonPanes = daemonDrawing.locator('[data-testid="window-pane"]');
    await expect(daemonPanes).toHaveCount(1);
    await expect(daemonPanes.first()).toHaveAttribute("data-agent", scene.repeated.daemon);
    await expect(daemonPicks.nth(0)).toHaveAttribute("data-picked", "true");
    await expect(daemonPicks.nth(1)).toHaveAttribute("data-picked", "false");
  });

  test("a deep link to one server's window draws that window and leaves the other server at its first @pr", async ({
    page,
    scene,
  }) => {
    const choice = encodeURIComponent(`${DAEMON_SOCKET}:9001:@1`);
    await page.goto(`/machines/${encodeURIComponent(scene.repeatedHost)}?window=${choice}`);
    await expect(page.getByRole("heading", { level: 1, name: scene.repeatedHost })).toBeVisible();

    const servers = page.locator('[data-testid="machine-server"]');
    // The link names the daemon's server, so the daemon's `@1` is drawn and the person's
    // server - which holds a `@1` of its own - is at its first window.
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
