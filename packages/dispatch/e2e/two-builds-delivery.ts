import { seedDeliverySettings } from "./delivery-seed";
import { sql } from "./psql";

const SEED_ACTOR = `'{"kind":"system","id":"e2e-seed"}'`;

export async function seedHistoricalDelivery(): Promise<void> {
  await seedDeliverySettings();
  await sql(
    `INSERT INTO projects (key, name, default_assignee) VALUES ('ACME', 'Acme', 'alice') ON CONFLICT DO NOTHING`,
    `INSERT INTO issues (key, project_key, number, title, status, priority, created_by, rank)
     VALUES ('ACME-1', 'ACME', 1, 'Ship the widgets', 'todo', 0, ${SEED_ACTOR}, 'U')`,
    `INSERT INTO delivery_pull_requests (
       repo, number, title, url, author, created_at, merged_at, additions, deletions, rework, issue_key, sessions, partial
     ) VALUES
       ('acme/widgets', 1, 'feat: a shipped widget', 'https://github.com/acme/widgets/pull/1', 'octocat',
        '2024-06-01T00:00:00Z', '2024-06-01T01:00:00Z', 12, 3, false, 'ACME-1', ARRAY[]::text[], false),
       ('acme/widgets', 2, 'fix: a waiting widget', 'https://github.com/acme/widgets/pull/2', 'octocat',
        '2024-06-01T02:00:00Z', '2024-06-01T03:00:00Z', 4, 1, true, null, ARRAY[]::text[], false)`,
    `INSERT INTO delivery_runs (
       repo, run_id, kind, head_sha, head_commit_at, started_at, created_at, completed_at, conclusion, url, head_branch, event
     ) VALUES
       ('acme/widgets', 500, 'deploy', 'a${(500).toString(16).padStart(39, "0")}', '2024-06-01T01:00:00Z',
        '2024-06-01T01:30:00Z', '2024-06-01T01:30:00Z', '2024-06-01T01:40:00Z', 'success', 'https://github.com/acme/widgets/actions/runs/500', 'main', 'push'),
       ('acme/widgets', 501, 'deploy', 'a${(501).toString(16).padStart(39, "0")}', '2024-06-01T03:00:00Z',
        '2024-06-01T12:00:00Z', '2024-06-01T12:00:00Z', '2024-06-01T12:20:00Z', 'failure', 'https://github.com/acme/widgets/actions/runs/501', 'main', 'push')`,
    `INSERT INTO delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion) VALUES
       ('acme/widgets', 500, 'build', '2024-06-01T01:30:00Z', '2024-06-01T01:32:00Z', 'success'),
       ('acme/widgets', 500, 'widgets-release / widgets-release', '2024-06-01T01:32:00Z', '2024-06-01T01:40:00Z', 'success'),
       ('acme/widgets', 501, 'build', '2024-06-01T12:00:00Z', '2024-06-01T12:05:00Z', 'success'),
       ('acme/widgets', 501, 'integration tests', '2024-06-01T12:05:00Z', '2024-06-01T12:20:00Z', 'failure'),
       ('acme/widgets', 501, 'widgets-release / widgets-release', null, null, 'skipped')`,
    `INSERT INTO deploys (repo, program, commit_sha, deployed_at, source, recorded_at, recorded_by, fanned_out_at)
     VALUES ('acme/widgets', 'widgets', '${(0xea).toString(16).padStart(40, "0")}', '2024-05-31T01:00:00.000Z', 'route',
       '2024-05-31T01:00:00.000Z', ${SEED_ACTOR}, '2024-05-31T01:00:00.000Z')`,
    `INSERT INTO deploys (repo, program, commit_sha, deployed_at, source, run_id, url, recorded_by, run_completed_at, fanned_out_at)
     SELECT lower(s.deploy_repo), 'delivery', r.head_sha,
       job.completed_at, 'delivery_run', r.run_id, r.url,
       ${SEED_ACTOR}, job.completed_at, job.completed_at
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
     JOIN delivery_pull_requests pr ON lower(pr.repo) = a.repo AND pr.number = a.number`
  );
}
