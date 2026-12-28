/** @stack real Fold storage crosses tabs, and the failure and read cases inspect real requests. */
import { readFileSync, writeFileSync } from "node:fs";
import * as api from "./api";
import { holdTooltip } from "./cold-tooltip";
import { expectDesignAudits } from "./design-audits";
import { seedNavColumn, visitNavigation } from "./nav-seed";
import { expect, type Page, test } from "./test";
import { signIn } from "./users";

async function open(page: Page) {
  await page.goto("/");
  if ((page.viewportSize()?.width ?? 0) < 1280) {
    await expect(page.getByRole("navigation", { name: "Navigation" })).toHaveCount(0);
    await page.getByRole("button", { name: "Open navigation" }).click();
    await expect(page.getByRole("dialog", { name: "Navigation" })).toBeVisible();
  }
  const nav = page.getByRole("navigation", { name: "Navigation" });
  await expect(nav).toBeVisible();
  return nav;
}

const sections = [
  { label: "Projects", retry: "projects", path: "/api/v1/projects", links: 4 },
  { label: "Pinned agents", retry: "agents", path: "/api/v1/me/agents/state", links: 2 },
  { label: "Pinned", retry: "pinned", path: "/api/v1/issues?pinned=true", links: 6 },
] as const;

function readBaseline(directory: string, key: string): string[] {
  const path = `${directory}/${key}.json`;
  try {
    const reads: unknown = JSON.parse(readFileSync(path, "utf8"));
    if (
      !Array.isArray(reads) ||
      reads.length === 0 ||
      reads.some((read) => typeof read !== "string" || !read.startsWith("/api/"))
    ) {
      throw new Error("expected a nonempty list of captured API reads");
    }
    return reads;
  } catch (error) {
    throw new Error(`UNKNOWN: cannot read the Navigation baseline at ${path}`, { cause: error });
  }
}

for (const width of [1440, 1024, 390]) {
  const phone = width === 390;
  test.describe(`navigation at ${width}${phone ? " @phone @phone-only" : ""}`, () => {
    test.use({ viewport: { height: phone ? 844 : 900, width } });
    test.beforeEach(async ({ page }) => {
      expect(page.viewportSize()?.width).toBe(width);
    });
    navigationCases();
  });
}

function navigationCases() {
  test("empty sections finish loading without a false error or an empty Pinned heading", async ({
    page,
  }) => {
    const requests = sections.map(({ path }) => page.waitForResponse(`**${path}`));
    const nav = await open(page);
    for (const response of await Promise.all(requests)) expect(response.ok()).toBe(true);
    const agents = nav.getByRole("region", { name: "Pinned agents" });
    await expect(
      agents.getByRole("button", { name: "Hide pinned agents", exact: true })
    ).toBeVisible();
    await expect(agents.getByRole("link")).toHaveCount(0);
    const projects = nav.getByRole("region", { name: "Projects" });
    await expect(projects.locator("ul")).toBeAttached();
    await expect(projects.getByRole("link")).toHaveCount(0);
    await expect(nav.getByRole("region", { name: "Pinned", exact: true })).toHaveCount(0);
    await expect(nav.getByRole("alert")).toHaveCount(0);
    await expect(nav.getByText(/^Loading /)).toHaveCount(0);
  });

  test("a folded section stays folded after a reload and in a second tab", async ({ page }) => {
    await seedNavColumn(api);
    const nav = await open(page);
    for (const { label, links } of sections) {
      const section = nav.getByRole("region", { name: label, exact: true });
      await expect(section.getByRole("link")).toHaveCount(links);
      if (label === "Projects")
        await expect(section.locator('a[href="/projects/CORE"]')).toBeVisible();
      await section.getByRole("button", { name: `Hide ${label.toLowerCase()}` }).click();
      await expect(
        section.getByRole("button", { name: `Show ${label.toLowerCase()}` })
      ).toHaveAttribute("aria-expanded", "false");
      await expect(section.getByRole("link")).toHaveCount(0);
    }
    const other = await page.context().newPage();
    try {
      const second = await open(other);
      for (const { label } of sections) {
        await expect(
          second.getByRole("button", { name: `Show ${label.toLowerCase()}`, exact: true })
        ).toBeVisible();
      }
      await page.reload();
      if ((page.viewportSize()?.width ?? 0) < 1280)
        await page.getByRole("button", { name: "Open navigation" }).click();
      for (const { label, links } of sections) {
        const show = { name: `Show ${label.toLowerCase()}`, exact: true };
        await expect(nav.getByRole("button", show)).toBeVisible();
        await second.getByRole("button", show).click();
        const section = nav.getByRole("region", { name: label, exact: true });
        await expect(section.getByRole("link")).toHaveCount(links);
        if (label === "Projects")
          await expect(section.locator('a[href="/projects/CORE"]')).toBeVisible();
      }
    } finally {
      await other.close();
    }
  });

  for (const { label, retry, path, links } of sections) {
    test(`a section whose read fails shows Retry, and Retry reads again for ${label}`, async ({
      page,
    }) => {
      await seedNavColumn(api);
      const held = Promise.withResolvers<void>();
      const retrySent = Promise.withResolvers<void>();
      const release = Promise.withResolvers<void>();
      let failed = true;
      let reads = 0;
      await page.route(`**${path}`, async (route) => {
        reads++;
        if (failed) {
          await held.promise;
          await route.fulfill({ status: 503, json: { message: "Unavailable" } });
        } else {
          retrySent.resolve();
          await release.promise;
          await route.continue();
        }
      });
      const nav = await open(page);
      const section = nav.getByRole("region", { name: label, exact: true });
      const loading = section.getByText(/^Loading\b/u);
      try {
        await expect(loading).toBeVisible();
      } finally {
        held.resolve();
      }
      const button = section.getByRole("button", { name: `Retry ${retry}`, exact: true });
      await expect(button).toBeVisible({ timeout: 15000 });
      await expect(section.getByRole("alert")).toBeVisible();
      await expect(loading).toHaveCount(0);
      const before = reads;
      failed = false;
      const recovery = page.waitForResponse(`**${path}`);
      try {
        await button.press("Enter");
        await retrySent.promise;
        await expect(button).toBeFocused();
        await expect(button).toHaveAttribute("aria-busy", "true");
        await expect(section.getByRole("status")).toBeVisible();
      } finally {
        release.resolve();
      }
      expect((await recovery).ok()).toBe(true);
      await expect(section.getByRole("link")).toHaveCount(links);
      if (label === "Projects")
        await expect(section.locator('a[href="/projects/CORE"]')).toBeVisible();
      await expect(button).toHaveCount(0);
      await expect(section.getByRole("status")).toHaveCount(0);
      await expect(loading).toHaveCount(0);
      await expect(section.getByRole("alert")).toHaveCount(0);
      expect(reads).toBeGreaterThan(before);
      await expect(
        section.getByRole("button", { name: `Hide ${label.toLowerCase()}`, exact: true })
      ).toBeFocused();
    });
  }

  test("the account menu opens from the app name by keyboard and Escape returns focus", async ({
    page,
  }) => {
    await seedNavColumn(api);
    await open(page);
    const trigger = page.getByRole("button", { name: "Dispatch", exact: true });
    await trigger.focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("menuitem", { name: "Sign out" })).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(trigger).toBeFocused();
    await expect(page.getByRole("menu")).toHaveCount(0);
  });

  test("the column makes the reads today's sidebar makes and no other", async ({ page }, info) => {
    const capture = process.env.NAV_CAPTURE_BASE;
    const compare = process.env.NAV_COMPARE_BASE;
    if (capture && compare) {
      throw new Error("Set only one of NAV_CAPTURE_BASE and NAV_COMPARE_BASE");
    }
    if (!capture && !compare && process.env.DISPATCH_E2E_NAV_COMPARE_REQUIRED === "1") {
      throw new Error("UNKNOWN: Navigation comparison needs NAV_COMPARE_BASE with a main capture");
    }
    await seedNavColumn(api);
    const reads: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (request.method() === "GET" && url.pathname.startsWith("/api/")) {
        reads.push(url.pathname + url.search);
      }
    });
    // The Inbox schedules its summary batch after the first paint, on both builds.
    const summaries = page.waitForResponse((response) => {
      const request = new URL(response.url());
      return (
        request.pathname === "/api/v1/reference-reads" &&
        request.searchParams.getAll("read").includes("/api/v1/issues/CORE-1/summary")
      );
    });
    const width = page.viewportSize()?.width ?? 0;
    await visitNavigation(page, "/", width);
    const nav = page.getByRole("navigation", { name: "Navigation" });
    await expect(nav.locator('a[href="/projects/CORE"]')).toBeVisible();
    await expect(nav.getByRole("link", { name: /^Inbox/ })).toContainText("3");
    await expect(nav.locator('a[href^="/agents/"][href$="/live"]')).toHaveCount(2);
    expect((await summaries).ok(), "Inbox reference batch").toBe(true);
    await page.waitForLoadState("networkidle");
    expect(reads).toContain("/api/v1/issues?pinned=true");
    expect(reads).toContain("/api/v1/projects");
    const key = `${info.project.name}-${width}`;
    if (capture) {
      writeFileSync(`${capture}/${key}.json`, JSON.stringify(reads));
    } else if (compare) {
      const base = readBaseline(compare, key);
      const excess: string[] = [];
      for (const read of reads) {
        const index = base.indexOf(read);
        if (index < 0) excess.push(read);
        else base.splice(index, 1);
      }
      expect(excess, "additional request beyond main").toEqual([]);
      expect(base, "missing request from main").toEqual([]);
    }
    expect(reads.filter((path) => path.startsWith("/api/v1/issues?"))).toEqual([
      "/api/v1/issues?pinned=true",
    ]);
    console.log("NAV_READS", key, JSON.stringify(reads));
    if (capture || compare) {
      const side = capture ? "main" : "candidate";
      for (const colorScheme of ["light", "dark"] as const) {
        await page.emulateMedia({ colorScheme });
        await page.screenshot({
          animations: "disabled",
          path: info.outputPath(`seeded-${side}-${key}-${colorScheme}.png`),
        });
      }
    }
  });
}

test("a suspended popup leaves Escape available to the Navigation drawer", async ({ page }) => {
  await seedNavColumn(api);
  await page.setViewportSize({ width: 1024, height: 900 });
  const checkEscape = await holdTooltip(page);
  const nav = await open(page);
  const target = nav.locator('a[href="/"]');
  for (let stop = 0; stop < 16; stop++) {
    await page.keyboard.press("Tab");
    if (await target.evaluate((node) => node === document.activeElement)) break;
  }
  const drawer = page.getByRole("dialog", { name: "Navigation" });
  const opener = page.getByRole("button", { name: "Open navigation" });
  await expect(drawer).toBeVisible();
  await checkEscape(target, opener);
  await expect(drawer).toBeHidden();
  await opener.press("Enter");
  await expect(drawer).toBeVisible();
  for (let stop = 0; stop < 16; stop++) {
    await page.keyboard.press("Tab");
    if (await target.evaluate((node) => node === document.activeElement)) break;
  }
  await expect(target).toBeFocused();
  await target.hover();
  const tip = page.getByRole("tooltip").filter({ hasText: "g i" });
  await expect(tip).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(tip).toHaveCount(0);
  await expect(drawer).toBeVisible();
  await expect(target).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(drawer).toBeHidden();
  await expect(opener).toBeFocused();
});

test("a shared browser keeps opposite project folds for Alice and Bob", async ({ page }) => {
  await seedNavColumn(api);
  await page.setViewportSize({ width: 1440, height: 900 });
  for (const [visit, login] of ["alice", "bob", "alice", "bob"].entries()) {
    await signIn(page.context(), login);
    const nav = await open(page);
    await page.getByRole("button", { name: "Dispatch", exact: true }).press("Enter");
    const account = page.getByRole("menu", { name: "Account", exact: true });
    await expect(account.getByRole("menuitem", { name: login, exact: true })).toHaveAttribute(
      "href",
      `/people/${login}`
    );
    await page.keyboard.press("Escape");
    await expect(account).toHaveCount(0);
    const show = nav.getByRole("button", { name: "Show projects", exact: true });
    const hide = nav.getByRole("button", { name: "Hide projects", exact: true });
    if (login === "alice") {
      if (visit === 0) await hide.click();
      await expect(show).toBeVisible();
    } else {
      await expect(hide).toBeVisible();
      await hide.click();
      await show.click();
      await expect(hide).toBeVisible();
    }
  }
});

for (const move of [false, true]) {
  test(`an empty Pinned recovery ${move ? "respects focus moved away" : "moves focus to Projects"}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    const path = "**/api/v1/issues?pinned=true";
    let failed = true;
    const release = Promise.withResolvers<void>();
    await page.route(path, async (route) => {
      if (failed) await route.fulfill({ status: 503, json: { message: "Unavailable" } });
      else {
        await release.promise;
        await route.continue();
      }
    });
    const nav = await open(page);
    const retry = nav.getByRole("button", { name: "Retry pinned", exact: true });
    await expect(retry).toBeVisible();
    failed = false;
    const response = page.waitForResponse(path);
    const away = nav.locator('a[href="/priorities"]');
    try {
      await retry.press("Enter");
      await expect(retry).toHaveAttribute("aria-busy", "true");
      if (move) {
        await page.keyboard.press("Shift+Tab");
        await page.keyboard.press("Shift+Tab");
        await expect(away).toBeFocused();
      }
    } finally {
      release.resolve();
    }
    expect((await response).ok()).toBe(true);
    await expect(nav.getByRole("region", { name: "Pinned", exact: true })).toHaveCount(0);
    await expect(move ? away : nav.getByRole("button", { name: "Hide projects" })).toBeFocused();
  });
}

test.describe("touch tablet", () => {
  test.use({ hasTouch: true, isMobile: false, viewport: { width: 1024, height: 900 } });
  test("the drawer pairs 28 px faces with 44 px touch targets under forced colors", async ({
    page,
  }) => {
    await seedNavColumn(api);
    await page.emulateMedia({ forcedColors: "active" });
    const nav = await open(page);
    await expect(nav.locator('a[href="/projects/CORE"]')).toBeVisible();
    expect(
      await page.evaluate(() => [
        innerWidth,
        matchMedia("(pointer: coarse)").matches,
        matchMedia("(any-pointer: coarse)").matches,
        matchMedia("(forced-colors: active)").matches,
      ])
    ).toEqual([1024, true, true, true]);
    await expectDesignAudits(page, '[data-slot="nav-surface"]', "Navigation");
  });
});

test("a late account menu leaves focus with the reader", async ({ page }) => {
  const held = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const done = Promise.withResolvers<string>();
  await page.route(/\/assets\/AccountActions-[\w-]+\.js$/, async (route) => {
    const response = await route.fetch();
    expect(response.ok()).toBe(true);
    held.resolve();
    await release.promise;
    await route.fulfill({ response });
    done.resolve(route.request().url());
  });
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/");
  const opener = page.getByRole("button", { name: "Dispatch", exact: true });
  const search = page.getByRole("button", { name: "Search", exact: true });
  const next = page.getByRole("button", { name: "New issue", exact: true });
  try {
    await opener.press("Enter");
    await held.promise;
    expect.soft(await opener.evaluate((node) => node === document.activeElement)).toBe(true);
    await page.keyboard.press("Tab");
    await expect(search).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(next).toBeFocused();
  } finally {
    release.resolve();
  }
  await page.evaluate(
    async (src) => {
      await import(src);
      await new Promise<void>((resolve) =>
        requestAnimationFrame(() => requestAnimationFrame(() => resolve()))
      );
    },
    await done.promise
  );
  await expect(page.getByRole("menu", { name: "Account" })).toHaveCount(0);
  await expect(next).toBeFocused();
  await opener.press("Enter");
  await expect(page.getByRole("menuitem", { name: "Sign out" })).toBeVisible();
});
