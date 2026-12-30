/** @stack real What a person ticked and unticked on the real server's planner, through a correction
 *  that proposes another value and through a second correction typed while the first is planned. */
import { createIssue, createProject, patchIssue } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import {
  ask,
  bar,
  box,
  needsStandIns,
  openBar,
  planRow,
  priorityOf,
  runStart,
  typeRequest,
  untick,
} from "./going-plan-helpers";
import { expect, test } from "./test";

test("a correction that proposes another value for an unticked change draws it ticked", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "SAIL", name: "Sails" });
  const jib = (await createIssue({ project: "SAIL", title: "Jib sheet wear" })).key;
  await patchIssue(jib, { priority: 3 });
  await setDecisions({ picks: { "priority:*": "1" }, yes: ["op:priority"] });

  await page.goto("/projects/SAIL/issues");
  await expect(page.getByRole("link", { name: /Jib sheet wear/u })).toBeVisible();
  await openBar(page);
  await ask(page, `set ${jib} to P1`);
  const plan = bar(page).getByRole("region", { name: "Plan" }).last();
  const tick = plan.getByRole("checkbox").first();
  await expect(plan.getByRole("checkbox"), "a tick for the one row").toHaveCount(1);
  await expect(
    planRow(plan, jib),
    "the row's priority now and the one the plan gives it"
  ).toContainText(/Priority\s*P3\s*→\s*P1/u);
  await untick(plan, tick);

  await setDecisions({ picks: { "priority:*": "2" }, yes: ["op:priority"] });
  await ask(page, `make ${jib} P2 instead`);
  const corrected = bar(page).getByRole("region", { name: "Plan" }).last();
  await expect(
    planRow(corrected, jib),
    "the row the correction proposes, with the value it now gives"
  ).toContainText(/Priority\s*P3\s*→\s*P2/u);
  await expect(
    corrected.getByRole("checkbox").first(),
    "the row of a correction that proposes another value than the one the person unticked"
  ).toBeChecked();

  const approve = corrected.getByRole("button", { name: "Approve 1 change" });
  await expect(approve, "Approve once the corrected plan can be read").toBeEnabled();
  await approve.click();
  await expect(
    bar(page).getByTestId("plan-run").locator("[data-plan-foot]").last(),
    "the foot once the corrected plan landed"
  ).toContainText("Made 1 change");
  expect(await priorityOf(jib), "the priority the correction gave the issue").toBe(2);
});

test("an untick lives through a second correction typed while the first is planned", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "HELM", name: "Helm" });
  const wheel = (await createIssue({ project: "HELM", title: "Wheel bearing" })).key;
  const tiller = (await createIssue({ project: "HELM", title: "Tiller arm" })).key;
  const quadrant = (await createIssue({ project: "HELM", title: "Quadrant chain" })).key;
  await setDecisions({ picks: { "priority:*": "1" }, yes: ["op:priority"] });

  await page.goto("/projects/HELM/issues");
  await expect(page.getByRole("link", { name: /Quadrant chain/u })).toBeVisible();
  await openBar(page);
  await ask(page, `set ${wheel} and ${tiller} to P1`);
  const plan = bar(page).getByRole("region", { name: "Plan" }).last();
  await expect(plan.getByRole("checkbox"), "a tick for each of the two rows").toHaveCount(2);
  await untick(plan, plan.getByRole("checkbox", { name: new RegExp(`${tiller}$`, "u") }));

  const first = runStart(page);
  const second = runStart(page);
  await typeRequest(page, `also set ${quadrant} to P1`);
  await page.keyboard.press("Enter");
  await box(page).fill(`and keep ${tiller} as it is`);
  await page.keyboard.press("Enter");
  expect(await first, "the run of the first correction").toEqual(expect.any(String));
  expect(await second, "the run of the second correction").toEqual(expect.any(String));

  const corrected = bar(page).getByRole("region", { name: "Plan" }).last();
  await expect(planRow(corrected, quadrant), "the row the first correction added").toBeVisible();
  await expect(
    corrected.getByRole("checkbox", { name: new RegExp(`${tiller}$`, "u") }),
    "the row the person unticked, after two corrections in a row"
  ).not.toBeChecked();
  await expect(
    corrected.getByRole("checkbox", { name: new RegExp(`${wheel}$`, "u") }),
    "the row the person left ticked, after two corrections in a row"
  ).toBeChecked();
});
