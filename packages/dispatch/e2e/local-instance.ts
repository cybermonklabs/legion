import { fileURLToPath } from "node:url";

import { harnessVariables } from "./harness-ports";
import { entryChunkOf, harnessProcessCount, webDistOf } from "./harness-processes";
import { type Harness, startHarness } from "./harness-start";
import { handOverMessage } from "./local-instance-hand-over";
import {
  agentViewRefusal,
  awaitPostgres,
  databaseUrlRefusal,
  holdConnectionsToTheUrl,
  Interrupted,
  otherRunRefusal,
  type PostgresProbe,
  Supervisor,
} from "./local-instance-support";
import { sqlAt } from "./psql";
import { sessionIds } from "./session-ids";

const dispatchPackage = fileURLToPath(new URL("..", import.meta.url));
const envoyPackage = fileURLToPath(new URL("../../envoy", import.meta.url));
const adminUrl = "postgres://postgres:dispatch@127.0.0.1:55432/postgres?sslmode=disable";
const localDatabase = "dispatch_local";

const supervisor = new Supervisor();
for (const signal of ["SIGINT", "SIGTERM"] as const) {
  process.on(signal, () => supervisor.interrupt());
}
const untilInterrupted = <T>(step: Promise<T>) => supervisor.untilInterrupted(step);
const adminSql = (...statements: string[]) =>
  untilInterrupted(sqlAt(adminUrl, statements, supervisor.signal));

function check(ok: boolean, what: string): void {
  if (!ok) throw new Error(`smoke failed: ${what}`);
}

async function ensureLocalPostgres(boundMs: number): Promise<string> {
  await supervisor.run(["bash", "scripts/dev-postgres.sh"], envoyPackage);
  const probe: PostgresProbe = async (query, limitMs) => {
    const limit = AbortSignal.timeout(limitMs);
    try {
      return await sqlAt(adminUrl, [query], AbortSignal.any([supervisor.signal, limit]));
    } catch (error) {
      if (!limit.aborted) throw error;
      throw new Error(`psql had not answered within ${(limitMs / 1_000).toFixed(1)} s`);
    }
  };
  await awaitPostgres(new URL(adminUrl).host, probe, boundMs, supervisor.signal);
  if ((await adminSql(`select 1 from pg_database where datname = '${localDatabase}'`)) === "") {
    await adminSql(`create database ${localDatabase}`);
  }
  return adminUrl.replace("/postgres?", `/${localDatabase}?`);
}

let harness: Harness | undefined;

async function main(): Promise<void> {
  const otherRun = otherRunRefusal(process.env);
  if (otherRun !== undefined) throw new Error(otherRun);
  holdConnectionsToTheUrl(process.env);
  if (harnessProcessCount !== 1) {
    throw new Error(
      "unset DISPATCH_E2E_PROCESSES: this command runs one Dispatch server; " +
        "`bun run e2e:multiprocess` runs two"
    );
  }
  const given = process.env.DATABASE_URL?.trim();
  for (const tool of ["go", "psql", "flock", "openssl", "python3", ...(given ? [] : ["docker"])]) {
    if (!Bun.which(tool)) throw new Error(`${tool} is required on PATH`);
  }
  const refusal = given ? databaseUrlRefusal(given) : undefined;
  if (refusal !== undefined) throw new Error(refusal);

  const postgresBoundMs = 30_000;
  const databaseUrl = given || (await ensureLocalPostgres(postgresBoundMs));
  process.env.DATABASE_URL = databaseUrl;

  await supervisor.run(["bun", "run", "build:web"], dispatchPackage);

  harness = await startHarness({ signal: supervisor.signal });
  Object.assign(process.env, harness.env);
  const { baseUrl, listAgents, listBroadcasts, userHeaders } = await import("./api");
  const { resetDatabase } = await import("./reset");
  const { seedWorkspace, workspaceSessionIds } = await import("./workspace");

  await untilInterrupted(resetDatabase());
  const seedBoundMs = 15_000;
  const seeded = await untilInterrupted(
    seedWorkspace({ boundMs: seedBoundMs, signal: supervisor.signal })
  );
  const whoami = await fetch(`${baseUrl}/auth/whoami`, { headers: await userHeaders("alice") });
  const identity = (await whoami.json()) as { login?: string };
  check(whoami.status === 200 && identity.login === "alice", "signed-in whoami");
  console.log(seeded.inboxLine);
  const [newest] = await listBroadcasts({ login: "alice" });
  check(newest?.id === seeded.broadcast.id, "broadcast listed");
  const agents = new Set((await listAgents({ login: "alice" })).map((agent) => agent.session_id));
  check(
    workspaceSessionIds.every((id) => agents.has(id)),
    "agents listed"
  );
  const liveViewBoundMs = 10_000;
  const liveView = await untilInterrupted(
    agentViewRefusal(
      baseUrl,
      await userHeaders("alice"),
      sessionIds.planner,
      entryChunkOf(webDistOf("a")),
      liveViewBoundMs
    )
  );
  check(liveView === undefined, `the Planner's live view: ${liveView}`);

  console.log(
    handOverMessage({
      baseUrl,
      broadcastId: seeded.broadcast.id,
      plannerSessionId: sessionIds.planner,
      fakeEnvoy: `http://127.0.0.1:${harness.env[harnessVariables.fakeEnvoy]}`,
      databaseUrl,
      supplied: Boolean(given),
      ports: harness.env,
      env: process.env,
    })
  );
  try {
    await untilInterrupted(harness.firstExit());
  } catch (error) {
    if (error instanceof Interrupted) return;
    throw error;
  }
}

let exitCode = 0;
try {
  await main();
  console.log("Stopping the Dispatch local instance.");
} catch (error) {
  if (error instanceof Interrupted) {
    const why = ["", "interrupted"].includes(error.message) ? "" : `: ${error.message}`;
    console.error(`dispatch:local interrupted before the instance was up${why}`);
    exitCode = 130;
  } else {
    console.error(
      `dispatch:local failed: ${error instanceof Error ? error.message : String(error)}`
    );
    exitCode = 1;
  }
}
await harness?.stop();
await supervisor.stop();
process.exit(exitCode);
