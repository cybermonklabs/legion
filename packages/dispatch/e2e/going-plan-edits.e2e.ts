/** @stack real A value a person edits on a plan row before Approve is the value the real server's
 *  planner lands, on a wide page and on a phone, with stand-ins for its two models. */
import { createIssue, createProject, patchIssue } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { ask, bar, needsStandIns, openBar, planRow, priorityOf } from "./going-plan-helpers";
import { expect, type Locator, type Page, test } from "./test";

function reviewSent(page: Page): Promise<unknown> {
  return page
    .waitForRequest(
      (request) =>
        request.method() === "PUT" && /\/plan-review$/u.test(new URL(request.url()).pathname)
    )
    .then((request): unknown => request.postDataJSON());
}

async function planOne(
  page: Page,
  project: string,
  title: string
): Promise<{ readonly key: string; readonly plan: Locator }> {
  await createProject({ key: project, name: title });
  const key = (await createIssue({ project, title })).key;
  await patchIssue(key, { priority: 3 });
  await setDecisions({ picks: { "priority:*": "1" }, yes: ["op:priority"] });

  await page.goto(`/projects/${project}/issues`);
  await expect(
    page.getByRole("main").getByRole("link", { name: new RegExp(title, "u") }),
    "the issue in the page's list, not the project of the same name in the rail"
  ).toBeVisible();
  await openBar(page);
  await ask(page, `set ${key} to P1`);
  const plan = bar(page).getByRole("region", { name: "Plan" }).last();
  await expect(plan.getByRole("checkbox"), "a tick for the one row").toHaveCount(1);
  await expect(
    planRow(plan, key),
    "the row's priority now and the one the plan gives it"
  ).toContainText(/Priority\s*P3\s*→\s*P1/u);
  return { key, plan };
}

async function landsEdited(page: Page, key: string, plan: Locator, lane: 0 | 2): Promise<void> {
  await expect(
    planRow(plan, key),
    "the row's priority now and the one the person edited it to"
  ).toContainText(new RegExp(`Priority\\s*P3\\s*→\\s*P${lane}`, "u"));
  const sent = reviewSent(page);
  const approve = plan.getByRole("button", { name: "Approve 1 change" });
  await expect(approve, "Approve once the edited plan can be read").toBeEnabled();
  await approve.click();
  expect(await sent, "the approval names the value the person edited").toMatchObject({
    rows: [{ row: 0, tick: true, values: { priority: lane } }],
  });
  await expect(
    bar(page).getByTestId("plan-run").locator("[data-plan-foot]").last(),
    "the foot once the edited plan landed"
  ).toContainText("Made 1 change");
  expect(await priorityOf(key), "the priority the edited row gave the issue").toBe(lane);
}

test("a priority edited on a plan row before Approve is the priority that lands", async ({
  page,
}) => {
  needsStandIns();
  const { key, plan } = await planOne(page, "KEEL", "Keel bolt survey");
  const row = planRow(plan, key);
  const edit = row.getByRole("button", { name: "Edit the values of row 1" });
  await edit.click();
  await expect(edit, "Edit once the row's editors are open").toHaveAttribute(
    "aria-expanded",
    "true"
  );
  const priority = row.getByRole("combobox", { name: "Priority" });
  await expect(priority, "the editor holds the value the plan proposes").toContainText("P1");
  await priority.click();
  await page.getByRole("option", { exact: true, name: "P2" }).click();
  await expect(priority, "the editor after the pick").toContainText("P2");
  await landsEdited(page, key, plan, 2);
});

test("on a phone a priority tapped on a plan row before Approve is the priority that lands @phone-only", async ({
  page,
}) => {
  needsStandIns();
  const { key, plan } = await planOne(page, "MAST", "Mast step corrosion");
  const row = planRow(plan, key);
  await row.getByRole("button", { name: "Edit the values of row 1" }).tap();
  const priority = row.getByRole("combobox", { name: "Priority" });
  await expect(priority, "the editor holds the value the plan proposes").toContainText("P1");
  await priority.tap();
  await page.getByRole("option", { exact: true, name: "P0" }).tap();
  await expect(priority, "the editor after the tap").toContainText("P0");
  await landsEdited(page, key, plan, 0);
});
