/** @stack stub The column uses the same routes and counts over recorded answers at every width. */
import { expect, type Locator, type Page } from "@playwright/test";
import * as api from "./api";
import { LARGE_FONT, setDefaultFont } from "./default-font";
import { seedNavColumn, visitNavigation } from "./nav-seed";
import { NAVIGATION, NAVIGATION_DRAWER } from "./page-column";
import { stubbed } from "./stub/stub-test";
import { navigationShortcuts } from "./tooltip-expected/nav";

const test = stubbed(() => seedNavColumn(api));

const HEADER = "header:has([aria-label^='Peek at the inbox'])";

function outOfPlace(page: Page, bar: string): Promise<string[]> {
  return page.locator(bar).evaluate((area) => {
    const edge = area.getBoundingClientRect();
    const parts = [...area.querySelectorAll<HTMLElement>("a, button")].map((node) => ({
      box: node.getBoundingClientRect(),
      name: (node.getAttribute("aria-label") ?? node.innerText).trim(),
      node,
    }));
    const outside = parts.flatMap(({ box, name, node }) => {
      const texts = document.createTreeWalker(node, NodeFilter.SHOW_TEXT);
      const words = document.createRange();
      let right = box.right;
      while (texts.nextNode()) {
        if (texts.currentNode.parentElement?.closest(".truncate, .sr-only")) continue;
        words.selectNodeContents(texts.currentNode);
        right = Math.max(right, words.getBoundingClientRect().right);
      }
      return right > edge.right + 0.5 || box.left < edge.left - 0.5 ? [`${name} is cut`] : [];
    });
    const over = parts.flatMap((one, at) =>
      parts.slice(at + 1).flatMap((two) => {
        const across =
          Math.min(one.box.right, two.box.right) - Math.max(one.box.left, two.box.left);
        const down = Math.min(one.box.bottom, two.box.bottom) - Math.max(one.box.top, two.box.top);
        return across > 0.5 && down > 0.5 ? [`${one.name} lies over ${two.name}`] : [];
      })
    );
    return [...outside, ...over];
  });
}

const MUTED = [202, 213, 226];
const COLUMN_COLOURS = {
  attention: { fill: [254, 154, 0], words: [2, 6, 24] },
  background: [2, 6, 24],
  counts: { agent: MUTED, issue: MUTED, project: MUTED },
  link: [241, 245, 249],
  words: [241, 245, 249],
};

function columnColours(nav: Locator): Promise<unknown> {
  return nav.evaluate((column) => {
    const pixel = new OffscreenCanvas(1, 1).getContext("2d");
    if (pixel === null) throw new Error("No canvas to read a colour from");
    const part = (selector: string) => {
      const found = column.querySelector(selector);
      if (found === null) throw new Error(`The column holds no ${selector}`);
      return found;
    };
    const read = (colour: string) => {
      pixel.clearRect(0, 0, 1, 1);
      pixel.fillStyle = colour;
      pixel.fillRect(0, 0, 1, 1);
      return [...pixel.getImageData(0, 0, 1, 1).data.slice(0, 3)];
    };
    const number = (row: string) =>
      read(getComputedStyle(part(`${row} [data-slot="count"] > *`)).color);
    const mark = getComputedStyle(part('a[href="/"] [data-slot="attention-mark"]'));
    return {
      attention: { fill: read(mark.backgroundColor), words: read(mark.color) },
      background: read(getComputedStyle(column).backgroundColor),
      counts: {
        agent: number("li:has([href$='/live'])"),
        issue: number("li:has([href='/issues/CORE-1'])"),
        project: number("li:has([href='/projects/CORE'])"),
      },
      link: read(getComputedStyle(part('a[href="/projects/CORE"]')).color),
      words: read(getComputedStyle(column).color),
    };
  });
}

function columnPlaces(nav: Locator): Promise<unknown> {
  return nav.evaluate((column, navigation) => {
    const frame = column.closest(navigation)?.getBoundingClientRect();
    if (frame === undefined) throw new Error("The column stands in no navigation");
    const between = (parts: readonly Element[]) =>
      parts.slice(1).map((part, at) => {
        const above = parts[at]?.getBoundingClientRect().bottom ?? 0;
        return Math.round(part.getBoundingClientRect().top - above);
      });
    const rows = (area: Element) => [...area.querySelectorAll('[data-slot="nav-row"]')];
    const groups = [...column.children].filter(
      (part) => getComputedStyle(part).position !== "absolute"
    );
    return {
      betweenGroups: [...new Set(between(groups))],
      betweenRows: [
        ...new Set([...column.querySelectorAll("ul")].flatMap((list) => between(rows(list)))),
      ],
      left: [
        ...new Set(
          rows(column).map((row) => Math.round(row.getBoundingClientRect().left - frame.left))
        ),
      ],
      width: Math.round(frame.width),
    };
  }, NAVIGATION);
}

async function expectPeekInPlaceOfTheCount(page: Page, nav: Locator, peek: Locator): Promise<void> {
  const row = nav.getByRole("link", { name: /^Inbox/ });
  const count = row.locator('[data-slot="attention-mark"]');
  const shown = async () => ({
    count: await count.evaluate((node) => node.checkVisibility({ opacityProperty: true })),
    peek: await peek.evaluate((node) => node.checkVisibility({ opacityProperty: true })),
  });
  const places = () =>
    nav
      .locator('[data-slot="nav-row"]')
      .evaluateAll((rows) => rows.map((one) => JSON.stringify(one.getBoundingClientRect())));
  const away = () => page.mouse.move(900, 4);
  await away();
  await expect.poll(shown, { message: "at rest" }).toEqual({ count: true, peek: false });
  const rest = await places();
  await row.hover();
  await expect.poll(shown, { message: "on hover" }).toEqual({ count: false, peek: true });
  expect(await places(), "no row moves on hover").toEqual(rest);
  await expect(row, "the hidden count stays in the row's name").toHaveAccessibleName(/4/);
  await away();
  await expect.poll(shown, { message: "after the hover" }).toEqual({ count: true, peek: false });
  await row.focus();
  await page.keyboard.press("Tab");
  await expect(peek).toBeFocused();
  await expect.poll(shown, { message: "on focus" }).toEqual({ count: false, peek: true });
  expect(await places(), "no row moves on focus").toEqual(rest);
}

for (const width of [1440, 1024, 390]) {
  const phone = width === 390;
  test(`navigation sizes, counts, keyboard hints and drawer at ${width}${phone ? " @phone @phone-only" : ""}`, async ({
    page,
    scene,
  }, info) => {
    await page.setViewportSize({ width, height: phone ? 844 : 900 });
    await visitNavigation(page, "/", width);
    const nav = page.getByRole("navigation", { name: "Navigation" });
    await expect(nav).toBeVisible();
    const quick = page.locator(NAVIGATION).locator("button[aria-keyshortcuts]");
    await expect(quick).toHaveCount(2);
    await expect(quick.locator("kbd")).toHaveCount(0);
    const inbox = nav.getByRole("link", { name: /^Inbox/ });
    await expect(inbox).toContainText("4");
    await expect(nav.locator('[data-slot="attention-mark"]')).toHaveCount(1);
    await expect(inbox.locator('[data-slot="attention-mark"]')).toHaveText("4");
    await expect(nav.getByTitle("New replies 2")).toHaveText("2");
    for (const { key, name } of scene.projects) {
      const project = nav.locator(`a[href="/projects/${key}"]`);
      await expect(project).toHaveCount(1);
      await expect(project.getByText(key, { exact: true })).toHaveCount(0);
      await expect(project.getByText(name, { exact: true })).toHaveCount(1);
      await expect(project.locator('[data-slot="attention-mark"]')).toHaveCount(0);
    }
    for (const key of scene.issues)
      await expect(nav.locator(`a[href="/issues/${key}"] [data-status-glyph]`)).toHaveCount(1);
    await expect(nav.locator('a[href$="/live"]')).toHaveCount(2);
    const rows = nav.locator('[data-slot="nav-row"]');
    expect(await rows.count()).toBeGreaterThanOrEqual(
      scene.projects.length + scene.issues.length + 4
    );
    for (const row of await rows.all()) {
      await row.evaluate((node) => node.scrollIntoView({ block: "center", behavior: "instant" }));
      const size = await row.evaluate((node) => {
        const box = node.getBoundingClientRect();
        const x = box.left + box.width / 2,
          y = box.top + box.height / 2;
        const probes = [-21, 0, 21].flatMap((dx) => [-21, 0, 21].map((dy) => ({ dx, dy })));
        const missed = probes.filter(
          ({ dx, dy }) => !node.contains(document.elementFromPoint(x + dx, y + dy))
        );
        return { height: Math.round(box.height), missed };
      });
      expect(size.height, await row.innerText()).toBe(phone ? 36 : 28);
      if (phone) expect(size.missed, await row.innerText()).toEqual([]);
    }
    expect(await columnPlaces(nav), "the column's width and distances").toEqual({
      betweenGroups: [phone ? 8 : 16],
      betweenRows: [phone ? 8 : 4],
      left: [8],
      width: 240,
    });
    for (const [href, icon] of [
      ["/", "inbox"],
      ["/agents", "agents"],
      ["/priorities", "priorities"],
      ["/settings", "settings"],
    ])
      await expect(nav.locator(`a[href="${href}"] svg[data-icon="${icon}"]`)).toHaveCount(1);
    await expect(
      nav
        .getByRole("button", { exact: true, name: "Unpin Planner from the sidebar" })
        .locator('svg[data-icon="pin"]')
    ).toHaveCSS("fill", /^(?!none)/);
    for (const theme of ["light", "dark"] as const) {
      await page.emulateMedia({ colorScheme: theme });
      await inbox.evaluate(
        (node, column) => node.closest(column)?.scrollTo({ top: 0, behavior: "instant" }),
        NAVIGATION
      );
      await expect
        .poll(() => columnColours(nav), { message: `the column's colours in ${theme}` })
        .toEqual(COLUMN_COLOURS);
      await page.screenshot({
        animations: "disabled",
        path: info.outputPath(`navigation-${width}-${theme}.png`),
      });
      if (phone) {
        await nav.getByRole("link", { name: "Settings" }).scrollIntoViewIfNeeded();
        await page.screenshot({
          animations: "disabled",
          path: info.outputPath(`navigation-bottom-${width}-${theme}.png`),
        });
      }
    }
    const column = page.locator(NAVIGATION);
    const unpin = "Unpin Planner from the sidebar";
    for (const { key, label, name, trigger } of [
      {
        key: navigationShortcuts.search,
        label: "Search",
        name: "Search",
        trigger: column.getByRole("button", { exact: true, name: "Search" }),
      },
      { key: navigationShortcuts.inbox, label: "Inbox", name: "Inbox", trigger: inbox },
      {
        key: navigationShortcuts.agents,
        label: "Agents",
        name: "Agents",
        trigger: nav.getByRole("link", { name: /^Agents/ }),
      },
      {
        key: "Enter",
        label: unpin,
        name: "Unpin",
        trigger: nav.getByRole("button", { exact: true, name: unpin }),
      },
      {
        key: "Enter",
        label: "CORE-1 Pinned work 1",
        name: "a pinned issue",
        trigger: nav.locator('a[href="/issues/CORE-1"]'),
      },
      {
        key: "Enter",
        label: "Public website · WEB",
        name: "a project",
        trigger: nav.locator('a[href="/projects/WEB"]'),
      },
      {
        key: navigationShortcuts.settings,
        label: "Settings",
        name: "Settings",
        trigger: nav.getByRole("link", { name: "Settings" }),
      },
    ]) {
      for (const action of phone ? ["focus"] : ["hover", "focus"]) {
        if (action === "hover") {
          await trigger.hover();
        } else {
          for (let stop = 0; stop < 40; stop++) {
            await page.keyboard.press("Tab");
            if (await trigger.evaluate((node) => document.activeElement === node)) break;
          }
          await expect(trigger).toBeFocused();
        }
        const tip = page.getByRole("tooltip");
        await expect(tip).toHaveCount(1);
        await expect(tip).toBeVisible();
        await expect(tip.locator(":scope > span"), `${name}: words on ${action}`).toHaveText(label);
        await expect(tip.locator("kbd"), `${name}: shortcut on ${action}`).toBeVisible();
        await expect(tip.locator("kbd"), `${name}: shortcut on ${action}`).toHaveText(key);
        const id = await tip.getAttribute("id");
        expect(id, name).toBeTruthy();
        expect((await trigger.getAttribute("aria-describedby"))?.split(/\s+/u)).toContain(id);
        await page.keyboard.press("Escape");
        await expect(tip).toHaveCount(0);
        await page.mouse.move(0, 0);
      }
    }
    await visitNavigation(page, "/no-such-page", width);
    const peek = page.getByRole("button", {
      includeHidden: true,
      name: "Peek at the inbox without leaving this page",
    });
    for (const [side, size] of [
      ["padding-left", "8px"],
      ["padding-right", "8px"],
      ["border-left-width", "0px"],
    ] as const) {
      await expect(peek, `Peek's ${side}`).toHaveCSS(side, size);
    }
    if (width === 1440) await expectPeekInPlaceOfTheCount(page, nav, peek);
    if (!phone) return;
    for (const [font, narrow] of [
      [LARGE_FONT, 280],
      [32, 320],
      [32, 390],
    ] as const) {
      await page.setViewportSize({ height: 844, width: narrow });
      await setDefaultFont(page, font);
      const at = `${narrow} px with a ${font} px font`;
      await expect
        .poll(() => outOfPlace(page, NAVIGATION_DRAWER), `the drawer at ${at}`)
        .toEqual([]);
      await expect.poll(() => outOfPlace(page, HEADER), `the header bar at ${at}`).toEqual([]);
    }
  });
}

test("a press anywhere on the strip of the hidden column opens it, and its chevron stands in the middle", async ({
  page,
  scene,
}) => {
  expect(scene.projects.length).toBeGreaterThan(0);
  await page.setViewportSize({ height: 900, width: 1440 });
  await visitNavigation(page, "/", 1440);
  const nav = page.getByRole("navigation", { name: "Navigation" });
  const strip = page.getByTestId("sidebar-rail");
  const show = strip.getByRole("button", { exact: true, name: "Show sidebar" });
  for (const y of [8, 450, 892]) {
    await page.getByRole("button", { exact: true, name: "Hide sidebar" }).click();
    await expect(nav).toHaveCount(0);
    const middle = await show.locator("svg").evaluate((icon) => {
      const box = icon.getBoundingClientRect();
      return [Math.round(box.left + box.width / 2), Math.round(box.top + box.height / 2)];
    });
    expect(middle).toEqual([28, 450]);
    await page.mouse.click(28, y);
    await expect(nav, `after a press at ${y} px`).toBeVisible();
  }
});
