// The facts of the delivery pages' e2e fixture that `e2e/delivery-seed.ts` writes into Postgres:
// the settings row, the timeline's issue, pull requests and deploy runs, the Pipeline page's runs
// and pull requests, and the deploy from the route each of the two records before its first
// merge. Data only, with no import, so the stubbed layer's builders read the same facts the seed
// writes without loading the harness (`e2e/stub/answers/`). acme/widgets-shaped placeholders
// throughout (AGENTS.md: "This repository is public").

/** Who the fixture's rows name as their writer. */
export const SEED_ACTOR = { kind: "system", id: "e2e-seed" } as const;

/** The delivery settings row: the deploy workflow, its production job and the population. */
export const DELIVERY_SETTINGS = {
  deploy_repo: "acme/widgets",
  deploy_workflow_path: ".github/workflows/deploy.yml",
  production_job_names: ["widgets-release / widgets-release"],
  pr_checks_workflow_path: ".github/workflows/pr-checks.yml",
  population_authors: ["octocat"],
  excluded_repos: [],
} as const;

/** The three job names the Pipeline page's rows set on the settings row. */
export const PIPELINE_JOB_NAMES = {
  staging_e2e_job_name: "staging-e2e / run",
  staging_apply_job_name: "staging-release / apply",
  pr_checks_rollup_job_name: "checks-complete",
} as const;

/** The hex digit of each fixture that seeds delivery runs, so that one run id in two fixtures
 *  (run 501 of the timeline and of the measures) gives two shas. */
const RUN_SHA_PREFIX = { live: "d", measures: "b", pipeline: "c", timeline: "a" } as const;

/** The head sha of a seeded run: its fixture's hex digit, then its run id in hex, padded with
 *  zeros to 40 lower-case hex digits in all. A whole commit sha, because the delivery reconcile
 *  records each production deploy's run under its head sha, and the `deploys` table takes only
 *  40 lower-case hex there (`deploys_commit_sha_check`): a short sha such as `deadbeef` failed
 *  every reconcile pass that ran during a row. One run, one sha, shared with no other run. */
export function seededRunSha(fixture: keyof typeof RUN_SHA_PREFIX, runId: number): string {
  return RUN_SHA_PREFIX[fixture] + runId.toString(16).padStart(39, "0");
}

/** A population pull request as `delivery_pull_requests` holds it. */
export interface DeliveryPull {
  readonly number: number;
  readonly title: string;
  readonly created_at: string;
  readonly merged_at: string;
  readonly additions: number;
  readonly deletions: number;
  readonly rework: boolean;
  readonly issue_key: string | null;
}

/** Every fixture pull request's repository, author and address. */
export const PULL_REPO = "acme/widgets";
export const PULL_AUTHOR = "octocat";
export const pullUrl = (number: number): string => `https://github.com/${PULL_REPO}/pull/${number}`;
export const runUrl = (id: number): string => `https://github.com/${PULL_REPO}/actions/runs/${id}`;

/** A deploy of the deploy repository from the route (`POST /api/v2/deploys`), which ships
 *  nothing: its program, its commit and when it deployed. */
export interface RouteDeploy {
  readonly program: string;
  readonly commit_sha: string;
  readonly deployed_at: string;
}

/** The route's deploy a day before `firstMerge`, a fixture's first merge in milliseconds since
 *  the epoch. A pull request merged before its repository's first recorded deploy, of any source,
 *  reads deployed all the same but counts no lead time to production
 *  (delivery.PullRequestDeploy.LeadTimed), so a fixture whose lead times a page reads records one
 *  before its first merge, as the Go fixtures' recordDeployBefore (api/delivery_deployed_test.go)
 *  does. A route's deploy has no run, so neither the attribution `e2e/delivery-seed.ts` writes nor
 *  the timeline's deploys, which are runs, read it. Its program is not the timeline's `delivery`,
 *  and it deployed before every merge, so no pull request's attribution can take it. Its commit is
 *  `commit` in hexadecimal, padded with zeros to 40 (deploys_commit_sha_check), as the Go fixture
 *  writes its own; each fixture gives its own commit and time, since review-seed.ts and the docs
 *  harness seed two of these fixtures into one database. */
export function routeDeployADayBefore(firstMerge: number, commit: number): RouteDeploy {
  return {
    program: "widgets",
    commit_sha: commit.toString(16).padStart(40, "0"),
    deployed_at: new Date(firstMerge - 24 * 60 * 60_000).toISOString(),
  };
}

/** The timeline's one issue: ACME-1, a P0 nobody claimed. */
export const TIMELINE_ISSUE = {
  key: "ACME-1",
  project: "ACME",
  number: 1,
  title: "Ship the widgets",
  status: "todo",
  priority: 0,
  rank: "U",
} as const;

/** The slice 1 timeline's pull requests, in 2024-06-01: #1 shipped by deploy run 500 and
 *  attributed to ACME-1; #2 waiting, a rework, with no issue. */
export const TIMELINE_PULLS: readonly DeliveryPull[] = [
  {
    number: 1,
    title: "feat: a shipped widget",
    created_at: "2024-06-01T00:00:00Z",
    merged_at: "2024-06-01T01:00:00Z",
    additions: 12,
    deletions: 3,
    rework: false,
    issue_key: TIMELINE_ISSUE.key,
  },
  {
    number: 2,
    title: "fix: a waiting widget",
    created_at: "2024-06-01T02:00:00Z",
    merged_at: "2024-06-01T03:00:00Z",
    additions: 4,
    deletions: 1,
    rework: true,
    issue_key: null,
  },
];

/** One job of a timeline run; a job that never started has no times. */
export interface TimelineJob {
  readonly name: string;
  readonly started_at: string | null;
  readonly completed_at: string | null;
  readonly conclusion: string;
}

/** One deploy run of the timeline: a push on main. */
export interface TimelineRun {
  readonly id: number;
  readonly head_commit_at: string;
  readonly started_at: string;
  readonly completed_at: string;
  readonly conclusion: string;
  readonly jobs: readonly TimelineJob[];
}

/** The timeline's deploy runs: 500 ships #1; 501 fails its integration tests and skips the
 *  production job. */
export const TIMELINE_RUNS: readonly TimelineRun[] = [
  {
    id: 500,
    head_commit_at: "2024-06-01T01:00:00Z",
    started_at: "2024-06-01T01:30:00Z",
    completed_at: "2024-06-01T01:40:00Z",
    conclusion: "success",
    jobs: [
      {
        name: "build",
        started_at: "2024-06-01T01:30:00Z",
        completed_at: "2024-06-01T01:32:00Z",
        conclusion: "success",
      },
      {
        name: "widgets-release / widgets-release",
        started_at: "2024-06-01T01:32:00Z",
        completed_at: "2024-06-01T01:40:00Z",
        conclusion: "success",
      },
    ],
  },
  {
    id: 501,
    head_commit_at: "2024-06-01T03:00:00Z",
    started_at: "2024-06-01T12:00:00Z",
    completed_at: "2024-06-01T12:20:00Z",
    conclusion: "failure",
    jobs: [
      {
        name: "build",
        started_at: "2024-06-01T12:00:00Z",
        completed_at: "2024-06-01T12:05:00Z",
        conclusion: "success",
      },
      {
        name: "integration tests",
        started_at: "2024-06-01T12:05:00Z",
        completed_at: "2024-06-01T12:20:00Z",
        conclusion: "failure",
      },
      {
        name: "widgets-release / widgets-release",
        started_at: null,
        completed_at: null,
        conclusion: "skipped",
      },
    ],
  },
];

/** The timeline's deploy from the route, the day before #1's merge, its first, so #1 counts its
 *  lead time. */
export const TIMELINE_ROUTE_DEPLOY = routeDeployADayBefore(
  Math.min(...TIMELINE_PULLS.map((pull) => Date.parse(pull.merged_at))),
  0xea
);

/** The window `/delivery` is opened on to see the timeline's rows, as a query string without the
 *  leading "?": it spans the day that fixture writes its pull requests and runs in. It is read
 *  from here by `e2e/delivery.e2e.ts`, by `e2e/review-seed.ts`, which hands it to the review
 *  layers, and by the stubbed layer's builders, rather than written out in each, because a window
 *  that no longer spans the rows fails nothing: `/delivery` still draws its heading, so a
 *  readiness locator passes and the baseline silently becomes an empty chart. */
export const TIMELINE_FIXTURE_QUERY = "from=2024-06-01T00%3A00%3A00Z&to=2024-06-02T00%3A00%3A00Z";

/** The Pipeline page's pinned "today" (`?at=`): the e2e rows and the docs screenshot show the
 *  seven days ending on its day, 2026-09-26 to 2026-10-02. */
export const PIPELINE_AT = "2026-10-02T12:00:00Z";

/** A time on 2026-09-<day> (a day past 30 rolls into October), as the prototype's
 *  collector/tests/test_pipeline.py `_ts` writes it. */
export function fixtureTime(day: number, hour: number, minute = 0): string {
  return new Date(Date.UTC(2026, 8, day, hour, 0, 0) + minute * 60_000).toISOString();
}

/** One job of a Pipeline run: it starts at its run's `jobStart` and lasts its minutes; a null
 *  conclusion is a job still running. */
export interface PipelineJob {
  readonly name: string;
  readonly minutes: number;
  readonly conclusion: string | null;
}

/** One stored run of the Pipeline page and its jobs. */
export interface PipelineRun {
  readonly id: number;
  readonly kind: "pr_checks" | "deploy";
  readonly started: string;
  readonly completed: string;
  readonly conclusion: string;
  readonly branch: string | null;
  readonly event: string;
  readonly jobStart: string;
  readonly jobs: readonly PipelineJob[];
}

const job = (
  name: string,
  minutes: number,
  conclusion: string | null = "success"
): PipelineJob => ({
  conclusion,
  minutes,
  name,
});

const check = (
  id: number,
  day: number,
  hour: number,
  minutes: number,
  conclusion: string,
  jobs: readonly PipelineJob[],
  event = "pull_request"
): PipelineRun => ({
  branch: null,
  completed: fixtureTime(day, hour, minutes),
  conclusion,
  event,
  id,
  jobStart: fixtureTime(day, hour),
  jobs,
  kind: "pr_checks",
  started: fixtureTime(day, hour),
});

const deploy = (
  id: number,
  branch: string,
  event: string,
  jobs: readonly PipelineJob[]
): PipelineRun => ({
  branch,
  completed: fixtureTime(32, 12),
  conclusion: "success",
  event,
  id,
  jobStart: fixtureTime(32, 9),
  jobs: [job("staging-e2e / inventory", 0, "skipped"), ...jobs],
  kind: "deploy",
  started: fixtureTime(32, 8),
});

/** The Pipeline page's runs: the ones the prototype's collector/tests/test_pipeline.py builds in
 *  code, with placeholder job names (the API test `api/delivery_pipeline_test.go` seeds the same
 *  rows), dated so `?at=PIPELINE_AT` shows them. PR checks: the failing-jobs runs (today, two
 *  failures and a cancelled run; yesterday, a success and a failure before the 24 hours) and 50
 *  build / unit results to rank among the slowest jobs, every one a `pull_request` run, plus a
 *  `merge_group` run no card counts. Deploys (run ids 601-606, clear of the measures fixture's
 *  501-508, so the docs harness seeds both): four push runs on main naming the three settings'
 *  jobs, plus a workflow_dispatch run and a push on feature/x no card counts. */
export const PIPELINE_RUNS: readonly PipelineRun[] = [
  check(1, 32, 8, 30, "failure", [
    job("build / unit", 29, "failure"),
    job("checks-complete", 0.5, "failure"),
    job("lint", 5),
  ]),
  check(2, 32, 10, 30, "failure", [job("build / unit", 29, "failure"), job("lint", 5, "failure")]),
  check(3, 31, 13, 30, "success", [
    job("build / unit", 29),
    job("lint", 5),
    job("docs", 0, "skipped"),
  ]),
  check(4, 31, 6, 30, "failure", [job("typecheck", 4, "failure")]),
  check(5, 32, 11, 10, "cancelled", [job("build / unit", 9, "failure")]),
  ...Array.from({ length: 50 }, (_, i) =>
    check(100 + i, 27 + (i % 5), 8, 95, "success", [job("build / unit", 90 + i)])
  ),
  check(900, 32, 9, 20, "success", [job("build / unit", 19)], "merge_group"),
  deploy(601, "main", "push", [
    job("staging-release / apply", 7),
    job("staging-e2e / run", 40),
    job("widgets-release / widgets-release", 9),
  ]),
  deploy(602, "main", "push", [
    job("staging-release / apply", 8),
    job("staging-e2e / run", 70, "failure"),
    job("widgets-release / widgets-release", 0, "skipped"),
  ]),
  deploy(603, "main", "push", [
    job("staging-release / apply", 9),
    job("staging-e2e / run", 3, "cancelled"),
  ]),
  deploy(604, "main", "push", [job("staging-release / apply", 0, null)]),
  deploy(605, "main", "workflow_dispatch", [
    job("staging-release / apply", 99, "failure"),
    job("staging-e2e / run", 99, "failure"),
  ]),
  deploy(606, "feature/x", "push", [
    job("staging-e2e / run", 30),
    job("widgets-release / widgets-release", 9),
  ]),
];

/** The Pipeline page's two pull requests merged today: #11 shipped by run 601 (created 08:00,
 *  after its 07:10 merge), #12 still waiting. */
export const PIPELINE_PULLS: readonly DeliveryPull[] = [
  {
    number: 11,
    title: "feat: a piped widget",
    created_at: fixtureTime(32, 7),
    merged_at: fixtureTime(32, 7, 10),
    additions: 3,
    deletions: 1,
    rework: false,
    issue_key: null,
  },
  {
    number: 12,
    title: "feat: a waiting widget",
    created_at: fixtureTime(32, 9),
    merged_at: fixtureTime(32, 10),
    additions: 2,
    deletions: 0,
    rework: false,
    issue_key: null,
  },
];

/** The Pipeline page's deploy from the route, the day before #11's 07:10 merge, its first, so #11
 *  counts its merge-to-production time. */
export const PIPELINE_ROUTE_DEPLOY = routeDeployADayBefore(
  Math.min(...PIPELINE_PULLS.map((pull) => Date.parse(pull.merged_at))),
  0xec
);
