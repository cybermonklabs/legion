/** @stack real Synthetic product writes and independent API reads drive both proof surfaces. */
import { baseUrl } from "./api";
import { withIssuePage } from "./issue-page-option";
import { publicSource } from "./redesign/public-source";
import { PendingCapability, scenarioGroups } from "./redesign/scenarios";
import { test } from "./test";
import { signIn } from "./users";

// Each group owns a module and case array. Later groups can add modules without editing these cases.
for (const group of scenarioGroups) {
  test.describe(group.title, () => {
    for (const scenario of group.cases) {
      const suffix = "state" in scenario && scenario.state ? ` ${scenario.state}` : "";
      // @phone: Every row asserts its packet, layout or trusted input on the explicit touch surface.
      // SLOW(>=2s): Each isolated row seeds real records and reads its view and canonical API answers.
      test(`${group.title} ${scenario.id}${suffix} @phone`, async ({ browser }, info) => {
        const phone = info.project.name === "iphone";
        const context = await browser.newContext({
          baseURL: baseUrl,
          viewport: phone ? { width: 390, height: 844 } : { width: 1440, height: 900 },
          screen: phone ? { width: 390, height: 844 } : { width: 1440, height: 900 },
          hasTouch: phone,
          isMobile: phone,
          deviceScaleFactor: 1,
        });
        try {
          await signIn(context, "alice");
          await withIssuePage(context, "alice");
          const page = await context.newPage();
          const source = publicSource(page, info);
          info.annotations.push({ type: "expected-at-base", description: scenario.base });
          try {
            await scenario.run(page, source);
          } catch (error) {
            if (!(error instanceof PendingCapability)) throw error;
            info.annotations.push({ type: "pending", description: error.message });
            test.skip(true, error.message);
          }
        } finally {
          await context.close();
        }
      });
    }
  });
}
