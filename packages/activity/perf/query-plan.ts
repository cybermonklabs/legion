import type { Database, SQLQueryBindings } from "bun:sqlite";
import assert from "node:assert/strict";
import { dirname, join } from "node:path";
import { createHandler } from "../server/http";
import { type Model, openModel } from "../server/model";
import { timelineSchema } from "../shared/timeline";
import { verifyLarge } from "./expectations";
import { fixtureSources } from "./fixture";
import { caller, callerHeader, type Fixture } from "./support";

function observePlans(db: Database, plans: string[]): Database {
  return new Proxy(db, {
    get(target, property, receiver) {
      if (property === "query") {
        return (sql: string) => {
          const statement = target.query(sql);
          return new Proxy(statement, {
            get(query, method, statementReceiver) {
              if (method === "all") {
                return (...parameters: SQLQueryBindings[]) => {
                  const explain = target.prepare<{ detail: string }, SQLQueryBindings[]>(
                    `EXPLAIN QUERY PLAN ${sql}`
                  );
                  try {
                    for (const { detail } of explain.all(...parameters)) plans.push(detail);
                  } finally {
                    explain.finalize();
                  }
                  return query.all(...parameters);
                };
              }
              const value = Reflect.get(query, method, statementReceiver);
              return typeof value === "function" ? value.bind(query) : value;
            },
          });
        };
      }
      const value = Reflect.get(target, property, receiver);
      return typeof value === "function" ? value.bind(target) : value;
    },
  });
}

function requireProjectSearch(plans: string[]) {
  const scan = plans.find((plan) => /^SCAN issues\b/.test(plan));
  assert.equal(scan, undefined, `Project query performs a full issues scan: ${scan}`);
  const search = plans.find((plan) => /^SEARCH issues USING .*\(project=\?/.test(plan));
  assert.ok(
    search,
    `SQLite reported no project-key search in the Timeline query plan:\n${plans.join("\n")}`
  );
  return search;
}

export async function verifyProjectPlan(
  fixture: Fixture,
  red: boolean,
  runArtifact: (mutant: Fixture) => Promise<void>
) {
  const surfaces = await loadSurfaceModules();
  const migrations = surfaces.flatMap((surface) => surface.migrations ?? []);
  const model = openModel(fixture.dbPath, migrations);
  try {
    async function readPlan(model: Model) {
      const plans: string[] = [];
      const handler = createHandler(
        surfaces.flatMap((surface) =>
          surface.routes({
            model: { ...model, db: observePlans(model.db, plans) },
            sources: fixtureSources(fixture.from, fixture.to),
          })
        )
      );
      const query = new URLSearchParams({
        project: "LINUX",
        from: new Date(fixture.from).toISOString(),
        to: new Date(fixture.to).toISOString(),
      });
      const response = await handler(
        new Request(`http://127.0.0.1/api/timeline?${query}`, {
          headers: { [callerHeader]: caller },
        })
      );
      const body = await response.text();
      assert.equal(response.status, 200, body.slice(0, 500));
      verifyLarge(timelineSchema.parse(JSON.parse(body)), fixture);
      return plans;
    }

    const row = model.db.query<{ rows: number }, []>("SELECT count(*) AS rows FROM issues").get();
    assert.equal(
      row?.rows,
      8_361,
      "Expected 169 Linux issues and 8,192 outsider issues in the scan control"
    );
    // The artifact uses a separate SQLite connection, so the index removal must be committed.
    const mutant = {
      ...fixture,
      dbPath: join(dirname(fixture.dbPath), "without-project-index.sqlite"),
    };
    model.db.query("VACUUM INTO ?").run(mutant.dbPath);
    const mutantModel = openModel(mutant.dbPath, migrations);
    try {
      mutantModel.db.exec("DROP INDEX issues_project");
      await runArtifact(mutant);
      const plans = await readPlan(mutantModel);
      if (red) requireProjectSearch(plans);
      assert.throws(() => requireProjectSearch(plans), /Project query performs a full issues scan/);
      console.log(
        `Without the project index: ${plans.find((plan) => /^SCAN issues\b/.test(plan))} across ${row.rows} issues (same response totals)`
      );
    } finally {
      mutantModel.close();
    }
    console.log(
      `With the project index: ${requireProjectSearch(await readPlan(model))} for 169 Linux issues`
    );
  } finally {
    model.close();
  }
}
