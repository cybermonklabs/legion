/** @stack real */
import { resolve, sep } from "node:path";
import { type BrowserContext, type Page, type Request, expect, test } from "./test";
import { navWidths, openNav, type NavWidth } from "./nav-column";
import { seedNavColumn } from "./nav-seed";
import { asUser } from "./users";

function projectRead(url: URL): boolean {
  return url.pathname === "/api/v1/projects" && url.search === "";
}

async function reads(page: Page, width: NavWidth, issue: string, running: string): Promise<string[]> {
  const requests: string[] = [];
  function collect(request: Request) {
    const url = new URL(request.url());
    if (request.method() === "GET" && (/^\/api\/v[12]\//.test(url.pathname) || url.pathname === "/auth/whoami")) {
      url.searchParams.sort();
      requests.push(`${url.pathname}${url.search}`);
    }
  }
  page.on("request", collect);
  try {
    const nav = await openNav(page, width, "/settings");
    await expect(nav.locator(`a[href="/issues/${issue}"]`)).toBeVisible();
    await expect(nav.locator('a[href="/projects/NAV"]')).toBeVisible();
    const inbox = nav.locator('a[href="/"]');
    await expect(inbox).toContainText("3");
    await expect(inbox).not.toHaveAttribute("data-inbox-count-pending");
    await expect(nav.locator(`a[href="/agents/${running}/live"]`).getByRole("img", { name: "Running", exact: true })).toBeVisible();
    return requests.sort();
  } finally {
    page.off("request", collect);
  }
}

async function serveBaseline(context: BrowserContext, dist: string): Promise<void> {
  const root = resolve(dist);
  await context.route(/\/settings$|\/assets\//, async (route) => {
    const pathname = new URL(route.request().url()).pathname;
    const file = resolve(root, pathname === "/settings" ? "index.html" : `.${pathname}`);
    if (!file.startsWith(`${root}${sep}`)) throw new Error(`Outside baseline dist: ${file}`);
    await route.fulfill({ path: file });
  });
}

for (const width of navWidths) {
  const tag = width === 390 ? " @phone @phone-only" : "";
  test(`a folded section stays folded after a reload and in a second tab at ${width}${tag}`, async ({ browser }) => {
    await seedNavColumn();
    const context = await asUser(browser, "alice");
    try {
      const first = await context.newPage();
      const second = await context.newPage();
      const one = await openNav(first, width);
      const two = await openNav(second, width);
      const toggle = (nav: typeof one, name: string) => nav.getByRole("button", { name, exact: true });
      for (const [name, selector] of [
        ["Projects", 'a[href="/projects/NAV"]'],
        ["Pinned", 'a[href^="/issues/"]'],
        ["Pinned agents", "#rail-pinned-agents"],
      ]) {
        await expect(one.locator(selector).first()).toBeVisible();
        await expect(toggle(one, name)).toHaveAttribute("aria-expanded", "true");
        await toggle(one, name).press("Enter");
        await expect(toggle(one, name)).toHaveAttribute("aria-expanded", "false");
        await expect(toggle(two, name)).toHaveAttribute("aria-expanded", "false");
        await expect(one.locator(selector).first()).toBeHidden();
      }
      await first.reload();
      if (width < 1280) await first.getByRole("button", { name: "Open navigation" }).click();
      const reloaded = first.getByRole("navigation", { name: "Navigation", exact: true });
      for (const name of ["Projects", "Pinned", "Pinned agents"]) {
        await expect(toggle(reloaded, name)).toHaveAttribute("aria-expanded", "false");
      }
    } finally {
      await context.close();
    }
  });

  test(`a section whose read fails shows Retry, and Retry reads again at ${width}${tag}`, async ({ browser }) => {
    await seedNavColumn();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      let attempts = 0;
      const release = Promise.withResolvers<void>();
      await page.route(projectRead, async (route) => {
        attempts++;
        if (attempts !== 1) return route.continue();
        await release.promise;
        await route.fulfill({ status: 404, json: { code: "SOURCE_NOT_FOUND", error: "Navigation project read refused" } });
      });
      await page.setViewportSize({ width, height: 900 });
      await page.goto("/");
      if (width < 1280) await page.getByRole("button", { name: "Open navigation" }).click();
      try {
        await expect(page.getByText("Loading projects…", { exact: true })).toBeVisible();
      } finally {
        release.resolve();
      }
      const retry = page.getByRole("button", { name: "Retry", exact: true });
      await expect(retry).toBeVisible();
      expect(attempts).toBe(1);
      const response = page.waitForResponse((response) => projectRead(new URL(response.url())) && response.ok());
      await retry.press("Enter");
      await response;
      await expect(page.locator('nav[aria-label="Navigation"] a[href="/projects/NAV"]')).toBeVisible();
      expect(attempts).toBe(2);
    } finally {
      await context.close();
    }
  });

  test(`the account menu opens from the app's name by keyboard and Escape returns focus at ${width}${tag}`, async ({ browser }) => {
    await seedNavColumn();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openNav(page, width);
      const trigger = page.getByRole("button", { name: "Dispatch", exact: true });
      await expect(trigger).toBeVisible();
      await trigger.focus();
      await page.keyboard.press("Enter");
      const menu = page.getByRole("menu");
      await expect(menu).toBeVisible();
      await expect(menu.getByRole("menuitem", { name: /alice/ })).toBeVisible();
      await expect(menu.getByRole("menuitem", { name: "Sign out" })).toBeVisible();
      await page.keyboard.press("Home");
      await expect(menu.getByRole("menuitem", { name: /alice/ })).toBeFocused();
      await page.keyboard.press("ArrowDown");
      await expect(menu.getByRole("menuitem", { name: "Sign out" })).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(menu).toBeHidden();
      await expect(trigger).toBeFocused();
    } finally {
      await context.close();
    }
  });

  test(`the column makes the reads today's sidebar makes and no other at ${width}${tag}`, async ({ browser }, info) => {
    const mainDist = process.env.DISPATCH_NAV_MAIN_DIST;
    expect(mainDist, "DISPATCH_NAV_MAIN_DIST must point to a build of the observed main").toBeTruthy();
    if (mainDist === undefined) throw new Error("Main web distribution is missing");
    const scene = await seedNavColumn();
    const baseline = await asUser(browser, "alice");
    const candidate = await asUser(browser, "alice");
    try {
      await serveBaseline(baseline, mainDist);
      const expected = await reads(await baseline.newPage(), width, scene.issues[0], scene.running);
      const actual = await reads(await candidate.newPage(), width, scene.issues[0], scene.running);
      await info.attach(`navigation-requests-${width}`, {
        body: JSON.stringify({ main: expected, candidate: actual }, null, 2),
        contentType: "application/json",
      });
      expect(expected).toContain("/api/v1/issues?pinned=true");
      expect(expected).not.toContain("/api/v1/inbox");
      expect(actual).toEqual(expected);
    } finally {
      await candidate.close();
      await baseline.close();
    }
  });
}
