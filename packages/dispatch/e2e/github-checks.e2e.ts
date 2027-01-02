/** @stack real the checks pill is the server's evaluation of fake GitHub runs */
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { createIssue, createProject, patchIssue } from "./api";
import { type FakeGithubRepo, seedFakeGithub } from "./fake-github-helpers";
import { gotoIssue, openDetails } from "./issue-page";
import { detailsRow } from "./issue-page-h";
import { type Browser, expect, test } from "./test";
import { asUser } from "./users";

const repository = "acme/checks-pill";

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
    await gotoIssue(page, `/issues/${issue.key}`);
    await openDetails(page);
    const link = detailsRow(page, PROPERTY_LABELS.pull_request).getByRole("link", {
      name: `${repository}#${number} ${title}`,
    });
    await expect(link).toBeVisible();
    await expect(link.getByText(/^checks: /)).toHaveText(`checks: ${checks}`);
  } finally {
    await context.close();
  }
}

test("the checks pill ignores a cancelled run its newer run of the same event passed", async ({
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
      {
        check_suite_id: 501,
        event: "pull_request",
        id: 701,
        path: ".github/workflows/pr-title.yml",
      },
      { check_suite_id: 502, event: "pull_request", id: 702, path: ".github/workflows/ci.yml" },
      {
        check_suite_id: 503,
        event: "pull_request",
        id: 703,
        path: ".github/workflows/pr-title.yml",
      },
    ],
    "success"
  );
});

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
      {
        check_suite_id: 601,
        event: "pull_request",
        id: 801,
        path: ".github/workflows/pr-title.yml",
      },
      {
        check_suite_id: 602,
        event: "pull_request_review",
        id: 802,
        path: ".github/workflows/pr-title.yml",
      },
    ],
    "failure"
  );
});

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
      {
        check_suite_id: 701,
        event: "pull_request",
        id: 901,
        path: ".github/workflows/pr-title.yml",
      },
      {
        check_suite_id: 702,
        event: "pull_request_review_comment",
        id: 902,
        path: ".github/workflows/pr-title.yml",
      },
      {
        check_suite_id: 703,
        event: "workflow_dispatch",
        id: 903,
        path: ".github/workflows/build.yml",
      },
    ],
    "success"
  );
});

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
    [{ check_suite_id: 1000, event: "pull_request", id: 1100, path: ".github/workflows/ci.yml" }],
    "failure"
  );
});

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
    [{ check_suite_id: 1010, event: "pull_request", id: 1200, path: ".github/workflows/ci.yml" }],
    "failure"
  );
});
