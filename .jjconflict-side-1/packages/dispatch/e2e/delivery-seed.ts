import { sql } from "./psql";

const SEED_ACTOR = `'{"kind":"system","id":"e2e-seed"}'`;

export async function seedDeliverySettings(): Promise<void> {
  await sql(
    `INSERT INTO delivery_settings (
       singleton, deploy_repo, deploy_workflow_path, production_job_names,
       pr_checks_workflow_path, population_authors, excluded_repos,
       staging_e2e_job_name, staging_apply_job_name, pr_checks_rollup_job_name, updated_by
     ) VALUES (
       true, 'acme/widgets', '.github/workflows/deploy.yml', ARRAY['widgets-release / widgets-release'],
       '.github/workflows/pr-checks.yml', ARRAY['octocat'], ARRAY[]::text[],
       'staging-e2e / run', 'staging-release / apply', 'checks-complete', ${SEED_ACTOR}
     )`
  );
}
