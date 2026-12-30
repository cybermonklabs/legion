/** @stack real The command bar hands an issue to Legion with the changes its words name, on the real
 *  server's planner with a stand-in decision model: the plan holds those rows and no other, a
 *  hand-off that names no change is asked about, and the approved changes are the person's own. */
import { changeIssueStatus, createIssue, createProject, getIssue, getIssueEvents } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import {
  bar,
  box,
  closeBar,
  needsStandIns,
  openBar,
  planRow,
  runStart,
} from "./going-plan-helpers";
import { expect, type Page, test } from "./test";

async function doRun(page: Page, words: string): Promise<void> {
  await box(page).fill(words);
  const doRow = bar(page).locator("#search-option-do");
  await expect(doRow, `the Do row for “${words}”`).toBeVisible();
  const started = runStart(page);
  await doRow.click();
  expect(await started, `the run the bar started for “${words}”`).toEqual(expect.any(String));
}

test("a hand-off to Legion is the label and the status its words name, made as the person", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "CORE", name: "Core" });
  const key = (await createIssue({ project: "CORE", title: "Survey the harbour wall" })).key;
  await changeIssueStatus(key, { status: "backlog" });
  const before = await getIssue(key);
  expect(before.status, "the issue before the hand-off").toBe("backlog");
  expect(before.labels ?? [], "the issue's labels before the hand-off").not.toContain("legion");

  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Survey the harbour wall/u })).toBeVisible();
  await openBar(page);

  await setDecisions({ picks: {}, yes: [] });
  await doRun(page, `Hand ${key} to Legion`);
  await expect(bar(page), "the question about which changes the hand-off makes").toContainText(
    "What should change, and on which issue?"
  );
  await expect(
    bar(page).getByRole("region", { name: "Plan" }),
    "no plan for a hand-off that names no change"
  ).toHaveCount(0);

  await closeBar(page);
  await openBar(page);
  await setDecisions({
    picks: { [`status:${key}`]: "todo" },
    yes: ["op:label_add", "op:status", `add:${key}:legion`],
  });
  await doRun(page, `Hand ${key} to Legion: add the label legion and set it to todo`);
  const plan = bar(page).getByRole("region", { name: "Plan" });
  await expect(plan.getByRole("checkbox"), "a tick for each change the words name").toHaveCount(2);
  await expect(plan.locator("[data-plan-row]"), "no row beside the two changes").toHaveCount(2);
  await expect(
    plan.getByRole("checkbox", { name: `Set the status of “Survey the harbour wall” ${key}` }),
    "the row that sets the status"
  ).toBeChecked();
  await expect(
    planRow(plan, key).filter({ hasText: "Set the status of" }),
    "the status now and the one the plan gives"
  ).toContainText(/Status\s*Backlog\s*→\s*Todo/u);
  await expect(
    planRow(plan, key).filter({ hasNotText: "Set the status of" }),
    "the other row, which adds the label"
  ).toContainText("legion");
  const seen = (await getIssueEvents(key, { limit: 200 })).reduce(
    (last, event) => Math.max(last, event.seq),
    0
  );

  const approve = plan.getByRole("button", { name: "Approve 2 changes" });
  await expect(approve, "Approve once the plan can be read").toBeEnabled();
  await approve.click();
  await expect(
    bar(page).getByTestId("plan-run").last().locator("[data-plan-foot]"),
    "the foot once both changes landed"
  ).toContainText("Made 2 changes");

  const after = await getIssue(key);
  expect(after.labels ?? [], "the issue's labels after the hand-off").toContain("legion");
  expect(after.status, "the issue's status after the hand-off").toBe("todo");
  const made = (await getIssueEvents(key, { limit: 200 })).filter((event) => event.seq > seen);
  expect(made.length, "the events the approved changes wrote").toBeGreaterThan(0);
  expect(
    made.map((event) => `${event.type} by ${event.actor.kind}:${event.actor.id}`),
    "each change of the hand-off made as the person who approved it"
  ).toEqual(made.map((event) => `${event.type} by user:alice`));
  const said = JSON.stringify(made.map((event) => event.payload));
  expect(said, "an event that adds the label").toContain("legion");
  expect(said, "an event that sets the status").toContain("todo");
});
