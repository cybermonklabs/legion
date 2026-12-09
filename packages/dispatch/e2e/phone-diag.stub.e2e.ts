/** @stack stub
 * DIAG ONLY, never pushed: the 390 px phone preservation sequence with the page's breadcrumbs. */
import { expect } from "@playwright/test";

import { expectTimeout } from "./expect-timeout";
import { preserveDocumentComments } from "./layout-proof";
import { layoutRoutes } from "./layout-routes";
import { seedLayoutStress } from "./layout-seed";
import { answerIssueReadMarks, armWrites, disarmWrites, routeLayoutSockets } from "./layout-sockets";
import { stubbed } from "./stub/stub-test";

const base = stubbed(() => seedLayoutStress({ boundMs: expectTimeout }));
const test = base.extend({ launchOptions: { ignoreDefaultArgs: ["--hide-scrollbars"] } });
test.use({ locale: "en-US", timezoneId: "UTC" });

for (const run of [1, 2]) {
  test(`phone preservation diagnostic ${run}`, async ({ page, scene }, testInfo) => {
    test.setTimeout(150_000);
    const route = layoutRoutes.find(({ name }) => name === "issue-document-new");
    if (route?.open === undefined) throw new Error("Missing marked-document reader path");
    page.on("console", (message) => {
      if (message.text().startsWith("DIAG")) console.log(`PAGE ${Date.now()} ${message.text()}`);
    });
    page.on("framenavigated", (frame) => {
      if (frame === page.mainFrame()) console.log(`PAGE ${Date.now()} NAVIGATED ${frame.url()}`);
    });
    const keep = await routeLayoutSockets(page, testInfo);
    await answerIssueReadMarks(page);
    try {
      await route.prepare?.(page.context());
      await page.setViewportSize({ width: 390, height: 900 });
      await page.goto(route.path(scene));
      for (const drawn of route.ready?.(page) ?? []) {
        await expect(drawn).toBeVisible({ timeout: expectTimeout });
      }
      armWrites(page);
      await route.open(page, scene, { bodyOnly: false });
      console.log(`PAGE ${Date.now()} ROUTE_OPENED`);
      await preserveDocumentComments(page, scene);
      console.log(`PAGE ${Date.now()} PRESERVED`);
    } finally {
      await page.screenshot({ path: testInfo.outputPath(`phone-diag-${run}.png`) });
      const writes = disarmWrites(page);
      console.log("PHONE_DIAG_WRITES", JSON.stringify(writes));
      keep();
    }
  });
}
