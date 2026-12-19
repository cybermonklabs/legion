// The delivery pages' e2e fixture, written directly in Postgres: the timeline, the measures and
// the Pipeline page read only stored facts, so these are the rows intake and reconcile would have
// written, without a live GitHub App. One module so the timeline rows, the measures rows, the
// Pipeline rows and the docs screenshots read the same data; the timeline's and the Pipeline's
// facts are `e2e/delivery-fixture.ts`'s, which the stubbed layer's builders read too.
// acme/widgets-shaped placeholders throughout (AGENTS.md: "This repository is public").
import {
  DELIVERY_SETTINGS,
  type DeliveryPull,
  PIPELINE_JOB_NAMES,
  PIPELINE_PULLS,
  PIPELINE_ROUTE_DEPLOY,
  PIPELINE_RUNS,
  type PipelineRun,
  PULL_AUTHOR,
  PULL_REPO,
  pullUrl,
  type RouteDeploy,
  routeDeployADayBefore,
  runUrl,
  SEED_ACTOR,
  seededRunSha,
  TIMELINE_ISSUE,
  TIMELINE_PULLS,
  TIMELINE_ROUTE_DEPLOY,
  TIMELINE_RUNS,
  type TimelineJob,
  type TimelineRun,
} from "./delivery-fixture";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";

const textArray = (values: readonly string[]): string =>
  values.length === 0 ? "ARRAY[]::text[]" : `ARRAY[${values.map(sqlLiteral).join(", ")}]`;
const ACTOR = sqlLiteral(JSON.stringify(SEED_ACTOR));

const S = DELIVERY_SETTINGS;
const SETTINGS = `INSERT INTO delivery_settings (
     singleton, deploy_repo, deploy_workflow_path, production_job_names,
     pr_checks_workflow_path, population_authors, excluded_repos, updated_by
   ) VALUES (
     true, ${sqlLiteral(S.deploy_repo)}, ${sqlLiteral(S.deploy_workflow_path)}, ${textArray(S.production_job_names)},
     ${sqlLiteral(S.pr_checks_workflow_path)}, ${textArray(S.population_authors)}, ${textArray(S.excluded_repos)}, ${ACTOR}
   )`;

/** The head of an insert of population pull requests, which `pullRow` rows follow. */
const PULLS_INSERT = `INSERT INTO delivery_pull_requests (
       repo, number, title, url, author, created_at, merged_at, additions, deletions, rework, issue_key, sessions, partial
     ) VALUES
`;

/** A population pull request as one VALUES row, first written by no session. */
const pullRow = (pull: DeliveryPull): string =>
  `       (${sqlLiteral(PULL_REPO)}, ${pull.number}, ${sqlLiteral(pull.title)}, ${sqlLiteral(pullUrl(pull.number))}, ${sqlLiteral(PULL_AUTHOR)},
        ${sqlLiteral(pull.created_at)}, ${sqlLiteral(pull.merged_at)}, ${pull.additions}, ${pull.deletions}, ${pull.rework}, ${pull.issue_key === null ? "null" : sqlLiteral(pull.issue_key)}, ARRAY[]::text[], false)`;

const orNull = (value: string | null): string => (value === null ? "null" : sqlLiteral(value));

/** A timeline deploy run as one VALUES row: a push on main. */
const timelineRunRow = (run: TimelineRun): string =>
  `       (${sqlLiteral(PULL_REPO)}, ${run.id}, 'deploy', ${sqlLiteral(seededRunSha("timeline", run.id))}, ${sqlLiteral(run.head_commit_at)},
        ${sqlLiteral(run.started_at)}, ${sqlLiteral(run.started_at)}, ${sqlLiteral(run.completed_at)}, ${sqlLiteral(run.conclusion)}, ${sqlLiteral(runUrl(run.id))}, 'main', 'push')`;

/** A timeline run's job as one VALUES row. */
const timelineJobRow = (run: TimelineRun, job: TimelineJob): string =>
  `       (${sqlLiteral(PULL_REPO)}, ${run.id}, ${sqlLiteral(job.name)}, ${orNull(job.started_at)}, ${orNull(job.completed_at)}, ${sqlLiteral(job.conclusion)})`;

/** Each production apply of the deploy repository's runs on main as the deploy the delivery
 *  timeline records of it, and each merged pull request of the deploy repository attributed to the
 *  first of them, by completion, whose run GitHub created after the merge. These fixtures' main is
 *  linear, so that is the first deploy whose commit holds the merge: the row the reconcile's
 *  attribution step stores in pull_request_deploys, which every reader of a pull request's deploy
 *  reads. deliverytest.ShipAsALinearHistory writes the same for the Go tests. Each deploy is the
 *  row RecordProductionDeploys writes for its run: the run's head (seededRunSha, a whole commit,
 *  as deploys_commit_sha_check requires), its production job's completion and its url, so a
 *  reconcile pass that runs during a row finds nothing of it to rewrite. A pull request whose
 *  merge commit is none or empty is attributed under its number in hexadecimal, padded with zeros
 *  to 40. Both statements skip what an earlier fixture of the same database recorded, so two
 *  fixtures can be seeded together, and the second logs the change of each pull request it
 *  attributes (delivery_change_log), as the reconcile's attribution step does, so a live view
 *  reads the pull request again. */
const SHIP_AS_A_LINEAR_HISTORY = [
  `INSERT INTO deploys (repo, program, commit_sha, deployed_at, source, run_id, url, recorded_by, run_completed_at, fanned_out_at)
   SELECT lower(s.deploy_repo), 'delivery', r.head_sha,
     job.completed_at, 'delivery_run', r.run_id, r.url,
     ${ACTOR}, job.completed_at, job.completed_at
   FROM delivery_runs r
   CROSS JOIN delivery_settings s
   CROSS JOIN LATERAL (
     SELECT j.completed_at FROM delivery_run_jobs j
     WHERE j.repo = r.repo AND j.run_id = r.run_id AND j.name = ANY (s.production_job_names)
       AND j.conclusion = 'success' AND j.completed_at IS NOT NULL
       AND (s.production_apply_step_name IS NULL OR j.apply_step IS DISTINCT FROM s.production_apply_step_name
         OR j.apply_step_conclusion = 'success')
     ORDER BY j.completed_at, j.name LIMIT 1
   ) job
   WHERE r.repo = s.deploy_repo AND r.kind = 'deploy' AND r.head_branch = 'main'
   ON CONFLICT DO NOTHING`,
  `WITH attributed AS (
     INSERT INTO pull_request_deploys (repo, number, merge_sha, deploy_id)
     SELECT lower(pr.repo), pr.number, coalesce(nullif(pr.merge_commit_sha, ''), lpad(to_hex(pr.number), 40, '0')), holder.id
     FROM delivery_pull_requests pr
     CROSS JOIN delivery_settings s
     CROSS JOIN LATERAL (
       SELECT d.id FROM deploys d
       JOIN delivery_runs r ON r.repo = s.deploy_repo AND r.run_id = d.run_id
       WHERE d.source = 'delivery_run' AND coalesce(r.created_at, r.started_at) > pr.merged_at
       ORDER BY d.deployed_at, d.run_id LIMIT 1
     ) holder
     WHERE pr.repo = s.deploy_repo AND pr.merged_at IS NOT NULL
     ON CONFLICT DO NOTHING
     RETURNING repo, number
   )
   SELECT delivery_change_log('pull_request', NULL::text, pr.repo, pr.number::text, pr.merged_at, pr.merged_at)
   FROM attributed a
   JOIN delivery_pull_requests pr ON lower(pr.repo) = a.repo AND pr.number = a.number`,
];

/** Records the deploy of each production apply the database holds and the attributions they
 *  give (SHIP_AS_A_LINEAR_HISTORY): what the delivery timeline's record of a deploy and the
 *  reconcile's attribution step write once a production job has succeeded, for a row that adds a
 *  run after its fixture was seeded. */
export async function shipAsALinearHistory(): Promise<void> {
  await sql(...SHIP_AS_A_LINEAR_HISTORY);
}

/** A deploy from the route (`routeDeployADayBefore`) as the route's row of it: a deploy of the
 *  deploy repository with no run, so SHIP_AS_A_LINEAR_HISTORY's attribution does not read it;
 *  recorded when it deployed; and written fanned out, so the fan-out worker owes no
 *  deploy.recorded events for it, as for SHIP_AS_A_LINEAR_HISTORY's rows. */
const routeDeployInsert = (deploy: RouteDeploy): string =>
  `INSERT INTO deploys (repo, program, commit_sha, deployed_at, source, recorded_at, recorded_by, fanned_out_at)
   VALUES (${sqlLiteral(S.deploy_repo)}, ${sqlLiteral(deploy.program)}, ${sqlLiteral(deploy.commit_sha)}, ${sqlLiteral(deploy.deployed_at)}, 'route',
     ${sqlLiteral(deploy.deployed_at)}, ${ACTOR}, ${sqlLiteral(deploy.deployed_at)})`;

/** The slice 1 timeline's fixture, in 2024-06-01 (`TIMELINE_PULLS`, `TIMELINE_RUNS`): two
 *  population pull requests (#1 shipped by deploy run 500 and attributed to ACME-1, a P0 issue; #2
 *  waiting, a rework, with no issue), the deploy run with its jobs, a failed run (501), and a
 *  deploy from the route the day before #1's merge (`TIMELINE_ROUTE_DEPLOY`). */
export async function seedDeliveryFixture(): Promise<void> {
  const I = TIMELINE_ISSUE;
  await sql(
    SETTINGS,
    // Every project names a default assignee, so the column takes none of these rows without
    // one; alice is the person every row of this fixture is read as.
    `INSERT INTO projects (key, name, default_assignee) VALUES ('ACME', 'Acme', 'alice') ON CONFLICT DO NOTHING`,
    `INSERT INTO issues (key, project_key, number, title, status, priority, created_by, rank)
     VALUES (${sqlLiteral(I.key)}, ${sqlLiteral(I.project)}, ${I.number}, ${sqlLiteral(I.title)}, ${sqlLiteral(I.status)}, ${I.priority}, ${ACTOR}, ${sqlLiteral(I.rank)})`,
    `${PULLS_INSERT}${TIMELINE_PULLS.map(pullRow).join(",\n")}`,
    `INSERT INTO delivery_runs (
       repo, run_id, kind, head_sha, head_commit_at, started_at, created_at, completed_at, conclusion, url, head_branch, event
     ) VALUES
${TIMELINE_RUNS.map(timelineRunRow).join(",\n")}`,
    `INSERT INTO delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion) VALUES
${TIMELINE_RUNS.flatMap((run) => run.jobs.map((job) => timelineJobRow(run, job))).join(",\n")}`,
    routeDeployInsert(TIMELINE_ROUTE_DEPLOY),
    ...SHIP_AS_A_LINEAR_HISTORY
  );
}

/** The session-groups fixture, relative to now so the window control's presets see it: two
 *  population pull requests merged in the last seven days, first written by sessions
 *  `e2e-planner-1` and `e2e-planner-2`, and one merged 20 days ago, first written by
 *  `e2e-reviewer`. Each session carries the title Dispatch learns it by: an event the session
 *  wrote with its origin's `session_title` (delivery/agents.go's ResolveSessionTitles). */
export async function seedSessionGroupsFixture(): Promise<void> {
  await sql(
    SETTINGS,
    `INSERT INTO projects (key, name, default_assignee) VALUES ('ACME', 'Acme', 'alice') ON CONFLICT DO NOTHING`,
    `INSERT INTO issues (key, project_key, number, title, status, priority, created_by, rank)
     VALUES ('ACME-7', 'ACME', 7, 'Group the planners', 'todo', 1, ${ACTOR}, 'U')`,
    `INSERT INTO delivery_pull_requests (
       repo, number, title, url, author, created_at, merged_at, additions, deletions, rework, issue_key, sessions, partial
     ) VALUES
       ('acme/widgets', 11, 'feat: plan the widgets', 'https://github.com/acme/widgets/pull/11', 'octocat',
        now() - interval '2 days 1 hour', now() - interval '2 days', 10, 2, false, null, ARRAY['e2e-planner-1'], false),
       ('acme/widgets', 12, 'feat: plan the gadgets', 'https://github.com/acme/widgets/pull/12', 'octocat',
        now() - interval '3 days 1 hour', now() - interval '3 days', 8, 1, false, null, ARRAY['e2e-planner-2'], false),
       ('acme/widgets', 13, 'feat: review the widgets', 'https://github.com/acme/widgets/pull/13', 'octocat',
        now() - interval '20 days 1 hour', now() - interval '20 days', 5, 5, false, null, ARRAY['e2e-reviewer'], false)`,
    `INSERT INTO events (issue_key, seq, type, actor, payload, notify, created_at) VALUES
       ('ACME-7', 1, 'message.created',
        '{"kind":"session","id":"e2e-planner-1","origin":{"session_title":"Planner, first run"}}', '{}', false, now() - interval '4 days'),
       ('ACME-7', 2, 'message.created',
        '{"kind":"session","id":"e2e-planner-2","origin":{"session_title":"Planner, second run"}}', '{}', false, now() - interval '4 days'),
       ('ACME-7', 3, 'message.created',
        '{"kind":"session","id":"e2e-reviewer","origin":{"session_title":"Reviewer"}}', '{}', false, now() - interval '21 days')`
  );
}

/** The measures fixture's window (packages/envoy/internal/dispatch/delivery/measures/testdata/
 *  dora-fixture.json, the prototype's own web/fixtures/dataset.json with its names replaced). */
export const FIXTURE_WINDOW = { from: "2026-08-30T00:00:00Z", to: "2026-09-27T20:00:00Z" } as const;

/** The measures fixture: the prototype fixture's 14 population pull requests and 8 deploy runs,
 *  each run's production job (`widgets-release / widgets-release`) and failed jobs, and project
 *  ACME's four issues, ACME-103 the one open P0 with neither a claim nor a route. Every run is a
 *  push on main. Its expected measures are the prototype's own computeDora with each deploy derived
 *  by its own containment, which counts every deployed pull request's lead time: a deploy from the
 *  route the day before #101's merge, the fixture's first (routeDeployADayBefore), lets Dispatch
 *  count #101's too. */
export async function seedMeasuresFixture(): Promise<void> {
  await sql(
    SETTINGS,
    `INSERT INTO projects (key, name, default_assignee) VALUES ('ACME', 'Acme', 'alice') ON CONFLICT DO NOTHING`,
    `INSERT INTO issues (key, project_key, number, title, status, priority, route, claimed_by, claimed_at, created_by, rank) VALUES
       ('ACME-100', 'ACME', 100, 'Build timeline UI', 'in_progress', 1, null,
        '{"kind":"session","id":"01a1-e2e-session"}', now(), ${ACTOR}, 'U100'),
       ('ACME-101', 'ACME', 101, 'DORA metrics module', 'in_progress', 2, 'role:e2e', null, null, ${ACTOR}, 'U101'),
       ('ACME-102', 'ACME', 102, 'Collector schema', 'done', 1, null, null, null, ${ACTOR}, 'U102'),
       ('ACME-103', 'ACME', 103, 'Production deploy gate flakes', 'triage', 0, null, null, null, ${ACTOR}, 'U103')`,
    `INSERT INTO delivery_pull_requests (
       repo, number, title, url, author, created_at, merged_at, first_commit_at,
       additions, deletions, rework, issue_key, sessions, partial
     ) VALUES
       ('acme/widgets', 101, 'Add timeline zoom brush', 'https://github.com/acme/widgets/pull/101', 'octocat',
        '2026-09-04T18:00:00Z', '2026-09-05T12:00:00Z', '2026-09-04T15:00:00Z', 210, 12, false, 'ACME-100', ARRAY[]::text[], false),
       ('acme/widgets', 102, 'fix: timeline brush jumps on resize', 'https://github.com/acme/widgets/pull/102', 'octocat',
        '2026-09-06T09:00:00Z', '2026-09-06T13:00:00Z', '2026-09-06T08:30:00Z', 18, 4, true, 'ACME-100', ARRAY[]::text[], false),
       ('acme/widgets', 103, 'Add DORA lead-time calc', 'https://github.com/acme/widgets/pull/103', 'octocat',
        '2026-09-07T10:00:00Z', '2026-09-07T16:00:00Z', '2026-09-07T08:00:00Z', 140, 6, false, 'ACME-101', ARRAY[]::text[], false),
       ('acme/widgets', 104, 'Add facet filtering module', 'https://github.com/acme/widgets/pull/104', 'octocat',
        '2026-09-08T09:00:00Z', '2026-09-08T15:00:00Z', '2026-09-08T07:00:00Z', 95, 3, false, 'ACME-100', ARRAY[]::text[], false),
       ('acme/widgets', 105, 'revert: Add facet filtering module', 'https://github.com/acme/widgets/pull/105', 'octocat',
        '2026-09-09T08:00:00Z', '2026-09-09T09:00:00Z', '2026-09-09T07:45:00Z', 3, 95, true, 'ACME-100', ARRAY[]::text[], false),
       ('acme/widgets', 106, 'Add drill-down panel', 'https://github.com/acme/widgets/pull/106', 'octocat',
        '2026-09-10T09:00:00Z', '2026-09-10T17:00:00Z', '2026-09-10T08:00:00Z', 180, 20, false, 'ACME-100', ARRAY[]::text[], false),
       ('acme/widgets', 107, 'hotfix: drill-down panel crash on null issue', 'https://github.com/acme/widgets/pull/107', 'octocat',
        '2026-09-11T10:00:00Z', '2026-09-11T11:00:00Z', '2026-09-11T09:45:00Z', 9, 2, true, 'ACME-100', ARRAY[]::text[], false),
       ('acme/gadgets', 20, 'Add dispatch API client', 'https://github.com/acme/gadgets/pull/20', 'octocat',
        '2026-09-12T09:00:00Z', '2026-09-12T14:00:00Z', '2026-09-12T08:00:00Z', 60, 0, false, 'ACME-102', ARRAY[]::text[], false),
       ('acme/widgets', 108, 'Wire SSE events endpoint', 'https://github.com/acme/widgets/pull/108', 'octocat',
        '2026-09-13T07:00:00Z', '2026-09-13T08:00:00Z', '2026-09-13T06:00:00Z', 75, 5, false, 'ACME-100', ARRAY[]::text[], false),
       ('acme/widgets', 109, 'Add priority facet counts', 'https://github.com/acme/widgets/pull/109', 'octocat',
        '2026-09-13T08:00:00Z', '2026-09-13T08:30:00Z', '2026-09-13T07:00:00Z', 40, 2, false, 'ACME-101', ARRAY[]::text[], false),
       ('acme/widgets', 110, 'Improve waiting-to-deploy step line', 'https://github.com/acme/widgets/pull/110', 'octocat',
        '2026-09-15T09:00:00Z', '2026-09-15T15:00:00Z', '2026-09-15T08:00:00Z', 30, 8, false, 'ACME-100', ARRAY[]::text[], false),
       ('acme/widgets', 111, 'Add component hierarchy filter', 'https://github.com/acme/widgets/pull/111', 'octocat',
        '2026-09-16T09:00:00Z', '2026-09-16T16:00:00Z', '2026-09-16T08:00:00Z', 120, 10, false, null, ARRAY[]::text[], false),
       ('acme/widgets', 112, 'fix: component hierarchy includes grandchildren', 'https://github.com/acme/widgets/pull/112', 'octocat',
        '2026-09-17T07:00:00Z', '2026-09-17T07:30:00Z', '2026-09-17T06:45:00Z', 14, 3, true, null, ARRAY[]::text[], false),
       ('acme/widgets', 113, 'Add rework share metric', 'https://github.com/acme/widgets/pull/113', 'octocat',
        '2026-09-18T09:00:00Z', '2026-09-18T15:00:00Z', '2026-09-18T08:00:00Z', 50, 4, false, 'ACME-101', ARRAY[]::text[], false)`,
    `INSERT INTO delivery_runs (
       repo, run_id, kind, head_sha, head_commit_at, started_at, created_at, completed_at, conclusion, url, head_branch, event
     ) VALUES
      ('acme/widgets', 501, 'deploy', '${seededRunSha("measures", 501)}', '2026-09-05T12:30:00Z', '2026-09-05T12:01:00Z', '2026-09-05T12:01:00Z',
        '2026-09-05T13:05:00Z', 'success', 'https://github.com/acme/widgets/actions/runs/501', 'main', 'push'),
       ('acme/widgets', 502, 'deploy', '${seededRunSha("measures", 502)}', '2026-09-06T13:30:00Z', '2026-09-06T13:35:00Z', '2026-09-06T13:35:00Z',
        '2026-09-06T14:05:00Z', 'success', 'https://github.com/acme/widgets/actions/runs/502', 'main', 'push'),
       ('acme/widgets', 503, 'deploy', '${seededRunSha("measures", 503)}', '2026-09-09T09:30:00Z', '2026-09-09T09:35:00Z', '2026-09-09T09:35:00Z',
        '2026-09-09T10:05:00Z', 'success', 'https://github.com/acme/widgets/actions/runs/503', 'main', 'push'),
       ('acme/widgets', 504, 'deploy', '${seededRunSha("measures", 504)}', '2026-09-13T08:45:00Z', '2026-09-13T08:50:00Z', '2026-09-13T08:50:00Z',
        '2026-09-13T09:05:00Z', 'success', 'https://github.com/acme/widgets/actions/runs/504', 'main', 'push'),
       ('acme/widgets', 505, 'deploy', '${seededRunSha("measures", 505)}', '2026-09-17T07:45:00Z', '2026-09-17T07:50:00Z', '2026-09-17T07:50:00Z',
        '2026-09-17T08:05:00Z', 'success', 'https://github.com/acme/widgets/actions/runs/505', 'main', 'push'),
       ('acme/widgets', 506, 'deploy', '${seededRunSha("measures", 506)}', '2026-09-11T08:00:00Z', '2026-09-11T08:30:00Z', '2026-09-11T08:30:00Z',
        '2026-09-11T09:05:00Z', 'failure', 'https://github.com/acme/widgets/actions/runs/506', 'main', 'push'),
       ('acme/widgets', 507, 'deploy', '${seededRunSha("measures", 507)}', '2026-09-14T08:30:00Z', '2026-09-14T08:35:00Z', '2026-09-14T08:35:00Z',
        '2026-09-14T09:05:00Z', 'failure', 'https://github.com/acme/widgets/actions/runs/507', 'main', 'push'),
       ('acme/widgets', 508, 'deploy', '${seededRunSha("measures", 508)}', '2026-09-19T09:50:00Z', '2026-09-19T10:00:00Z', '2026-09-19T10:00:00Z',
        null, 'cancelled', 'https://github.com/acme/widgets/actions/runs/508', 'main', 'push')`,
    `INSERT INTO delivery_run_jobs (repo, run_id, name, completed_at, conclusion) VALUES
       ('acme/widgets', 501, 'widgets-release / widgets-release', '2026-09-05T13:00:00Z', 'success'),
       ('acme/widgets', 502, 'widgets-release / widgets-release', '2026-09-06T14:00:00Z', 'success'),
       ('acme/widgets', 503, 'widgets-release / widgets-release', '2026-09-09T10:00:00Z', 'success'),
       ('acme/widgets', 504, 'widgets-release / widgets-release', '2026-09-13T09:00:00Z', 'success'),
       ('acme/widgets', 505, 'widgets-release / widgets-release', '2026-09-17T08:00:00Z', 'success'),
       ('acme/widgets', 506, 'integration-test', '2026-09-11T09:00:00Z', 'failure'),
       ('acme/widgets', 507, 'widgets-release / widgets-release', '2026-09-14T09:00:00Z', 'failure')`,
    routeDeployInsert(routeDeployADayBefore(Date.parse("2026-09-05T12:00:00Z"), 0xeb)),
    ...SHIP_AS_A_LINEAR_HISTORY
  );
}

/** One stored Pipeline run and its jobs as VALUES rows: each job starts at `jobStart` and lasts
 *  its minutes; a null conclusion is a job still running. */
function pipelineRun(run: PipelineRun): { run: string; jobs: string[] } {
  const prNumber = run.kind === "pr_checks" ? "7" : "null";
  const started = Date.parse(run.jobStart);
  return {
    run: `(${sqlLiteral(PULL_REPO)}, ${run.id}, '${run.kind}', ${prNumber}, '${seededRunSha("pipeline", run.id)}', '${run.started}', '${run.started}', '${run.started}', '${run.completed}', '${run.conclusion}', '${runUrl(run.id)}', ${orNull(run.branch)}, '${run.event}')`,
    jobs: run.jobs.map(
      (job) =>
        `(${sqlLiteral(PULL_REPO)}, ${run.id}, '${job.name}', '${run.jobStart}', '${new Date(started + job.minutes * 60_000).toISOString()}', ${orNull(job.conclusion)})`
    ),
  };
}

const N = PIPELINE_JOB_NAMES;

/** The Pipeline page's rows (`PIPELINE_RUNS`, `PIPELINE_PULLS`), dated so `?at=PIPELINE_AT`
 *  shows them, the three job names set on the stored settings row, and a deploy from the route
 *  the day before #11's 07:10 merge (`PIPELINE_ROUTE_DEPLOY`), so the one shipped counts its
 *  merge-to-production time. */
export async function seedPipelineRows(): Promise<void> {
  const runs = PIPELINE_RUNS.map(pipelineRun);
  await sql(
    `UPDATE delivery_settings SET staging_e2e_job_name = ${sqlLiteral(N.staging_e2e_job_name)},
       staging_apply_job_name = ${sqlLiteral(N.staging_apply_job_name)}, pr_checks_rollup_job_name = ${sqlLiteral(N.pr_checks_rollup_job_name)}
     WHERE singleton`,
    `${PULLS_INSERT}${PIPELINE_PULLS.map(pullRow).join(",\n")}`,
    `INSERT INTO delivery_runs (
       repo, run_id, kind, pr_number, head_sha, head_commit_at, started_at, created_at, completed_at, conclusion, url, head_branch, event
     ) VALUES ${runs.map((r) => r.run).join(",\n")}`,
    `INSERT INTO delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion) VALUES
       ${runs.flatMap((r) => r.jobs).join(",\n")}`,
    routeDeployInsert(PIPELINE_ROUTE_DEPLOY),
    ...SHIP_AS_A_LINEAR_HISTORY
  );
}

/** The Pipeline page's fixture on a reset database: the delivery settings, then its rows. */
export async function seedPipelineFixture(): Promise<void> {
  await sql(SETTINGS);
  await seedPipelineRows();
}
