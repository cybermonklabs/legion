import { afterAll, beforeAll, describe, expect, setDefaultTimeout, test } from "bun:test";
import { chmodSync, existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { connect, nkeys } from "nats";
import {
  NATS_START_HOOK_MS,
  NATS_STOP_HOOK_MS,
  natsHookDeadline,
  natsServer,
  useNatsServerDirectory,
} from "../../test/nats-server";
import type {
  ContainerRead,
  StopOutcome,
  StopProbeReport,
  StopProbeResult,
  StopProbeScenario,
} from "../../test/nats-stop-probe";
import { natsSeedFromEnvironment } from "../envoy-settings";
import { natsAuthOptions } from "../nats-auth";
import type { BrokerNatsCredential, NatsCredential } from "../nats-credential";

// The rows wait on files, processes or local servers, which a loaded machine slows. Their bound
// is a hang guard, not a verdict, for every row of this file that states none of its own.
setDefaultTimeout(HANG_GUARD_MS);

interface TestKeyPair {
  getSeed(): Uint8Array;
  getPublicKey(): string;
}

/** nats.js types its `nkeys` export `any`. */
const testKeys: { createUser(): TestKeyPair; createAccount(): TestKeyPair } = nkeys;

const makeDirectory = temporaryDirectories("nats-seed");
const serverDirectory = useNatsServerDirectory();
const makeStopProbeDirectory = temporaryDirectories("nats-stop-probe");
const hostDocker = hostTool("docker");

function createUser(): { readonly seed: string; readonly publicKey: string } {
  const user = testKeys.createUser();
  return { seed: new TextDecoder().decode(user.getSeed()), publicKey: user.getPublicKey() };
}

function seedFile(contents: string): string {
  const file = path.join(makeDirectory(), "seed");
  writeFileSync(file, contents, { mode: 0o600 });
  return file;
}

/** The credential the environment's seed variables name, or none. */
async function seedCredential(env: NodeJS.ProcessEnv): Promise<NatsCredential> {
  const seed = await natsSeedFromEnvironment(env);
  return seed === undefined ? { kind: "none" } : { kind: "seed", seed };
}

/** Connects as a client of this package does: `servers` plus the authenticator the environment
 * names, and nothing else that bears on authentication. */
async function connectWith(url: string, env: NodeJS.ProcessEnv) {
  const connection = await connect({
    servers: [url],
    name: "nats-auth-test",
    ...natsAuthOptions(await seedCredential(env)),
    reconnect: false,
  });
  await connection.flush();
  return connection;
}

/** Settles every one of `steps` before it throws, naming each that failed: a step that fails
 *  leaves the others to finish, so the afterAll finds each server as far as its own start got. */
async function settleAll(steps: readonly Promise<void>[]): Promise<void> {
  const failures = (await Promise.allSettled(steps)).flatMap((step) =>
    step.status === "rejected"
      ? [step.reason instanceof Error ? step.reason.message : String(step.reason)]
      : []
  );
  if (failures.length > 0) throw new Error(failures.join("; "));
}

/** The guard of the leak, read-error and remove-error rows: Bun's kill (`test`'s third argument).
 *  Each starts one server in a probe child and stops it at most twice, so its bound is one
 *  start's and two stops'; package.json's `"//"` note gives the leak row's reading. */
const LEAK_CONTROL_ROW_MS = NATS_START_HOOK_MS + 2 * NATS_STOP_HOOK_MS;

/** The docker wrapper is on the probe child's PATH from its start, when Bun resolves docker. */
const STOP_PROBE_DOCKER = `#!/bin/sh
state="$NATS_STOP_PROBE_STATE"
printf '%s\\n' "$*" >> "$state/calls"
target=
if [ -f "$state/target" ]; then
  target=$(cat "$state/target")
fi
if [ -n "$target" ]; then
  if [ "$#" -eq 3 ] && [ "$1" = port ] && [ "$2" = "$target" ] && [ "$3" = 8222/tcp ]; then
    monitor=$("$NATS_STOP_PROBE_DOCKER" "$@")
    status=$?
    if [ "$status" -ne 0 ]; then
      exit "$status"
    fi
    printf '%s\\n' "$monitor" > "$state/monitor"
    cat "$state/front"
    exit 0
  fi
  if [ "$#" -eq 4 ] && [ "$1" = rm ] && [ "$2" = -f ] && [ "$3" = -v ] && [ "$4" = "$target" ] && [ -f "$state/fail-first-removal" ]; then
    rm "$state/fail-first-removal"
    printf '%s\\n' 'planted removal failure' >&2
    exit 1
  fi
fi
exec "$NATS_STOP_PROBE_DOCKER" "$@"
`;

/** Only a logs read which names a missing container proves absence, not a failed docker call. */
function containerAbsent(read: ContainerRead): boolean {
  return (
    read.exit !== null &&
    read.exit !== 0 &&
    read.exit !== 125 &&
    read.stderr.includes("No such container")
  );
}

/** A captured stop again as a promise, for the same assertions as a stop called in this process. */
function outcome(stop: StopOutcome): Promise<void> {
  return stop.ok ? Promise.resolve() : Promise.reject(new Error(stop.message));
}

/** A removed container's monitor may already belong to another server; a later stop never reads it. */
function expectNoForeignRequests(report: StopProbeResult): void {
  if (report.requests.foreign !== 0) {
    throw new Error(
      `foreign monitor requests after removal: expected 0, got ${report.requests.foreign}`
    );
  }
}

/** Emergency cleanup never replaces the row's failure, even when docker or the disk refuses it. */
async function removeProbe(state: string, end: number): Promise<void> {
  let name: string | undefined;
  try {
    const target = path.join(state, "target");
    if (!existsSync(target)) return;
    name = readFileSync(target, "utf8").trim();
    if (hostDocker === null) throw new Error("docker is not on PATH");
    const removal = Bun.spawn([hostDocker, "rm", "-f", "-v", name], {
      stdout: "pipe",
      stderr: "pipe",
      timeout: Math.max(1, Math.ceil(end - performance.now())),
      killSignal: "SIGKILL",
    });
    const [stdout, stderr, exit] = await Promise.all([
      new Response(removal.stdout).text(),
      new Response(removal.stderr).text(),
      removal.exited,
    ]);
    if (exit !== 0 || removal.signalCode !== null) {
      throw new Error(`docker rm -f -v ${name} exited ${exit}: ${stdout}${stderr}`);
    }
  } catch (error) {
    console.error("stop probe emergency removal failed:", error);
  } finally {
    if (name !== undefined) {
      try {
        rmSync(path.join(serverDirectory, `${name}.conf`), { force: true });
      } catch (error) {
        console.error("stop probe emergency configuration removal failed:", error);
      }
    }
  }
}

/** Runs one server's two stops in a child, and removes by name whatever a failed probe left. */
async function stopProbe(scenario: StopProbeScenario): Promise<StopProbeResult> {
  const end = performance.now() + LEAK_CONTROL_ROW_MS;
  const deadline = natsHookDeadline(LEAK_CONTROL_ROW_MS);
  const state = makeStopProbeDirectory(scenario);
  let report: StopProbeReport | undefined;
  try {
    if (hostDocker === null) throw new Error("the stop probe needs docker on PATH");
    const bin = path.join(state, "bin");
    mkdirSync(bin);
    const wrapper = path.join(bin, "docker");
    writeFileSync(wrapper, STOP_PROBE_DOCKER);
    chmodSync(wrapper, 0o755);
    const remaining = Math.max(1, Math.ceil(deadline - performance.now()));
    const child = Bun.spawn(
      [process.execPath, path.join(import.meta.dir, "../../test/nats-stop-probe.ts"), scenario],
      {
        env: {
          ...process.env,
          PATH: `${bin}${path.delimiter}${process.env.PATH ?? ""}`,
          NATS_STOP_PROBE_STATE: state,
          NATS_STOP_PROBE_DOCKER: hostDocker,
          NATS_STOP_PROBE_DIRECTORY: serverDirectory,
          NATS_STOP_PROBE_ROW_MS: String(remaining),
        },
        stdout: "pipe",
        stderr: "pipe",
        timeout: remaining,
        killSignal: "SIGKILL",
      }
    );
    const [stdout, stderr, exit] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    if (stderr !== "") console.error(stderr);
    if (exit !== 0 || child.signalCode !== null) {
      throw new Error(`the stop probe exited ${exit} (${child.signalCode}): ${stdout}`);
    }
    report = JSON.parse(stdout.trim()) as StopProbeReport;
    console.log(`stop probe ${scenario}: ${JSON.stringify(report)}`);
  } finally {
    const last = report?.afterLater ?? report?.afterFirst;
    if (
      report === undefined ||
      report.failure !== undefined ||
      last === undefined ||
      !containerAbsent(last.container)
    ) {
      await removeProbe(state, end);
    }
  }
  if (report.failure !== undefined) {
    throw new Error(`the stop probe failed before its stops ended: ${report.failure}`);
  }
  return report;
}

// Docker-backed: CI runs this package's tests with LEGION_E2E=1 after pulling the image.
describe.skipIf(process.env.LEGION_E2E !== "1")("natsAuthOptions against a real NATS", () => {
  const user = createUser();
  const open = natsServer(serverDirectory);
  const authorized = natsServer(serverDirectory, user.publicKey);

  // The two starts side by side, and the two removals, each whatever its start got to.
  beforeAll(async () => {
    const deadline = natsHookDeadline(NATS_START_HOOK_MS);
    await settleAll([open.start(deadline), authorized.start(deadline)]);
  }, NATS_START_HOOK_MS);
  afterAll(async () => {
    const deadline = natsHookDeadline(NATS_STOP_HOOK_MS);
    await settleAll([open.stop(deadline), authorized.stop(deadline)]);
  }, NATS_STOP_HOOK_MS);

  test("with no seed, connects to a server that asks for no credential", async () => {
    const connection = await connectWith(open.url, {});
    await connection.close();
  });

  test("with the user's seed, from the file (which wins) or the variable, connects to a server that requires it", async () => {
    for (const env of [
      { NATS_NKEY_SEED_FILE: seedFile(`\n  ${user.seed}\n`), NATS_NKEY_SEED: "not a seed" },
      { NATS_NKEY_SEED: user.seed },
    ]) {
      const connection = await connectWith(authorized.url, env);
      await connection.close();
    }
  });

  test("with no seed, is refused by a server that requires one", async () => {
    await expect(connectWith(authorized.url, {})).rejects.toThrow(/authorization violation/i);
  });

  // The leak check's control: a client left connected, reconnecting forever, fails its server's
  // stop, which names it. `leftOpen` ends that read as soon as the server lists that one client.
  // The later stop must not read a monitor which may now belong to another server.
  test(
    "stopping a server a client is still connected to fails, naming the client",
    async () => {
      const report = await stopProbe("leak");
      await expect(outcome(report.first)).rejects.toThrow(
        /still had 1 client\(s\) connected .*leftover-client/
      );
      await expect(outcome(report.first)).rejects.toThrow(`NATS container ${report.name}: `);
      expect(report.requests.real).toBeGreaterThan(0);
      expect(containerAbsent(report.afterFirst.container)).toBe(true);
      expect(report.afterFirst.configExists).toBe(false);
      expectNoForeignRequests(report);
      await expect(outcome(report.later)).resolves.toBeUndefined();
      expect(containerAbsent(report.afterLater.container)).toBe(true);
      expect(report.afterLater.configExists).toBe(false);
    },
    LEAK_CONTROL_ROW_MS
  );

  test(
    "a later stop does not read a released monitor after the first read fails",
    async () => {
      const report = await stopProbe("read-error");
      await expect(outcome(report.first)).rejects.toThrow(
        `NATS container ${report.name}: its clients could not be read`
      );
      await expect(outcome(report.first)).rejects.toThrow("answered 503");
      expect(report.requests.error503).toBeGreaterThan(0);
      expect(containerAbsent(report.afterFirst.container)).toBe(true);
      expect(report.afterFirst.configExists).toBe(false);
      expectNoForeignRequests(report);
      await expect(outcome(report.later)).resolves.toBeUndefined();
      expect(containerAbsent(report.afterLater.container)).toBe(true);
      expect(report.afterLater.configExists).toBe(false);
    },
    LEAK_CONTROL_ROW_MS
  );

  test(
    "a later stop still removes by name after the first removal fails",
    async () => {
      const report = await stopProbe("remove-error");
      await expect(outcome(report.first)).rejects.toThrow(
        `NATS container ${report.name}: its docker rm failed`
      );
      await expect(outcome(report.first)).rejects.toThrow("planted removal failure");
      await expect(outcome(report.first)).rejects.not.toThrow("still had");
      expect(report.afterFirst.configExists).toBe(false);
      expect(report.afterFirst.container.exit).toBe(0);
      expectNoForeignRequests(report);
      expect(report.removals).toBe(2);
      await expect(outcome(report.later)).resolves.toBeUndefined();
      expect(containerAbsent(report.afterLater.container)).toBe(true);
    },
    LEAK_CONTROL_ROW_MS
  );
});

describe("natsAuthOptions", () => {
  const user = createUser();

  test("is no option for no credential", async () => {
    expect(await natsSeedFromEnvironment({})).toBeUndefined();
    expect(natsAuthOptions({ kind: "none" })).toEqual({});
  });

  test("authenticates with a seed resolved elsewhere, and names its source when it is no user seed", () => {
    const source = "envoy.natsSeed in /tmp/envoy.json";
    expect(natsAuthOptions({ kind: "seed", seed: { value: user.seed, source } })).toHaveProperty(
      "authenticator"
    );
    expect(() => natsAuthOptions({ kind: "seed", seed: { value: "hunter2", source } })).toThrow(
      "envoy.natsSeed in /tmp/envoy.json does not hold a valid nkey seed"
    );
  });

  test("presents the broker credential's own CONNECT credential", () => {
    const asked: (string | undefined)[] = [];
    const presented = "example-session-credential";
    const broker: BrokerNatsCredential = {
      ready: async () => {},
      renew: async () => {},
      expiresAt: () => new Date(0),
      needsReconnect: () => false,
      tokenGeneration: () => 0,
      tokenSession: () => undefined,
      refused: () => undefined,
      admitted: () => {},
      admissions: () => ({ count: 0, dialedAt: undefined }),
      authenticator: (nonce?: string) => {
        asked.push(nonce);
        return { auth_token: presented, sig: "the-proof" };
      },
    };
    const { authenticator } = natsAuthOptions({ kind: "broker", broker });
    if (typeof authenticator !== "function") throw new Error("no authenticator for the broker");
    expect(authenticator("server-nonce")).toEqual({
      auth_token: presented,
      sig: "the-proof",
    });
    expect(asked).toEqual(["server-nonce"]);
  });

  test("refuses an unusable seed naming its variable, never its path, never falling back", async () => {
    const dir = makeDirectory();
    const missing = path.join(dir, "missing");
    const blank = seedFile(" \n");
    const notASeed = seedFile("SUNOTASEED");
    const account = seedFile(new TextDecoder().decode(testKeys.createAccount().getSeed()));
    const cases: [NodeJS.ProcessEnv, string][] = [
      [
        { NATS_NKEY_SEED_FILE: missing, NATS_NKEY_SEED: user.seed },
        "NATS_NKEY_SEED_FILE names a file that could not be read (ENOENT)",
      ],
      [{ NATS_NKEY_SEED_FILE: blank }, "NATS_NKEY_SEED_FILE names a file that is empty"],
      [{ NATS_NKEY_SEED_FILE: "" }, "NATS_NKEY_SEED_FILE is set but empty"],
      [
        { NATS_NKEY_SEED_FILE: notASeed },
        "the file NATS_NKEY_SEED_FILE names does not hold a valid nkey seed",
      ],
      [
        { NATS_NKEY_SEED_FILE: account },
        "the file NATS_NKEY_SEED_FILE names holds an nkey seed that is not a user's",
      ],
      [{ NATS_NKEY_SEED: "  " }, "NATS_NKEY_SEED is set but empty"],
      [{ NATS_NKEY_SEED: "hunter2" }, "NATS_NKEY_SEED does not hold a valid nkey seed"],
    ];
    for (const [env, message] of cases) {
      let thrown: unknown;
      try {
        natsAuthOptions(await seedCredential(env));
      } catch (error) {
        thrown = error;
      }
      if (!(thrown instanceof Error)) throw new Error(`accepted ${JSON.stringify(env)}`);
      const text = thrown.message;
      expect(text).toContain(message);
      expect(text).not.toContain(user.seed);
      expect(text).not.toContain("hunter2");
      expect(text).not.toContain(dir);
    }
  });
});
