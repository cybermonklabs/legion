/** The rows of a run on a named data shape (`DISPATCH_E2E_SHAPE`, e2e/harness-shape.ts): each
 *  stack's server starts on a new clone of the shape's template, which `dispatch-seed` made, and
 *  no row resets it.
 *
 *  The first row reads the subject issue's comments, the shape's count, and adds one; the second
 *  reads one more, so no row between them reset the data. Run twice against one Postgres server
 *  that outlives both runs (`DATABASE_URL`), the second run's first row reads the shape's count
 *  again, so its clone replaced the database the first run wrote. The third signs alice in on the
 *  shape's data and opens the subject issue, and the fourth reads the shape's roster, which the
 *  harness loaded into the fake Envoy after its preflight emptied it.
 *
 *  Every row is skipped in a run that names no shape, which is every run of the pull-request and
 *  full lanes, so they spend no time on it.
 *
 *  @stack real the database a clone of the shape's template restored and the server's own answers
 *  read from it, which no recording gives
 */

import { createComment, devSignInPath, getIssue, listComments } from "./api";
import { shapeSubjects } from "./harness-shape";
import { namedShape } from "./shape-names";
import { type ShapeCounts, shapeNamed } from "./shapes";
import { expect, type Page, test } from "./test";

const shape = namedShape();

/** Opens the page of the shape's subject issue, A, which the stack's subjects file names, and
 *  waits for its title, which the API names. */
async function openSubjectIssue(page: Page): Promise<string> {
  const issue = shapeSubjects().subject_issue;
  if (issue === "") throw new Error(`the shape ${shape} holds no subject issue to open`);
  await page.goto(`/issues/${issue}`);
  const { title } = await getIssue(issue);
  await expect(
    page.getByTestId("issue-header").getByRole("heading", { level: 1, name: title })
  ).toBeVisible();
  return issue;
}

/** The counts of the run's shape. */
function shapeCounts(): ShapeCounts {
  if (shape === undefined) throw new Error("the rows run only with DISPATCH_E2E_SHAPE");
  return shapeNamed(shape);
}

// SLOW(>=2s): each row opens the page of the shape's subject issue, which draws every comment and
// ask of it (1.7 s to 5.0 s a row at `ci` in an issue pod), and the roster row reads a roster the
// server copies from the fake Envoy at most every 5 s (`routeRosterTTL`,
// internal/dispatch/api/agents.go), after the preflight emptied and refilled the listener.
test.describe("a run on a shape", () => {
  // The second row reads the comment the first wrote, which is the whole of what it proves, so
  // the rows run in order, in one worker, and a first row that fails skips the rest.
  test.describe.configure({ mode: "serial" });
  test.skip(shape === undefined, "runs only with DISPATCH_E2E_SHAPE");

  test("the run starts on the shape's data, and a row adds a comment", async ({ page }) => {
    const issue = await openSubjectIssue(page);
    expect((await listComments(issue)).length).toBe(shapeCounts().subject_issue.comments);
    await createComment(issue, { body: "A comment a restore row adds to the shape's data." });
  });

  test("no row reset the data", async ({ page }) => {
    const issue = await openSubjectIssue(page);
    expect((await listComments(issue)).length).toBe(shapeCounts().subject_issue.comments + 1);
  });

  test("alice signs in on the shape and opens the subject issue", async ({ page }) => {
    // The sign-in the default context carries is dropped, so the page signs in itself, through
    // the dev sign-in route, on the shape's data.
    await page.context().clearCookies();
    const signIn = await page.request.get(devSignInPath("alice"), { maxRedirects: 0 });
    expect(signIn.status()).toBe(302);
    await openSubjectIssue(page);
  });

  test("the roster is the shape's", async ({ page }) => {
    await openSubjectIssue(page);
    const rosterAgents = shapeCounts().roster_agents;
    await expect
      .poll(async () => {
        const answer = await page.request.get("/api/v2/agents?limit=1");
        const read: unknown = await answer.json();
        return typeof read === "object" && read !== null && "total" in read
          ? read.total
          : `${answer.status()} ${JSON.stringify(read)}`;
      })
      .toBe(rosterAgents);
  });
});
