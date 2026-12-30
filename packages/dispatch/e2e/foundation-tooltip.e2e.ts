/** @stack real The saved navigation state and issue claim require the signed-in harness. */
import * as api from "./api";
import { withIssuePage } from "./issue-page-option";
import { seedNavColumn } from "./nav-seed";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { expectedNavigationTooltips, navigationShortcuts as keys } from "./tooltip-expected/nav";
import { type NavigationTooltip, navigationShell, navigationTooltips } from "./tooltip-pages/nav";

type TabStop = { name: string; trigger: Locator };
const projectIssues = "/projects/CORE/issues";
const issueConversation = "/issues/CORE-1/conversation";

async function tabInOrder<T extends TabStop>(
  page: Page,
  stops: readonly T[],
  onFocus?: (stop: T) => Promise<void>,
  key: "Tab" | "Shift+Tab" = "Tab"
) {
  for (const stop of stops) {
    for (let step = 0; step < 64; step++) {
      await page.keyboard.press(key);
      const focused = await Promise.all(
        stops.map(({ trigger }) => trigger.evaluate((node) => node === document.activeElement))
      );
      const actual = focused.indexOf(true);
      if (actual === -1) continue;
      expect(stops[actual]?.name, `${key} should reach ${stop.name} next`).toBe(stop.name);
      break;
    }
    await expect(stop.trigger, `${stop.name}: unreachable by ${key}`).toBeFocused();
    await onFocus?.(stop);
  }
}

async function expectCallers(rows: readonly NavigationTooltip[], expected: readonly string[]) {
  expect(rows.length).toBeGreaterThan(0);
  expect(new Set(rows.map((row) => row.name)).size).toBe(rows.length);
  expect(rows.map((row) => row.name).sort(), "missing tooltip caller").toEqual(
    [...expected].sort()
  );
  for (const { name, trigger } of rows) await expect(trigger, name).toBeVisible();
}

async function expectTooltip(
  page: Page,
  { name, trigger, key }: NavigationTooltip,
  action: string
) {
  const popup = page.getByRole("tooltip");
  await expect(trigger, `${name}: missing description link`).toHaveAttribute(
    "aria-describedby",
    /\S/u
  );
  await expect(popup, `${name}: missing tooltip role on ${action}`).toHaveCount(1);
  await expect(popup, `${name}: missing tooltip role on ${action}`).toBeVisible();
  await expect(
    navigationShell(page).getByRole("tooltip"),
    `${name}: tooltip must leave the shell through its portal`
  ).toHaveCount(0);
  const shortcut = popup.locator("kbd");
  await expect(shortcut, `${name}: shortcut on ${action}`).toBeVisible();
  await expect(shortcut, `${name}: shortcut on ${action}`).toHaveText(key);
  const id = await popup.getAttribute("id");
  expect(id, name).toBeTruthy();
  await expect
    .poll(async () => ((await trigger.getAttribute("aria-describedby")) ?? "").split(/\s+/u), {
      message: `${name}: missing description link`,
    })
    .toContain(id);
  console.log("TOOLTIP", name, action, id);
  await page.keyboard.press("Escape");
  await expect(popup).toHaveCount(0);
}

async function expectHoverTooltips(page: Page, rows: readonly NavigationTooltip[]) {
  for (const row of rows) {
    await row.trigger.hover();
    await expectTooltip(page, row, "hover");
  }
  await page.mouse.move(0, 0);
}

async function expectMappedActions(page: Page) {
  for (const { key, name } of [
    { key: "ControlOrMeta+k", name: "Search" },
    { key: keys.newIssue, name: "Create issue" },
    { key: keys.peek, name: "Inbox" },
  ]) {
    await page.keyboard.press(key);
    const dialog = page.getByRole("dialog", { name, exact: true });
    await expect(dialog, `${key} opens ${name}`).toBeVisible();
    await expect(page).toHaveURL((url) => url.pathname === projectIssues);
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
  }
  await page.keyboard.press(keys.hideSidebar);
  await expect(page.getByRole("button", { name: "Show sidebar", exact: true })).toBeVisible();
  await page.keyboard.press(keys.hideSidebar);
  await expect(navigationShell(page)).toBeVisible();

  for (const [chord, path] of [
    [keys.inbox, "/"],
    [keys.agents, "/agents"],
    [keys.settings, "/settings"],
  ] as const) {
    for (const key of chord.split(" ")) await page.keyboard.press(key);
    await expect(page, `${chord} navigates to ${path}`).toHaveURL((url) => url.pathname === path);
    await page.goBack();
    await expect(page).toHaveURL((url) => url.pathname === projectIssues);
  }
}

// SLOW(>=2s): open twelve real tooltips twice and drive their mapped shell actions.
test("navigation tooltips name and describe each trigger by hover and keyboard focus", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await seedNavColumn(api);
  await page.setViewportSize({ width: 1440, height: 1000 });
  await page.goto(projectIssues);
  const rows = navigationTooltips(page);
  await expectCallers(
    rows,
    expectedNavigationTooltips.filter((name) => name !== "agent workspace")
  );
  await expectHoverTooltips(page, rows);
  await tabInOrder(page, [
    {
      name: "Dispatch",
      trigger: navigationShell(page).getByRole("button", { name: "Dispatch", exact: true }),
    },
  ]);
  await tabInOrder(page, rows, (row) => expectTooltip(page, row, "keyboard"));
  await expectMappedActions(page);
});

// SLOW(>=2s): open an agent and reload the project with its saved workspace.
test("agent workspace appears after opening an agent and has an Enter tooltip", async ({
  page,
}) => {
  await seedNavColumn(api);
  await page.setViewportSize({ width: 1440, height: 1000 });
  await page.goto(projectIssues);
  const shell = navigationShell(page);
  const workspace = shell.getByRole("link", { name: "Agent workspace", exact: true });
  await expect(shell.getByRole("link", { name: "Running Planner", exact: true })).toBeVisible();
  await expect(workspace).toHaveCount(0);
  await shell.getByRole("link", { name: "Running Planner", exact: true }).click();
  await expect(page.getByTestId("agent-pane-area")).toBeVisible();
  await page.goBack();
  await expect(page).toHaveURL((url) => url.pathname === projectIssues);
  await page.reload();
  const rows = navigationTooltips(page, { workspace: true });
  await expectCallers(rows, expectedNavigationTooltips);
  const row = rows.find(({ name }) => name === "agent workspace");
  if (row === undefined) throw new Error("missing tooltip caller: agent workspace");
  await expectHoverTooltips(page, [row]);
  await tabInOrder(page, [row], (stop) => expectTooltip(page, stop, "keyboard"));
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL((url) => url.pathname === `/agents/${sessionIds.planner}/live`);
  await expect(page.getByTestId("agent-pane-area")).toBeVisible();
});

// SLOW(>=2s): open the issue shell and check ten tooltips by pointer and keyboard.
test("issue shell keeps its tooltip callers in keyboard order", async ({ page }) => {
  test.setTimeout(120_000);
  await seedNavColumn(api);
  await withIssuePage(page.context(), "alice");
  await page.setViewportSize({ width: 1440, height: 1000 });
  await page.goto(issueConversation);
  await expect(page.getByTestId("issue-column")).toBeVisible();
  const open = page.getByRole("button", { name: "Open navigation", exact: true });
  await expect(open).toBeVisible();
  await tabInOrder(page, [{ name: "Open navigation", trigger: open }], undefined, "Shift+Tab");
  await page.keyboard.press("Enter");
  const drawer = page.getByRole("dialog", { name: "Navigation", exact: true });
  const close = drawer.getByRole("button", { name: "Close navigation", exact: true });
  await expect(close).toBeFocused();
  const rows = navigationTooltips(page, { compact: true });
  await expectCallers(
    rows,
    expectedNavigationTooltips.filter(
      (name) => name !== "agent workspace" && name !== "hide sidebar" && name !== "peek"
    )
  );
  await expectHoverTooltips(page, rows);
  await page.keyboard.press("Shift+Tab");
  await expect(drawer.getByRole("button", { name: "Dispatch", exact: true })).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(close).toBeFocused();
  await tabInOrder(page, rows, (row) => expectTooltip(page, row, "keyboard"));
  await page.keyboard.press("Escape");
  await expect(drawer).toHaveCount(0);
  await expect(open).toBeFocused();
});

async function expectNoClaimTooltip(page: Page) {
  await expect(page.getByRole("tooltip"), "issue claim opened a tooltip").toHaveCount(0);
  const appeared = await page.evaluate(() => {
    const selector = '[role="tooltip"]';
    let seen = document.querySelector(selector) !== null;
    const observer = new MutationObserver(() => {
      seen ||= document.querySelector(selector) !== null;
    });
    observer.observe(document, {
      attributes: true,
      attributeFilter: ["role"],
      childList: true,
      subtree: true,
    });
    const { promise, resolve } = Promise.withResolvers<boolean>();
    window.setTimeout(() => {
      observer.disconnect();
      resolve(seen);
    }, 600);
    return promise;
  });
  expect(appeared, "issue claim opened a tooltip").toBe(false);
}

// SLOW(>=2s): create a signed-in claim and observe both tooltip suppression windows.
test("issue claim keeps its full date visible without a hover surface", async ({ page }) => {
  await seedNavColumn(api);
  const token = await api.mintAgentToken("claim-holder", "alice");
  const { claim: storedClaim } = await api.claimIssue("CORE-1", {
    actor: { id: sessionIds.planner, kind: "session", origin: { session_title: "Planner" } },
    as: "agent",
    token,
  });
  if (!storedClaim || !Number.isFinite(Date.parse(storedClaim.at))) {
    throw new Error("The seeded issue claim has no valid timestamp");
  }
  await withIssuePage(page.context(), "alice");
  await page.setViewportSize({ width: 1440, height: 1000 });
  await page.goto(issueConversation);
  await expect(page.getByTestId("issue-column")).toBeVisible();
  const claim = page.getByTestId("issue-claim").filter({ visible: true }).first();
  if (!(await claim.isVisible())) await page.keyboard.press("Shift+M");
  await expect(claim).toBeVisible();
  const holder = claim.getByRole("link", { name: /^Planner\b/u });
  await holder.hover();
  await expect(claim).not.toHaveAttribute("title", /.+/);
  await expectNoClaimTooltip(page);
  await page.mouse.move(0, 0);
  await tabInOrder(page, [{ name: "issue claim holder", trigger: holder }]);
  await expectNoClaimTooltip(page);
  const time = claim.locator("time[datetime]").first();
  const full = await page.evaluate(
    (at) => new Date(at).toLocaleString(undefined, { dateStyle: "short", timeStyle: "short" }),
    storedClaim.at
  );
  const visibleTime = "issue claim is missing its full date and time";
  await expect(time, visibleTime).toBeVisible();
  await expect(time, visibleTime).toHaveAttribute("datetime", storedClaim.at);
  await expect(time, visibleTime).toBeInViewport();
  const box = await time.boundingBox();
  expect(box?.width ?? 0, visibleTime).toBeGreaterThan(1);
  expect(box?.height ?? 0, visibleTime).toBeGreaterThan(1);
  await expect(time, visibleTime).toContainText(full, { useInnerText: true });
  console.log("TOOLTIP_SUPPRESSED", "issue claim", full);
});
