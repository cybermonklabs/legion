import { expect, test } from "bun:test";
import { openModel, stageTables, surfaceStepBudgetMs } from "../../model";
import { prepareSurfaces, surfaceGenerationRead } from "../../model/surface-steps";
import type { StoreReader } from "../../sources/store";
import { gradesRefresh } from "./grades";
import { migrations } from "./index";
import { mergeFactsRefresh } from "./merge-facts";

const span = { from: Date.parse("2033-05-02T00:00:00Z"), to: Date.parse("2033-05-02T06:00:00Z") };
const columns = "experiment_id, host, session_id, title, role, started_at, ended_at, evidence";

/**
 * A read model whose published members belong to the launcher experiment `old`, staged for a
 * refresh whose generation adds the launcher experiment `added`, as the core stages it.
 */
function staged(old: string, added: string) {
  const opened = openModel(":memory:", migrations);
  const member = `INSERT INTO %s (${columns})
    VALUES (?, 'box-1', ?, NULL, 'prover', ?, NULL, '["experiment_path"]')`;
  opened.db.run(member.replace("%s", "experiment_memberships"), [old, "s-0", span.from]);
  stageTables(opened.db);
  opened.db.run(
    `INSERT INTO stage_experiment_memberships (${columns}) SELECT ${columns} FROM experiment_memberships`
  );
  opened.db.run(member.replace("%s", "stage_experiment_memberships"), [added, "s-1", span.from]);
  return Object.assign(opened, { [Symbol.dispose]: () => opened.close() });
}

for (const [name, step] of [
  ["merge facts", (store: StoreReader) => mergeFactsRefresh(store, "FIXTURE")],
  ["grades", (store: StoreReader) => gradesRefresh(store, "FIXTURE")],
] as const)
  test(`the ${name} step reads in the same refresh an experiment new in this generation`, async () => {
    using opened = staged("ash-one", "birch-two");
    const asked = new Set<string>();
    const store: StoreReader = async function* (_sql, params) {
      asked.add(String(params.experiment_id));
      yield* [];
    };

    await prepareSurfaces(
      opened.db,
      surfaceGenerationRead(opened.db, "stage_experiment_memberships"),
      [step(store)],
      { ...span, observedAt: span.to, previous: null },
      new AbortController().signal,
      surfaceStepBudgetMs
    );

    expect([...asked].toSorted()).toEqual(["ash-one", "birch-two"]);
  });
