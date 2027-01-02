/** @stack real A hand-off to Legion that names no change, which the real server's planner reads with
 *  the stand-in decision model: it asks which changes to make, gives no plan and changes nothing. */
import { createIssue, createProject, getIssue, patchIssue } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { ask, bar, needsStandIns, openBar } from "./going-plan-helpers";
import { expect, test } from "./test";

test("Hand it to Legion alone asks which changes to make, gives no plan and changes nothing", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "COMET", name: "Comets" });
  const issue = await createIssue({ project: "COMET", title: "Catalogue the comets" });
  await patchIssue(issue.key, { status: "backlog" });
  await setDecisions({ picks: { route: "PATCH /api/v2/issues/{key}", wants: "do" }, yes: [] });
  await page.goto(`/issues/${issue.key}`);
  await openBar(page);
  await ask(page, `Hand ${issue.key} to Legion`);

  const run = bar(page).getByTestId("plan-run");
  await expect(run.locator("[data-plan-answer]"), "the question the bar asks").toContainText(
    "What should change"
  );
  await expect(
    run.getByRole("region", { name: "Plan" }),
    "no plan for words that name no change"
  ).toHaveCount(0);
  const after = await getIssue(issue.key);
  expect(after.labels, "the issue's labels after the question").toEqual([]);
  expect(after.status, "the issue's status after the question").toBe("backlog");
});
