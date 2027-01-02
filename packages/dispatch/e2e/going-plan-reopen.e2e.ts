/** @stack real A follow-up typed on an earlier result the person reopened: it plans on that run,
 *  not on the newest one. */
import { createIssue, createProject } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import {
  ask,
  bar,
  box,
  closeBar,
  needsStandIns,
  openBar,
  openSearchOverRun,
  planRow,
  priorityOf,
} from "./going-plan-helpers";
import { expect, test } from "./test";

test("a follow-up on a reopened earlier result plans on that result's run", async ({ page }) => {
  needsStandIns();
  await createProject({ key: "PIER", name: "Piers" });
  const bollard = (await createIssue({ project: "PIER", title: "Bollard bolts" })).key;
  const fender = (await createIssue({ project: "PIER", title: "Fender ropes" })).key;
  const ladder = (await createIssue({ project: "PIER", title: "Ladder rungs" })).key;
  await setDecisions({ picks: { "priority:*": "1" }, yes: ["op:priority"] });

  await page.goto("/projects/PIER/issues");
  await expect(page.getByRole("link", { name: /Ladder rungs/u })).toBeVisible();
  await openBar(page);
  const earlierWords = `set ${bollard} to P1`;
  const earlier = await ask(page, earlierWords);
  const plan = bar(page).getByRole("region", { name: "Plan" }).last();
  const approveEarlier = plan.getByRole("button", { name: "Approve 1 change" });
  await expect(approveEarlier, "Approve once the earlier plan can be read").toBeEnabled();
  await approveEarlier.click();
  await expect(
    bar(page).getByTestId("plan-run").locator("[data-plan-foot]").last(),
    "the foot once the earlier run landed"
  ).toContainText("Made 1 change");

  await closeBar(page);
  await openBar(page);
  await ask(page, `set ${fender} to P1`);
  const newerPlan = bar(page).getByRole("region", { name: "Plan" }).last();
  await expect(
    newerPlan.getByRole("button", { name: "Approve 1 change" }),
    "Approve once the newer plan can be read"
  ).toBeEnabled();
  await closeBar(page);
  await openSearchOverRun(page);

  const kept = bar(page).getByTestId("kept-run").filter({ hasText: earlierWords });
  await expect(kept, "the kept line of the earlier result").toHaveCount(1);
  await kept.getByRole("button", { name: "Open" }).click();
  await expect(
    bar(page).getByTestId("plan-run").last(),
    "the card of the earlier result, reopened"
  ).toContainText(earlierWords);

  const started = page.waitForRequest(
    (request) =>
      request.method() === "POST" && new URL(request.url()).pathname === "/api/v2/going-runs"
  );
  await box(page).fill(`now set ${ladder} to P1`);
  await page.keyboard.press("Enter");
  const followUp = (await started).postDataJSON() as { continues?: string };
  expect(followUp.continues, "the run the follow-up names").toBe(earlier);

  const card = bar(page).getByTestId("plan-run").last();
  await expect(card, "the card of the follow-up").not.toContainText("Continue the conversation");
  const followPlan = bar(page).getByRole("region", { name: "Plan" }).last();
  await expect(planRow(followPlan, ladder), "the follow-up's row").toBeVisible();
  const approveFollow = followPlan.getByRole("button", { name: "Approve 1 change" });
  await expect(approveFollow, "Approve once the follow-up's plan can be read").toBeEnabled();
  await approveFollow.click();
  await expect
    .poll(() => priorityOf(ladder), { message: "the priority the follow-up gave the issue" })
    .toBe(1);
});
