/** @stack real A hand-off to Legion that the real server's planner makes from typed judgments, with
 *  stand-ins for its two models: the label and the status that the words name and no other row,
 *  made as the person. */
import { createIssue, createProject, getIssue, getIssueEvents, patchIssue } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { ask, bar, needsStandIns, openBar } from "./going-plan-helpers";
import { expect, test } from "./test";

test("Hand it to Legion with a label and a status gives those two rows and no other, and one approval makes both as the person", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "NEBULA", name: "Nebulae" });
  const issue = await createIssue({ project: "NEBULA", title: "Catalogue the nebulae" });
  await patchIssue(issue.key, { status: "backlog" });
  expect((await getIssue(issue.key)).status, "the issue before the hand-off").toBe("backlog");
  const seen = Math.max(0, ...(await getIssueEvents(issue.key)).map((event) => event.seq));
  await setDecisions({
    picks: { [`status:${issue.key}`]: "todo", [`word:${issue.key}`]: "legion" },
    yes: ["op:label_add", "op:status"],
  });
  await page.goto(`/issues/${issue.key}`);
  await openBar(page);
  await ask(page, `Hand ${issue.key} to Legion: add the label legion and set it to todo`);

  const plan = bar(page).getByRole("region", { name: "Plan" });
  const rows = plan.locator("[data-plan-row]");
  await expect(rows, "the plan's rows: the label and the status alone").toHaveCount(2);
  await expect(rows.filter({ hasText: "legion" }), "the label's row").toHaveCount(1);
  await expect(rows.filter({ hasText: /to ?do/iu }), "the status's row").toHaveCount(1);
  await plan.getByRole("button", { name: "Approve 2 changes" }).click();
  await expect(
    bar(page).getByTestId("plan-run").locator("[data-plan-foot]"),
    "the foot once both changes were made"
  ).toContainText("Made 2 changes");

  const after = await getIssue(issue.key);
  expect(after.labels, "the issue's labels after the approval").toEqual(["legion"]);
  expect(after.status, "the issue's status after the approval").toBe("todo");
  const updates = (await getIssueEvents(issue.key)).filter(
    (event) => event.seq > seen && event.type === "issue.updated"
  );
  expect(
    updates.flatMap((event) =>
      event.type === "issue.updated" ? (event.payload.changed ?? []) : []
    ),
    "the fields the approval changed"
  ).toEqual(expect.arrayContaining(["labels", "status"]));
  expect(
    updates.map((event) => ({ id: event.actor.id, kind: event.actor.kind })),
    "the actor of each change"
  ).toEqual(updates.map(() => ({ id: "alice", kind: "user" })));
});
