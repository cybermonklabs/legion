/** @stack real derives a check CI proves from Dispatch's CI record, which Dispatch's CI intake
 *  fills from the real listener's copies of signed GitHub deliveries; where a result's commit
 *  stands is the server's comparison with the PR head
 *
 *  The Verification tab's rows of a check that names the CI run proving it (`ci_check`). Dispatch
 *  reads such a check only from its own CI record, and only its CI intake writes that record, from
 *  the copy of each GitHub CI delivery the Envoy listener publishes on the CI lane. So these rows
 *  run in the verified OIDC two-process profile with `DISPATCH_E2E_GITHUB_EVENTS=1`
 *  (`verifiedGithubSpecs`, e2e/configurations.ts), whose stack runs the real listener with the CI
 *  copies on (e2e/run-github-listener.sh) on the bus both Dispatch processes read, and they post
 *  each head's CI to it as GitHub delivers it (e2e/github-events.ts), after recording an activation
 *  of Dispatch's CI lane long before that CI (activateCILane): the record reads no head whole
 *  before an activation, nor a fact GitHub made before one. A run without that profile fails each
 *  row at `waitForListener`, naming the profile. */
import {
  createIssue,
  createIssueArtifact,
  createProject,
  putProjectDefaultRepository,
} from "./api";
import { fakeGithubCheckRunReads, seedFakeGithub } from "./fake-github-helpers";
import { activateCILane, postDelivery, waitForCIApplied, waitForListener } from "./github-events";
import { sql } from "./psql";
import { expect, test } from "./test";
import { asUser } from "./users";

const repository = "acme/widgets";
const head = "2".repeat(40);

/** The spec the check serves. A `serves` pointer is refused unless it names a block that exists,
 *  so the requirement is written with the issue, before the check points at it. */
const spec = `:::requirement{#r1}
Every check of the Verification document is listed.
:::
`;

/** The CI run the `ci_check` check names: a job of its own, since a check naming ci-ok, the
 *  verdict over every job, is refused, and a ci-ok run from 2026-12-19T02:00:00Z proves nothing. */
const ciRun = "go-checks";

/** GitHub Actions' App, whose check suite Dispatch's CI record holds whole only beside the suite's
 *  workflow run: here the one attempt of the pull_request run of `.github/workflows/ci.yaml`. */
const actionsApp = { id: 15368, slug: "github-actions" };

/** When GitHub created check suite 41: when its workflow run's one attempt started, before the
 *  suite's run started. Each check_run and check_suite delivery carries it, as GitHub's do; it is
 *  the GitHub time Dispatch's CI record reads the run and the suite as made at, long after the
 *  lane's activation (activateCILane). */
const suiteCreatedAt = "2026-11-12T09:00:00Z";

/** Delivers the one check run `run` of `ciRun` at `head`, the head of pull request 7, to the real
 *  listener as GitHub delivers a whole head, and returns once Dispatch's CI record holds every
 *  delivery (waitForCIApplied): the run's completed check_run, in check suite 41; the suite's
 *  workflow_run, attempt 1 of workflow run 40, the pull_request run of `.github/workflows/ci.yaml`,
 *  completed; and the suite's completed check_suite, which counts the one run. Without the
 *  workflow_run or the check_suite the record holds a gap at the head, and the check reads unread
 *  for read_failed. Each row starts from an emptied database (e2e/reset.ts empties the record's
 *  tables and the lane's controls), so the ids are the row's own. */
async function feedHead(run: { conclusion: string; output: { title: string; summary: string } }) {
  const [owner = "", name = ""] = repository.split("/");
  const fields = {
    repository: {
      default_branch: "main",
      full_name: repository,
      id: 931000,
      name,
      owner: { login: owner },
    },
    sender: { login: "github-actions[bot]", type: "Bot" },
  };
  const deliveries = [
    {
      body: {
        action: "completed",
        check_run: {
          app: actionsApp,
          check_suite: {
            created_at: suiteCreatedAt,
            head_branch: "legion/pr-7",
            head_sha: head,
            id: 41,
          },
          completed_at: "2026-11-12T10:00:00Z",
          conclusion: run.conclusion,
          head_sha: head,
          html_url: `https://github.com/${repository}/actions/runs/40/job/9001`,
          id: 9001,
          name: ciRun,
          output: run.output,
          pull_requests: [],
          started_at: "2026-11-12T09:30:00Z",
          status: "completed",
        },
        ...fields,
      },
      event: "check_run" as const,
    },
    {
      body: {
        action: "completed",
        workflow_run: {
          check_suite_id: 41,
          conclusion: run.conclusion,
          event: "pull_request",
          head_branch: "legion/pr-7",
          head_repository: fields.repository,
          head_sha: head,
          html_url: `https://github.com/${repository}/actions/runs/40`,
          id: 40,
          name: "ci.yaml",
          path: ".github/workflows/ci.yaml",
          pull_requests: [],
          repository: fields.repository,
          run_attempt: 1,
          run_started_at: suiteCreatedAt,
          status: "completed",
        },
        ...fields,
      },
      event: "workflow_run" as const,
    },
    {
      body: {
        action: "completed",
        check_suite: {
          app: actionsApp,
          conclusion: run.conclusion,
          created_at: suiteCreatedAt,
          head_branch: "legion/pr-7",
          head_sha: head,
          id: 41,
          latest_check_runs_count: 1,
          pull_requests: [],
          status: "completed",
          updated_at: "2026-11-12T10:05:00Z",
        },
        ...fields,
      },
      event: "check_suite" as const,
    },
  ];
  const posted: string[] = [];
  for (const { body, event } of deliveries) {
    const answer = await postDelivery(event, body);
    expect(answer.status, `the listener's answer to ${event} delivery ${answer.delivery}`).toBe(
      200
    );
    posted.push(answer.delivery);
  }
  await waitForCIApplied(posted);
}

/** Seeds an issue whose Verification document holds one check CI proves, `c-ci`, which names
 *  `ciRun`; the issue's open pull request 7 at `head`; an activation of Dispatch's CI lane long
 *  before the run (activateCILane); and the one check run `run` there, fed to Dispatch's CI record
 *  through the listener (feedHead). No `pull_request` delivery reaches the server and the results
 *  read only reads the heads Dispatch holds, so the head is staged as the `pull_request` envelope
 *  would have stored it: one `pull_request_heads` row, attributed to the issue by its title. The
 *  fake GitHub holds the pull request and serves no check runs. */
async function seedCICheck(
  title: string,
  run: { conclusion: string; output: { title: string; summary: string } }
) {
  await waitForListener();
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
      commits: [head],
      contents: "read",
      installation_id: 256,
      pull_requests: "read",
      pulls: { "7": { head_sha: head, state: "open", title: `${issue.key} the tab` } },
    },
  });
  await sql(
    `INSERT INTO pull_request_heads (repo, number, head_sha, state, issue_key, attribution_source, title, checked_at)
     VALUES ('${repository}', 7, '${head}', 'open', '${issue.key}', 'title_body', '${issue.key} the tab', now())`
  );
  await activateCILane();
  await feedHead(run);
  return issue;
}

// SLOW(>=2s): a project, its default repository, a Verification document, a staged pull request
// head, a seeded fake GitHub, the CI lane's activation and three signed deliveries the CI intake
// applies, before one load of the tab, whose results read takes the run from Dispatch's CI record.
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
    await expect(result.getByTestId("verification-result-commit")).toHaveText(head);
    await expect(result.getByTestId("verification-result-commit-stands")).toContainText(
      `At the head of pull request 7 ${head}`
    );

    // No answer of the results route asked GitHub for the head's check runs: the run came from
    // Dispatch's CI record. The fake counts every check-runs read since its seed, so a results
    // read that listed them at GitHub would show here.
    expect(answers.length).toBeGreaterThan(0);
    expect(await fakeGithubCheckRunReads()).toEqual({});
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the same seeding and the same one load of the tab as the row above, with the run
// skipped rather than passed.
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
      `CI run ${ciRun} concluded skipped at ${head}, the head of ${repository}#7, which proves nothing.`
    );
    await expect(check).toHaveAttribute("data-pass-stands", "no");
    await expect(check.getByTestId("verification-result")).toHaveCount(0);
    await expect(check.getByTestId("verification-check-no-results")).toHaveCount(0);
  } finally {
    await alice.close();
  }
});
