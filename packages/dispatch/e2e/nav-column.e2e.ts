/** @stack real Fold storage crosses tabs, and the failure and read cases inspect real requests. */
import { readFileSync, writeFileSync } from "node:fs";
import * as api from "./api";
import { seedNavColumn } from "./nav-seed";
import { expect, type Page, test } from "./test";

async function open(page: Page) {
  await page.goto("/");
  if ((page.viewportSize()?.width ?? 0) < 1280) {
    await page.getByRole("button", { name: "Open navigation" }).click();
  }
  const nav = page.getByRole("navigation", { name: "Navigation" });
  await expect(nav).toBeVisible();
  return nav;
}

test("a folded section stays folded after a reload and in a second tab @phone", async ({page}) => {
  await seedNavColumn(api);
  const nav = await open(page);
  const section = nav.getByRole("button", {name: "Hide projects"});
  await expect(nav.locator('a[href="/projects/CORE"]')).toBeVisible();
  await section.click();
  await expect(nav.getByRole("button", {name: "Show projects"})).toHaveAttribute("aria-expanded", "false");
  const other = await page.context().newPage();
  try {
    const second = await open(other);
    await expect(second.getByRole("button", {name: "Show projects"})).toBeVisible();
    await page.reload();
    if ((page.viewportSize()?.width ?? 0) < 1280) await page.getByRole("button", { name: "Open navigation" }).click();
    await expect(nav.getByRole("button", {name: "Show projects"})).toBeVisible();
    await second.getByRole("button", {name: "Show projects"}).click();
    await expect(nav.locator('a[href="/projects/CORE"]')).toBeVisible();
  } finally { await other.close(); }
});

test("a section whose read fails shows Retry, and Retry reads again @phone", async ({ page }) => {
  await seedNavColumn(api);
  let failed = true;
  let reads = 0;
  await page.route("**/api/v1/projects", async route => {
    reads++;
    if (failed) await route.fulfill({status: 503, json:{message:"Unavailable"}});
    else await route.continue();
  });
  const nav = await open(page);
  const retry = nav.getByRole("button", {name:"Retry projects"});
  await expect(retry).toBeVisible({timeout:15000});
  const before = reads;
  failed = false;
  await retry.click();
  await expect(nav.locator('a[href="/projects/CORE"]')).toBeVisible();
  expect(reads).toBeGreaterThan(before);
});

test("the account menu opens from the app name by keyboard and Escape returns focus @phone", async ({page}) => {
  await seedNavColumn(api);
  await open(page);
  const trigger = page.getByRole("button",{name:"Dispatch",exact:true});
  await trigger.focus();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("menuitem", {name:"Sign out"})).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(trigger).toBeFocused();
  await expect(page.getByRole("menu")).toHaveCount(0);
});

test("the column makes the reads today's sidebar makes and no other @phone", async ({page},info) => {
  await seedNavColumn(api);
  const reads: string[] = [];
  page.on("request", request => {
    const url = new URL(request.url());
    if (request.method() === "GET" && url.pathname.startsWith("/api/")) {
      reads.push(url.pathname + url.search);
    }
  });
  // The Inbox schedules its summary batch after the first paint, on both builds.
  const summaries = page.waitForResponse(response => {
    const request = new URL(response.url());
    return request.pathname === "/api/v1/reference-reads" &&
      request.searchParams.getAll("read").includes("/api/v1/issues/CORE-1/summary");
  });
  const nav = await open(page);
  await expect(nav.locator('a[href="/projects/CORE"]')).toBeVisible();
  await expect(nav.getByRole("link", {name:/^Inbox/})).toContainText("3");
  await expect(nav.locator('a[href^="/agents/"][href$="/live"]')).toHaveCount(2);
  expect((await summaries).ok(), "Inbox reference batch").toBe(true);
  await page.waitForLoadState("networkidle");
  expect(reads).toContain("/api/v1/issues?pinned=true");
  expect(reads).toContain("/api/v1/projects");
  const key = info.project.name;
  if (process.env.NAV_CAPTURE_BASE) {
    writeFileSync(`${process.env.NAV_CAPTURE_BASE}/${key}.json`, JSON.stringify(reads));
  } else if (process.env.NAV_COMPARE_BASE) {
    const base: string[] = JSON.parse(readFileSync(`${process.env.NAV_COMPARE_BASE}/${key}.json`, "utf8"));
    const excess: string[] = [];
    for (const read of reads) {
      const index = base.indexOf(read);
      if (index < 0) excess.push(read);
      else base.splice(index, 1);
    }
    expect(excess, "additional request beyond main").toEqual([]);
  }
  expect(reads.filter(path => path.startsWith("/api/v1/issues?"))).toEqual(["/api/v1/issues?pinned=true"]);
  console.log("NAV_READS",key,JSON.stringify(reads));
});
