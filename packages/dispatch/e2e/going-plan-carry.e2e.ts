/** @stack real A correction stopped while the real server plans it, and taken up again: what the
 *  person ticked and unticked is still theirs. */
import { createIssue, createProject } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { ask, bar, latencyOf, needsStandIns, openBar, planRow, untick } from "./going-plan-helpers";
import { expect, test } from "./test";

test("an untick lives through a stop while the correction is planned and the Continue after it", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "ANCH", name: "Anchors" });
  const chain = (await createIssue({ project: "ANCH", title: "Anchor chain gauge" })).key;
  const windlass = (await createIssue({ project: "ANCH", title: "Windlass brake" })).key;
  const bower = (await createIssue({ project: "ANCH", title: "Bower shackle" })).key;
  await setDecisions({ picks: { "priority:*": "1" }, yes: ["op:priority"] });
  const latency = await latencyOf(page);

  await page.goto("/projects/ANCH/issues");
  await expect(page.getByRole("link", { name: /Bower shackle/u })).toBeVisible();
  await openBar(page);
  await ask(page, `set ${chain} and ${windlass} to P1`);
  const plan = bar(page).getByRole("region", { name: "Plan" }).last();
  await expect(plan.getByRole("checkbox"), "a tick for each of the two rows").toHaveCount(2);
  await untick(plan, plan.getByRole("checkbox", { name: new RegExp(`${windlass}$`, "u") }));

  await latency(1_000);
  await ask(page, `also set ${bower} to P1`);
  const stop = bar(page).getByRole("button", { name: "Stop" });
  await expect(stop, "the Stop of the correction while the server plans it").toBeVisible();
  await stop.click();
  await latency(0);
  const carryOn = bar(page).getByRole("button", { name: "Continue" });
  await expect(carryOn, "the Continue of the correction the person stopped").toBeVisible();
  await carryOn.click();

  const corrected = bar(page).getByRole("region", { name: "Plan" }).last();
  await expect(planRow(corrected, bower), "the row the correction added").toBeVisible();
  await expect(
    corrected.getByRole("checkbox", { name: new RegExp(`${windlass}$`, "u") }),
    "the row the person unticked, after the stop and the Continue"
  ).not.toBeChecked();
  await expect(
    corrected.getByRole("checkbox", { name: new RegExp(`${chain}$`, "u") }),
    "the row the person left ticked, after the stop and the Continue"
  ).toBeChecked();
});
