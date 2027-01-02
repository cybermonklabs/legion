/** @stack real the issue is written through the API, and the assignee chosen in Details is read
 *  back from the server and after a reload */
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { createIssue, createProject, getIssue } from "./api";
import { listOf } from "./filters";
import { gotoIssue, openDetails, phase, viewportAt } from "./issue-page";
import { assigneeTrigger } from "./issue-page-p";
import { expect, test } from "./test";

const PROJECT = "ASG";

async function seed(): Promise<string> {
  await createProject({ key: PROJECT, name: "The assignee in Details" });
  const { key } = await createIssue({
    force: true,
    project: PROJECT,
    title: "Nobody holds this issue yet",
    unassigned: true,
  });
  return key;
}

// SLOW(>=2s): the issue page loads twice at a phone's width and Details opens each time.
test("at 390 px Details' Assignee opens its list of people, and the person chosen there is the issue's assignee @phone-only", async ({
  browser,
}) => {
  await phase(browser, seed, async (page, key) => {
    await page.setViewportSize(viewportAt(390));
    await gotoIssue(page, `/issues/${key}/conversation`);
    await openDetails(page);
    const details = page.getByRole("dialog", { exact: true, name: CONTROL_LABELS.details });
    await expect(details, "Details is no dialog at 390 px").toBeVisible();
    const assignee = assigneeTrigger(page, key);
    await expect(
      assignee.getByText(CONTROL_LABELS.unassigned, { exact: true }),
      "Details' Assignee does not say that nobody holds the issue"
    ).toBeVisible();

    await assignee.click();
    const people = listOf(assignee);
    await expect(people, "Details' Assignee opened no list of people").toBeVisible();
    await people.getByRole("option", { exact: true, name: "bob" }).click();
    await expect
      .poll(async () => (await getIssue(key)).assignee, {
        message: "the choice in Details wrote no assignee",
      })
      .toBe("bob");
    await expect(
      assignee.getByText("bob", { exact: true }),
      "Details' Assignee does not name the person chosen"
    ).toBeVisible();

    await gotoIssue(page, `/issues/${key}/conversation`);
    await openDetails(page);
    await expect(
      assigneeTrigger(page, key).getByText("bob", { exact: true }),
      "a reload lost the assignee chosen in Details"
    ).toBeVisible();
  });
});
