/** The keyed drawing rows' two fleets: one server and one database per build. The drawing-side
 *  proxy gives the existing process and split page/API cookies one origin without making the
 *  builds share schema admission. The ordinary read-only comparison keeps the suite's harness. */

import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { createIssue, createProject, quiesceDocuments } from "../api";
import { harnessListeners } from "../harness-listeners";
import { harnessPorts, harnessVariables } from "../harness-ports";
import { type StackDatabase, stackPostgres } from "../harness-postgres";
import { type DispatchProcess, webDistOf } from "../harness-processes";
import { type Harness, startHarness } from "../harness-start";
import { sqlAt } from "../psql";
import { sqlLiteral } from "../seed";
import { expect } from "../test";
import type { DrawingFixture } from "./fixtures";
import { PROJECT } from "./rows";

export interface KeyedFleets {
  readonly origin: string;
  /** Stores the same fixture state in a fresh document through the build's own database. */
  seed(build: DispatchProcess, fixture: DrawingFixture): Promise<string>;
}

/** Waits for both databases to stop before removing their files, and keeps the files if a stop
 *  fails, so no running Postgres loses its data directory. */
async function stopDatabases(databases: readonly StackDatabase[], dir: string): Promise<void> {
  const stopped = await Promise.allSettled(databases.map((database) => database.stop(true)));
  const failure = stopped.find((result) => result.status === "rejected");
  if (failure !== undefined) throw failure.reason;
  rmSync(dir, { force: true, recursive: true });
}

/** Starts just the drawing proxy and the two servers from the existing listener table, each
 *  server with a Postgres of its own. Stops the servers before their databases, also on failure. */
export async function withKeyedFleets(use: (fleets: KeyedFleets) => Promise<void>): Promise<void> {
  const dir = mkdtempSync(join(tmpdir(), "drawing-fleets-"));
  const databases: StackDatabase[] = [];
  let harness: Harness | undefined;
  try {
    const postgres = stackPostgres({ dir, run: `drawing-${process.pid}` });
    if (postgres === undefined) {
      throw new Error(
        "The keyed drawing rows need DISPATCH_E2E_PG_BIN or DISPATCH_E2E_PG_IMAGE for each build's isolated database"
      );
    }
    for (const index of [0, 1]) databases.push(await postgres.start(index));
    expect(databases[0].url, "the builds have different databases").not.toBe(databases[1].url);
    const ports = harnessPorts();
    const env: Record<string, string> = { DISPATCH_E2E_STACKS: "" };
    for (const [key, variable] of Object.entries(harnessVariables)) {
      // The fake listeners already belong to this worker. The drawing proxy and Dispatch
      // listeners need ports of their own, not the suite harness's ports from its manifest.
      env[variable] = key.startsWith("fake")
        ? String(ports[key as keyof typeof ports].port || "")
        : "";
    }
    const listeners = harnessListeners
      .filter((listener) => ["round-robin-proxy", "dispatch-a", "dispatch-b"].includes(listener.id))
      .map((listener) => {
        if (listener.key !== "dispatchA" && listener.key !== "dispatchB") return listener;
        const build = listener.key === "dispatchA" ? "a" : "b";
        return {
          ...listener,
          env: {
            ...listener.env,
            DATABASE_URL: databases[build === "a" ? 0 : 1].url,
            DISPATCH_E2E_SERVER_WEB_DIST: webDistOf(build),
          },
        };
      });
    harness = await startHarness({ env, listeners, logDir: join(dir, "log") });
    const origin = `http://127.0.0.1:${harness.env.DISPATCH_E2E_PORT}`;
    for (const build of ["a", "b"] as const) {
      await sqlAt(databases[build === "a" ? 0 : 1].url, [
        "insert into people (email) values ('alice'), ('bob') on conflict do nothing",
      ]);
      await createProject(
        { default_assignee: "alice", key: PROJECT, name: "Drawing" },
        { as: "agent", baseUrl: origin, process: build }
      );
    }
    await use({
      origin,
      seed: async (build, fixture) => {
        const options = { as: "agent", baseUrl: origin, process: build } as const;
        const issue = await createIssue(
          { force: true, project: PROJECT, title: `Seeded ${fixture.name}` },
          options
        );
        // Issue creation can leave an empty resident room. Drain it before installing the
        // fixture's whole state, so no cached empty tree can overwrite the seed. This hook
        // exists in both builds; the stored-version fixture hook does not exist in pinned main.
        await quiesceDocuments({ baseUrl: origin });
        const id = sqlLiteral(issue.primary_artifact_id);
        await sqlAt(databases[build === "a" ? 0 : 1].url, [
          "begin",
          `select pg_advisory_xact_lock(hashtext(${id}))`,
          `delete from doc_snapshots where artifact_id = ${id}`,
          `delete from doc_checkpoints where artifact_id = ${id}`,
          `delete from doc_updates where artifact_id = ${id}`,
          `insert into doc_updates (artifact_id, version, update, content_changed)
             values (${id}, 1, decode(${sqlLiteral(fixture.yjs_update_v1_b64)}, 'base64'), true)`,
          `insert into artifact_versions (artifact_id, number, markdown, authors, doc_update_version)
             select ${id}, coalesce(max(number), 0) + 1, ${sqlLiteral(fixture.markdown)}, '[]', 1
             from artifact_versions where artifact_id = ${id}`,
          "commit",
        ]);
        return issue.key;
      },
    });
  } finally {
    try {
      await harness?.stop();
    } finally {
      await stopDatabases(databases, dir);
    }
  }
}
