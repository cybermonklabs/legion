/** @stack real A live claim and keyboard hand-off in a second page require the real harness. */
import * as api from "./api";
import { withIssuePage } from "./issue-page-option";
import { seedNavColumn } from "./nav-seed";
import { sessionIds } from "./session-ids";
import { expect, test } from "./test";
import { expectedNavigationTooltips } from "./tooltip-expected/nav";
import { navigationTooltips } from "./tooltip-pages/nav";

test("navigation tooltips name and describe each trigger by hover and keyboard focus", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await seedNavColumn(api);
  await page.setViewportSize({ width: 1440, height: 1000 });
  await page.goto("/projects/CORE/issues");
  const rows = navigationTooltips(page);
  expect(rows.length).toBeGreaterThan(0);
  expect(new Set(rows.map((row) => row.name)).size).toBe(rows.length);
  expect(rows.map((row) => row.name).sort(), "missing tooltip caller").toEqual(
    [...expectedNavigationTooltips].sort()
  );
  for (const { name, trigger, key } of rows) {
    await expect(trigger, name).toBeVisible();
    for (const action of ["hover", "keyboard"]) {
      if (action === "hover") await trigger.hover();
      else {
        await page.mouse.move(0, 0);
        await page.keyboard.press("Tab");
        await trigger.focus();
      }
      const popup = page.getByRole("tooltip");
      await expect(trigger, `${name}: missing description link`).toHaveAttribute(
        "aria-describedby",
        /\S/
      );
      await expect(popup, `${name}: missing tooltip role on ${action}`).toHaveCount(1);
      await expect(popup, `${name}: missing tooltip role on ${action}`).toBeVisible();
      await expect(popup, `${name}: shortcut on ${action}`).toContainText(key);
      const id = await popup.getAttribute("id");
      expect(id, name).toBeTruthy();
      await expect
        .poll(
          async () => {
            const descriptions = (await trigger.getAttribute("aria-describedby")) ?? "";
            return descriptions.split(/\s+/u);
          },
          { message: `${name}: missing description link` }
        )
        .toContain(id);
      console.log("TOOLTIP", name, action, id);
      await page.keyboard.press("Escape");
      await expect(popup).toHaveCount(0);
    }
  }
});

test("issue claim keeps its full date visible without a hover surface", async ({ page }) => {
  await seedNavColumn(api);
  const token = await api.mintAgentToken("claim-holder", "alice");
  await api.claimIssue("CORE-1", {
    actor: { id: sessionIds.planner, kind: "session", origin: { session_title: "Planner" } },
    as: "agent",
    token,
  });
  await withIssuePage(page.context(), "alice");
  await page.setViewportSize({ width: 1440, height: 1000 });
  await page.goto("/issues/CORE-1/conversation");
  await expect(page.getByTestId("issue-column")).toBeVisible();
  const claim = page.getByTestId("issue-claim").filter({ visible: true }).first();
  if (!(await claim.isVisible())) await page.keyboard.press("Shift+M");
  await expect(claim).toBeVisible();
  const holder = claim.getByRole("link").first();
  await holder.hover();
  await expect(claim).not.toHaveAttribute("title", /.+/);
  await expect(page.getByRole("tooltip"), "issue claim opened a tooltip").toHaveCount(0);
  await page.mouse.move(0, 0);
  await page.keyboard.press("Tab");
  await holder.focus();
  await expect(holder).toBeFocused();
  await expect(page.getByRole("tooltip"), "issue claim opened a tooltip").toHaveCount(0);
  const time = claim.locator("time[datetime]").first();
  const full = await time.evaluate((el) =>
    new Date(el.getAttribute("datetime") ?? "").toLocaleString(undefined, {
      dateStyle: "short",
      timeStyle: "short",
    })
  );
  await expect(time, "issue claim is missing its full date and time").toContainText(full);
  console.log("TOOLTIP_SUPPRESSED", "issue claim", full);
});
