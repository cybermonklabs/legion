/** @stack real Fold storage crosses tabs, and the failure and read cases inspect real requests. */
import * as api from "./api";
import { holdTooltip } from "./cold-tooltip";
import { expectDesignAudits } from "./design-audits";
import { delayFrames, nextFrames } from "./frames";
import { linkedIssueKeys, readsLinkedIssue } from "./linked-records";
import { seedNavColumn, visitNavigation } from "./nav-seed";
import { NAVIGATION, NAVIGATION_DRAWER } from "./page-column";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { signIn } from "./users";

async function open(page: Page) {
  await page.goto("/");
  if ((page.viewportSize()?.width ?? 0) < 1280) {
    await expect(page.getByRole("navigation", { name: "Navigation" })).toHaveCount(0);
    await page.getByRole("button", { name: "Open navigation" }).click();
    await expect(page.getByRole("dialog", { name: "Navigation" })).toBeVisible();
    await expect(page.getByRole("dialog", { name: "Navigation" }).locator(":focus")).toHaveCount(1);
  }
  const nav = page.getByRole("navigation", { name: "Navigation" });
  await expect(nav).toBeVisible();
  return nav;
}

function covered(box: Locator): Promise<string[]> {
  return box.evaluate((root) => {
    const missed: string[] = [];
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      const range = document.createRange();
      range.selectNodeContents(node);
      for (const rect of range.getClientRects()) {
        if (rect.width === 0 || rect.height === 0) continue;
        const y = (rect.top + rect.bottom) / 2;
        for (const x of [rect.left + 1, (rect.left + rect.right) / 2, rect.right - 1]) {
          const hit = document.elementFromPoint(x, y);
          if (hit === null || !root.contains(hit)) {
            const word = node.textContent?.trim().slice(0, 24);
            missed.push(
              `"${word}" at ${Math.round(x)},${Math.round(y)} under ${hit?.outerHTML.slice(0, 60)}`
            );
          }
        }
      }
    }
    return missed;
  });
}

const PINNED_READ = "/api/v2/issues?pinned=true&sort=created&limit=250";

const sections = [
  { label: "Projects", retry: "projects", path: "/api/v1/projects", links: 4 },
  { label: "Pinned agents", retry: "agents", path: "/api/v1/me/agents/state", links: 2 },
  { label: "Pinned", retry: "pinned", path: "/api/v2/issues?pinned=true*", links: 6 },
] as const;

const INBOX_WITH_COLUMN_READS = [
  `/api/v2/agents/states?id=${sessionIds.planner}`,
  `/api/v2/agents/states?id=${sessionIds.tester}`,
  "/api/v1/credential-requests?approver=me",
  "/api/v1/me/agents/state",
  "/api/v1/projects",
  "/api/v2/issues?key=CORE-1",
  "/api/v2/issues?key=OPS-1",
  "/api/v2/issues?key=WEB-1",
  PINNED_READ,
  "/api/v2/me/inbox",
  "/api/v2/priorities?limit=0",
];

function eachRead(url: URL): string[] {
  if (url.pathname === "/api/v2/reference-reads") return url.searchParams.getAll("read");
  const keys = linkedIssueKeys(url);
  if (keys.length > 0) return keys.map((key) => `${url.pathname}?${new URLSearchParams({ key })}`);
  const ids = url.searchParams.getAll("id");
  if (url.pathname === "/api/v2/agents/states" && ids.length > 0) {
    return ids.map((id) => `${url.pathname}?${new URLSearchParams({ id })}`);
  }
  return [url.pathname + url.search];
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

test.describe("the navigation drawer", () => {
  test.use({ viewport: { height: 1200, width: 1024 } });

  // SLOW(>=2s): the seeded column, opened as a drawer.
  test("after a press on a free place in it Tab goes to its first control and Shift+Tab to its last", async ({
    page,
  }) => {
    await seedNavColumn(api);
    await open(page);
    const drawer = page.getByRole("dialog", { name: "Navigation" });
    for (const [key, control] of [
      ["Tab", drawer.getByRole("button", { name: "Dispatch", exact: true })],
      ["Shift+Tab", drawer.getByRole("link", { name: "Settings", exact: true })],
    ] as const) {
      await drawer.click({ position: { x: 160, y: 1180 } });
      await expect(drawer.locator("a:focus, button:focus")).toHaveCount(0);
      await page.keyboard.press(key);
      await expect.soft(control, `${key} after a press in the drawer`).toBeFocused();
    }
  });
});

test.describe("the navigation drawer over an issue", () => {
  test.use({ viewport: { height: 844, width: 390 } });

  // SLOW(>=2s): the seeded column and an issue page whose dialogs' script has come.
  test("Search opened from it lists the commands of the issue behind it", async ({ page }) => {
    await seedNavColumn(api);
    await page.goto("/issues/CORE-1?issue_page=new");
    await page.getByRole("button", { name: "Open navigation" }).click();
    const drawer = page.locator(`${NAVIGATION_DRAWER}[data-open]`);
    await expect(drawer, "the loaded dialog draws the drawer").toBeVisible();
    await drawer.getByRole("button", { name: "Search", exact: true }).click();
    const search = page.getByRole("dialog", { name: "Search" });
    await search.getByRole("combobox").fill("Edit the title");
    await expect(search.getByRole("option", { name: /^Edit the title/ })).toBeVisible();
  });
});

function navigationCases() {
  // SLOW(>=2s): a fresh database, a sign-in and the three section reads before the column is read.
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

  // SLOW(>=2s): two tabs, a reload, and three folds read back in each tab.
  test("a folded section stays folded after a reload and in a second tab, and a fold there hands the focus in the list to its fold button", async ({
    page,
  }) => {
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
        const link = section.getByRole("link").first();
        await link.focus();
        await expect(link).toBeFocused();
        await second
          .getByRole("button", { name: `Hide ${label.toLowerCase()}`, exact: true })
          .click();
        await expect(section.getByRole("button", show)).toBeFocused();
      }
    } finally {
      await other.close();
    }
  });

  for (const { label, retry, path, links } of sections) {
    // SLOW(>=2s): a held failed read, a held Retry read, and the recovered list read back.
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
        await expect(section.getByRole("alert")).toBeVisible();
      } finally {
        release.resolve();
      }
      expect((await recovery).ok()).toBe(true);
      await expect(section.getByRole("link")).toHaveCount(links);
      if (label === "Projects")
        await expect(section.locator('a[href="/projects/CORE"]')).toBeVisible();
      await expect(button).toHaveCount(0);
      await expect(loading).toHaveCount(0);
      await expect(section.getByRole("alert")).toHaveCount(0);
      expect(reads).toBeGreaterThan(before);
      await expect(
        section.getByRole("button", { name: `Hide ${label.toLowerCase()}`, exact: true })
      ).toBeFocused();
    });
  }

  // SLOW(>=2s): the seeded column, then the account menu opened and closed twice by keyboard.
  test("the account menu opens from the app name by keyboard on its first item, by ArrowUp on its last, and Escape returns focus", async ({
    page,
  }) => {
    await seedNavColumn(api);
    await open(page);
    const trigger = page.getByRole("button", { name: "Dispatch", exact: true });
    const menu = page.getByRole("menu", { name: "Account", exact: true });
    for (const { key, landing, opening } of [
      { key: "ArrowUp", landing: "Sign out", opening: "first" },
      { key: "Enter", landing: "alice", opening: "second" },
      { key: "ArrowUp", landing: "Sign out", opening: "third" },
    ]) {
      await trigger.focus();
      await page.keyboard.press(key);
      await expect(menu.getByRole("menuitem", { name: "Sign out" })).toBeVisible();
      await expect(
        menu.getByRole("menuitem", { name: landing, exact: true }),
        `${opening} opening, by ${key}`
      ).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(trigger).toBeFocused();
      await expect(page.getByRole("menu")).toHaveCount(0);
    }
  });

  // SLOW(>=2s): the seeded column opened twice, and the account menu with each frame 400 ms late.
  test("the account menu stays open on a slow screen, by keyboard and by a press", async ({
    page,
  }) => {
    await seedNavColumn(api);
    for (const how of ["by keyboard", "by a press"] as const) {
      await open(page);
      await delayFrames(page, 400);
      const trigger = page.getByRole("button", { name: "Dispatch", exact: true });
      if (how === "by keyboard") await trigger.press("Enter");
      else await trigger.click();
      const inMenu = page.locator('[role="menu"]:focus, [role="menu"] :focus');
      await expect(inMenu, `${how}: the focus is in the account menu`).toHaveCount(1);
      await nextFrames(page);
      await expect(inMenu, `${how}: two late frames on, it is still there`).toHaveCount(1);
    }
  });

  // SLOW(>=2s): the seeded column, the account menu, and a refused sign-out round trip.
  test("a refused sign-out closes the account menu, leaves focus on Dispatch, and nothing covers its reason or Retry", async ({
    page,
  }) => {
    await seedNavColumn(api);
    let logouts = 0;
    await page.route("**/auth/logout", async (route) => {
      logouts++;
      await route.fulfill({ status: 403, json: { error: "Not now." } });
    });
    await open(page);
    const trigger = page.getByRole("button", { name: "Dispatch", exact: true });
    await trigger.press("Enter");
    const menu = page.getByRole("menu", { name: "Account", exact: true });
    await menu.getByRole("menuitem", { name: "Sign out" }).press("Enter");
    const refusal = page.getByRole("alert").filter({ hasText: "The sign-out did not go through." });
    await expect(refusal).toBeVisible();
    expect(logouts).toBe(1);
    await expect.soft(menu).toHaveCount(0);
    await expect.soft(trigger).toBeFocused();
    const retry = refusal.getByRole("button", { name: "Retry", exact: true });
    await retry.scrollIntoViewIfNeeded();
    await expect(retry).toBeInViewport();
    expect(await covered(refusal)).toEqual([]);

    await retry.press("Enter");
    await expect.poll(() => logouts, "Retry sends the sign-out again").toBe(2);
    await expect(trigger).toBeFocused();
  });

  // SLOW(>=2s): the seeded Inbox waits for the read of its linked issues and an idle network before the reads are compared.
  test("the Inbox with the column makes the committed reads and no other", async ({ page }) => {
    await seedNavColumn(api);
    const reads: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (request.method() === "GET" && url.pathname.startsWith("/api/")) {
        reads.push(url.pathname + url.search);
      }
    });
    const linked = page.waitForResponse((response) =>
      readsLinkedIssue("CORE-1")(new URL(response.url()))
    );
    const width = page.viewportSize()?.width ?? 0;
    await visitNavigation(page, "/", width);
    const nav = page.getByRole("navigation", { name: "Navigation" });
    await expect(nav.locator('a[href="/projects/CORE"]')).toBeVisible();
    await expect(nav.getByRole("link", { name: /^Inbox/ })).toContainText("4");
    await expect(nav.locator('a[href^="/agents/"][href$="/live"]')).toHaveCount(2);
    expect((await linked).ok(), "the Inbox's read of the issues it links").toBe(true);
    await page.waitForLoadState("networkidle");
    const lists = reads
      .filter((path) => /^\/api\/v[12]\/issues\?/.test(path))
      .map((path) => linkedIssueKeys(new URL(path, page.url())).length || path);
    expect(new Set(lists), "the links' issues are read in one list").toEqual(
      new Set([PINNED_READ, 3])
    );
    expect(lists).toHaveLength(2);
    const made = reads.flatMap((read) => eachRead(new URL(read, page.url())));
    const plannerAgain = width < 1280 ? [`/api/v2/agents/states?id=${sessionIds.planner}`] : [];
    const openQuestion =
      width < 1024 ? [] : ["/api/v2/issues/WEB-1/subscribers?limit=200&offset=0&sort=session_id"];
    expect(made.sort()).toEqual(
      [...INBOX_WITH_COLUMN_READS, ...plannerAgain, ...openQuestion].sort()
    );
  });
}

// SLOW(>=2s): a held tooltip, the drawer opened twice, and Tab walks to the Inbox link each time.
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

// SLOW(>=2s): four sign-ins in one browser, each with the account menu and a project fold.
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
  // SLOW(>=2s): a failed Pinned read, a held Retry, and the recovery read back.
  test(`an empty Pinned recovery ${move ? "respects focus moved away" : "moves focus to Projects"}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width: 1440, height: 900 });
    const path = "**/api/v2/issues?pinned=true*";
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
  // SLOW(>=2s): the seeded drawer under forced colours, and the design audits over the column.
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
    await expectDesignAudits(page, `${NAVIGATION} div[data-palette="rail"]`, "Navigation");
  });

  // SLOW(>=2s): the seeded drawer, a failed refresh of Projects with its own retries, and a held read.
  test("above a list that is kept, a tap on the lower edge of Retry reads again and opens no project", async ({
    page,
  }) => {
    await seedNavColumn(api);
    const nav = await open(page);
    const section = nav.getByRole("region", { name: "Projects" });
    const first = section.getByRole("link").first();
    await expect(section.getByRole("link")).toHaveCount(4);
    const release = Promise.withResolvers<void>();
    let held = false;
    let retried = 0;
    await page.route("**/api/v1/projects", async (route) => {
      if (held) {
        retried++;
        await release.promise;
        await route.continue();
      } else await route.fulfill({ status: 503, json: { message: "Unavailable" } });
    });
    await api.createProject({ key: "NEXT", name: "Next" });
    const retry = section.getByRole("button", { name: "Retry projects" });
    await expect(retry).toBeVisible({ timeout: 15_000 });
    await expect(first).toBeVisible();
    await retry.scrollIntoViewIfNeeded();
    const face = await retry.boundingBox();
    if (face === null) throw new Error("Retry has no box");
    held = true;
    const before = page.url();
    try {
      await page.touchscreen.tap(face.x + face.width / 2, face.y + face.height - 2);
      await expect.poll(() => retried, "the tap reads the projects again").toBe(1);
      expect(page.url(), "the tap opens no project").toBe(before);
      await expect(retry).toHaveAttribute("aria-busy", "true");
    } finally {
      release.resolve();
    }
    await expect(section.getByRole("link", { name: "Next" })).toBeVisible();
    await expect(retry).toHaveCount(0);
  });
});

// SLOW(>=2s): the account menu's code is held at the network and released after two Tab presses.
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
  await expect(opener).not.toHaveAttribute("aria-busy", "true");
  const at = await opener.boundingBox();
  try {
    await opener.press("Enter");
    await held.promise;
    expect.soft(await opener.evaluate((node) => node === document.activeElement)).toBe(true);
    await expect(opener).toHaveAttribute("aria-busy", "true");
    expect(await opener.boundingBox()).toEqual(at);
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

// SLOW(>=2s): a sign-in, the column, a refused menu chunk, and the profile page the second Enter opens.
test("an account menu whose code cannot load leaves the second Enter on the profile link, never on Sign out, and opens at a later press", async ({
  page,
}) => {
  await page.addInitScript(() => {
    const now = Date.now();
    sessionStorage.setItem("dispatch.chunk-reloads", JSON.stringify([now, now, now]));
  });
  let logouts = 0;
  await page.route("**/auth/logout", async (route) => {
    logouts++;
    await route.continue();
  });
  await page.route(/\/assets\/AccountActions-[\w-]+\.js$/, (route) => route.abort());
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/");
  await page.getByRole("button", { name: "Dispatch", exact: true }).press("Enter");
  const profile = page.getByRole("link", { name: "alice", exact: true });
  await expect(profile).toBeFocused();
  await expect(profile).toHaveCSS("outline-width", "2px");
  await expect(profile).toHaveCSS("outline-offset", "2px");
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(/\/people\/alice$/);
  expect(logouts).toBe(0);
  await expect(page.getByRole("button", { name: "Sign out", exact: true })).toHaveCount(0);
  await page.unroute(/\/assets\/AccountActions-[\w-]+\.js$/);
  await page.getByRole("button", { name: "Dispatch", exact: true }).press("Enter");
  await expect(page.getByRole("menuitem", { name: "alice", exact: true })).toBeFocused();
});

for (const hasTouch of [true, false]) {
  test.describe(hasTouch ? "first load by touch" : "first load with a mouse", () => {
    test.use({ hasTouch, isMobile: false, viewport: { width: 390, height: 844 } });
    test("the top bar of the first load is as high as the real one, with its word in the same place", async ({
      page,
    }) => {
      const answer = Promise.withResolvers<void>();
      await page.route("**/auth/whoami", async (route) => {
        await answer.promise;
        await route.continue();
      });
      const bar = page.locator("header").filter({ hasText: /^Dispatch/ });
      const drawn = () =>
        bar.evaluate((node) => {
          const word = document.createTreeWalker(node, NodeFilter.SHOW_TEXT).nextNode();
          const range = document.createRange();
          if (word !== null) range.selectNodeContents(word);
          const { left, top } = range.getBoundingClientRect();
          return { height: node.getBoundingClientRect().height, left, top };
        });
      const arrival = page.goto("/agents").catch(() => undefined);
      await expect(page.getByRole("status", { name: "Loading Dispatch" })).toBeVisible();
      const first = await drawn();

      answer.resolve();
      await arrival;
      await expect(bar.getByRole("link", { name: "Dispatch", exact: true })).toBeVisible();
      expect(await drawn()).toEqual(first);
    });
  });
}
