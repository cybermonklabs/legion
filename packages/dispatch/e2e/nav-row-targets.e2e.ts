/** @stack real Check the navigation limits with stored names and a real issue pin write. */
import type { Locator, Page } from "@playwright/test";
import { setLiveSessions } from "./agents";
import * as api from "./api";
import { setDefaultFont } from "./default-font";
import { expectDesignAudits } from "./design-audits";
import { NAVIGATION } from "./page-column";
import { sessionIds } from "./session-ids";
import { expect, test } from "./test";
import { workspaceSessions } from "./workspace";

test.use({
  launchOptions: {
    args: [
      "--blink-settings=primaryPointerType=4,availablePointerTypes=6,primaryHoverType=2,availableHoverTypes=3",
    ],
  },
});

for (const width of [1440, 1024, 390]) {
  const phone = width === 390;
  const profile = phone ? "390 @phone @phone-only" : String(width);
  // SLOW(>=2s): three seeded rows, each measured, pressed by touch at its edge, and followed to its page.
  test(`long agent and issue titles stay on one line of their navigation row, and a long project name shows whole, at ${profile}`, async ({
    browserName,
    page,
  }) => {
    test.skip(browserName !== "chromium", "Chromium supplies the hybrid pointer profile");
    await page.setViewportSize({ height: phone ? 844 : 900, width });
    const name = `${"Project ".repeat(9)}boundary`;
    expect(name).toHaveLength(80);
    const title = `Preserve the full title ${"after wrapping ".repeat(6)}at the boundary`;
    const agentTitle = `Planner ${"reviewing every navigation row ".repeat(3)}to the end`;
    await api.createProject({ key: "CORE", name });
    const issue = await api.createIssue({ project: "CORE", title });
    await api.putIssueState(issue.key, { pinned: true });
    await setLiveSessions(
      workspaceSessions
        .filter((agent) => agent.session_id === sessionIds.planner)
        .map((agent) => ({ ...agent, title: agentTitle }))
    );
    await api.putAgentState(sessionIds.planner, { pinned: true });
    await page.goto("/");
    if (width < 1280) await page.getByRole("button", { name: "Open navigation" }).click();
    const nav = page.getByRole("navigation", { name: "Navigation" });
    if (width === 1024) {
      await page.emulateMedia({ forcedColors: "active" });
      expect(await page.evaluate(() => matchMedia("(forced-colors: active)").matches)).toBe(true);
      await expect(nav.locator('a[href="/projects/CORE"]')).toBeVisible();
      await expectDesignAudits(
        page,
        '[data-slot="nav-surface"] > :not([aria-label="Projects"])',
        "Hybrid navigation around the project whose name wraps"
      );
    }
    for (const [href, words] of [
      ["/projects/CORE", name],
      [`/agents/${sessionIds.planner}/live`, agentTitle],
      [`/issues/${issue.key}`, title],
    ] as const) {
      const row = nav.locator(`a[href="${href}"]`);
      await expect(row).toBeVisible();
      await expect(row).toHaveAccessibleName(new RegExp(words));
      await row.evaluate((node) => node.scrollIntoView({ block: "center", behavior: "instant" }));
      const detail = await row.getByText(words, { exact: true }).evaluate((element) => {
        const visible = element.getBoundingClientRect();
        const text = [...element.childNodes].find(
          (node): node is Text => node instanceof Text && node.data.trim() !== ""
        );
        if (text === undefined) throw new Error("missing navigation text");
        const first = document.createRange();
        first.setStart(text, 0);
        first.setEnd(text, text.data.split(" ")[0]?.length ?? 0);
        const range = first.getBoundingClientRect();
        const whole = document.createRange();
        whole.selectNodeContents(text);
        const boxes = [...whole.getClientRects()].filter((box) => box.width > 0);
        const link = element.closest("a");
        if (!link) throw new Error("missing navigation link");
        const face = link.getBoundingClientRect();
        const style = getComputedStyle(element);
        return {
          width: visible.width,
          firstWord: range.width,
          lines: new Set(boxes.map((box) => Math.round(box.top))).size,
          spill: Math.max(0, ...boxes.map((box) => box.bottom - face.bottom)),
          wide: Math.max(0, ...boxes.map((box) => box.right - face.right)),
          visible:
            element.checkVisibility({ opacityProperty: true, visibilityProperty: true }) &&
            style.color !== "rgba(0, 0, 0, 0)" &&
            range.height > 0 &&
            range.left >= visible.left - 1 &&
            range.right <= visible.right + 1 &&
            range.top >= visible.top - 1 &&
            range.bottom <= visible.bottom + 1,
        };
      });
      if (words === name) expect.soft(detail.lines, "the project's name wraps").toBeGreaterThan(1);
      else expect.soft(detail.lines, `${href} name laid out on one line`).toBe(1);
      expect.soft(detail.spill, `${href} name laid out inside its row`).toBeLessThanOrEqual(0.5);
      if (words === name) {
        expect
          .soft(detail.wide, "the project's whole name is inside its row")
          .toBeLessThanOrEqual(0.5);
      }
      expect(detail.firstWord).toBeGreaterThan(0);
      expect.soft(detail.visible, `${href} first word visible`).toBe(true);
      expect
        .soft(detail.width, `${href} first word visible`)
        .toBeGreaterThanOrEqual(detail.firstWord);
      const size = await row.evaluate((node, column) => {
        const rect = node.getBoundingClientRect();
        const sidebar = node.closest(column);
        if (!sidebar) throw new Error("missing navigation container");
        const misses = [];
        for (const dx of [-21, 0, 21]) {
          for (const dy of [-21, 0, 21]) {
            const point = document.elementFromPoint(
              rect.x + rect.width / 2 + dx,
              rect.y + rect.height / 2 + dy
            );
            if (!node.contains(point)) misses.push({ dx, dy, hit: point?.tagName });
          }
        }
        return {
          coarse: matchMedia("(any-pointer: coarse)").matches,
          columnOverflow: sidebar.scrollWidth - sidebar.clientWidth,
          fine: matchMedia("(pointer: fine)").matches,
          height: rect.height,
          misses,
          overflow: node.scrollWidth - node.clientWidth,
          x: rect.x + rect.width / 2,
          y: rect.y + rect.height / 2,
        };
      }, NAVIGATION);
      expect(size.coarse).toBe(true);
      expect(size.fine).toBe(!phone);
      expect
        .soft(size.height, `${href} navigation face`)
        .toBe(Math.max(phone ? 36 : 28, detail.lines * 20 + 8));
      expect.soft(size.misses, `${href} 44 px press square`).toEqual([]);
      expect.soft(size.overflow, `${href} stays within the column`).toBe(0);
      expect.soft(size.columnOverflow, "the entire sidebar fits").toBe(0);
      const touch = await page.context().newCDPSession(page);
      await touch.send("Input.dispatchTouchEvent", {
        type: "touchStart",
        touchPoints: [{ x: size.x, y: size.y - 21 }],
      });
      await touch.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
      await expect.poll(() => new URL(page.url()).pathname).toBe(href);
      await touch.detach();
      if (href !== `/issues/${issue.key}` && width < 1280) {
        await page.getByRole("button", { name: "Open navigation" }).click();
        await expect(nav).toBeVisible();
      }
    }
  });
}

// SLOW(>=2s): two projects, one page load and a second font size.
test("in a drawer of 280 px two projects with one name show their whole keys, also with a 32 px font", async ({
  browserName,
  page,
}) => {
  test.skip(browserName !== "chromium", "The font size is set through Chromium's own protocol");
  await page.setViewportSize({ height: 844, width: 280 });
  const keys = ["MWMWMWMWMA", "MWMWMWMWMB"];
  for (const key of keys) await api.createProject({ key, name: "Field operations" });
  await page.goto("/");
  await page.getByRole("button", { name: "Open navigation" }).click();
  const nav = page.getByRole("navigation", { name: "Navigation" });
  for (const font of [16, 32]) {
    if (font !== 16) await setDefaultFont(page, font);
    for (const key of keys) {
      const row = nav.locator(`a[href="/projects/${key}"]`);
      await expect(row).toHaveAccessibleName(`Field operations ${key}`);
      const drawn = await row.getByText(key, { exact: true }).evaluate((node) => {
        const words = document.createRange();
        words.selectNodeContents(node);
        const face = node.closest("a")?.getBoundingClientRect();
        if (face === undefined) throw new Error("the key is in no row");
        const boxes = [...words.getClientRects()];
        return {
          cut: node.scrollWidth - node.clientWidth,
          under: Math.max(0, ...boxes.map((box) => Math.round(box.bottom - face.bottom))),
          wide: Math.max(0, ...boxes.map((box) => Math.round(box.right - face.right))),
        };
      });
      expect(drawn, `${key} with a ${font} px font`).toEqual({ cut: 0, under: 0, wide: 0 });
    }
  }
});

async function refuseAccountMenu(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const now = Date.now();
    sessionStorage.setItem("dispatch.chunk-reloads", JSON.stringify([now, now, now]));
  });
  await page.route(/\/assets\/AccountActions-[\w-]+\.js$/, (route) => route.abort());
}

async function openAccountLinks(page: Page, login: string): Promise<Locator> {
  await page.getByRole("button", { name: "Dispatch", exact: true }).press("Enter");
  const profile = page.getByRole("link", { name: login, exact: true });
  await expect(profile).toBeFocused();
  return profile;
}

function pressFace(control: Locator) {
  return control.evaluate((node) => {
    const rect = node.getBoundingClientRect();
    const misses = [-21, 0, 21].flatMap((dx) =>
      [-21, 0, 21].filter(
        (dy) =>
          !node.contains(
            document.elementFromPoint(rect.x + rect.width / 2 + dx, rect.y + rect.height / 2 + dy)
          )
      )
    );
    return { height: rect.height, misses, square: rect.width === rect.height };
  });
}

// SLOW(>=2s): a sign-in, a pinned agent's row, and an account menu whose code is refused.
test("by touch at 1440 px, Unpin is square, and it and both links of an account menu whose code cannot load are 28 px high and take a press 44 px wide and high", async ({
  browserName,
  page,
}) => {
  test.skip(browserName !== "chromium", "Chromium supplies the hybrid pointer profile");
  await refuseAccountMenu(page);
  await page.setViewportSize({ height: 900, width: 1440 });
  await setLiveSessions(
    workspaceSessions.filter((agent) => agent.session_id === sessionIds.planner)
  );
  await api.putAgentState(sessionIds.planner, { pinned: true });
  await page.goto("/");
  const unpin = page
    .getByRole("navigation", { name: "Navigation" })
    .getByRole("button", { name: /^Unpin .* from the sidebar$/u });
  await expect(unpin).toBeVisible();
  await page.goto("/settings");
  const peek = page.getByRole("button", { name: "Peek at the inbox without leaving this page" });
  await expect(peek).toBeVisible();
  expect(
    await peek.evaluate((node) => node.checkVisibility({ opacityProperty: true })),
    "by touch Peek shows with no hover"
  ).toBe(true);
  expect(await pressFace(peek)).toEqual({ height: 28, misses: [], square: false });
  const profile = await openAccountLinks(page, "alice");
  const measured = [];
  for (const control of [unpin, profile, page.getByRole("button", { name: "Sign out" })]) {
    measured.push(await pressFace(control));
  }
  expect(await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches)).toBe(true);
  expect(measured).toEqual([
    { height: 28, misses: [], square: true },
    { height: 28, misses: [], square: false },
    { height: 28, misses: [], square: false },
  ]);
});

test.describe("a login as wide as the column", () => {
  const login = "alexandria-montgomery-fitzgerald-hughes";
  test.use({ signedIn: login });

  // SLOW(>=2s): a sign-in and an account menu whose code is refused.
  test("by touch at 1440 px, the links of an account menu whose code cannot load stand on two lines and each keeps its press area, the cut login has its title, and a click on Search opens Search", async ({
    browserName,
    page,
  }) => {
    test.skip(browserName !== "chromium", "Chromium supplies the hybrid pointer profile");
    await refuseAccountMenu(page);
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/");
    const profile = await openAccountLinks(page, login);
    const signOut = page.getByRole("button", { name: "Sign out" });
    expect(await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches)).toBe(true);
    const [first, second] = [await profile.boundingBox(), await signOut.boundingBox()];
    if (first === null || second === null) throw new Error("UNKNOWN: the two links have no box");
    expect(second.y).toBeGreaterThan(first.y + first.height);
    for (const control of [profile, signOut]) {
      expect.soft(await pressFace(control)).toEqual({ height: 28, misses: [], square: false });
    }
    const across = second.x + second.width / 2;
    const pressed = await page.evaluate(
      (points) =>
        points.map(({ x, y }) => {
          const control = document.elementFromPoint(x, y)?.closest("a, button");
          return control?.textContent ?? null;
        }),
      [
        { x: across, y: first.y + first.height / 2 + 21 },
        { x: across, y: second.y + second.height / 2 - 21 },
      ]
    );
    expect
      .soft(pressed, "above Sign out, the login and Sign out each keep their press area")
      .toEqual([login, "Sign out"]);
    const words = profile.getByTitle(login, { exact: true });
    expect.soft(await words.count()).toBe(1);
    expect(
      await profile.evaluate((node) => {
        const text = node.firstElementChild;
        return text !== null && text.scrollWidth > text.clientWidth;
      }),
      "UNKNOWN: the login is not cut"
    ).toBe(true);
    await page.getByRole("button", { name: "Search", exact: true }).click();
    await expect(page.getByRole("dialog", { name: "Search" })).toBeVisible();
    await expect(profile).toHaveCount(0);
  });
});

// SLOW(>=2s): a pin write whose refresh fails, then a Retry and the recovered list.
test("an empty Pinned list offers Retry when pinning an issue fails to refresh it", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await api.createProject({ key: "CORE", name: "Core" });
  const issue = await api.createIssue({ project: "CORE", title: "First pinned issue" });
  const pinned = "**/api/v2/issues?pinned=true*";
  let fail = false;
  await page.route(pinned, async (route) => {
    if (fail) await route.fulfill({ status: 503, json: { message: "Unavailable" } });
    else await route.continue();
  });
  const first = page.waitForResponse(pinned);
  await page.goto(`/issues/${issue.key}`);
  const initial = await first;
  expect(initial.ok()).toBe(true);
  expect(await initial.json()).toMatchObject({ items: [], next: null, total: 0 });
  const nav = page.getByRole("navigation", { name: "Navigation" });
  const pin = page.getByRole("button", { name: "Pin issue", exact: true });
  await expect(pin).toBeVisible();
  await expect(nav.getByRole("region", { name: "Pinned", exact: true })).toHaveCount(0);
  fail = true;
  const write = page.waitForResponse(
    (response) =>
      response.request().method() === "PUT" &&
      response.url().endsWith(`/me/issues/${issue.key}/state`)
  );
  const refresh = page.waitForResponse(pinned);
  await pin.click();
  expect((await write).ok()).toBe(true);
  expect((await refresh).status()).toBe(503);
  const retry = nav.getByRole("button", { name: "Retry pinned", exact: true });
  await expect(retry, "Retry pinned after an empty result and a failed refetch").toBeVisible({
    timeout: 15000,
  });
  fail = false;
  const recovered = page.waitForResponse(pinned);
  await retry.press("Enter");
  expect((await recovered).ok()).toBe(true);
  await expect(nav.locator(`a[href="/issues/${issue.key}"]`)).toContainText(issue.title);
  await expect(retry).toHaveCount(0);
  await expect(nav.getByRole("button", { name: "Hide pinned", exact: true })).toBeFocused();
});
