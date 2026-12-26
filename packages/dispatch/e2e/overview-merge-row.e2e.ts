/** @stack real the Overview's merge rows come from the server's own pass over pull_request_heads,
 *  and the null this row proves is one only a real response carries: a merge row leaves
 *  OpenByReason unset and Go encodes a nil slice as null, which no hand-made object reproduces
 *  unless its author already knows to write it */
import { createIssue, createProject } from "./api";
import { PULL_REQUEST_REPOSITORY, writePullRequestHead } from "./pull-request-heads";
import { expect, test } from "./test";
import { asUser } from "./users";

test("the Overview draws a merged pull request's issue row without throwing", async ({
  browser,
}) => {
  const project = "OVR";
  await createProject({ key: project, name: "Overview" });
  const issue = (await createIssue({ project, title: "A tree that merged" })).key;
  // The row the page must survive: merged, so the server reports it under rows, and with no
  // open pull request of its own, so its openByReason arrives as null rather than as [].
  await writePullRequestHead({
    event: new Date(Date.now() - 60_000).toISOString(),
    issue,
    number: 4201,
    state: "merged",
    url: `https://github.com/${PULL_REQUEST_REPOSITORY}/pull/4201`,
  });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    // Any uncaught exception fails the row, whatever else the page manages to draw: the fault
    // this proves showed as a thrown TypeError, not as a missing element.
    const thrown: string[] = [];
    page.on("pageerror", (error) => thrown.push(error.message));

    await page.goto(`/overview?project=${project}`);
    await expect(page.getByRole("region", { name: "Overview" })).toBeVisible();

    const row = page.locator(`[data-issue-row="${issue}"]`);
    // The guard: without this row the page never reached the null, and a pass would say
    // nothing. It fails naming what the response carried instead.
    await expect(
      row,
      `the Overview carried no merge row for ${issue}, so this row proved nothing about the ` +
        "null a merge row's openByReason arrives as"
    ).toBeVisible();
    await expect(row).toContainText("1 merged pull request");

    expect(thrown).toEqual([]);
  } finally {
    await alice.close();
  }
});
