/** Prepares the command bar evaluation fixture: the Dispatch seed for `going-eval seed`
 *  and the session roster for the fake Envoy. Call it after the fake Envoy starts and before
 *  Dispatch starts. */

import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { goOutput } from "@legion/test-fixtures/go-command";

import { harnessVariables } from "./harness-ports";

const envoyPackage = fileURLToPath(new URL("../../envoy", import.meta.url));

/** How long the seed may take: a cold `go run` builds the command first, as run-server.sh builds
 *  the server, so it gets the server's ten minutes. */
const seedMs = 600_000;

/** One agent session of the seed, as `going-eval seed --envoy-fixture-out` writes it
 *  (eval.Session). */
interface SeedSession {
  readonly id: string;
  readonly role: string;
  readonly title: string;
  readonly state: "live" | "unresponsive" | "gone";
  /** When it was last seen. A gone session has none, since Envoy keeps no record of it; every
   *  other session has one, which eval.LoadSeed refuses a seed without. */
  readonly last_seen?: string;
}

/** Seeds the database `environment.DATABASE_URL` names with the eval's seed, and puts the seed's
 *  sessions in the fake Envoy `environment` names the port of. A failure is thrown with the
 *  command's own words. */
export async function seedEval(
  environment: NodeJS.ProcessEnv,
  signal?: AbortSignal
): Promise<void> {
  const databaseURL = environment.DATABASE_URL;
  const envoyPort = environment[harnessVariables.fakeEnvoy];
  if (!databaseURL || !envoyPort) {
    throw new Error(
      `the eval's seed needs DATABASE_URL and ${harnessVariables.fakeEnvoy}, the database it ` +
        "fills and the fake Envoy that holds its sessions"
    );
  }
  const dir = mkdtempSync(join(tmpdir(), "dispatch-e2e-eval-seed-"));
  try {
    const fixture = join(dir, "sessions.json");
    try {
      const stdout = await goOutput(
        [
          "run",
          "./cmd/going-eval",
          "seed",
          "--database-url",
          databaseURL,
          "--envoy-fixture-out",
          fixture,
        ],
        {
          cwd: envoyPackage,
          env: environment,
          signal: AbortSignal.any([
            ...(signal === undefined ? [] : [signal]),
            AbortSignal.timeout(seedMs),
          ]),
        }
      );
      process.stderr.write(stdout);
    } catch (error) {
      // goOutput's error carries go's stderr as `stderr`, which says why the seed refused; its
      // message stays out, since it names the command line, whose database URL can hold a password.
      const stderr =
        error instanceof Error && "stderr" in error ? String(error.stderr ?? "").trim() : "";
      throw new Error(
        `The Dispatch e2e harness could not write the eval's seed${stderr === "" ? "" : `: ${stderr}`}`
      );
    }
    const sessions = JSON.parse(readFileSync(fixture, "utf8")) as SeedSession[];
    await handEnvoy(`http://127.0.0.1:${envoyPort}`, sessions);
  } finally {
    rmSync(dir, { force: true, recursive: true });
  }
}

/** Seeds the fake Envoy at `origin` with `sessions`: each one registered, then an unresponsive one
 *  set so since its last heartbeat and a gone one dropped from the listener's store and list, as
 *  e2e/fake-envoy.ts models a session that has ended. A live one is stamped live at each read. */
async function handEnvoy(origin: string, sessions: readonly SeedSession[]): Promise<void> {
  await fixtureCall(
    origin,
    "PUT",
    "/__fixture/sessions",
    sessions.map((session) => ({ session_id: session.id, title: session.title }))
  );
  for (const session of sessions) {
    const path = `/__fixture/sessions/${encodeURIComponent(session.id)}`;
    if (session.state === "unresponsive") {
      await fixtureCall(origin, "PATCH", path, {
        last_seen: Date.parse(session.last_seen ?? ""),
        state: "unresponsive",
      });
    } else if (session.state === "gone") {
      await fixtureCall(origin, "PATCH", path, { record: "absent" });
    }
  }
}

/** One fixture call to the fake Envoy, refused naming the route on a status other than 200. */
async function fixtureCall(
  origin: string,
  method: string,
  path: string,
  body: unknown
): Promise<void> {
  const response = await fetch(`${origin}${path}`, {
    body: JSON.stringify(body),
    headers: { "Content-Type": "application/json" },
    method,
  });
  if (response.status !== 200) {
    throw new Error(
      `the fake Envoy refused ${method} ${path}: ${response.status} ${await response.text()}`
    );
  }
}
