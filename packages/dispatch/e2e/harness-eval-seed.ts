import { execFile } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { goOutput } from "@legion/test-fixtures/go-command";

import { harnessVariables } from "./harness-ports";

const envoyPackage = fileURLToPath(new URL("../../envoy", import.meta.url));

const seedMs = 600_000;

interface SeedSession {
  readonly id: string;
  readonly role: string;
  readonly title: string;
  readonly state: "live" | "unresponsive" | "gone";
  readonly last_seen?: string;
}

export async function seedEval(
  environment: NodeJS.ProcessEnv,
  signal?: AbortSignal,
  binary?: string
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
      const args = ["seed", "--database-url", databaseURL, "--envoy-fixture-out", fixture];
      const options = {
        cwd: envoyPackage,
        env: environment,
        signal: AbortSignal.any([
          ...(signal === undefined ? [] : [signal]),
          AbortSignal.timeout(seedMs),
        ]),
      };
      const stdout =
        binary === undefined
          ? await goOutput(["run", "./cmd/going-eval", ...args], options)
          : (await promisify(execFile)(binary, args, options)).stdout;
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
