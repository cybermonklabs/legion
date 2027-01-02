/** @stack real the issue, its documents and its results are written through the API; the
 *  refused and held reads are the Verification view's checks reads a case says it refuses or holds */

import { recordCheckResult } from "./api";
import { seedWholeIssue } from "./issue-layout-seed";
import { HEAD_SHA, recorderActor } from "./issue-layout-seed-support";
import { phase } from "./issue-page";
import { viewPanel } from "./issue-views";
import { expectPageLanded } from "./one-issue-page-landed";
import { expect, type Page, type Route, test } from "./test";

interface ChecksRead {
  hold(): { readonly asked: Promise<void>; release(): void };
  refusals(): number;
  refuse(): void;
}

async function routeChecksRead(page: Page, key: string): Promise<ChecksRead> {
  let mode: "hold" | "pass" | "refuse" = "pass";
  let refusals = 0;
  let asked = Promise.withResolvers<void>();
  let gate = Promise.withResolvers<void>();
  const standing = (url: URL) =>
    url.pathname === `/api/v1/issues/${key}/results` &&
    url.searchParams.get("results") === "standing" &&
    !url.searchParams.has("comparisons");
  await page.route(standing, async (route: Route) => {
    if (mode === "refuse") {
      refusals += 1;
      await route.fulfill({ json: { code: "INTERNAL", error: "boom" }, status: 500 });
      return;
    }
    if (mode === "hold") {
      asked.resolve();
      await gate.promise;
    }
    await route.fallback();
  });
  return {
    hold: () => {
      mode = "hold";
      asked = Promise.withResolvers<void>();
      gate = Promise.withResolvers<void>();
      const held = gate;
      return {
        asked: asked.promise,
        release: () => {
          mode = "pass";
          held.resolve();
        },
      };
    },
    refusals: () => refusals,
    refuse: () => {
      mode = "refuse";
    },
  };
}

// SLOW(>=2s): a whole seeded issue loaded, a result recorded, then its checks read refused twice and answered once
test("the Verification view keeps its checks when their read fails after it answered, and Retry pressed by the keyboard keeps the focus and lands on the first check", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const read = await routeChecksRead(page, seeded.key);
    await page.goto(`/issues/${seeded.key}/verification?issue_page=new`);
    await expectPageLanded(page);
    const panel = viewPanel(page, "Verification");
    const rows = panel.getByTestId("verification-tab").getByTestId("verification-check");
    const count = seeded.checks.all.length;
    await expect(rows, "the view drew no row for each check").toHaveCount(count);

    read.refuse();
    await recordCheckResult(
      seeded.key,
      {
        check: seeded.checks.passed,
        commit: HEAD_SHA,
        failed: 0,
        negative_control: "Removed the check's row and the run failed.",
        observed: "1 passed, read again by the view",
        run: "bun run e2e -- e2e/one-issue-page-verification-reads.e2e.ts",
        surface: "browser",
        verdict: "pass",
      },
      { actor: recorderActor, as: "agent" }
    );
    await expect
      .poll(() => read.refusals(), { message: "the recorded result did not ask the checks again" })
      .toBeGreaterThanOrEqual(1);
    const line = panel.getByTestId("verification-error");
    const retry = line.getByRole("button", { exact: true, name: "Retry" });
    await expect(retry, "the refused read drew no Retry").toHaveCount(1);
    await expect(rows, "the refused read took the drawn checks away").toHaveCount(count);

    await expect(retry, "the refused read is still out").not.toHaveAttribute(
      "aria-disabled",
      "true"
    );
    await retry.focus();
    const refused = read.refusals();
    await page.keyboard.press("Enter");
    await expect
      .poll(() => read.refusals() - refused, { message: "Retry did not ask the checks again" })
      .toBeGreaterThanOrEqual(1);
    await expect(retry, "the read refused again drew no Retry").toHaveCount(1);
    await expect(
      retry,
      "Enter on Retry lost the focus once the read was refused again"
    ).toBeFocused();
    await expect(rows, "the read refused again took the drawn checks away").toHaveCount(count);

    await expect(retry, "the read Retry asked again is still out").not.toHaveAttribute(
      "aria-disabled",
      "true"
    );
    const held = read.hold();
    await page.keyboard.press("Enter");
    await held.asked;
    await expect(retry, "Enter on Retry lost the focus while the read was out").toBeFocused();
    held.release();
    await expect(line, "the answered read left its failure drawn").toHaveCount(0);
    await expect(rows, "the answered read drew no row for each check").toHaveCount(count);
    await expect(
      rows.first(),
      "the answered read left the focus off the first check"
    ).toBeFocused();
  });
});
