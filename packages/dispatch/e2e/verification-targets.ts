// The implementation of verification.e2e.ts's row "target checks show their current head and
// provenance": the target and selection reports it stores as Dispatch's report routes store them,
// its Verification document, the hook that puts the target selectors back at the schema the store
// ships, and the row's body. verification.e2e.ts registers the row and runs the hook before and
// after it.
import type { IssueCheckResults } from "@legion/contracts";

import { createIssueArtifact, recordCheckResult } from "./api";
import {
  builtSchemaVersion,
  makeStagedCheckAttributesCreatable,
  restoreStagedCheckAttributes,
  servedCheckAttributesCreatableSince,
  shippedCheckAttributesCreatableSince,
} from "./block-schema";
import { holdFirstRequest } from "./editor";
import { expectTimeout } from "./expect-timeout";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { type Browser, expect, type TestInfo } from "./test";
import { asUser } from "./users";
import {
  firstHead,
  repository,
  secondHead,
  seedIssue,
  seedPullRequestHead,
  tester,
} from "./verification";

/** The Bazel test targets the checks of the row below name, one for each way a target's pass is
 *  found: it ran at the head, Bazel reused it from the local cache or the remote one, or the
 *  selection did not select it and a base commit holds its pass. */
const listTest = "//widgets:list_test";
const cacheTest = "//widgets:cache_test";
const remoteTest = "//widgets:remote_test";
const baseTest = "//widgets:base_test";

/** The two commits the base walk of `baseTest` passes through from the first head: the base the
 *  selection at that head compared it with, and that base's own selection base, where the target
 *  ran and passed. */
const selectionBase = "8".repeat(40);
const terminalSource = "9".repeat(40);

/** The display name of the CI job every target report below came from, as Dispatch stores it
 *  from the check run that verified the report. */
const reportingJob = "unit-tests / bazel";

/** The GitHub page of the job whose check run is `checkRun`, as Dispatch stores it from that
 *  check run. */
function jobPage(checkRun: number): string {
  return `https://github.com/${repository}/actions/runs/40/job/${checkRun}`;
}

/** The identity Dispatch takes from a verified run and its check run, and stores as a report's
 *  header (`citarget.Header`, internal/dispatch/citarget/outcome.go), for a report of `commit`
 *  from the job `job`, named `jobName`, whose check run is `checkRun`. */
function reportHeader(commit: string, checkRun: number, job: string, jobName: string) {
  return {
    check_run_id: checkRun,
    commit,
    configuration: "",
    event_name: "pull_request",
    id: "",
    invocation: `e2e-invocation-${checkRun}`,
    job,
    job_name: jobName,
    job_url: jobPage(checkRun),
    job_workflow: ".github/workflows/ci-job-test.yaml",
    ref: "refs/pull/7/merge",
    repository,
    run_attempt: 1,
    run_id: 40,
    tested_tree: `${commit.slice(0, -1)}f`,
    unit: "widgets/unit",
  };
}

/**
 * The statement that stores one target report as `POST /api/v1/projects/{key}/ci-targets` stores
 * a verified CI job's (`appendCITargetReport`, internal/dispatch/api/ci_target_reports.go): its
 * header and the target's row, with the target's Bazel records (`citarget.Record`) and its
 * completed summary (`citarget.Summary`), in one statement, as the route writes them in one
 * transaction. The harness has no way to that route: it takes a report only under a GitHub
 * Actions token GitHub's issuer signed, or a CI run's broker token. The report holds one run and
 * one shard of the target, Bazel's first attempt, in the plain configuration.
 */
function targetReport(report: {
  readonly cases: readonly { readonly name: string; readonly status: "fail" | "pass" | "skip" }[];
  readonly checkRun: number;
  readonly commit: string;
  readonly execution: "executed" | "reused-local" | "reused-remote";
  readonly status: "FAILED" | "PASSED";
  readonly target: string;
}): string {
  const header = reportHeader(report.commit, report.checkRun, "bazel", reportingJob);
  const configuration = { id: "k8-fastbuild" };
  const records = [
    {
      cases: report.cases,
      execution: report.execution,
      id: { attempt: 1, configuration, label: report.target, run: 1, shard: 1 },
      status: report.status,
      tags: [],
    },
  ];
  const summaries = [
    {
      configuration: configuration.id,
      label: report.target,
      runs: 1,
      shards: 1,
      status: report.status,
      total: 1,
    },
  ];
  return `WITH report AS (
      INSERT INTO ci_target_reports (project_key, repository, commit_sha, job, unit,
          bazel_configuration, run_id, run_attempt, check_run_id, invocation, header)
        VALUES ('VER', ${sqlLiteral(repository)}, ${sqlLiteral(report.commit)}, ${sqlLiteral(header.job)},
          ${sqlLiteral(header.unit)}, '', ${header.run_id}, ${header.run_attempt}, ${header.check_run_id},
          ${sqlLiteral(header.invocation)}, ${sqlLiteral(JSON.stringify(header))}::jsonb)
        RETURNING id)
    INSERT INTO ci_target_rows (report_id, target, records, summaries)
      SELECT id, ${sqlLiteral(report.target)}, ${sqlLiteral(JSON.stringify(records))}::jsonb,
        ${sqlLiteral(JSON.stringify(summaries))}::jsonb FROM report`;
}

/**
 * The statement that stores one selection report as `POST /api/v1/projects/{key}/ci-selections`
 * stores the selection job's (`appendCISelection`): its header, and a row for each target of the
 * universe it selected from, in one statement. Of the four targets, the change at `commit`
 * selected all but `baseTest`, which it compared with `base`.
 */
function selectionReport(commit: string, base: string, checkRun: number): string {
  const header = {
    ...reportHeader(commit, checkRun, "changes", "changes"),
    job_workflow: ".github/workflows/ci.yaml",
    unit: "",
    invocation: "",
  };
  const universe = [listTest, cacheTest, remoteTest, baseTest]
    .map((target) => `(${sqlLiteral(target)}, ${target !== baseTest})`)
    .join(", ");
  return `WITH report AS (
      INSERT INTO ci_selection_reports (project_key, repository, commit_sha, base_sha,
          bazel_configuration, header)
        VALUES ('VER', ${sqlLiteral(repository)}, ${sqlLiteral(commit)}, ${sqlLiteral(base)}, '',
          ${sqlLiteral(JSON.stringify(header))}::jsonb)
        RETURNING id)
    INSERT INTO ci_selection_rows (report_id, target, selected, tags)
      SELECT report.id, universe.target, universe.selected, '[]'::jsonb
        FROM report, (VALUES ${universe}) AS universe(target, selected)`;
}

/** The Verification document of the row below: a check for each of the four targets, the list's
 *  and the cache's naming a test case of it too, and `c-run`, a check a role runs, whose recorded
 *  results move the pull request's head. */
function targetChecksDocument(issueKey: string): string {
  const serves = `dispatch://${issueKey}/spec#b-r1`;
  return `How ${issueKey} is proved.

:::check{#c-exec serves="${serves}" surface="cli" ci_target="${listTest}" ci_test="TestList" negative_control="Break the list and its test fails."}
The list draws every widget.
:::

:::check{#c-local serves="${serves}" surface="cli" ci_target="${cacheTest}" ci_test="TestCache" negative_control="Break the cache and its test fails."}
The cache keeps each widget it was given.
:::

:::check{#c-remote serves="${serves}" surface="cli" ci_target="${remoteTest}" negative_control="Break the remote store and its test fails."}
The remote store answers for each widget.
:::

:::check{#c-base serves="${serves}" surface="cli" ci_target="${baseTest}" negative_control="Break the base layout and its test fails."}
The base layout holds each widget in place.
:::

:::check{#c-run serves="dispatch://${issueKey}/spec#b-r2" surface="cli" run="bun test web/src" negative_control="Move the head and this run is left behind."}
A run of the suite at a head of the pull request.
:::
`;
}

/** Records the tester's pass of `c-run` at `commit`. Its record route reads through to the fake
 *  GitHub for the pull request `commit` heads and stores that head, as a push does, and the
 *  result's event tells each open page of the issue to read its results again. */
async function recordRunAt(issueKey: string, commit: string): Promise<void> {
  await recordCheckResult(
    issueKey,
    {
      check: "c-run",
      commit,
      negative_control: "Moved the head and the run was left behind.",
      observed: "41 passed",
      role: "tester",
      verdict: "pass",
    },
    tester
  );
}

/** Puts the target selectors of a check back at the creatable_since the store ships them with,
 *  and waits until the server serves them so. The row below has the store create them
 *  (`makeStagedCheckAttributesCreatable`), and the reset keeps the schema's own nodes
 *  (e2e/seed.ts), so verification.e2e.ts does this before and after it: a row that failed before
 *  its end must not leave the next one on another schema. */
export async function shipStagedCheckAttributes(): Promise<void> {
  await restoreStagedCheckAttributes();
  await expect
    .poll(() => servedCheckAttributesCreatableSince())
    .toEqual(shippedCheckAttributesCreatableSince());
}

/** The body of the row "target checks show their current head and provenance". */
export async function targetChecksRow(browser: Browser, testInfo: TestInfo): Promise<void> {
  const issue = await seedIssue("Target checks", firstHead);
  // This build reads ci_target, ci_test and ci_config and creates them only from the next block
  // schema version (blocks.json), so the store creates them first, and the document is written
  // once the server serves that.
  await makeStagedCheckAttributesCreatable();
  await expect
    .poll(() => servedCheckAttributesCreatableSince())
    .toEqual({
      ci_config: builtSchemaVersion,
      ci_target: builtSchemaVersion,
      ci_test: builtSchemaVersion,
    });
  await createIssueArtifact(issue.key, {
    content: targetChecksDocument(issue.key),
    name: "verification.md",
  });
  await recordRunAt(issue.key, firstHead);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/verification`);
    const checks = page.getByTestId("verification-check");
    await expect(checks).toHaveCount(5);
    const listed = checks.filter({ hasText: "The list draws every widget." });
    const cached = checks.filter({ hasText: "The cache keeps each widget it was given." });
    const remote = checks.filter({ hasText: "The remote store answers for each widget." });
    const based = checks.filter({ hasText: "The base layout holds each widget in place." });

    // No report at the head: no pass, the target and its case named as a target, not a CI job,
    // and no result, so no conclusion of any job stands in for the target's.
    await expect(listed).toHaveAttribute("data-pass-stands", "no");
    await expect(listed.getByTestId("verification-check-pass-stands")).toHaveText("No pass stands");
    await expect(listed.getByText("Bazel target", { exact: true })).toBeVisible();
    await expect(listed.getByText("CI check", { exact: true })).toHaveCount(0);
    await expect(listed.getByTestId("verification-check-ci")).toHaveText(
      `${listTest} case "TestList"`
    );
    await expect(listed.getByTestId("verification-check-ci-unproved")).toContainText(firstHead);
    await expect(listed.getByTestId("verification-result")).toHaveCount(0);
    await expect(listed).not.toContainText("concluded");
    await expect(cached.getByTestId("verification-check-ci")).toHaveText(
      `${cacheTest} case "TestCache"`
    );
    await expect(cached).toHaveAttribute("data-pass-stands", "no");

    // The head's reports arrive: the list's target ran and passed, Bazel reused the cache's pass
    // from its local cache and the remote store's from the remote one, and the selection did not
    // select the base layout's target, whose pass is two selection bases back.
    await sql(
      targetReport({
        cases: [{ name: "TestList", status: "pass" }],
        checkRun: 9101,
        commit: firstHead,
        execution: "executed",
        status: "PASSED",
        target: listTest,
      }),
      targetReport({
        cases: [{ name: "TestCache", status: "pass" }],
        checkRun: 9102,
        commit: firstHead,
        execution: "reused-local",
        status: "PASSED",
        target: cacheTest,
      }),
      targetReport({
        cases: [],
        checkRun: 9103,
        commit: firstHead,
        execution: "reused-remote",
        status: "PASSED",
        target: remoteTest,
      }),
      selectionReport(firstHead, selectionBase, 9104),
      selectionReport(selectionBase, terminalSource, 8804),
      targetReport({
        cases: [],
        checkRun: 8801,
        commit: terminalSource,
        execution: "executed",
        status: "PASSED",
        target: baseTest,
      })
    );
    await page.reload();

    // The target ran at the head: a pass, from ci, at the head, naming the run and its job.
    await expect(listed).toHaveAttribute("data-pass-stands", "yes");
    await expect(listed.getByTestId("verification-check-roles")).toHaveText("from ci");
    await expect(listed.getByTestId("verification-check-ci")).toHaveText(
      `${listTest} case "TestList"; executed; job ${reportingJob}; ${jobPage(9101)}`
    );
    const ran = listed.getByTestId("verification-result");
    await expect(ran).toHaveCount(1);
    await expect(ran.getByTestId("verification-result-verdict")).toHaveText("Pass");
    await expect(ran.getByTestId("verification-result-role")).toHaveText("ci");
    await expect(ran.getByTestId("verification-result-run")).toHaveText(
      `Bazel target ${listTest} case "TestList"; executed`
    );
    await expect(ran.getByTestId("verification-result-commit")).toHaveText(firstHead);
    await expect(ran.getByTestId("verification-result-commit-stands")).toContainText(
      `At the head of pull request 7 ${firstHead}`
    );
    await expect(ran.getByTestId("verification-result-observed")).toContainText(
      `pass at ${firstHead}`
    );

    // Reused passes say which cache they came from.
    await expect(cached).toHaveAttribute("data-pass-stands", "yes");
    await expect(cached.getByTestId("verification-check-ci")).toHaveText(
      `${cacheTest} case "TestCache"; reused-local; job ${reportingJob}; ${jobPage(9102)}`
    );
    await expect(cached.getByTestId("verification-result-run")).toHaveText(
      `Bazel target ${cacheTest} case "TestCache"; reused-local`
    );
    await expect(remote).toHaveAttribute("data-pass-stands", "yes");
    await expect(remote.getByTestId("verification-check-ci")).toHaveText(
      `${remoteTest}; reused-remote; job ${reportingJob}; ${jobPage(9103)}`
    );
    await expect(remote.getByTestId("verification-result-run")).toHaveText(
      `Bazel target ${remoteTest}; reused-remote`
    );

    // A target the selection did not select passes from its base: the tab names the base the
    // head's selection compared it with and the commit whose run passed, with that run's job,
    // and the pass stands at the head.
    await expect(based).toHaveAttribute("data-pass-stands", "yes");
    await expect(based.getByTestId("verification-check-ci")).toHaveText(
      `${baseTest}; selection base ${selectionBase}; terminal source ${terminalSource}; executed; job ${reportingJob}; ${jobPage(8801)}`
    );
    await expect(based.getByTestId("verification-result-commit")).toHaveText(firstHead);
    await expect(based.getByTestId("verification-result-run")).toHaveText(
      `Bazel target ${baseTest}; selection base ${selectionBase}; terminal source ${terminalSource}; executed`
    );
    await page.screenshot({ fullPage: true, path: testInfo.outputPath("target-checks.png") });

    // The head moves while an answer read at the old head is still on its way. The page holds
    // the results read a recorded result's event starts and answers it only once the head has
    // moved and a second result's event has asked for the results again. Dispatch's client never
    // has two reads of one query out, so that second read goes once the held one is answered
    // (`DispatchQueryClient`, web/src/api/query-client.ts): the old answer reaches the page
    // first, and the page must end on the new head's own state, with no pass there.
    const resultsRoute = new RegExp(`/api/v1/issues/${issue.key}/results(\\?.*)?$`);
    const { held } = await holdFirstRequest(page, resultsRoute, { method: "GET" });
    const asked = page.waitForRequest(
      (request) => resultsRoute.test(request.url()) && request.method() === "GET",
      { timeout: expectTimeout }
    );
    await recordRunAt(issue.key, firstHead);
    await asked;
    const route = await held;
    const answered = await route.fetch();
    const oldAnswer = (await answered.json()) as IssueCheckResults;
    // That answer is the old head's own: the list's target passed there, and only there.
    const oldList = oldAnswer.checks?.find((check) => check.block_id === "c-exec");
    expect(oldList?.ci).toMatchObject({ commit: firstHead, state: "pass" });
    expect(oldList?.results?.map((result) => result.commit_sha)).toEqual([firstHead]);
    await seedPullRequestHead(issue.key, secondHead);
    await recordRunAt(issue.key, secondHead);
    const readAfter = page.waitForResponse(
      (response) => resultsRoute.test(response.url()) && response.request() !== route.request(),
      { timeout: expectTimeout }
    );
    // The fetched answer's body is decoded, so it goes back as JSON rather than under the
    // server's own content encoding.
    await route.fulfill({ json: oldAnswer, status: answered.status() });
    await readAfter;
    await expect(listed.getByTestId("verification-check-compared-with")).toContainText(
      `the head of pull request 7 ${secondHead}`
    );
    await expect(listed).toHaveAttribute("data-pass-stands", "no");
    await expect(listed.getByTestId("verification-check-ci")).toHaveText(
      `${listTest} case "TestList"`
    );
    await expect(listed.getByTestId("verification-check-ci-unproved")).toContainText(secondHead);
    await expect(listed.getByTestId("verification-result")).toHaveCount(0);
    await expect(listed).not.toContainText(firstHead);

    // The new head's own reports: the list's target failed, and the cache's target passed with
    // its named case skipped. The failure reads as a fail, and the result line a reader copies
    // names the new head, not the old head's pass; the skipped case gives no pass and says why.
    await sql(
      targetReport({
        cases: [{ name: "TestList", status: "fail" }],
        checkRun: 9201,
        commit: secondHead,
        execution: "executed",
        status: "FAILED",
        target: listTest,
      }),
      targetReport({
        cases: [{ name: "TestCache", status: "skip" }],
        checkRun: 9202,
        commit: secondHead,
        execution: "executed",
        status: "PASSED",
        target: cacheTest,
      })
    );
    await page.reload();
    await expect(listed.getByTestId("verification-check-compared-with")).toContainText(
      `the head of pull request 7 ${secondHead}`
    );
    await expect(listed).toHaveAttribute("data-pass-stands", "no");
    await expect(listed.getByTestId("verification-check-ci")).toHaveText(
      `${listTest} case "TestList"; job ${reportingJob}; ${jobPage(9201)}`
    );
    const failed = listed.getByTestId("verification-result");
    await expect(failed).toHaveCount(1);
    await expect(failed.getByTestId("verification-result-verdict")).toHaveText("Fail");
    await expect(failed.getByTestId("verification-result-commit")).toHaveText(secondHead);
    await expect(failed.getByTestId("verification-result-observed")).toContainText(
      `- Check c-exec (before_merge): fail at ${secondHead}`
    );
    await expect(listed).not.toContainText(firstHead);
    await expect(cached).toHaveAttribute("data-pass-stands", "no");
    await expect(cached.getByTestId("verification-check-ci")).toHaveText(
      `${cacheTest} case "TestCache"`
    );
    await expect(cached.getByTestId("verification-check-ci-unproved")).toContainText('"TestCache"');
    await expect(cached.getByTestId("verification-result")).toHaveCount(0);
    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath("target-checks-moved-head.png"),
    });
  } finally {
    await alice.close();
  }
}
