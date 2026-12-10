/** @stack real opens the document's live room; where a result's commit stands is the server's
 *  comparison with the PR head */
import type { IssueCheckResults } from "@legion/contracts";

import {
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifactText,
  patchIssue,
  putIssueRoleHolders,
  putProjectDefaultRepository,
  recordCheckResult,
  retractCheckResult,
} from "./api";
import {
  builtSchemaVersion,
  makeStagedCheckAttributesCreatable,
  restoreStagedCheckAttributes,
  servedCheckAttributesCreatableSince,
  shippedCheckAttributesCreatableSince,
} from "./block-schema";
import { connectedDot, documentEditor, holdFirstRequest, paste, placeCaret } from "./editor";
import { expectTimeout } from "./expect-timeout";
import { fakeGithubCheckRunReads, seedFakeGithub } from "./fake-github-helpers";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, test } from "./test";
import { asUser } from "./users";

// A result is compared with the head of the pull request Dispatch holds for the check's
// issue. The browser harness runs with NATS disabled, so no `pull_request` envelope can reach
// the server to teach it that head; the record route's own read-through does it instead
// (`readThroughPullRequests`), asking the fake GitHub which pull requests name the result's
// commit and storing that pull request's head. Re-seeding the fake with a later head and
// recording another result moves the head exactly as a push does, which is how a row below
// leaves a result behind at a commit the head has moved past.
const repository = "acme/widgets";
const firstHead = "1".repeat(40);
const secondHead = "2".repeat(40);

/** The spec the checks serve. A `serves` pointer is refused unless it names a block that
 *  exists, so the requirements are written with the issue, before any check points at one. */
const spec = `:::requirement{#r1}
Every check of the Verification document is listed.
:::

:::requirement{#r2}
A check says whether a pass of it stands.
:::
`;

/** The session of each role a result below is recorded as, one session for each role. Dispatch
 *  stores the role the recording session holds on the issue, as the project's Legion daemon
 *  published it, so `seedIssue` gives each session its role before any result is recorded. */
const tester = { actor: { id: "e2e-tester", kind: "session" as const }, as: "agent" as const };
const reviewer = { actor: { id: "e2e-reviewer", kind: "session" as const }, as: "agent" as const };

/** Seeds the project and its default repository, the issue and its spec, the sessions that hold
 *  its tester and reviewer roles, and the pull request the results are measured against, whose
 *  head is `head` and whose title attributes it to the issue. */
async function seedIssue(title: string, head: string) {
  await createProject({ key: "VER", name: "Verification" });
  await putProjectDefaultRepository("VER", repository);
  const issue = await createIssue({ project: "VER", spec, title });
  await putIssueRoleHolders(issue.key, [
    { role: "tester", session: tester.actor.id },
    { role: "reviewer", session: reviewer.actor.id },
  ]);
  await seedPullRequestHead(issue.key, head);
  return issue;
}

/** Has the fake GitHub answer that the issue `issueKey`'s pull request 7 is open at `head`: the
 *  next result recorded at `head` reads through to it and stores that head, as a push does. */
async function seedPullRequestHead(issueKey: string, head: string): Promise<void> {
  await seedFakeGithub({
    [repository]: {
      commit_pulls: { [head]: [7] },
      contents: "read",
      installation_id: 256,
      pull_requests: "read",
      pulls: { "7": { head_sha: head, state: "open", title: `${issueKey} the tab` } },
    },
  });
}

// SLOW(>=2s): 2.3 s - a project, its default repository, a pull request in the fake GitHub, a
// Verification document of three checks and two recorded results, each result's record route
// reading through to that fake for the pull request's head, before one load of the tab, which
// opens the document's live room and draws all three checks with every field of both results.
// @pr: The Verification tab's own row: every check of the document, each with the results recorded against it.
test("the Verification tab lists every check of the document, each with the results recorded against it @pr", async ({
  browser,
}, testInfo) => {
  const issue = await seedIssue("Verification tab", secondHead);
  await createIssueArtifact(issue.key, {
    content: `How ${issue.key} is proved.

:::check{#c-passed serves="dispatch://${issue.key}/spec#b-r1" surface="browser" run="bun run e2e -- e2e/verification.e2e.ts" negative_control="Draw no checks and the row fails."}
The tab lists every check of the document.
:::

:::check{#c-failed serves="dispatch://${issue.key}/spec#b-r2" surface="cli" run="bun test web/src" negative_control="Record no result and the check reads no result."}
A check whose one result failed holds no pass that stands.
:::

:::check{#c-none serves="dispatch://${issue.key}/spec#b-r2" surface="api" run="curl the results route" negative_control="Record a result and the check stops reading no result."}
A check nobody has run yet reads no result.
:::
`,
    name: "verification.md",
  });
  await recordCheckResult(
    issue.key,
    {
      check: "c-passed",
      commit: secondHead,
      negative_control: "Removed the list and the run failed.",
      observed: "3 checks listed",
      role: "tester",
      run: "bun run e2e -- e2e/verification.e2e.ts",
      surface: "browser",
      verdict: "pass",
    },
    tester
  );
  await recordCheckResult(
    issue.key,
    {
      check: "c-failed",
      commit: secondHead,
      failed: 2,
      negative_control: "Fixed the panel and the run passed.",
      observed: "2 failed",
      role: "tester",
      run: "bun test web/src",
      surface: "cli",
      verdict: "fail",
    },
    tester
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/verification`);
    await expect(page.getByTestId("verification-tab")).toBeVisible();

    // Every check of the document, in document order, whatever anyone has recorded against it.
    const checks = page.getByTestId("verification-check");
    await expect(checks).toHaveCount(3);
    await expect(checks.getByTestId("verification-check-pass-stands")).toHaveText([
      "A pass stands",
      "No pass stands",
      "No pass stands",
    ]);

    // The result recorded through the API sits under its own check, and a pass of that check
    // stands, from the role that recorded it.
    const passed = checks.filter({ hasText: "The tab lists every check of the document." });
    await expect(passed).toHaveAttribute("data-pass-stands", "yes");
    await expect(passed.getByTestId("verification-check-roles")).toHaveText("from tester");
    await expect(passed.getByTestId("verification-check-when")).toHaveText("before_merge");
    await expect(passed.getByTestId("verification-check-surface")).toHaveText("browser");
    const result = passed.getByTestId("verification-result");
    await expect(result).toHaveCount(1);
    await expect(result.getByTestId("verification-result-verdict")).toHaveText("Pass");
    // The commit the result ran at is the pull request's head, which is what the check
    // compared with, and the page prints that commit whole.
    await expect(result.getByTestId("verification-result-commit-stands")).toContainText(
      `At the head of pull request 7 ${secondHead}`
    );
    await expect(result.getByTestId("verification-result-check-words")).toHaveText(
      /^This check's words \(version \d+\)$/
    );
    await expect(result.getByTestId("verification-result-role")).toHaveText("tester");
    await expect(result.getByTestId("verification-result-surface")).toHaveText("browser");
    await expect(result.getByTestId("verification-result-observed")).toHaveText("3 checks listed");
    await expect(result.getByTestId("verification-result-commit")).toHaveText(secondHead);
    await expect(result.getByTestId("verification-result-negative-control")).toHaveText(
      "Removed the list and the run failed."
    );
    await expect(result.getByTestId("verification-result-failed")).toHaveText("0");

    // A check that holds one fail answers that no pass of it stands, and counts what that run
    // counted.
    const failed = checks.filter({ hasText: "A check whose one result failed holds no pass" });
    await expect(failed).toHaveAttribute("data-pass-stands", "no");
    await expect(failed.getByTestId("verification-result-verdict")).toHaveText("Fail");
    await expect(failed.getByTestId("verification-result-failed")).toHaveText("2");

    // A check nobody has run says so instead of showing an empty list.
    const none = checks.filter({ hasText: "A check nobody has run yet reads no result." });
    await expect(none).toHaveAttribute("data-pass-stands", "no");
    await expect(none.getByTestId("verification-check-no-results")).toHaveText(
      "No result recorded against this check."
    );
    await expect(none.getByTestId("verification-result")).toHaveCount(0);
    await page.screenshot({ path: testInfo.outputPath("verification-checks.png") });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): 8.3 s, 6.2 s and 5.0 s over three one-worker runs on this pod. The 8.3 s run,
// measured step by step, spends 7.9 s in the row's body. Seeding through the API is 1.5 s, of
// which the issue's create is 0.77 s (0.76 s of it the server's handler, by its log) and no other
// step is over 0.3 s; the two records are 0.37 s, the first asking the fake GitHub about the
// issue's own repository, the linked pull request and the linked repository's commit before
// reading through to it. Then the browser: a fresh context (0.18 s), its first page (0.67 s), the
// load of the tab (1.29 s), the first assertion's wait while the dashboard makes its boot reads
// and reads the document, its results and the linked head's check runs before the check draws
// (2.98 s), the assertion on the other result's commit (0.37 s), the two other assertions
// (0.18 s) and closing the context (0.32 s). The server's log shows every request answered once,
// with no retry, sleep or timeout behind any step.
test("a result at a linked pull request's head stands at it, and one at another commit of that repository names it", async ({
  browser,
}) => {
  // A second repository the issue does not resolve to, which the issue links a pull request in,
  // and two commits of it: that pull request's head, and one no pull request heads.
  const linkedRepository = "acme/widget-tools";
  const linkedHead = "3".repeat(40);
  const linkedOther = "4".repeat(40);
  const issue = await seedIssue("Verification linked repository", secondHead);
  await patchIssue(issue.key, {
    external_links: [{ kind: "github_pr", url: `https://github.com/${linkedRepository}/pull/9` }],
  });
  await seedFakeGithub({
    [repository]: {
      commit_pulls: { [secondHead]: [7] },
      contents: "read",
      installation_id: 256,
      pull_requests: "read",
      pulls: { "7": { head_sha: secondHead, state: "open", title: `${issue.key} the tab` } },
    },
    [linkedRepository]: {
      commit_pulls: { [linkedHead]: [9] },
      commits: [linkedOther],
      contents: "read",
      installation_id: 257,
      pull_requests: "read",
      pulls: { "9": { head_sha: linkedHead, state: "open", title: "The second half of the work" } },
    },
  });
  await createIssueArtifact(issue.key, {
    content: `How ${issue.key} is proved.

:::check{#c-linked-head serves="dispatch://${issue.key}/spec#b-r2" surface="cli" run="bun test web/src" negative_control="Move the linked pull request's head and this one is left behind."}
A result at the linked pull request's head stands at it.
:::

:::check{#c-linked-other serves="dispatch://${issue.key}/spec#b-r2" surface="cli" run="bun test web/src" negative_control="Open a pull request at this commit and it stands at its head."}
A result at another commit of the linked repository names that repository.
:::
`,
    name: "verification.md",
  });
  // Neither commit is the issue's own repository's, so each is taken as the linked repository's,
  // whose open pull request the issue links, and the first record's read-through teaches the
  // server that pull request's head. Each check is before_merge, so each pass states its
  // negative control (400 NEGATIVE_CONTROL_REQUIRED without one).
  await recordCheckResult(
    issue.key,
    {
      check: "c-linked-head",
      commit: linkedHead,
      negative_control: "Moved the linked pull request's head and this result was left behind.",
      observed: "41 passed",
      role: "tester",
      verdict: "pass",
    },
    tester
  );
  await recordCheckResult(
    issue.key,
    {
      check: "c-linked-other",
      commit: linkedOther,
      negative_control: "Opened a pull request at this commit and the result stood at its head.",
      observed: "41 passed",
      role: "tester",
      verdict: "pass",
    },
    tester
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/verification`);
    const checks = page.getByTestId("verification-check");

    // The head of a pull request in another repository reads by GitHub's own name for it, so it
    // reads apart from pull request 9 of the issue's own repository.
    const head = checks.filter({ hasText: "A result at the linked pull request's head" });
    await expect(head.getByTestId("verification-check-compared-with")).toContainText(
      `the head of ${linkedRepository}#9 ${linkedHead}`
    );
    await expect(head.getByTestId("verification-result-commit-stands")).toContainText(
      `At the head of ${linkedRepository}#9 ${linkedHead}`
    );

    // A commit of that repository no compared head is, is another commit of that repository,
    // which the page names rather than leaving a reader to take it for the issue's own.
    const other = checks.filter({ hasText: "A result at another commit of the linked repository" });
    await expect(other.getByTestId("verification-result-commit-stands")).toHaveText(
      `At another commit of ${linkedRepository}`
    );
    await expect(other.getByTestId("verification-result-commit")).toHaveText(linkedOther);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): 1.9 s here, over the bar on the four-worker report this rule is read against, and
// this pod puts it over in a third of runs. Two results recorded against the document's two
// checks, each one's record route reading through to the fake GitHub for the pull request's
// head, with the fake re-seeded between them so the first result is left behind; then one
// load of the Verification tab. Most of it is the floor every row of these files pays,
// measured on this row: a fresh Chromium context (0.25 s), the cold parse of the dashboard
// bundle a fresh context cannot cache (0.40 s) and the dashboard's own fifteen boot reads
// before the first check draws (0.80 s). The row's own seven assertions are 0.26 s of it.
// INFRA-1109 holds that floor; nothing in the row is removable.
test("a result the pull request has moved past stands at no commit the check compared with", async ({
  browser,
}) => {
  const issue = await seedIssue("Verification comparison", firstHead);
  await createIssueArtifact(issue.key, {
    content: `How ${issue.key} is proved.

:::check{#c-past serves="dispatch://${issue.key}/spec#b-r2" surface="cli" run="bun test web/src" negative_control="Keep the head and the result stands at it."}
A result the head has moved past stands at another commit.
:::

:::check{#c-head serves="dispatch://${issue.key}/spec#b-r2" surface="cli" run="bun test web/src" negative_control="Move the head again and this one is left behind too."}
A result at the head is a pass that stands.
:::
`,
    name: "verification.md",
  });
  // Recorded at the head as it stands, so the read-through stores that head and the result is
  // at what the check compares with the moment it is written.
  await recordCheckResult(
    issue.key,
    {
      check: "c-past",
      commit: firstHead,
      negative_control: "Kept the head where it was and the result stood at it.",
      observed: "41 passed",
      role: "tester",
      verdict: "pass",
    },
    tester
  );

  // The work moves on: the pull request's head is now a later commit, and the next result's
  // read-through teaches the server that head.
  await seedFakeGithub({
    [repository]: {
      commit_pulls: { [secondHead]: [7] },
      contents: "read",
      installation_id: 256,
      pull_requests: "read",
      pulls: { "7": { head_sha: secondHead, state: "open", title: `${issue.key} the tab` } },
    },
  });
  await recordCheckResult(
    issue.key,
    {
      check: "c-head",
      commit: secondHead,
      negative_control: "Moved the head again and this result was left behind too.",
      observed: "41 passed",
      role: "tester",
      verdict: "pass",
    },
    tester
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/verification`);
    const checks = page.getByTestId("verification-check");

    const past = checks.filter({ hasText: "A result the head has moved past" });
    await expect(past).toHaveAttribute("data-pass-stands", "no");
    await expect(past.getByTestId("verification-check-pass-stands")).toHaveText("No pass stands");
    // The result itself still says it passed; what the page says is that its commit is not one
    // of the commits the check compared with, and the whole commit is there to read.
    await expect(past.getByTestId("verification-result-verdict")).toHaveText("Pass");
    await expect(past.getByTestId("verification-result-commit-stands")).toHaveText(
      "At another commit"
    );
    await expect(past.getByTestId("verification-result-commit")).toHaveText(firstHead);

    const head = checks.filter({ hasText: "A result at the head is a pass that stands." });
    await expect(head).toHaveAttribute("data-pass-stands", "yes");
    await expect(head.getByTestId("verification-check-compared-with")).toContainText(
      `the head of pull request 7 ${secondHead}`
    );
    await expect(head.getByTestId("verification-result-commit-stands")).toContainText(
      `At the head of pull request 7 ${secondHead}`
    );
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): 2.1 s - a project, its default repository, a pull request in the fake GitHub, a
// Verification document of two checks, three recorded results and one retraction, each record
// route reading through to that fake for the pull request's head, before one load of the tab.
// The floor the row above measures is most of it.
test("a conflict at a required head stays visible until retraction leaves its pass", async ({
  browser,
}) => {
  const issue = await seedIssue("Every result", secondHead);
  await createIssueArtifact(issue.key, {
    content: `How ${issue.key} is proved.

:::check{#c-both serves="dispatch://${issue.key}/spec#b-r2" surface="cli" run="bun test web/src" negative_control="Retract the fail and the remaining pass stands."}
A pass and a fail at one required head read not known until one is retracted.
:::

:::check{#c-retracted serves="dispatch://${issue.key}/spec#b-r2" surface="cli" run="bun test web/src" negative_control="Leave the pass alone and it stands."}
A retracted pass stands for nothing.
:::
`,
    name: "verification.md",
  });
  // Both observations stay visible, but their conflicting verdicts leave the required head
  // unknown. Retracting the fail below restores the original positive pass control. A result is
  // retracted by the session that recorded it.
  await recordCheckResult(
    issue.key,
    {
      check: "c-both",
      commit: secondHead,
      negative_control: "Recorded the fail alone and no pass stood.",
      observed: "41 passed, 0 failed",
      role: "tester",
      verdict: "pass",
    },
    tester
  );
  const conflictingFail = await recordCheckResult(
    issue.key,
    {
      check: "c-both",
      commit: secondHead,
      failed: 1,
      observed: "40 passed, 1 failed",
      role: "reviewer",
      verdict: "fail",
    },
    reviewer
  );
  const retract = await recordCheckResult(
    issue.key,
    {
      check: "c-retracted",
      commit: secondHead,
      negative_control: "Left the pass unretracted and it stood.",
      observed: "41 passed",
      role: "tester",
      verdict: "pass",
    },
    tester
  );
  await retractCheckResult(
    retract.result.id,
    { reason: "The run was against the wrong branch." },
    tester
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/verification`);
    const checks = page.getByTestId("verification-check");

    // The newer fail does not hide the earlier pass, and neither verdict erases the other.
    const both = checks.filter({ hasText: "A pass and a fail at one required head" });
    await expect(both.getByTestId("verification-result")).toHaveCount(2);
    await expect(both.getByTestId("verification-result-verdict")).toHaveText(["Fail", "Pass"]);
    await expect(both.getByTestId("verification-result-role")).toHaveText(["reviewer", "tester"]);
    await expect(both.getByTestId("verification-result-observed")).toHaveText([
      "40 passed, 1 failed",
      "41 passed, 0 failed",
    ]);
    await expect(both).toHaveAttribute("data-pass-stands", "unknown");
    await expect(both.getByTestId("verification-check-pass-stands")).toHaveText(
      "Dispatch cannot say whether a pass stands"
    );
    await expect(both.getByTestId("verification-check-roles")).toHaveCount(0);

    await retractCheckResult(
      conflictingFail.result.id,
      { reason: "Control: remove the conflicting fail." },
      reviewer
    );
    await page.reload();
    await expect(both.getByTestId("verification-result")).toHaveCount(2);
    await expect(both).toHaveAttribute("data-pass-stands", "yes");
    await expect(both.getByTestId("verification-check-pass-stands")).toHaveText("A pass stands");
    await expect(both.getByTestId("verification-check-roles")).toHaveText("from tester");
    await expect(both.getByTestId("verification-result-retracted")).toHaveText("Retracted");

    // The one pass of the other check is retracted, so no pass of it stands. The result is
    // neither changed nor hidden: it shows as retracted, with the reason it is wrong.
    const gone = checks.filter({ hasText: "A retracted pass stands for nothing." });
    await expect(gone).toHaveAttribute("data-pass-stands", "no");
    await expect(gone.getByTestId("verification-check-pass-stands")).toHaveText("No pass stands");
    await expect(gone.getByTestId("verification-result-retracted")).toHaveText("Retracted");
    await expect(gone.getByTestId("verification-result-retraction")).toContainText(
      "Retracted: The run was against the wrong branch."
    );
    await expect(gone.getByTestId("verification-result-verdict")).toHaveText("Pass");
    await expect(gone.getByTestId("verification-result-commit")).toHaveText(secondHead);
  } finally {
    await alice.close();
  }
});

/** The CI run a `ci_check` check below names. */
const ciRun = "ci-ok";

/** Seeds an issue whose Verification document holds one check CI proves, `c-ci`, which names
 *  the CI run `ciRun`, and the issue's open pull request 7 at `secondHead`, whose head carries
 *  the one check run `run` in the fake GitHub. The harness runs with NATS disabled and the
 *  results read only reads the heads Dispatch holds, so the head is staged as the
 *  `pull_request` envelope would have stored it: one `pull_request_heads` row, attributed to the
 *  issue by its title. */
async function seedCICheck(
  title: string,
  run: { conclusion: string; output: { title: string; summary: string } }
) {
  await createProject({ key: "VER", name: "Verification" });
  await putProjectDefaultRepository("VER", repository);
  const issue = await createIssue({ project: "VER", spec, title });
  await createIssueArtifact(issue.key, {
    content: `How ${issue.key} is proved.

:::check{#c-ci serves="dispatch://${issue.key}/spec#b-r1" surface="cli" ci_check="${ciRun}" negative_control="Break the list and the run fails."}
Every check of the document is listed.
:::
`,
    name: "verification.md",
  });
  await seedFakeGithub({
    [repository]: {
      check_runs: {
        [secondHead]: [
          {
            check_suite_id: 41,
            completed_at: "2026-11-12T10:00:00Z",
            conclusion: run.conclusion,
            html_url: `https://github.com/${repository}/actions/runs/40/job/9001`,
            id: 9001,
            name: ciRun,
            output: run.output,
            status: "completed",
          },
        ],
      },
      contents: "read",
      installation_id: 256,
      pull_requests: "read",
      pulls: { "7": { head_sha: secondHead, state: "open", title: `${issue.key} the tab` } },
    },
  });
  await sql(
    `INSERT INTO pull_request_heads (repo, number, head_sha, state, issue_key, attribution_source, title, checked_at)
     VALUES ('${repository}', 7, '${secondHead}', 'open', '${issue.key}', 'title_body', '${issue.key} the tab', now())`
  );
  return issue;
}

// SLOW(>=2s): 2.6 s - a project, its default repository, a Verification document, a staged pull
// request head and a seeded fake GitHub, before one load of the tab, whose results read mints a
// token and reads the head's check runs from that fake. The floor the first row of this file
// pays is most of it.
test("a check with ci_check shows the pass its CI run concluded at the issue's open head", async ({
  browser,
}) => {
  const issue = await seedCICheck("CI proves it", {
    conclusion: "success",
    output: { summary: "41 passed", title: "ci-ok passed" },
  });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const answers: string[] = [];
    page.on("response", (response) => {
      if (new URL(response.url()).pathname === `/api/v1/issues/${issue.key}/results`) {
        answers.push(response.url());
      }
    });
    await page.goto(`/issues/${issue.key}/verification`);
    const check = page.getByTestId("verification-check");
    await expect(check).toHaveCount(1);

    // The check names the run that proves it, and a pass of it stands, from ci.
    await expect(check.getByTestId("verification-check-ci")).toHaveText(ciRun);
    await expect(check).toHaveAttribute("data-pass-stands", "yes");
    await expect(check.getByTestId("verification-check-roles")).toHaveText("from ci");

    // Its one result is the one derived from that run, drawn as a recorded one is.
    const result = check.getByTestId("verification-result");
    await expect(result).toHaveCount(1);
    await expect(result.getByTestId("verification-result-role")).toHaveText("ci");
    await expect(result.getByTestId("verification-result-verdict")).toHaveText("Pass");
    await expect(result.getByTestId("verification-result-run")).toHaveText(ciRun);
    await expect(result.getByTestId("verification-result-observed")).toContainText(
      "conclusion: success"
    );
    await expect(result.getByTestId("verification-result-commit")).toHaveText(secondHead);
    await expect(result.getByTestId("verification-result-commit-stands")).toContainText(
      `At the head of pull request 7 ${secondHead}`
    );

    // Each answer of the results route read the head's check runs once, one page of one run.
    await expect
      .poll(
        async () => (await fakeGithubCheckRunReads())[repository]?.[secondHead] === answers.length
      )
      .toBe(true);
    expect(answers.length).toBeGreaterThan(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): 2.6 s - the same seeding and the same one load of the tab as the row above, with
// the fake's run skipped rather than passed.
test("a check with ci_check whose CI run was skipped says its run proved nothing", async ({
  browser,
}) => {
  const issue = await seedCICheck("CI skipped it", {
    conclusion: "skipped",
    output: { summary: "", title: "" },
  });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/verification`);
    const check = page.getByTestId("verification-check");
    await expect(check.getByTestId("verification-check-ci")).toHaveText(ciRun);
    await expect(check.getByTestId("verification-check-ci-unproved")).toHaveText(
      `CI run ${ciRun} concluded skipped at ${secondHead}, the head of ${repository}#7, which proves nothing.`
    );
    await expect(check).toHaveAttribute("data-pass-stands", "no");
    await expect(check.getByTestId("verification-result")).toHaveCount(0);
    await expect(check.getByTestId("verification-check-no-results")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

/** The four check blocks a person can paste that each break one rule of a check CI proves, by
 *  block id, with the rule's own words. `c-old` reuses the id of a check that held a recorded
 *  result, which was deleted from the document before the paste. */
const brokenCIChecks = [
  {
    block: `:::check{#c-run ci_check="${ciRun}" run="bun test web/src" negative_control="Break it and the run fails."}\nA check CI proves that names a run.\n:::\n`,
    id: "c-run",
    rule: "a check proved by CI carries no run",
  },
  {
    block: `:::check{#c-when ci_check="${ciRun}" when="after_merge" negative_control="Break it and the run fails."}\nA check CI proves after the merge.\n:::\n`,
    id: "c-when",
    rule: "ci_check takes when of before_merge",
  },
  {
    block: `:::check{#c-control ci_check="${ciRun}"}\nA check CI proves with no negative control.\n:::\n`,
    id: "c-control",
    rule: "a check proved by CI names its negative control",
  },
  {
    block: `:::check{#c-old ci_check="${ciRun}" negative_control="Break it and the run fails."}\nA check that already holds a result.\n:::\n`,
    id: "c-old",
    rule: "this check already holds a recorded result, so it does not become CI's; write a new check block under a new id and delete this one",
  },
] as const;

// SLOW(>=2s): 4.6 s - a project, its default repository, a pull request in the fake GitHub, a
// Verification document, a recorded result reading through to that fake and a block deletion,
// then a load of the document that opens its live room, the paste, the room's settlement and its
// repair reaching the editor, and a second load, of the Activity tab.
// The live editor writes through the document socket, which refuses no update, so the four rules
// reach a browser's write at the room's settlement: it deletes the `ci_check` of each block that
// breaks one and posts one block.invalid naming the block and the rule, which the issue's
// Activity reads as the refusal. A valid check pasted on a fresh id keeps its `ci_check`.
test("a pasted check block whose ci_check breaks a rule loses it, and the Activity names the rule", async ({
  browser,
}) => {
  const issue = await seedIssue("CI refusals", secondHead);
  const created = await createIssueArtifact(issue.key, {
    content: `How ${issue.key} is proved.

:::check{#c-old serves="dispatch://${issue.key}/spec#b-r1" surface="cli" run="bun test web/src" negative_control="Break the list and the run fails."}
A check a role ran.
:::

End.
`,
    name: "verification.md",
  });
  const artifactId = created.artifact.id;
  await recordCheckResult(
    issue.key,
    {
      check: "c-old",
      commit: secondHead,
      negative_control: "Broke the list and the run failed.",
      observed: "41 passed",
      role: "tester",
      verdict: "pass",
    },
    tester
  );
  await editArtifact(artifactId, { ops: [{ block: "c-old", op: "delete" }] });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/artifacts/${created.artifact.slug}`);
    await expect(connectedDot(page)).toHaveText("connected");
    await placeCaret(page, "after", "End.");
    const valid = `:::check{#c-fresh ci_check="${ciRun}" negative_control="Break it and the run fails."}\nA check CI proves under a new id.\n:::\n`;
    await paste(page, {
      html: "",
      text: [...brokenCIChecks.map(({ block }) => block), valid].join("\n"),
    });

    // Once the room has settled, the stored document holds all five blocks, and only the valid
    // one carries a ci_check.
    await expect
      .poll(async () => {
        const { markdown } = await getArtifactText(artifactId);
        const blocks = [...markdown.matchAll(/^:::check\{#([a-z-]+)([^}]*)\}/gm)];
        return Object.fromEntries(blocks.map(([, id, rest]) => [id, rest?.includes("ci_check")]));
      })
      .toEqual({
        "c-control": false,
        "c-fresh": true,
        "c-old": false,
        "c-run": false,
        "c-when": false,
      });

    // The editor shows the same: no broken block draws a ci_check, and the valid one does.
    const editor = documentEditor(page);
    const ciCheckOf = (id: string) =>
      editor.locator(`[data-block-id="${id}"] [data-proof-block-attribute="ci_check"]`);
    for (const { id } of brokenCIChecks) {
      await expect(editor.locator(`[data-block-id="${id}"]`)).toBeVisible();
      await expect(ciCheckOf(id)).toHaveCount(0);
    }
    await expect(ciCheckOf("c-fresh")).toHaveText(ciRun);

    // The Activity names each refusal, by block and rule, and none for the valid block.
    await page.goto(`/issues/${issue.key}/activity`);
    const rows = page.getByRole("list", { name: "Issue activity" }).getByRole("listitem");
    for (const { id, rule } of brokenCIChecks) {
      await expect(rows.filter({ hasText: `refused check ${id}: ${rule}` })).toHaveCount(1);
    }
    await expect(rows.filter({ hasText: "refused check c-fresh" })).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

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
 *  (e2e/seed.ts), so it does this before and after: a row that failed before its end must not
 *  leave the next one on another schema. */
async function shipStagedCheckAttributes(): Promise<void> {
  await restoreStagedCheckAttributes();
  await expect
    .poll(() => servedCheckAttributesCreatableSince())
    .toEqual(shippedCheckAttributesCreatableSince());
}

test.describe(() => {
  test.beforeEach(shipStagedCheckAttributes);
  test.afterEach(shipStagedCheckAttributes);

  // A check a Bazel target proves reads its result at the pull request's head from the target's
  // reports, and the tab says where that result came from. Writing a report sends the page no
  // event, so the page is loaded again after each report, as a reader does; the move of the head
  // is a recorded result's, whose event the open page hears.
  // SLOW(>=2s): it waits for the server to install the schema twice, seeds a document of five
  // checks and three recorded results, and loads the tab three times, one load for each state of
  // the reports, besides the two reads of the results that recorded results' events start.
  // @pr: The Verification tab's row for checks a Bazel target proves: each head's own result, and where it came from.
  test("target checks show their current head and provenance @pr", async ({
    browser,
  }, testInfo) => {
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
      await expect(listed.getByTestId("verification-check-pass-stands")).toHaveText(
        "No pass stands"
      );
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
      await expect(cached.getByTestId("verification-check-ci-unproved")).toContainText(
        '"TestCache"'
      );
      await expect(cached.getByTestId("verification-result")).toHaveCount(0);
      await page.screenshot({
        fullPage: true,
        path: testInfo.outputPath("target-checks-moved-head.png"),
      });
    } finally {
      await alice.close();
    }
  });
});
