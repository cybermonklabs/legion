import { type ElementHandle, expect, type Page, test } from "@playwright/test";
import { healthPath } from "../server/http";
import { type Selection, selectionFrom, selectionParams } from "../shared/contract";
import { minimapPlotClass, pendingAttribute, pressTargets } from "../shared/page-markers";
import { activityAddress } from "../web/src/address";
import { experimentFirstRead } from "../web/src/surfaces/experiment/first-read";
import { overviewFirstRead } from "../web/src/surfaces/overview/first-read";
import { timelineFirstRead } from "../web/src/surfaces/timeline/first-read";
import { expectPhone } from "./phone";
import { experimentScope, projectScope } from "./scenario";

const cases = [
  { name: "Overview", firstRead: overviewFirstRead, scope: experimentScope },
  { name: "Experiment", firstRead: experimentFirstRead, scope: { kind: "all" } },
  { name: "Timeline", firstRead: timelineFirstRead, scope: projectScope },
] as const;

async function visibleBox(target: ElementHandle) {
  await target.scrollIntoViewIfNeeded();
  const box = await target.boundingBox();
  if (!box) throw new Error("The old control has no on-screen bounds");
  return box;
}

async function dragAcross(page: Page, chart: ElementHandle): Promise<void> {
  const { x, y, width, height } = await visibleBox(chart);
  await page.mouse.move(x + width / 4, y + height / 2);
  await page.mouse.down();
  await page.mouse.move(x + (3 * width) / 4, y + height / 2, { steps: 6 });
  await page.mouse.up();
}

for (const { name, firstRead, scope } of cases) {
  test(`${name} ignores input on old content while its new window is pending`, async ({ page }) => {
    const start = { scope, window: { hours: 24 } } satisfies Selection;
    const target = { scope, window: { hours: 168 } } satisfies Selection;
    const startPage = `${firstRead.path}?${selectionParams(start)}`;
    const newRead = activityAddress(firstRead.read(target, new URLSearchParams()));
    const overviewTargets = pressTargets.overview.row?.experiments;
    if (!overviewTargets) throw new Error("The Overview has no declared experiment disclosure");
    const chooserTargets = pressTargets.experiment.row?.other;
    if (!chooserTargets) throw new Error("The Experiment page has no declared chooser target");
    const control =
      name === "Timeline"
        ? page.locator(`.${minimapPlotClass} canvas`)
        : name === "Overview"
          ? page.locator(overviewTargets.join(", ")).filter({ visible: true }).first()
          : page.locator(chooserTargets.join(", "));

    if (name === "Timeline") {
      await page.goto(startPage);
      if (test.info().project.use.isMobile) await expectPhone(page);
      await expect(control).toBeVisible();
      await control.click({ trial: true });
      await dragAcross(page, await control.elementHandle());
      await expect(page, "the chart can narrow the window before the held read").toHaveURL(
        (url) => {
          return "from" in selectionFrom(url.searchParams).window;
        }
      );
    }

    const held = Promise.withResolvers<void>();
    const release = Promise.withResolvers<void>();
    const matchesRead = (url: URL) => {
      return `${url.pathname}${url.search}` === newRead;
    };
    await page.route(matchesRead, (route) => {
      held.resolve();
      return release.promise.then(() => route.continue());
    });
    try {
      await page.goto(startPage);
      if (test.info().project.use.isMobile) await expectPhone(page);
      await expect(control).toBeVisible();
      await control.click({ trial: true });
      const oldControl = await control.elementHandle();
      const picker = page.getByRole("combobox");
      await expect(picker).toHaveValue(String(start.window.hours));
      await picker.selectOption(String(target.window.hours));
      await held.promise;
      const pending = page.locator(`[${pendingAttribute}]`);
      await expect(pending).toBeVisible();
      const pendingAddress = page.url();
      expect(selectionFrom(new URL(pendingAddress).searchParams).window).toEqual(target.window);
      const sent: string[] = [];
      page.on("request", (request) => {
        if (request.resourceType() === "fetch" || request.resourceType() === "xhr") {
          sent.push(request.url());
        }
      });

      const { x, y, width, height } = await visibleBox(oldControl);
      await page.mouse.click(x + width / 2, y + height / 2);
      if (name === "Timeline") await dragAcross(page, oldControl);
      if (name === "Overview") {
        const open = await oldControl.evaluate((element) => element.closest("details")?.open);
        expect.soft(open, "the held Overview disclosure stays closed").toBe(false);
      }
      const sentinel = new URL(healthPath, pendingAddress);
      sentinel.searchParams.set("input-check", "");
      const [, addressAfterInput] = await Promise.all([
        page.waitForRequest(sentinel.href),
        page.evaluate(async (url) => {
          const { promise, resolve } = Promise.withResolvers<number>();
          requestAnimationFrame(resolve);
          await promise;
          await fetch(url, { cache: "no-store" });
          return location.href;
        }, sentinel.href),
      ]);
      const sentinelIndex = sent.indexOf(sentinel.href);
      expect(sentinelIndex, "Playwright observed the input check request").toBeGreaterThanOrEqual(
        0
      );
      expect
        .soft(addressAfterInput, "input on the old content leaves the address unchanged")
        .toBe(pendingAddress);
      expect
        .soft(sent.slice(0, sentinelIndex), "input on the old content sends no requests")
        .toEqual([]);
      expect(await pending.isVisible(), "the same read stays pending during input").toBe(true);
    } finally {
      release.resolve();
    }
  });
}
