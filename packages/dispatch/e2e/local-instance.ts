/** `bun run dispatch:local`: the e2e harness, left running and seeded, with a signed-in URL.
 *  It starts one stack through `e2e/harness-launcher.ts` (`packages/envoy/cmd/dispatch-stack`), on
 *  ports the OS chooses (or those the port variables set), and prints them, so
 *  `DISPATCH_E2E_REUSE_SERVERS=1 <those ports> bunx playwright test ...` runs any spec against this
 *  instance — and empties its database and its fake Envoy, so restart it to reseed.
 *
 *  With `DATABASE_URL` given, the launcher refuses a host that is neither loopback nor a unix
 *  socket before anything touches it (checked early here too, before the web build). Without it,
 *  the launcher starts Postgres itself: from `DISPATCH_E2E_PG_BIN` if set, else its pinned Docker
 *  image (`packages/envoy/internal/testpg/testpgimage`). */

import { fileURLToPath } from "node:url";

import { binDirVariable, type LaunchedStacks, startLauncher } from "./harness-launcher";
import { harnessVariables } from "./harness-ports";
import { harnessProcessCount } from "./harness-processes";
import {
  agentViewRefusal,
  databaseUrlRefusal,
  handOverMessage,
  Interrupted,
  Supervisor,
} from "./local-instance-support";
import { sessionIds } from "./session-ids";

const dispatchPackage = fileURLToPath(new URL("..", import.meta.url));

/** Every foreground step this command runs. Ctrl-C or a SIGTERM interrupts it from the first step
 *  on, so a stop during the web build, the launcher start or the seed stops what has started rather
 *  than leaving it listening. */
const supervisor = new Supervisor();
for (const signal of ["SIGINT", "SIGTERM"] as const) {
  process.on(signal, () => supervisor.interrupt());
}
const untilInterrupted = <T>(step: Promise<T>) => supervisor.untilInterrupted(step);

function check(ok: boolean, what: string): void {
  if (!ok) throw new Error(`smoke failed: ${what}`);
}

let launcher: LaunchedStacks | undefined;

async function main(): Promise<void> {
  // 1. Preconditions: no deployed-server override, one Dispatch process, required tools, and a
  // loopback database if supplied.
  if (process.env.PLAYWRIGHT_BASE_URL) {
    throw new Error("unset PLAYWRIGHT_BASE_URL: this command starts its own servers");
  }
  // It builds, seeds and hands out one server, where two-process mode needs B's build of its own
  // (DISPATCH_E2E_WEB_DIST_B) and serves only the multiprocess specs `bun run e2e:multiprocess` runs.
  if (harnessProcessCount !== 1) {
    throw new Error(
      "unset DISPATCH_E2E_PROCESSES: this command runs one Dispatch server; " +
        "`bun run e2e:multiprocess` runs two"
    );
  }
  const given = process.env.DATABASE_URL?.trim();
  const hasBinDir = (process.env[binDirVariable] ?? "").trim() !== "";
  const hasPgBin = (process.env.DISPATCH_E2E_PG_BIN ?? "").trim() !== "";
  const neededTools = [
    "psql",
    ...(hasBinDir ? [] : ["go"]),
    ...(given || hasPgBin ? [] : ["docker"]),
  ];
  for (const tool of neededTools) {
    if (!Bun.which(tool)) throw new Error(`${tool} is required on PATH`);
  }
  const refusal = given ? databaseUrlRefusal(given) : undefined;
  if (refusal !== undefined) throw new Error(refusal);

  // 2. The SPA, which the server reads from web/dist on every request.
  await supervisor.run(["bun", "run", "build:web"], dispatchPackage);

  // 3. One stack through `dispatch-stack`, ready once Postgres, the fakes, the server and the
  // proxies are up. An interrupt while it starts stops the launcher and rejects with Interrupted.
  launcher = await startLauncher({ signal: supervisor.signal, stacks: 1 });
  const [stack] = launcher.stacks;
  if (stack === undefined) throw new Error("dispatch-stack reported no stack");
  // The e2e modules read the ports and DATABASE_URL when first imported, so import them only now.
  Object.assign(process.env, stack.env);
  const databaseUrl = stack.env.DATABASE_URL ?? given;
  if (!databaseUrl) throw new Error("dispatch-stack reported no DATABASE_URL");

  const { baseUrl, listAgents, listBroadcasts, userHeaders } = await import("./api");
  const { resetDatabase } = await import("./seed");
  const { seedWorkspace, workspaceSessionIds } = await import("./workspace");

  // 4. Reset, seed, and prove the signed-in surfaces over HTTP before handing out the URL. The
  // broadcast's recipient ORDER is deliberately not checked here: e2e/broadcast.e2e.ts owns that
  // assertion, and this instance has to start on a server without the fix so that spec can go
  // red against it. The reset runs only now, after the server's own loopback check let it boot.
  await untilInterrupted(resetDatabase());
  // The Inbox was read settling in 230 ms (the sampler e2e/workspace.ts cites); 15 s is far
  // above that, so only a seed that does not settle fails it.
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
  // The live view rides the live socket, not the API, and Dispatch refuses an agent view whose
  // session id is not a uuid: a seed of named sessions passes every check above and still reads
  // "This session's conversation is unavailable" at /agents/<id>/live.
  // Dispatch answers an agent view's subscribe at once, accepted or refused, so 10 s fails only
  // a Dispatch that does not answer.
  const liveViewBoundMs = 10_000;
  const liveView = await untilInterrupted(
    agentViewRefusal(baseUrl, await userHeaders("alice"), sessionIds.planner, liveViewBoundMs)
  );
  check(liveView === undefined, `the Planner's live view: ${liveView}`);

  // 5. Hand over, and run until Ctrl-C or until one of the processes stops by itself. A password
  // the person gave in DATABASE_URL is printed nowhere (`handOverMessage`).
  const portNames = new Set<string>(Object.values(harnessVariables));
  const ports = Object.fromEntries(
    Object.entries(stack.env).filter(([variable]) => portNames.has(variable))
  );
  console.log(
    handOverMessage({
      baseUrl,
      broadcastId: seeded.broadcast.id,
      plannerSessionId: sessionIds.planner,
      fakeEnvoy: `http://127.0.0.1:${stack.env[harnessVariables.fakeEnvoy]}`,
      databaseUrl,
      supplied: Boolean(given),
      ports,
      env: process.env,
    })
  );
  try {
    await untilInterrupted(launcher.firstExit());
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
    console.error("dispatch:local interrupted before the instance was up");
    exitCode = 130;
  } else {
    console.error(
      `dispatch:local failed: ${error instanceof Error ? error.message : String(error)}`
    );
    exitCode = 1;
  }
}
await launcher?.stop();
await supervisor.stop();
process.exit(exitCode);
