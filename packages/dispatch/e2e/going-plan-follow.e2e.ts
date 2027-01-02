/** @stack real The command bar's follow-up under a result longer than the window, on the real
 *  server's planner, with stand-ins for its two models. */
import { createProject } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import {
  ask,
  bar,
  issuesOf,
  needsStandIns,
  openBar,
  planReviews,
  planRow,
  priorityOf,
} from "./going-plan-helpers";
import { expect, test } from "./test";

test("a follow-up under a long result shows its plan in view and keeps the earlier Undo, and two Enters on that Undo approve nothing @phone", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "DECK", name: "Deck" });
  const hatches = await issuesOf(
    "DECK",
    Array.from({ length: 12 }, (_, at) => `Hatch cover ${at + 1}`)
  );
  const [mast] = await issuesOf("DECK", ["Mast survey"]);
  await setDecisions({
    picks: { "priority:*": "1", [`priority:${mast}`]: "2" },
    yes: ["op:priority"],
  });
  const reviews = planReviews(page);
  await page.goto("/projects/DECK/issues");
  await expect(page.getByRole("link", { name: /Mast survey/u })).toBeVisible();
  await openBar(page);
  await ask(page, `set ${hatches.join(", ")} to P1`);
  const approveAll = bar(page).getByRole("button", { name: "Approve 12 changes" });
  await expect(approveAll, "Approve once the long plan can be read").toBeEnabled();
  await approveAll.click();
  const feet = bar(page).getByTestId("plan-run").locator("[data-plan-foot]");
  await expect(feet.first(), "the foot once the long plan landed").toContainText("Made 12 changes");

  await ask(page, `set ${mast} to P2`);
  const plans = bar(page).getByRole("region", { name: "Plan" });
  await expect(plans, "the earlier plan above the follow-up's plan").toHaveCount(2);
  const newest = plans.last();
  const approveOne = newest.getByRole("button", { name: "Approve 1 change" });
  await expect(approveOne, "Approve once the follow-up's plan can be read").toBeEnabled();
  await expect
    .soft(planRow(newest, mast), "the follow-up's row, in view in the bar")
    .toBeInViewport();
  await expect.soft(approveOne, "the follow-up's Approve, in view in the bar").toBeInViewport();
  const undo = bar(page).getByRole("button", { name: "Undo" });
  await expect(undo, "the earlier result's Undo above the follow-up's plan").toHaveCount(1);

  await undo.focus();
  await page.keyboard.press("Enter");
  await expect(feet.first(), "the earlier result after its Undo").toContainText("Undone");
  await page.keyboard.press("Enter");
  await expect(approveOne, "the follow-up's plan, still waiting after two Enters").toBeEnabled();
  await approveOne.click();
  await expect(feet.last(), "the foot once the follow-up landed").toContainText("Made 1 change");
  expect(
    reviews.length,
    "approvals sent: one for the long plan and one for the press on the follow-up's Approve"
  ).toBe(2);
  expect(await priorityOf(mast), "the mast issue's priority").toBe(2);
  await expect
    .poll(() => priorityOf(hatches[0] ?? ""), {
      message: "the first hatch's priority after the earlier Undo",
    })
    .toBeNull();
});
