/** The keyed drawing rows' two fleets: one server and one database per build. The drawing-side
 *  proxy gives the existing process and split page/API cookies one origin without making the
 *  builds share schema admission. The ordinary read-only comparison keeps the suite's harness. */

import { mkdtempSync, rmSync } from "node:fs";
import { request } from "node:http";
import { tmpdir } from "node:os";
import { join } from "node:path";

import {
  createIssue,
  createProject,
  e2eAgentToken,
  getArtifactText,
  quiesceDocuments,
} from "../api";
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

/** One build's document holding a fixture, as a keyed row starts from it. */
export interface KeyedSeed {
  readonly issueKey: string;
  readonly artifactId: string;
  /** How the fixture reached the build's database. */
  readonly via: "stored-version hook" | "sql";
  /** The Markdown the build's own document read answered before any key. */
  readonly readBack: { readonly markdown: string };
}

export interface KeyedFleets {
  readonly origin: string;
  /** Stores `fixture` in a fresh document of `build`'s fleet and reads its Markdown back through
   *  that build's own HTTP route. The keyed pair also checks the document socket's full tree. */
  seed(build: DispatchProcess, fixture: DrawingFixture): Promise<KeyedSeed>;
}

/** Calls the test hook `path` on the Dispatch server listening on `port`, as the agent the harness
 *  seeds as, with the fleet origin's `Host` the server's host fence requires: the fleet's proxy
 *  sends every `/_test/` request to both builds, and only the head serves this hook. */
function hookOn(
  port: string,
  origin: string,
  path: string,
  body: object
): Promise<{ readonly status: number; readonly body: unknown }> {
  const sent = JSON.stringify(body);
  const { promise, reject, resolve } = Promise.withResolvers<{ status: number; body: unknown }>();
  const call = request(
    {
      headers: {
        Authorization: `Bearer ${e2eAgentToken}`,
        "Content-Length": Buffer.byteLength(sent),
        "Content-Type": "application/json",
        Host: new URL(origin).host,
      },
      host: "127.0.0.1",
      method: "POST",
      path,
      port: Number(port),
      timeout: 30_000,
    },
    (response) => {
      let text = "";
      response.setEncoding("utf8");
      response.on("data", (chunk: string) => {
        text += chunk;
      });
      response.on("end", () => {
        let parsed: unknown = text;
        try {
          parsed = text === "" ? null : JSON.parse(text);
        } catch {
          // A body that is not JSON is kept as its text for the refusal.
        }
        resolve({ body: parsed, status: response.statusCode ?? 0 });
      });
      response.on("error", reject);
    }
  );
  call.on("timeout", () => call.destroy(new Error(`POST ${path} on port ${port} timed out`)));
  call.on("error", reject);
  call.end(sent);
  return promise;
}

/** Waits for both databases to stop before removing their files, and keeps the files if a stop
 *  fails, so no running Postgres loses its data directory. */
async function stopDatabases(databases: readonly StackDatabase[], dir: string): Promise<void> {
  const stopped = await Promise.allSettled(databases.map((database) => database.stop(true)));
  const failures: unknown[] = [];
  for (const result of stopped) {
    if (result.status === "rejected") failures.push(result.reason);
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) {
    throw new AggregateError(failures, "the keyed fleets' databases did not stop");
  }
  rmSync(dir, { force: true, recursive: true });
}

/** Starts just the drawing proxy and the two servers from the existing listener table, each
 *  server with a Postgres of its own. Stops the servers before their databases, also on failure.
 *  A failure of the start or of `use` is thrown with any teardown failure beside it, never
 *  replaced by one. */
export async function withKeyedFleets(use: (fleets: KeyedFleets) => Promise<void>): Promise<void> {
  const dir = mkdtempSync(join(tmpdir(), "drawing-fleets-"));
  const databases: StackDatabase[] = [];
  let harness: Harness | undefined;
  let primary: { readonly error: unknown } | undefined;
  try {
    const postgres = stackPostgres({ dir, run: `drawing-${process.pid}` });
    if (postgres === undefined) {
      throw new Error(
        "The keyed drawing rows need DISPATCH_E2E_PG_BIN or DISPATCH_E2E_PG_IMAGE for each build's isolated database"
      );
    }
    for (const index of [0, 1]) databases.push(await postgres.start(index));
    const databaseOf = (build: DispatchProcess) => databases[build === "a" ? 0 : 1].url;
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
            DATABASE_URL: databaseOf(build),
            DISPATCH_E2E_SERVER_WEB_DIST: webDistOf(build),
          },
        };
      });
    const started = await startHarness({ env, listeners, logDir: join(dir, "log") });
    harness = started;
    const origin = `http://127.0.0.1:${started.env.DISPATCH_E2E_PORT}`;
    for (const build of ["a", "b"] as const) {
      await sqlAt(databaseOf(build), [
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
        const artifactId = issue.primary_artifact_id;
        let via: KeyedSeed["via"];
        if (build === "a") {
          // The head seeds through its own stored-version hook (SeedStoredVersionForTest), as the
          // rows did in one fleet: the hook refuses a tree this build does not accept and records
          // the issue's task count.
          const path = `/api/v1/artifacts/${artifactId}/_test/stored-version`;
          const answer = await hookOn(started.env.DISPATCH_E2E_PORT_A, origin, path, {
            markdown: fixture.markdown,
            yjs_update_v1_b64: fixture.yjs_update_v1_b64,
          });
          const stored = answer.body as { version?: { number?: unknown } } | null;
          if (answer.status !== 200 || typeof stored?.version?.number !== "number") {
            throw new Error(
              `POST ${path} answered ${answer.status}: ${JSON.stringify(answer.body)}`
            );
          }
          via = "stored-version hook";
        } else {
          // Pinned main serves no stored-version hook, and its own writes store the Markdown with
          // the tree that build derives from it, not the fixture's recorded Yjs update and block
          // ids. So the same update and Markdown bytes are written into its database with SQL,
          // once its room for the new document is drained, so no cached empty tree overwrites
          // them. The read back below holds what pinned main then loads to the fixture's tree.
          await quiesceDocuments({ baseUrl: origin });
          const id = sqlLiteral(artifactId);
          await sqlAt(databaseOf(build), [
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
          via = "sql";
        }
        // The build's own HTTP read must keep the seeded Markdown byte for byte. Its display
        // tree is a sparse parse of this text, not the full loaded Yjs tree; keyedPair checks
        // that full tree from the first sync answer, through its closing SyncStep2, before any key.
        const text = await getArtifactText(artifactId, options);
        expect(
          text.markdown,
          `${fixture.name}: ${build}'s own document read keeps the fixture's Markdown before any key`
        ).toBe(fixture.markdown);
        return { artifactId, issueKey: issue.key, readBack: { markdown: text.markdown }, via };
      },
    });
  } catch (error) {
    primary = { error };
  }
  const teardown: unknown[] = [];
  try {
    await harness?.stop();
  } catch (error) {
    teardown.push(error);
  }
  try {
    await stopDatabases(databases, dir);
  } catch (error) {
    teardown.push(error);
  }
  if (primary !== undefined) {
    if (teardown.length === 0) throw primary.error;
    const first = primary.error instanceof Error ? primary.error.message : String(primary.error);
    throw new AggregateError(
      [primary.error, ...teardown],
      `the keyed fleets failed (${first}), and so did their teardown`
    );
  }
  if (teardown.length === 1) throw teardown[0];
  if (teardown.length > 1) throw new AggregateError(teardown, "the keyed fleets' teardown failed");
}
