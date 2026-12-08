/** Browser consumer of the head's supersede-fixture command (packages/envoy/internal/pgmigrate/cmd/
 *  supersede-fixture). The command owns preparation, old-code data probes, the witness and every
 *  comparison. This adapter only selects the ordinary browser pair and calls those steps at the
 *  stack's lifecycle boundaries. Nothing runs at import, and no preparation or probe is cached.
 *
 *  An ordinary run sets none of DISPATCH_SUPERSEDE_MANIFEST, DISPATCH_SUPERSEDE_BUILDS,
 *  DISPATCH_SUPERSEDE_HISTORY and DISPATCH_SUPERSEDE_COMMAND. A fixture run sets all four: absolute
 *  manifest, variant directory, before-l|from-empty, and absolute executable. B's binary and web
 *  dist must be that directory's landed bundle; the independently pinned first-rollout run sets
 *  none of these. CI stages the head's synthetic migrations before building A.
 *
 *  Each stack has its own witness, prepared before listener construction and observed as each
 *  actual application becomes healthy. Exit 3 from prepare/probe keeps failed evidence without
 *  skipping later boots. Finalize is the verdict, and runs again after the suite: scenario resets
 *  retain schema_migrations and cannot erase the marker object. Only the pre-reset observation
 *  probes named case data, which a normal reset may intentionally delete.
 *
 *  Database and bearer values go only in the command child's environment, never argv or logs.
 *  The bearer is run-server.sh's public test token, not a credential from the caller's shell.
 *  The command's one JSON answer stays off stdout; its diagnostic lines go to stderr. */
import { once } from "node:events";
import { mkdirSync } from "node:fs";
import { createServer, request } from "node:http";
import type { AddressInfo } from "node:net";
import { isAbsolute, join, resolve } from "node:path";
import { text } from "node:stream/consumers";
import { fileURLToPath } from "node:url";

import type { HarnessListener } from "./harness-listeners";
import { harnessVariables } from "./harness-ports";
import { binaryB, type DispatchProcess, harnessProcessCount } from "./harness-processes";
import type { Harness } from "./harness-start";
import { Interrupted, Supervisor } from "./local-instance-support";

const named = "e2e/harness-supersede.ts";
const envoyDirectory = fileURLToPath(new URL("../../envoy", import.meta.url));
const variables = [
  "DISPATCH_SUPERSEDE_MANIFEST",
  "DISPATCH_SUPERSEDE_BUILDS",
  "DISPATCH_SUPERSEDE_HISTORY",
  "DISPATCH_SUPERSEDE_COMMAND",
] as const;

interface SupersedeFixture {
  readonly manifest: string;
  readonly builds: string;
  readonly history: "before-l" | "from-empty";
  readonly command: string;
}

/** A partial or explicitly empty selection is never an ordinary run. */
export function selectedSupersedeFixture(env: NodeJS.ProcessEnv): SupersedeFixture | undefined {
  if (variables.every((variable) => env[variable] === undefined)) return undefined;
  const missing = variables.filter((variable) => !env[variable]?.trim());
  if (missing.length !== 0) {
    throw new Error(
      `A supersede browser run sets all four of ${variables.join(", ")}; an ordinary run sets ` +
        `none. Unset or empty: ${missing.join(", ")}.`
    );
  }
  const manifest = env.DISPATCH_SUPERSEDE_MANIFEST as string;
  const builds = env.DISPATCH_SUPERSEDE_BUILDS as string;
  const history = env.DISPATCH_SUPERSEDE_HISTORY;
  const command = env.DISPATCH_SUPERSEDE_COMMAND as string;
  for (const [variable, path] of [
    [variables[0], manifest],
    [variables[1], builds],
    [variables[3], command],
  ] as const) {
    if (!isAbsolute(path)) throw new Error(`${variable} must name an absolute path.`);
  }
  if (history !== "before-l" && history !== "from-empty") {
    throw new Error("DISPATCH_SUPERSEDE_HISTORY must be before-l or from-empty.");
  }
  return { builds, command, history, manifest };
}

/** Hold the browser's binary, dashboard and schema manifest to one verified old bundle. */
export async function verifySupersedeBrowserPair(
  fixture: SupersedeFixture,
  env: NodeJS.ProcessEnv,
  listeners: readonly HarnessListener[] | undefined,
  signal?: AbortSignal
): Promise<void> {
  if (
    harnessProcessCount !== 2 ||
    env.PLAYWRIGHT_BASE_URL ||
    env.DISPATCH_E2E_FIRST_ROLLOUT_COMMIT ||
    listeners !== undefined
  ) {
    throw new Error(
      "A supersede browser fixture requires the ordinary local two-process pair, not a deployed, " +
        "pinned first-rollout or custom-listener run."
    );
  }
  const landed = join(fixture.builds, "landed");
  if (
    binaryB !== join(landed, "envoy-dispatch") ||
    !env.DISPATCH_E2E_WEB_DIST_B ||
    resolve(envoyDirectory, env.DISPATCH_E2E_WEB_DIST_B) !== join(landed, "web")
  ) {
    throw new Error(
      `Dispatch B must run ${landed}/envoy-dispatch and serve ${landed}/web: set ` +
        "DISPATCH_E2E_BINARY_B and DISPATCH_E2E_WEB_DIST_B to that same landed bundle."
    );
  }
  const record = JSON.parse(
    await command(fixture, ["verify", "--variant", "landed", "--dir", landed], {}, signal)
  ) as { fixture: string; identity: string; commit: string };
  console.error(
    `${named}: fixture ${record.fixture}, history ${fixture.history}, landed ${record.identity} ` +
      `(base ${record.commit}); builds ${fixture.builds}`
  );
}

export interface SupersedeStack {
  readonly firstDispatch: DispatchProcess;
  onServing(listener: HarnessListener, port: number): Promise<void>;
  rebootAndFinalize(harness: Harness): Promise<void>;
  finalize(): Promise<void>;
}

/** The database already exists here, including a caller-supplied DATABASE_URL. No application has
 *  been constructed or started. The command creates one new witness per stack, never reused. */
export async function prepareSupersedeStack(
  fixture: SupersedeFixture,
  database: string,
  dir: string,
  signal?: AbortSignal
): Promise<SupersedeStack> {
  if (database === "") throw new Error("A supersede browser fixture needs a stack database.");
  mkdirSync(dir, { recursive: true });
  const witness = join(dir, "supersede-witness.json");
  const environment = { SUPERSEDE_FIXTURE_DATABASE_URL: database };
  await command(
    fixture,
    [
      "prepare",
      "--loopback-only",
      "--history",
      fixture.history,
      "--builds",
      fixture.builds,
      "--witness",
      witness,
    ],
    environment,
    signal
  );
  let proxyPort: number | undefined;
  const observe = async (target: DispatchProcess, port: number) => {
    if (proxyPort === undefined) throw new Error("The supersede browser pair has no proxy origin.");
    // The dev sign-in fence requires the proxy's Host, even for bearer API reads. A short-lived
    // transport reaches this process alone with that Host: the command accepts only a URL and a
    // bearer, and the round-robin proxy could otherwise send its old-data probe to the head.
    const relay = createServer((incoming, outgoing) => {
      const upstream = request(
        {
          agent: false,
          headers: { ...incoming.headers, host: `127.0.0.1:${proxyPort}` },
          hostname: "127.0.0.1",
          method: incoming.method,
          path: incoming.url,
          port,
        },
        (response) => {
          outgoing.writeHead(response.statusCode ?? 502, response.headers);
          response.pipe(outgoing);
        }
      );
      upstream.on("error", () => {
        if (outgoing.headersSent) outgoing.destroy();
        else outgoing.writeHead(502).end();
      });
      outgoing.once("close", () => upstream.destroy());
      incoming.pipe(upstream);
    });
    const listening = once(relay, "listening");
    relay.listen(0, "127.0.0.1");
    await listening;
    try {
      await command(
        fixture,
        [
          "probe",
          "--witness",
          witness,
          "--release",
          target === "b" ? "landed" : "head",
          "--url",
          `http://127.0.0.1:${(relay.address() as AddressInfo).port}`,
        ],
        { ...environment, SUPERSEDE_FIXTURE_TOKEN: "e2e-token" },
        signal
      );
    } finally {
      const closed = once(relay, "close");
      relay.close();
      await closed;
    }
  };
  const finalize = async (verdictSignal?: AbortSignal) => {
    const result = JSON.parse(
      await command(fixture, ["finalize", "--witness", witness], environment, verdictSignal)
    ) as { observations: { release: string; commit: string | null }[] };
    console.error(
      `${named}: ${fixture.history}: observed ${result.observations
        .map(({ release, commit }) => `${release} (${commit ?? "null"})`)
        .join(" -> ")}; witness ${witness}`
    );
  };
  return {
    firstDispatch: fixture.history === "before-l" ? "b" : "a",
    finalize: () => finalize(),
    onServing: async (listener, port) => {
      if (listener.key === "dispatch") proxyPort = port;
      if (listener.key === "dispatchA") await observe("a", port);
      if (listener.key === "dispatchB") await observe("b", port);
    },
    rebootAndFinalize: async (harness) => {
      if (harness.processControl === undefined) {
        throw new Error("The supersede browser pair has no two-process control.");
      }
      let stopping: Promise<void> | undefined;
      const interrupt = () => {
        stopping ??= harness.stop();
      };
      signal?.addEventListener("abort", interrupt, { once: true });
      try {
        if (signal?.aborted) throw new Interrupted("interrupted");
        // start alone is a no-op on a healthy process. stop/start retains its held port and waits
        // for readiness before the command observes the head again, after the old release.
        await harness.processControl.stop("a");
        await harness.processControl.start("a");
        await observe("a", Number(harness.env[harnessVariables.dispatchA]));
        await finalize(signal);
      } finally {
        signal?.removeEventListener("abort", interrupt);
        await stopping;
      }
    },
  };
}

/** One foreground command in its own process group, including any migration-only driver it
 *  starts. The pool's abort ends the whole group, not just its parent. Only prepare/probe accept
 *  exit 3: their stderr already records every failed check, and finalize must still fail them. */
async function command(
  fixture: SupersedeFixture,
  args: readonly string[],
  environment: NodeJS.ProcessEnv,
  signal?: AbortSignal
): Promise<string> {
  const supervisor = new Supervisor();
  const interrupt = () => supervisor.interrupt();
  signal?.addEventListener("abort", interrupt, { once: true });
  if (signal?.aborted) interrupt();
  try {
    if (supervisor.signal.aborted) throw new Interrupted("interrupted");
    const running = supervisor.startPiped(
      `supersede-fixture ${args[0]}`,
      [fixture.command, ...args, "--manifest", fixture.manifest],
      envoyDirectory,
      { PATH: process.env.PATH, TMPDIR: process.env.TMPDIR, ...environment }
    );
    const stdout = text(running.child.stdout);
    const stderr = text(running.child.stderr);
    // Logs remain stderr, and machine output remains one JSON answer with no harness chatter.
    running.child.stderr.on("data", (chunk) => process.stderr.write(chunk));
    const code = await supervisor.untilInterrupted(running.exited);
    const [answer, diagnostics] = await Promise.all([stdout, stderr]);
    if (code !== 0 && !(code === 3 && (args[0] === "prepare" || args[0] === "probe"))) {
      throw new Error(
        `supersede-fixture ${args[0]} exited ${code ?? running.child.signalCode}:\n${diagnostics.trim()}`
      );
    }
    return answer;
  } finally {
    signal?.removeEventListener("abort", interrupt);
    await supervisor.stop();
  }
}
