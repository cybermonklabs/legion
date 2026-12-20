// The implementation of verification.e2e.ts's row "target checks show their current head and
// provenance": the target and selection reports it stores as Dispatch's report writers store them,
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
import { expectTimeout } from "./expect-timeout";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { type Browser, expect, type Page, type Route, type TestInfo } from "./test";
import { asUser } from "./users";
import {
  firstHead,
  repository,
  secondHead,
  seedIssue,
  seedPullRequestHead,
  tester,
} from "./verification";

/** The Bazel test targets the checks of the row below name, one for each state a target reads at
 *  the head: it ran and passed, Bazel reused its pass from the local cache or from the remote
 *  one, it failed, the head's run did not select it, and the run selected it and sent no report
 *  of it. */
const listTest = "//widgets:list_test";
const cacheTest = "//widgets:cache_test";
const remoteTest = "//widgets:remote_test";
const layoutTest = "//widgets:layout_test";
const exportTest = "//widgets:export_test";
const importTest = "//widgets:import_test";

/** The commit the head's selection job compared the head with. The store keeps it beside the
 *  selection, and no read of a target's state reads it: a target is derived from the reports at
 *  the head alone. */
const comparedBase = "8".repeat(40);

/** The display name of the CI job every target report below came from, as Dispatch stores it
 *  from the check run that verified the report. */
const reportingJob = "unit-tests / bazel";

/** The GitHub page of the job whose check run is `checkRun`, as Dispatch stores it from that
 *  check run: it names the workflow run, 40, and the check run. */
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
 * The statement that stores one target report as `cireports.AppendTarget` stores a verified CI
 * job's (internal/dispatch/cireports/appends.go): its header and the target's row, with the
 * target's Bazel records (`citarget.Record`) and its completed summary (`citarget.Summary`), in
 * one statement, as that writer stores them in one transaction. The harness's server has no route
 * that takes a report, and the results read derives a target's state from these rows at each
 * read. The report holds one run and one shard of the target, Bazel's first attempt, in the plain
 * configuration.
 */
function targetReport(report: {
  readonly cases: readonly { readonly name: string; readonly status: "fail" | "pass" }[];
  readonly checkRun: number;
  readonly execution: "executed" | "reused-local" | "reused-remote";
  readonly status: "FAILED" | "PASSED";
  readonly target: string;
}): string {
  const header = reportHeader(firstHead, report.checkRun, "bazel", reportingJob);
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
        VALUES ('VER', ${sqlLiteral(repository)}, ${sqlLiteral(firstHead)}, ${sqlLiteral(header.job)},
          ${sqlLiteral(header.unit)}, '', ${header.run_id}, ${header.run_attempt}, ${header.check_run_id},
          ${sqlLiteral(header.invocation)}, ${sqlLiteral(JSON.stringify(header))}::jsonb)
        RETURNING id)
    INSERT INTO ci_target_rows (report_id, target, records, summaries)
      SELECT id, ${sqlLiteral(report.target)}, ${sqlLiteral(JSON.stringify(records))}::jsonb,
        ${sqlLiteral(JSON.stringify(summaries))}::jsonb FROM report`;
}

/**
 * The statement that stores the selection report of the pull request's run at the first head as
 * `cireports.AppendSelection` stores one: its header, and a row for each target of the universe
 * it selected from, in one statement. The run selected every target of the row below but
 * `exportTest`.
 */
function selectionReport(checkRun: number): string {
  const header = {
    ...reportHeader(firstHead, checkRun, "changes", "changes"),
    invocation: "",
    job_workflow: ".github/workflows/ci.yaml",
    unit: "",
  };
  const universe = [listTest, cacheTest, remoteTest, layoutTest, exportTest, importTest]
    .map((target) => `(${sqlLiteral(target)}, ${target !== exportTest})`)
    .join(", ");
  return `WITH report AS (
      INSERT INTO ci_selection_reports (project_key, repository, commit_sha, base_sha,
          bazel_configuration, header)
        VALUES ('VER', ${sqlLiteral(repository)}, ${sqlLiteral(firstHead)}, ${sqlLiteral(comparedBase)}, '',
          ${sqlLiteral(JSON.stringify(header))}::jsonb)
        RETURNING id)
    INSERT INTO ci_selection_rows (report_id, target, selected, tags)
      SELECT report.id, universe.target, universe.selected, '[]'::jsonb
        FROM report, (VALUES ${universe}) AS universe(target, selected)`;
}

/** The Verification document of the row below: a check for each of the six targets, the list's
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

:::check{#c-fail serves="${serves}" surface="cli" ci_target="${layoutTest}" negative_control="Break the layout and its test fails."}
The layout holds each widget in place.
:::

:::check{#c-unselected serves="${serves}" surface="cli" ci_target="${exportTest}" negative_control="Break the export and its test fails."}
The export writes each widget.
:::

:::check{#c-pending serves="${serves}" surface="cli" ci_target="${importTest}" negative_control="Break the import and its test fails."}
The import reads each widget.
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

/** Lets every request of `page` for a URL matching `url` through until `next` is called, then
 *  holds the first GET after that call: `next` resolves with its route, for the row to answer. A
 *  row installs it before the page loads, since a route first added to a page already loaded can
 *  miss a request the page sends straight after it (docs/testing/a-dispatch-browser-row.md). */
async function holdNextRead(page: Page, url: RegExp): Promise<{ next: () => Promise<Route> }> {
  let take: ((route: Route) => void) | undefined;
  await page.route(url, async (route) => {
    if (take !== undefined && route.request().method() === "GET") {
      const held = take;
      take = undefined;
      held(route);
      return;
    }
    await route.continue();
  });
  return {
    next: () => {
      const held = Promise.withResolvers<Route>();
      take = held.resolve;
      return held.promise;
    },
  };
}

/** Puts the target selectors of a check back at the creatable_since the store ships them with,
 *  and waits until the server serves them so. The row below has the store create them
 *  (`makeStagedCheckAttributesCreatable`), and the reset keeps the schema's own nodes, so
 *  verification.e2e.ts does this before and after it: a row that failed before its end must not
 *  leave the next one on another schema. */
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
  // The first head's reports: the list's target ran and passed, Bazel reused the cache's pass
  // from its local cache and the remote store's from the remote one, the layout's target failed,
  // and the run selected every target but the export's and sent no report of the import's.
  await sql(
    targetReport({
      cases: [{ name: "TestList", status: "pass" }],
      checkRun: 9101,
      execution: "executed",
      status: "PASSED",
      target: listTest,
    }),
    targetReport({
      cases: [{ name: "TestCache", status: "pass" }],
      checkRun: 9102,
      execution: "reused-local",
      status: "PASSED",
      target: cacheTest,
    }),
    targetReport({
      cases: [],
      checkRun: 9103,
      execution: "reused-remote",
      status: "PASSED",
      target: remoteTest,
    }),
    targetReport({
      cases: [],
      checkRun: 9104,
      execution: "executed",
      status: "FAILED",
      target: layoutTest,
    }),
    selectionReport(9105)
  );
  await recordRunAt(issue.key, firstHead);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const resultsRoute = new RegExp(`/api/v1/issues/${issue.key}/results(\\?.*)?$`);
    const reads = await holdNextRead(page, resultsRoute);
    await page.goto(`/issues/${issue.key}/verification`);
    const checks = page.getByTestId("verification-check");
    await expect(checks).toHaveCount(7);
    const listed = checks.filter({ hasText: "The list draws every widget." });
    const cached = checks.filter({ hasText: "The cache keeps each widget it was given." });
    const remote = checks.filter({ hasText: "The remote store answers for each widget." });
    const failed = checks.filter({ hasText: "The layout holds each widget in place." });
    const unselected = checks.filter({ hasText: "The export writes each widget." });
    const pending = checks.filter({ hasText: "The import reads each widget." });

    // Each target check names its proof as a Bazel target, never as a CI job.
    for (const check of [listed, cached, remote, failed, unselected, pending]) {
      await expect(check.getByText("Bazel target", { exact: true })).toBeVisible();
      await expect(check.getByText("CI check", { exact: true })).toHaveCount(0);
    }

    // The target ran at the head: a pass, from ci, at the head, naming its case, how Bazel got
    // the result, and the job whose page names the workflow run and the check run.
    await expect(listed).toHaveAttribute("data-pass-stands", "yes");
    await expect(listed.getByTestId("verification-check-pass-stands")).toHaveText("A pass stands");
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
      `- Check c-exec (before_merge): pass at ${firstHead}`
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

    // The failed target reads as a fail from its job, and no pass stands.
    await expect(failed).toHaveAttribute("data-pass-stands", "no");
    await expect(failed.getByTestId("verification-check-pass-stands")).toHaveText("No pass stands");
    await expect(failed.getByTestId("verification-check-ci")).toHaveText(
      `${layoutTest}; job ${reportingJob}; ${jobPage(9104)}`
    );
    const failure = failed.getByTestId("verification-result");
    await expect(failure).toHaveCount(1);
    await expect(failure.getByTestId("verification-result-verdict")).toHaveText("Fail");
    await expect(failure.getByTestId("verification-result-role")).toHaveText("ci");
    await expect(failure.getByTestId("verification-result-run")).toHaveText(
      `Bazel target ${layoutTest}`
    );
    await expect(failure.getByTestId("verification-result-commit")).toHaveText(firstHead);
    await expect(failure.getByTestId("verification-result-observed")).toContainText(
      `- Check c-fail (before_merge): fail at ${firstHead}`
    );

    // A target the head's run did not select is not due there: no pass and no fail, no result,
    // and the merge group's run decides it.
    await expect(unselected).toHaveAttribute("data-pass-stands", "yes");
    await expect(unselected.getByTestId("verification-check-pass-stands")).toHaveText(
      "Not due at this head"
    );
    await expect(unselected.getByTestId("verification-check-roles")).toHaveCount(0);
    await expect(unselected.getByTestId("verification-check-ci")).toHaveText(exportTest);
    await expect(unselected.getByTestId("verification-check-head")).toHaveText(
      `#7 at ${firstHead}: not due: the pull request's run did not select Bazel target ${exportTest}; the merge group's run decides it.`
    );
    await expect(unselected.getByTestId("verification-check-ci-unproved")).toHaveText(
      `the run at ${firstHead} did not select ${exportTest}; the merge group's run decides it`
    );
    await expect(unselected.getByTestId("verification-result")).toHaveCount(0);

    // A target the run selected and sent no report of has no result, and no pass stands.
    await expect(pending).toHaveAttribute("data-pass-stands", "no");
    await expect(pending.getByTestId("verification-check-pass-stands")).toHaveText(
      "No pass stands"
    );
    await expect(pending.getByTestId("verification-check-ci")).toHaveText(importTest);
    await expect(pending.getByTestId("verification-check-ci-unproved")).toHaveText(
      `selected target has no report at ${firstHead}.`
    );
    await expect(pending.getByTestId("verification-result")).toHaveCount(0);
    await page.screenshot({ fullPage: true, path: testInfo.outputPath("target-checks.png") });

    // The head moves while an answer read at the old head is still on its way. The page holds
    // the results read a recorded result's event starts and answers it only once the head has
    // moved and a second result's event has asked for the results again. Dispatch's client never
    // has two reads of one query out, so that second read goes once the held one is answered
    // (`DispatchQueryClient`, web/src/api/query-client.ts): the old answer reaches the page
    // first, and the page must end on the new head's own state, with no pass there.
    const held = reads.next();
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

    // The new head holds no report and no selection: the list's pass stays at the old head, and
    // the export's target, not due at the old head, has no result at the new one.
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
    await expect(unselected).toHaveAttribute("data-pass-stands", "no");
    await expect(unselected.getByTestId("verification-check-pass-stands")).toHaveText(
      "No pass stands"
    );
    await expect(unselected.getByTestId("verification-check-head")).toHaveText(
      `#7 at ${secondHead}: no, as it holds no result.`
    );
    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath("target-checks-moved-head.png"),
    });
  } finally {
    await alice.close();
  }
}
