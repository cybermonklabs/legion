/** @stack real opens the document's live room; where a result's commit stands is the server's
 *  comparison with the PR head */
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
import { connectedDot, documentEditor, paste, placeCaret } from "./editor";
import { fakeGithubCheckRunReads, seedFakeGithub } from "./fake-github-helpers";
import { sql } from "./psql";
import { expect, test } from "./test";
import { asUser } from "./users";

const repository = "acme/widgets";
const firstHead = "1".repeat(40);
const secondHead = "2".repeat(40);

const spec = `:::requirement{#r1}
Every check of the Verification document is listed.
:::

:::requirement{#r2}
A check says whether a pass of it stands.
:::
`;

const tester = { actor: { id: "e2e-tester", kind: "session" as const }, as: "agent" as const };
const reviewer = { actor: { id: "e2e-reviewer", kind: "session" as const }, as: "agent" as const };

async function seedIssue(title: string, head: string) {
  await createProject({ key: "VER", name: "Verification" });
  await putProjectDefaultRepository("VER", repository);
  const issue = await createIssue({ project: "VER", spec, title });
  await putIssueRoleHolders(issue.key, [
    { role: "tester", session: tester.actor.id },
    { role: "reviewer", session: reviewer.actor.id },
  ]);
  await seedFakeGithub({
    [repository]: {
      commit_pulls: { [head]: [7] },
      contents: "read",
      installation_id: 256,
      pull_requests: "read",
      pulls: { "7": { head_sha: head, state: "open", title: `${issue.key} the tab` } },
    },
  });
  return issue;
}

// SLOW(>=2s): 2.3 s - a project, its default repository, a pull request in the fake GitHub, a
test("the Verification tab lists every check of the document, each with the results recorded against it", async ({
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

    const checks = page.getByTestId("verification-check");
    await expect(checks).toHaveCount(3);
    await expect(checks.getByTestId("verification-check-pass-stands")).toHaveText([
      "A pass stands",
      "No pass stands",
      "No pass stands",
    ]);

    const passed = checks.filter({ hasText: "The tab lists every check of the document." });
    await expect(passed).toHaveAttribute("data-pass-stands", "yes");
    await expect(passed.getByTestId("verification-check-roles")).toHaveText("from tester");
    await expect(passed.getByTestId("verification-check-when")).toHaveText("before_merge");
    await expect(passed.getByTestId("verification-check-surface")).toHaveText("browser");
    const result = passed.getByTestId("verification-result");
    await expect(result).toHaveCount(1);
    await expect(result.getByTestId("verification-result-verdict")).toHaveText("Pass");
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

    const failed = checks.filter({ hasText: "A check whose one result failed holds no pass" });
    await expect(failed).toHaveAttribute("data-pass-stands", "no");
    await expect(failed.getByTestId("verification-result-verdict")).toHaveText("Fail");
    await expect(failed.getByTestId("verification-result-failed")).toHaveText("2");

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

test("Verification reads one check's older results only when opened", async ({ browser }) => {
  const issue = await seedIssue("Long verification history", secondHead);
  await createIssueArtifact(issue.key, {
    content: `:::check{#c-long serves="dispatch://${issue.key}/spec#b-r1" surface="cli" run="check" negative_control="Break the check."}
The history of this check.
:::
`,
    name: "verification.md",
  });
  for (let index = 1; index <= 12; index++) {
    await recordCheckResult(
      issue.key,
      {
        check: "c-long",
        commit: secondHead,
        negative_control: "Broke the check and it failed.",
        observed: `Run ${index} counted.`,
        role: "tester",
        run: "check",
        surface: "cli",
        verdict: "pass",
      },
      tester
    );
  }
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const path = `/api/v1/issues/${issue.key}/results`;
    const received = page.waitForResponse((response) => new URL(response.url()).pathname === path);
    await page.goto(`/issues/${issue.key}/verification`);
    const response = await received;
    expect(response.ok()).toBe(true);
    const reads = page.getByTestId("verification-result-observed");
    await expect(reads.first()).toHaveText("Run 12 counted.");
    console.log(`first results response bytes: ${(await response.body()).length}`);
    await expect(reads).toHaveCount(1);
    const older = page.waitForResponse((answer) => {
      const url = new URL(answer.url());
      return url.pathname === path && url.searchParams.get("check") === "c-long";
    });
    await page.getByRole("button", { name: "Show 11 earlier results" }).click();
    expect((await older).ok()).toBe(true);
    await expect(reads).toHaveText(
      Array.from({ length: 12 }, (_, index) => `Run ${12 - index} counted.`)
    );
    const dashboardResults = page.waitForResponse((answer) => {
      const url = new URL(answer.url());
      return url.pathname === path && url.searchParams.get("comparisons") === "none";
    });
    const dashboardCoverage = page.waitForResponse(
      (answer) => new URL(answer.url()).pathname === `/api/v1/issues/${issue.key}/coverage`
    );
    await page.getByRole("tab", { name: "Dashboard" }).click();
    const [compact, coverage] = await Promise.all([dashboardResults, dashboardCoverage]);
    for (const answer of [compact, coverage]) {
      expect(answer.ok()).toBe(true);
      expect(answer.request().headers()["dispatch-trees"]).toBeUndefined();
    }
    await expect(page.getByRole("meter", { name: "Checks passed" })).toHaveAttribute(
      "aria-valuenow",
      "1"
    );
    const { checks } = await compact.json();
    expect(checks[0].compared_with).toEqual([]);
    expect(checks[0].pass_stands.subjects).toBeUndefined();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): 8.3 s, 6.2 s and 5.0 s over three one-worker runs on this pod. The 8.3 s run,
test("a result at a linked pull request's head stands at it, and one at another commit of that repository names it", async ({
  browser,
}) => {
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

    const head = checks.filter({ hasText: "A result at the linked pull request's head" });
    await expect(head.getByTestId("verification-check-compared-with")).toContainText(
      `the head of ${linkedRepository}#9 ${linkedHead}`
    );
    await expect(head.getByTestId("verification-result-commit-stands")).toContainText(
      `At the head of ${linkedRepository}#9 ${linkedHead}`
    );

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

const ciRun = "go-checks";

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
test("a check with ci_check shows the pass its CI run concluded at the issue's open head", async ({
  browser,
}) => {
  const issue = await seedCICheck("CI proves it", {
    conclusion: "success",
    output: { summary: "41 passed", title: "go-checks passed" },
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

    await expect(check.getByTestId("verification-check-ci")).toHaveText(ciRun);
    await expect(check).toHaveAttribute("data-pass-stands", "yes");
    await expect(check.getByTestId("verification-check-roles")).toHaveText("from ci");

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

    const editor = documentEditor(page);
    const ciCheckOf = (id: string) =>
      editor.locator(`[data-block-id="${id}"] [data-proof-block-attribute="ci_check"]`);
    for (const { id } of brokenCIChecks) {
      await expect(editor.locator(`[data-block-id="${id}"]`)).toBeVisible();
      await expect(ciCheckOf(id)).toHaveCount(0);
    }
    await expect(ciCheckOf("c-fresh")).toHaveText(ciRun);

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

// SLOW(>=2s): seeds a project, its default repository, an issue with one check, a merged pull
test("a merged pull request's head reads as the final head of a merged pull request on the Verification tab", async ({
  browser,
}) => {
  await createProject({ key: "VER", name: "Verification" });
  await putProjectDefaultRepository("VER", repository);
  const issue = await createIssue({ project: "VER", spec, title: "Merged pull request head" });
  await putIssueRoleHolders(issue.key, [{ role: "tester", session: tester.actor.id }]);
  await seedFakeGithub({
    [repository]: {
      commit_pulls: { [firstHead]: [7], [secondHead]: [8] },
      contents: "read",
      installation_id: 256,
      pull_requests: "read",
      pulls: {
        "7": {
          head_sha: firstHead,
          merge_commit_sha: "3".repeat(40),
          merged: true,
          merged_at: "2026-11-20T12:00:00Z",
          state: "closed",
          title: `${issue.key} merged head`,
        },
        "8": {
          head_sha: secondHead,
          state: "open",
          title: `${issue.key} open head`,
        },
      },
    },
  });
  await createIssueArtifact(issue.key, {
    content: `How ${issue.key} is proved.

:::check{#c-merged serves="dispatch://${issue.key}/spec#b-r1" surface="browser" run="bun run e2e -- e2e/verification.e2e.ts" negative_control="Drop basis.merged and the tab calls it a plain head."}
The tab names a merged pull request's head as its final head.
:::
`,
    name: "verification.md",
  });
  await recordCheckResult(
    issue.key,
    {
      check: "c-merged",
      commit: firstHead,
      negative_control: "Dropped basis.merged and it read as an open head.",
      observed: "Recorded on merged PR #7 final head.",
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
      check: "c-merged",
      commit: secondHead,
      negative_control: "Dropped basis.merged and it read as an open head.",
      observed: "Recorded on open PR #8 head.",
      role: "tester",
      run: "bun run e2e -- e2e/verification.e2e.ts",
      surface: "browser",
      verdict: "pass",
    },
    tester
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/verification`);
    const check = page.getByTestId("verification-check");
    await expect(check).toHaveCount(1);

    const comparedWith = check.getByTestId("verification-check-compared-with");
    await expect(comparedWith).toContainText(
      `the final head of merged pull request 7 ${firstHead}`
    );
    await expect(comparedWith).toContainText(`the head of pull request 8 ${secondHead}`);

    const results = check.getByTestId("verification-result");
    await expect(results).toHaveCount(2);
    const atMerged = results.filter({ hasText: "Recorded on merged PR #7 final head." });
    await expect(atMerged.getByTestId("verification-result-commit-stands")).toContainText(
      `At the final head of merged pull request 7 ${firstHead}`
    );
    const atOpen = results.filter({ hasText: "Recorded on open PR #8 head." });
    await expect(atOpen.getByTestId("verification-result-commit-stands")).toContainText(
      `At the head of pull request 8 ${secondHead}`
    );
  } finally {
    await alice.close();
  }
});
