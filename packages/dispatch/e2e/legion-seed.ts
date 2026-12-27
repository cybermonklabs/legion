import { sql } from "./psql";

const SEED_ACTOR = `'{"kind":"user","id":"alice"}'`;

export const LEGION_PROJECT = "ACME";

export async function seedLegionProject(): Promise<void> {
  await sql(
    `INSERT INTO projects (key, name, default_assignee) VALUES ('${LEGION_PROJECT}', 'Acme', 'alice') ON CONFLICT DO NOTHING`,
    `INSERT INTO people (email) VALUES ('alice') ON CONFLICT DO NOTHING`
  );
}

export async function seedLegionDaemon(stateUrl: string): Promise<void> {
  await seedLegionProject();
  await sql(
    `INSERT INTO legion_settings (project, state_url, created_by, updated_at)
       VALUES ('${LEGION_PROJECT}', '${stateUrl}', ${SEED_ACTOR}, now())`
  );
}
