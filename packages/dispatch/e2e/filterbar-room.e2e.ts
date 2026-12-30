/** @stack real reads each page's control bar against seeded rows, at every window width */
import type { Browser, Locator, Page } from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";
import { boxSession, setLiveSessions } from "./agents";
import { createAsk } from "./api";
import { control, controlRow, openFilterPanel } from "./filters";
import { resizeSettled } from "./frames";
import { drawer, peekTrigger } from "./inbox-drawer";
import {
  closeControlPanel,
  openIssuesTab,
  pickInboxField,
  SURFACE_SESSION,
  type SurfaceScene,
  seedSurfaces,
} from "./table-controls";
import { expect, test } from "./test";
import { asUser } from "./users";

interface Reading {
  readonly bar: number;
  readonly barRight: number;
  readonly barClient: number;
  readonly barScroll: number;
  readonly chips: number | null;
  readonly coarse: boolean;
  readonly cut: readonly string[];
  readonly last: string;
  readonly lastRight: number;
  readonly line: number;
  readonly more: string | null;
  readonly names: readonly string[];
  readonly over: number;
  readonly overlaps: readonly string[];
  readonly pageClient: number;
  readonly pageScroll: number;
  readonly search: number | null;
  readonly window: number;
}

type Open = (page: Page, scene: SurfaceScene, many: boolean) => Promise<Locator>;

const main = (page: Page) => page.getByTestId("main-content");

async function filtersOn(root: Locator): Promise<number> {
  const trigger = control(controlRow(root), CONTROL.panelTrigger);
  const words = `${await trigger.getAttribute("aria-label")} ${await trigger.textContent()}`;
  return Number(/\u00b7 (\d+)/.exec(words)?.[1] ?? 0);
}

async function pickOn(page: Page, root: Locator, field: string, option: RegExp) {
  const before = await filtersOn(root);
  await pickInboxField(page, field, option, root);
  if ((await filtersOn(root)) < before) await pickInboxField(page, field, option, root);
}

async function pickPalette(page: Page, root: Locator, field: string, option: string) {
  await openFilterPanel(page, root);
  await page
    .getByRole("dialog", { name: "Filter" })
    .getByRole("button", { exact: true, name: field })
    .click();
  await page
    .getByRole("listbox", { name: `${field} options` })
    .getByRole("option", { name: option })
    .first()
    .click();
  await closeControlPanel(root);
}

const SURFACES: Record<string, Open> = {
  agents: async (page, _scene, many) => {
    await page.goto(
      many ? "/agents?machine=build-host&role=planner&group=active" : "/agents?machine=build-host"
    );
    return controlRow(main(page));
  },
  inbox: async (page, _scene, many) => {
    await page.goto(
      many
        ? "/?priority=P0,P1,P2&urgency=blocking,high,med&type=question,approval&project=CORE"
        : "/?project=CORE"
    );
    return controlRow(page.locator("body"));
  },
  drawer: async (page, scene, many) => {
    await openIssuesTab(page, scene.project, "List");
    await expect(page.locator("[data-issue-row]").first()).toBeVisible();
    await peekTrigger(page).click();
    const root = drawer(page);
    await expect(root.locator("[data-inbox-row]").first()).toBeVisible();
    await pickOn(page, root, "type", /^Question,/);
    if (many) await pickOn(page, root, "project", /^CORE,/);
    return controlRow(root);
  },
  "drawer-unread": async (page, scene) => {
    await openIssuesTab(page, scene.project, "List");
    await expect(page.locator("[data-issue-row]").first()).toBeVisible();
    await peekTrigger(page).click();
    const root = drawer(page);
    await expect(root.locator("[data-inbox-row]").first()).toBeVisible();
    await pickOn(page, root, "project", /^CORE,/);
    await expect(control(controlRow(root), CONTROL.moreMenu)).toBeVisible();
    return controlRow(root);
  },
  threads: async (page, scene, many) => {
    await page.goto(
      `/issues/${scene.issue}/threads?threads=1&type=question${many ? ",approval&state=open&urgency=high,med" : ""}`
    );
    return controlRow(page.locator("[data-issue-threads-head]"));
  },
  priorities: async (page, _scene, many) => {
    await page.goto(
      `/priorities?p.f.owner=alice${many ? "&p.f.status=in_progress&p.f.title=Keep" : ""}`
    );
    return controlRow(main(page).getByRole("region", { exact: true, name: "Priorities" }));
  },
  "active-under-none": async (page, _scene, many) => {
    await page.goto(`/priorities?tab=none&n.status=in_progress${many ? "&needs-you=1" : ""}`);
    return controlRow(
      main(page).getByRole("region", { exact: true, name: "Active under no priority" })
    );
  },
  "priority-issues": async (page, scene, many) => {
    await page.goto(`/priorities/${scene.priority}?needs-you=1${many ? "&unread=1" : ""}`);
    return controlRow(main(page));
  },
  board: async (page, scene, many) => {
    await openIssuesTab(page, scene.project, "Board");
    await page.goto(
      `/projects/CORE/issues?needs-you=1${many ? "&unread=1&unclaimed=1&roots=1&label=frontend&label=backend" : ""}`
    );
    await expect(page.getByRole("button", { exact: true, name: "Board" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    return controlRow(main(page));
  },
  list: async (page, scene, many) => {
    await openIssuesTab(page, scene.project, "List");
    await page.goto(
      `/projects/CORE/issues?needs-you=1${many ? "&unread=1&status=todo&unclaimed=1" : ""}`
    );
    await expect(page.getByRole("button", { exact: true, name: "List" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    return controlRow(main(page));
  },
  palette: async (page, _scene, many) => {
    await page.goto("/agents");
    await expect(main(page).getByRole("heading", { level: 1, name: "Agents" })).toBeVisible();
    await page.keyboard.press("Control+k");
    const root = page.getByRole("dialog", { name: "Search" });
    await expect(root).toBeVisible();
    await pickPalette(page, root, "Status", "Todo");
    if (many) await pickPalette(page, root, "Project", "CORE");
    return controlRow(root);
  },
};

async function readRow(row: Locator): Promise<Reading> {
  await expect(row).toHaveCount(1);
  return row.evaluate(async (node) => {
    const round = (value: number) => Math.round(value * 100) / 100;
    const read = () => {
      const bar = node.getBoundingClientRect();
      const controls = [...node.querySelectorAll("button, input, a[href]")]
        .filter((each) => each.getClientRects().length > 0)
        .map((each) => ({
          box: each.getBoundingClientRect(),
          name: each.getAttribute("aria-label") ?? each.textContent?.trim() ?? each.tagName,
        }));
      const last = controls.reduce((most, each) =>
        each.box.right > most.box.right ? each : most
      );
      const overlaps = controls.flatMap((one, index) =>
        controls.slice(index + 1).flatMap((two) => {
          const wide = Math.min(one.box.right, two.box.right) - Math.max(one.box.left, two.box.left);
          const tall = Math.min(one.box.bottom, two.box.bottom) - Math.max(one.box.top, two.box.top);
          return wide > 0.5 && tall > 0.5 ? [`${one.name} / ${two.name}: ${round(wide)}`] : [];
        })
      );
      const strip = node.querySelector("[data-chip-strip]");
      const more = controls.find((each) => /^\d+ more filters?$/.test(each.name));
      const search = node.querySelector('[data-control="search-box"]');
      const root = document.documentElement;
      return {
        bar: round(bar.width),
        barClient: node.clientWidth,
        barRight: round(bar.right),
        barScroll: node.scrollWidth,
        chips:
          strip?.parentElement == null
            ? null
            : round(strip.parentElement.getBoundingClientRect().width),
        coarse: window.matchMedia("(any-pointer: coarse)").matches,
        cut: [...node.querySelectorAll("button")].flatMap((each) =>
          [each, ...each.querySelectorAll("*")]
            .filter(
              (part) =>
                getComputedStyle(part).overflowX !== "visible" &&
                getComputedStyle(part).position !== "absolute" &&
                part.scrollWidth > part.clientWidth
            )
            .map(
              (part) =>
                `${each.getAttribute("aria-label") ?? each.textContent?.trim()}: ${part.clientWidth} of ${part.scrollWidth}`
            )
        ),
        last: last.name,
        lastRight: round(last.box.right),
        line: strip?.children.length ?? 0,
        more: more?.name ?? null,
        names: controls.map((each) => `${each.name}@${round(each.box.width)}`),
        over: round(last.box.right - bar.right),
        overlaps,
        pageClient: root.clientWidth,
        pageScroll: root.scrollWidth,
        search: search === null ? null : round(search.getBoundingClientRect().width),
        window: window.innerWidth,
      };
    };
    let last = JSON.stringify(read());
    for (let still = 0, turns = 0; still < 2 && turns < 30; turns += 1) {
      const drawn = Promise.withResolvers<void>();
      requestAnimationFrame(() => requestAnimationFrame(() => drawn.resolve()));
      await drawn.promise;
      const next = JSON.stringify(read());
      still = next === last ? still + 1 : 0;
      last = next;
    }
    return JSON.parse(last);
  });
}

function windows(): number[] {
  const widths = [1600, 1440, 1408, 1360, 1312, 1296, 1281, 1280];
  for (let width = 1279; width > 1024; width -= 8) widths.push(width);
  widths.push(1024);
  for (let width = 1023; width > 768; width -= 4) widths.push(width);
  for (let width = 768; width > 702; width -= 2) widths.push(width);
  for (let width = 702; width >= 660; width -= 1) widths.push(width);
  return widths;
}

const TARGETS = [640, 641, 642, 643, 644, 645, 700, 800, 900];

function faultsOf(reading: Reading): string[] {
  if (reading.bar < 640) return [];
  const at = `window ${reading.window}, bar ${reading.bar}`;
  return [
    ...(reading.over > 0.5 ? [`${at}: ${reading.last} ends ${reading.over} px past the bar`] : []),
    ...reading.overlaps.map((overlap) => `${at}: ${overlap}`),
    ...(reading.pageScroll > reading.pageClient
      ? [`${at}: the page scrolls ${reading.pageScroll} in ${reading.pageClient}`]
      : []),
  ];
}

async function sweep(browser: Browser, name: string, touch: boolean, faults: string[]) {
  const open = SURFACES[name];
  if (open === undefined) throw new Error(`no surface ${name}`);
  await setLiveSessions([
    boxSession("019a1c11-6d4b-7e8a-bf39-4a1b5c8d9e11", "Scrum planning", {
      last_seen: Date.now(),
      machine_id: "build-host",
      roles: ["planner"],
    }),
  ]);
  const scene = await seedSurfaces();
  for (let index = 0; index < 6; index += 1) {
    await createAsk(scene.issue, { question: `Extra ${index}?` }, SURFACE_SESSION);
  }
  const alice = await asUser(browser, "alice", { hasTouch: touch });
  try {
    for (const many of name === "drawer-unread" ? [false] : [false, true]) {
      const label = `${name}|${touch ? "touch" : "mouse"}|${many ? "many" : "one"}`;
      const say = (kind: string, reading: unknown) =>
        console.log(`FBR|${label}|${kind}|${JSON.stringify(reading)}`);
      const page = await alice.newPage();
      await page.addInitScript(() => localStorage.setItem("dispatch.shell.sidebar:alice", "shown"));
      await page.setViewportSize({ height: 900, width: 1600 });
      const row = await open(page, scene, many);
      await expect(row).toBeVisible();
      await page.evaluate(() => document.fonts.ready);
      const seen: Reading[] = [];
      for (const width of windows()) {
        await page.setViewportSize({ height: 900, width });
        await resizeSettled(page, width);
        const reading = await readRow(row);
        seen.push(reading);
        say("sweep", { ...reading, names: undefined });
        faults.push(...faultsOf(reading).map((fault) => `${label} resized ${fault}`));
      }
      expect(
        seen.some((reading) => reading.line > 0 || reading.more !== null),
        `${label}: a chip is on`
      ).toBe(true);
      const wide = seen.filter((reading) => reading.bar >= 640);
      const chosen = new Set([1280, 1024]);
      for (const target of TARGETS) {
        const near = wide
          .filter((reading) => Math.abs(reading.bar - target) <= (target < 650 ? 0.6 : 5))
          .sort((a, b) => Math.abs(a.bar - target) - Math.abs(b.bar - target))[0];
        if (near === undefined) say("unreached", { target });
        else chosen.add(near.window);
      }
      say("smallest", {
        bar: Math.min(...wide.map((reading) => reading.bar)),
        largest: Math.max(...wide.map((reading) => reading.bar)),
        windows: wide.map((reading) => reading.window).slice(-1),
      });
      await page.close();
      for (const width of [...chosen].sort((a, b) => a - b)) {
        const fresh = await alice.newPage();
        await fresh.addInitScript(() =>
          localStorage.setItem("dispatch.shell.sidebar:alice", "shown")
        );
        await fresh.setViewportSize({ height: 900, width });
        const freshRow = await open(fresh, scene, many);
        await expect(freshRow).toBeVisible();
        await fresh.evaluate(() => document.fonts.ready);
        const reading = await readRow(freshRow);
        say("loaded", reading);
        faults.push(...faultsOf(reading).map((fault) => `${label} loaded ${fault}`));
        await fresh.close();
      }
    }
  } finally {
    await alice.close();
  }
}

for (const touch of [false, true]) {
  for (const name of Object.keys(SURFACES)) {
    test(`${name}: no control of the bar ends past it, ${touch ? "touch" : "mouse"}`, async ({
      browser,
    }) => {
      test.setTimeout(900_000);
      const faults: string[] = [];
      await sweep(browser, name, touch, faults);
      expect(faults).toEqual([]);
    });
  }
}
