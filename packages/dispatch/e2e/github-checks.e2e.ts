/** @stack real the checks pill is the server's evaluation of fake GitHub runs */
import { createIssue, createProject, patchIssue } from "./api";
import { type FakeGithubRepo, seedFakeGithub } from "./fake-github-helpers";
import { issueDetailsRow, openIssueDetails } from "./issue-details";
import { type Browser, expect, test } from "./test";
import { asUser } from "./users";

// The repository is used by no other spec: the server remembers which installation covers a
// repository it has read, so reusing one another spec expects to be unavailable would leak. Each
// row reads a pull request of its own, since the server keeps a GitHub answer it read for 15 s
// whatever the database reset between rows does, and a pull request one row seeded would answer
// the next row with the first row's head and title.
const repository = "acme/checks-pill";

/** Seeds pull request `number` of `repository` at `headSHA` with those runs and opens its issue. */
async function expectChecksPill(
  browser: Browser,
  number: string,
  headSHA: string,
  title: string,
  checkRuns: NonNullable<FakeGithubRepo["check_runs"]>[string],
  workflowRuns: NonNullable<FakeGithubRepo["workflow_runs"]>[string],
  checks: string
): Promise<void> {
  await seedFakeGithub({
    [repository]: {
      check_runs: { [headSHA]: checkRuns },
      contents: "read",
      installation_id: 256,
      pulls: { [number]: { head_sha: headSHA, state: "open", title } },
      pull_requests: "read",
      workflow_runs: { [headSHA]: workflowRuns },
    },
  });
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Checks pill" });
  await patchIssue(issue.key, {
    external_links: [{ kind: "github_pr", url: `https://github.com/${repository}/pull/${number}` }],
  });

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}`);
    // The issue's pull requests are a row of the sidebar (the design's 11.2, Code): each a link
    // in the row's words, its state and its checks after it.
    await openIssueDetails(page);
    const row = issueDetailsRow(page, "pull-requests");
    const link = row.getByRole("link", { name: `${repository}#${number} ${title}` });
    await expect(link).toHaveAttribute("title", `${repository}#${number}: ${title}`);
    await expect(row.getByText(/^checks: /)).toHaveText(`checks: ${checks}`);
  } finally {
    await context.close();
  }
}

// GitHub's merge reads the newest run of each check, workflow and event: a PR Title run that a
// newer PR Title run of the same event replaced no longer counts.
// @pr: Live delivery: the checks pill has to read the newest run of each check, as GitHub's own merge does.
test("the checks pill ignores a cancelled run its newer run of the same event passed @pr", async ({
  browser,
}) => {
  await expectChecksPill(
    browser,
    "7",
    "1111111111111111111111111111111111111111",
    "A re-run title check",
    [
      {
        check_suite_id: 501,
        conclusion: "cancelled",
        id: 9001,
        name: "pr-title",
        status: "completed",
      },
      { check_suite_id: 502, conclusion: "success", id: 9002, name: "lint", status: "completed" },
      {
        check_suite_id: 503,
        conclusion: "success",
        id: 9003,
        name: "pr-title",
        status: "completed",
      },
    ],
    [
      { check_suite_id: 501, event: "pull_request", id: 701, name: "PR Title" },
      { check_suite_id: 502, event: "pull_request", id: 702, name: "CI" },
      { check_suite_id: 503, event: "pull_request", id: 703, name: "PR Title" },
    ],
    "success"
  );
});

// The newest run per event: a pull_request run that failed still blocks beside a later
// pull_request_review run of the same check that passed.
test("the checks pill keeps a check that failed for one event and passed for another", async ({
  browser,
}) => {
  await expectChecksPill(
    browser,
    "8",
    "2222222222222222222222222222222222222222",
    "A title check failed on one event",
    [
      {
        check_suite_id: 601,
        conclusion: "failure",
        id: 9101,
        name: "pr-title",
        status: "completed",
      },
      {
        check_suite_id: 602,
        conclusion: "success",
        id: 9102,
        name: "pr-title",
        status: "completed",
      },
    ],
    [
      { check_suite_id: 601, event: "pull_request", id: 801, name: "PR Title" },
      { check_suite_id: 602, event: "pull_request_review", id: 802, name: "PR Title" },
    ],
    "failure"
  );
});

// GitHub evaluates a workflow job's check for a pull request only when a push, pull_request,
// pull_request_review, pull_request_target, deployment or deployment_status event started its run
// ("Checks from some workflow jobs are not evaluated"): an inline review comment's PR Title run
// that failed, or a workflow_dispatch run still queued, is not in the pull request's checks.
test("the checks pill ignores checks of events GitHub does not evaluate for a pull request", async ({
  browser,
}) => {
  await expectChecksPill(
    browser,
    "9",
    "3333333333333333333333333333333333333333",
    "A review comment check failed",
    [
      {
        check_suite_id: 701,
        conclusion: "success",
        id: 9201,
        name: "pr-title",
        status: "completed",
      },
      {
        check_suite_id: 702,
        conclusion: "failure",
        id: 9202,
        name: "pr-title",
        status: "completed",
      },
      { check_suite_id: 703, conclusion: null, id: 9203, name: "build", status: "queued" },
    ],
    [
      { check_suite_id: 701, event: "pull_request", id: 901, name: "PR Title" },
      { check_suite_id: 702, event: "pull_request_review_comment", id: 902, name: "PR Title" },
      { check_suite_id: 703, event: "workflow_dispatch", id: 903, name: "Build" },
    ],
    "success"
  );
});

// The workflow-run listing can lack a check run's suite (it lags behind the check runs, or is cut
// short). A run of no App in such a suite may be GitHub Actions', whose runs all carry one App, so
// it is its name and suite: nothing says two such suites are one workflow's runs, and the newer
// pass of one does not hide the older failure of the other.
test("the checks pill keeps a check of no App that failed in one unlisted suite beside a newer pass in another", async ({
  browser,
}) => {
  await expectChecksPill(
    browser,
    "10",
    "4444444444444444444444444444444444444444",
    "A title check of no App failed in one suite",
    [
      { check_suite_id: 1000, conclusion: "success", id: 9301, name: "lint", status: "completed" },
      {
        app_id: null,
        check_suite_id: 1001,
        conclusion: "failure",
        id: 9302,
        name: "pr-title",
        status: "completed",
      },
      {
        app_id: null,
        check_suite_id: 1002,
        conclusion: "success",
        id: 9303,
        name: "pr-title",
        status: "completed",
      },
    ],
    [{ check_suite_id: 1000, event: "pull_request", id: 1100, name: "CI" }],
    "failure"
  );
});

// Every GitHub Actions run carries one App, the fake's default, so two unlisted Actions suites are
// two checks only by their suites.
test("the checks pill keeps a GitHub Actions check that failed in one unlisted suite beside a newer pass in another", async ({
  browser,
}) => {
  await expectChecksPill(
    browser,
    "11",
    "5555555555555555555555555555555555555555",
    "A GitHub Actions title check failed in one suite",
    [
      { check_suite_id: 1010, conclusion: "success", id: 9401, name: "lint", status: "completed" },
      {
        check_suite_id: 1011,
        conclusion: "failure",
        id: 9402,
        name: "pr-title",
        status: "completed",
      },
      {
        check_suite_id: 1012,
        conclusion: "success",
        id: 9403,
        name: "pr-title",
        status: "completed",
      },
    ],
    [{ check_suite_id: 1010, event: "pull_request", id: 1200, name: "CI" }],
    "failure"
  );
});
