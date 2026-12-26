/** @stack real the Overview selects issues from the worker's published rows and reads merge
 *  heads live. Go encodes a merge row's unset OpenByReason slice as JSON null. */
import { createIssue, createProject } from "./api";
import { sql } from "./psql";
import { PULL_REQUEST_REPOSITORY, writePullRequestHead } from "./pull-request-heads";
import { sqlLiteral } from "./seed";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): wait for the Overview worker to publish the issue created by this row.
test("the Overview draws a merged pull request's issue row without throwing", async ({
  browser,
}) => {
  const project = "OVR";
  await createProject({ key: project, name: "Overview" });
  const issue = (await createIssue({ project, title: "A tree that merged" })).key;
  // The row the page must survive: merged, so the server reports it under rows, and with no
  // open pull request of its own, so its openByReason arrives as null rather than as [].
  const mergedAt = new Date(Date.now() - 60_000).toISOString();
  await writePullRequestHead({
    event: mergedAt,
    issue,
    mergedAt,
    number: 4201,
    state: "merged",
    url: `https://github.com/${PULL_REQUEST_REPOSITORY}/pull/4201`,
  });
  const published = `select exists (select from activity_overview_issue where issue_key = ${sqlLiteral(issue)})`;
  await expect
    .poll(() => sql(published), { message: `the Overview worker never published ${issue}` })
    .toBe("t");

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    // Any uncaught exception fails the row, whatever else the page manages to draw: the fault
    // this proves showed as a thrown TypeError, not as a missing element.
    const thrown: string[] = [];
    page.on("pageerror", (error) => thrown.push(error.message));

    const rendered = Promise.race([
      expect(page.getByRole("region", { name: "Overview" })).toBeVisible(),
      page.waitForEvent("pageerror").then((error) => {
        throw error;
      }),
      page
        .waitForEvent("console", {
          predicate: (message) =>
            message.type() === "error" &&
            message.text().startsWith("Dispatch: this page failed to render"),
        })
        .then((message) => {
          throw new Error(message.text());
        }),
    ]);
    const [response] = await Promise.all([
      page.waitForResponse((answer) => new URL(answer.url()).pathname === "/api/v2/overview"),
      page.goto(`/overview?project=${project}`),
      rendered,
    ]);

    const row = page.locator(`[data-issue-row="${issue}"]`);
    // The guard: without this row the page never reached the null, and a pass would say
    // nothing. It fails naming what the response carried instead.
    await expect(
      row,
      `the Overview carried no merge row for ${issue}, so this row proved nothing about the ` +
        "null a merge row's openByReason arrives as"
    ).toBeVisible();
    await expect(row).toContainText("1 merged pull request");
    expect((await response.json()).rows).toContainEqual(
      expect.objectContaining({ key: issue, merges: 1, openByReason: null })
    );

    expect(thrown).toEqual([]);
  } finally {
    await alice.close();
  }
});
