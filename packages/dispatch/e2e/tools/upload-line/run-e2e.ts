/** `bun e2e/tools/upload-line/run-e2e.ts [--tree=<root>] [--dry-run]`, from `packages/dispatch`:
 *  INFRA-5478's check `k-e2e`, the two clients' uploads through a real Dispatch on a slow line.
 *
 *  It starts one stack of the e2e harness (`startStacks` of `e2e/harness-pool.ts`, as
 *  `e2e/harness-up.ts` does: Postgres, the fakes, the file store's bucket and the Dispatch server,
 *  `DISPATCH_E2E_SERVER_BIN` where the caller built one) serving the web app of `--tree`
 *  (`packages/dispatch/web/dist` there, through run-server.sh's `DISPATCH_E2E_SERVER_WEB_DIST`),
 *  and puts the kit's proxy (`proxy.ts`) in front of it at 128 KiB/s. Each client reaches the
 *  server at its own origin through the proxy, as its HTTP proxy: the `dispatch` command through
 *  `HTTP_PROXY`, Chromium through `--proxy-server` (`drive-page.ts --proxy`). A plain request goes
 *  to a proxy whole, its own origin in its request line, so the server sees the `Host` its
 *  dev sign-in fence and its CSRF guard admit, and the proxy forwards its bytes as it forwards any.
 *  `--tree` is the checkout whose clients run (this kit's own repository when absent): a checkout
 *  of the head's merge base with `main` is the check's control, against the same server.
 *
 *  It makes a project and an issue as alice, then runs two rounds, each an upload through the
 *  `dispatch` command of `--tree` (`packages/envoy-client/bin/dispatch.ts artifact`, 5 MiB, with
 *  the command's own 60 s call deadline) and one through Chromium on the tree's page (12 MiB, from
 *  the issue's Artifacts tab, with the page driver's patience): `line`, the proxy forwarding every
 *  byte, and `stopped`, the proxy holding each connection it takes from then on after 2 MiB of its
 *  client's bytes. The command runs under `record-attempts.ts`, which records each attempt its
 *  `fetch` sends; the page's attempts are the page driver's own.
 *
 *  It prints `uname -r` first, since a run is a result only on the kernel the check names, then one
 *  JSON line per upload (`E2eUpload`): the round and the client, the kit's and the tree's commits,
 *  the client's silence bound, how the upload ended and how long it took, each attempt with the
 *  proxy's connection that carried it (`carried`) and, for an attempt the client cut, either how
 *  long after that connection's last forwarded byte it was cut (`cutAfterLastForwardMs`) or, where
 *  the proxy went on forwarding it after the cut, for how long (`forwardedAfterCutMs`), and the
 *  versions Dispatch stores under the upload's name, read back through its API
 *  (`GET /api/v1/issues/{key}/artifacts`). It exits 0 once every upload printed its line, 1 where
 *  the stack or an upload could not run, and 2 for a bad command line or a missing input.
 *
 *  `--dry-run` starts nothing: it prints `uname -r` and one JSON line of the plan, the uploads and
 *  the commands it would run, with each input it would read and whether it is there. Its unit rows
 *  are e2e/__tests__/upload-line-e2e.test.ts. */
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { release, tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";

import type { PageUpload } from "./drive-page";
import {
  boundMs,
  commitOf,
  cutAgainst,
  type DriverAsks,
  type DriverAttempt,
  errorText,
  KIT_TREE,
} from "./kit";
import { type ConnectionRecord, type LineProxy, startProxy } from "./proxy";
import { patienceMs } from "./run-matrix";

const KiB = 1 << 10;
const MiB = 1 << 20;

/** The check's line: its rate, and where it stops in the round that stops it. */
export const LINE_RATE = 128 * KiB;
export const STOP_AFTER = 2 * MiB;

const DRIVE_PAGE = fileURLToPath(new URL("./drive-page.ts", import.meta.url));
const RECORDER = fileURLToPath(new URL("./record-attempts.ts", import.meta.url));

/** The bearer every agent write of the harness's server presents (run-server.sh's
 *  `DISPATCH_AGENT_TOKEN`, `e2eAgentToken` of e2e/api.ts), which the `dispatch` command sends. */
const AGENT_TOKEN = "e2e-token";

/** One upload of the check: its round, its client, its size and the name it is stored under. */
export interface PlannedUpload {
  readonly round: "line" | "stopped";
  readonly client: "dispatch command" | "Chromium";
  readonly size: number;
  readonly stopAfter: number | null;
  readonly name: string;
}

/** `k-e2e`'s uploads, in the order it runs them: the command's 5 MiB and the page's 12 MiB on the
 *  line, then the two again on the line that stops after 2 MiB, each under a name of its own, since
 *  Dispatch refuses an upload under a name the issue already holds that names no version. */
export const UPLOADS: readonly PlannedUpload[] = (["line", "stopped"] as const).flatMap((round) => [
  {
    round,
    client: "dispatch command" as const,
    size: 5 * MiB,
    stopAfter: round === "stopped" ? STOP_AFTER : null,
    name: `k-e2e-command-${round}.bin`,
  },
  {
    round,
    client: "Chromium" as const,
    size: 12 * MiB,
    stopAfter: round === "stopped" ? STOP_AFTER : null,
    name: `k-e2e-page-${round}.bin`,
  },
]);

/** An attempt with the proxy's connection that carried it: its client bytes forwarded, when its
 *  `MEGABYTE`th byte went and when its last, when the line stopped it, and, for an attempt the
 *  client cut (ended `failed: ...`), how long after that last byte the client cut it, or how long
 *  the proxy went on forwarding it after the cut (`cutAgainst`). */
export interface CarriedAttempt extends DriverAttempt {
  readonly forwarded: number | null;
  readonly megabyteAt: number | null;
  readonly lastForwardAt: number | null;
  readonly stoppedAt: number | null;
  readonly cutAfterLastForwardMs: number | null;
  readonly forwardedAfterCutMs: number | null;
}

/**
 * Each of `attempts`, in the order they began, with the connection of `connections` that carried
 * it: the one, of those its attempt has not taken, whose forwarded client bytes reached `MEGABYTE`
 * first between the attempt's start and its end (no end for an attempt still out). No other
 * request an upload's client makes (the page's reads, the asks of how much Dispatch has read)
 * carries a megabyte, so the connection reached it on the attempt's own body, while that attempt
 * was out, whatever the order the connections opened in: a browser opens connections ahead of its
 * requests and sends an attempt on one it opened before an earlier attempt's (k-e2e at 7afa68ec's
 * kit, Job ke2e: Chromium's first attempt on the stopped line went out on the third connection to
 * reach a megabyte). The moment of the last forwarded byte is no witness either: a connection the
 * client cut on a line that does not stop forwards what its client had sent ahead after the cut
 * (`cutAgainst`).
 * The request's `Idempotency-Key` is none at all, since every attempt of a write carries one key.
 */
export function carried(
  attempts: readonly DriverAttempt[],
  connections: readonly ConnectionRecord[]
): CarriedAttempt[] {
  const taken = new Set<ConnectionRecord>();
  return attempts.map((attempt) => {
    const [connection] = connections
      .filter((candidate) => {
        const at = candidate.megabyteAt;
        return (
          at !== null &&
          !taken.has(candidate) &&
          at >= attempt.startedAt &&
          (attempt.endedAt === null || at <= attempt.endedAt)
        );
      })
      .sort((one, other) => (one.megabyteAt ?? 0) - (other.megabyteAt ?? 0));
    if (connection !== undefined) taken.add(connection);
    const { before, after } = cutAgainst(attempt, connection?.lastForwardAt ?? null);
    return {
      ...attempt,
      forwarded: connection?.forwarded ?? null,
      megabyteAt: connection?.megabyteAt ?? null,
      lastForwardAt: connection?.lastForwardAt ?? null,
      stoppedAt: connection?.stoppedAt ?? null,
      cutAfterLastForwardMs: before,
      forwardedAfterCutMs: after,
    };
  });
}

/** One upload's line. */
export interface E2eUpload extends PlannedUpload {
  readonly check: "k-e2e";
  readonly rate: number;
  readonly kit: { readonly root: string; readonly commit: string | null };
  readonly tree: { readonly root: string; readonly commit: string | null };
  readonly boundMs: number | null;
  readonly ended: string;
  readonly ms: number | null;
  readonly attempts: readonly CarriedAttempt[];
  readonly asks: DriverAsks;
  /** How many versions Dispatch stores under the upload's name once it has ended. */
  readonly versions: number;
  readonly exit: number;
  /** The last line the client printed: the command's answer or refusal, the page driver's error. */
  readonly said: string | null;
}

/** What a run reads, by name, and whether each is there. */
export function inputsOf(tree: string): Record<string, { path: string; present: boolean }> {
  const named = (path: string) => ({ path, present: existsSync(path) });
  const serverBin = process.env.DISPATCH_E2E_SERVER_BIN;
  return {
    command: named(join(tree, "packages/envoy-client/bin/dispatch.ts")),
    webDist: named(join(tree, "packages/dispatch/web/dist/index.html")),
    // run-server.sh builds the server with the caller's `go` where no build is named.
    server:
      serverBin === undefined
        ? { path: "go build (run-server.sh)", present: true }
        : named(serverBin),
    // The stack's Postgres: a provider of the harness's (e2e/harness-postgres.ts), or one named.
    postgres: {
      path: process.env.DISPATCH_E2E_PG_BIN ?? process.env.DISPATCH_E2E_PG_IMAGE ?? "DATABASE_URL",
      present:
        existsSync(join(process.env.DISPATCH_E2E_PG_BIN ?? "", "pg_ctl")) ||
        (process.env.DISPATCH_E2E_PG_IMAGE ?? "") !== "" ||
        (process.env.DATABASE_URL ?? "") !== "",
    },
  };
}

/** The `dispatch` command's argv for `upload` of `file` to `issue`, under the recorder. */
function commandArgv(tree: string, upload: PlannedUpload, issue: string, file: string): string[] {
  return [
    process.execPath,
    "--preload",
    RECORDER,
    join(tree, "packages/envoy-client/bin/dispatch.ts"),
    "artifact",
    "--issue",
    issue,
    "--name",
    upload.name,
    "--path",
    file,
  ];
}

/** The page driver's argv for `upload` to `issue` at `server`, through `proxy`. */
function pageArgv(upload: PlannedUpload, issue: string, server: string, proxy: string): string[] {
  return [
    process.execPath,
    DRIVE_PAGE,
    `--url=${server}`,
    `--proxy=${proxy}`,
    "--sign-in=/auth/_dev/signin?login=alice",
    `--issue=${issue}`,
    `--size=${upload.size}`,
    `--name=${upload.name}`,
    `--patience-ms=${patienceMs({ id: upload.name, client: "Chromium", size: upload.size, rate: LINE_RATE, route: "count" })}`,
  ];
}

/** The last non-empty line of `text`, or null. */
function lastLine(text: string): string | null {
  return (
    text
      .split("\n")
      .filter((line) => line.trim() !== "")
      .at(-1) ?? null
  );
}

/** A line `record-attempts.ts` writes: an attempt, or an ask's status. */
type RecordedLine = DriverAttempt | { readonly ask: number | "failed" };

/** Runs `argv` to its end, and answers its exit and output. */
async function ran(argv: string[], env: Record<string, string | undefined>, cwd: string) {
  const child = Bun.spawn(argv, { cwd, env, stdout: "pipe", stderr: "pipe" });
  const [stdout, stderr, exit] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { exit, stdout, stderr };
}

/** The command's upload: what its recorder wrote, and how it ended. */
async function commandUpload(
  tree: string,
  upload: PlannedUpload,
  issue: string,
  server: string,
  proxy: LineProxy,
  dir: string
) {
  const file = join(dir, upload.name);
  writeFileSync(file, Buffer.alloc(upload.size, 97));
  const recorded = join(dir, `${upload.name}.attempts.jsonl`);
  const startedAt = Date.now();
  const { exit, stdout, stderr } = await ran(
    commandArgv(tree, upload, issue, file),
    {
      ...bunCacheOff,
      PATH: process.env.PATH,
      HOME: dir,
      DISPATCH_STATE_DIR: dir,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: crypto.randomUUID(),
      DISPATCH_URL: server,
      DISPATCH_TOKEN: AGENT_TOKEN,
      HTTP_PROXY: `http://${proxy.host}:${proxy.port}`,
      UPLOAD_LINE_ATTEMPTS: recorded,
    },
    dir
  );
  const ms = Date.now() - startedAt;
  const lines: RecordedLine[] = existsSync(recorded)
    ? readFileSync(recorded, "utf8")
        .split("\n")
        .filter((line) => line !== "")
        .map((line) => JSON.parse(line))
    : [];
  const attempts: DriverAttempt[] = [];
  const asks: DriverAsks = { sent: 0, answered: {}, failed: 0 };
  for (const line of lines) {
    if (!("ask" in line)) {
      attempts.push(line);
      continue;
    }
    asks.sent += 1;
    if (line.ask === "failed") asks.failed += 1;
    else asks.answered[line.ask] = (asks.answered[line.ask] ?? 0) + 1;
  }
  return {
    ended: exit === 0 ? "landed" : "failed",
    ms,
    attempts,
    asks,
    exit,
    said: lastLine(exit === 0 ? stdout : `${stdout}\n${stderr}`),
  };
}

/** The page's upload, through the page driver. */
async function pageUpload(
  upload: PlannedUpload,
  issue: string,
  server: string,
  proxy: LineProxy,
  dir: string
) {
  const { exit, stdout, stderr } = await ran(
    pageArgv(upload, issue, server, `${proxy.host}:${proxy.port}`),
    { ...process.env },
    dir
  );
  let driven: PageUpload | undefined;
  // A runtime can print beside the driver's diagnostic. As in run-matrix's driverLine, read
  // backwards for its own JSON line, not merely the last line of stdout. Validate the fields
  // consumed below so malformed diagnostics cannot turn a run that did nothing into success.
  for (const line of stdout.trim().split("\n").reverse()) {
    let candidate: PageUpload | null;
    try {
      candidate = JSON.parse(line);
    } catch {
      continue;
    }
    if (
      typeof candidate !== "object" ||
      candidate === null ||
      candidate.client !== "Chromium" ||
      !["landed", "unfinished", "driver failed"].includes(candidate.ended) ||
      typeof candidate.ms !== "number" ||
      !Number.isFinite(candidate.ms) ||
      (candidate.error !== null && typeof candidate.error !== "string") ||
      !Array.isArray(candidate.attempts) ||
      !candidate.attempts.every(
        (attempt) =>
          typeof attempt === "object" &&
          attempt !== null &&
          Number.isSafeInteger(attempt.n) &&
          typeof attempt.startedAt === "number" &&
          (attempt.key === null || typeof attempt.key === "string") &&
          (attempt.endedAt === null || typeof attempt.endedAt === "number") &&
          (attempt.ended === null || typeof attempt.ended === "string")
      ) ||
      typeof candidate.asks !== "object" ||
      candidate.asks === null ||
      !Number.isSafeInteger(candidate.asks.sent) ||
      !Number.isSafeInteger(candidate.asks.failed) ||
      typeof candidate.asks.answered !== "object" ||
      candidate.asks.answered === null ||
      Array.isArray(candidate.asks.answered) ||
      !Object.values(candidate.asks.answered).every((count) => Number.isSafeInteger(count))
    )
      continue;
    driven = candidate;
    break;
  }
  return {
    ended: driven?.ended ?? "driver printed no line",
    ms: driven?.ms ?? null,
    attempts: driven?.attempts ?? [],
    asks: driven?.asks ?? { sent: 0, answered: {}, failed: 0 },
    exit,
    said: driven?.error ?? lastLine(stderr),
  };
}

/** Runs the check against one stack, and answers whether every upload printed its line. */
async function run(tree: string): Promise<boolean> {
  const dir = mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "upload-line-e2e-"));
  const kit = { root: KIT_TREE, commit: commitOf(KIT_TREE) };
  const treeLine = { root: tree, commit: commitOf(tree) };
  // run-server.sh reads this path from packages/envoy, where an absolute one names the same file.
  process.env.DISPATCH_E2E_SERVER_WEB_DIST = join(tree, "packages/dispatch/web/dist");
  // Imported here and not at the top: the harness reads its settings from the environment as its
  // modules load (e2e/harness-listeners.ts), and the web dist above is one of them.
  const { startStacks, stopStacks } = await import("../../harness-pool");
  let proxy: LineProxy | undefined;
  try {
    const [stack] = await startStacks(1);
    Object.assign(process.env, stack.env);
    // The helpers address the stack this process now names (e2e/harness-ports.ts).
    const api = await import("../../api");
    const server = api.baseUrl;
    const { port } = new URL(server);
    proxy = await startProxy({ to: { host: "127.0.0.1", port: Number(port) }, rate: LINE_RATE });
    await api.createProject({ key: "KE", name: "k-e2e" });
    const issue = await api.createIssue({ project: "KE", title: "Uploads on a slow line" });
    let ranAll = true;
    for (const upload of UPLOADS) {
      proxy.stopEach(upload.stopAfter ?? undefined);
      const before = proxy.connections.length;
      const outcome =
        upload.client === "dispatch command"
          ? await commandUpload(tree, upload, issue.key, server, proxy, dir)
          : await pageUpload(upload, issue.key, server, proxy, dir);
      if (outcome.ended === "driver printed no line") ranAll = false;
      const stored = await api.listIssueArtifacts(issue.key);
      const versions =
        stored.find((artifact) => artifact.name === upload.name)?.versions?.length ?? 0;
      const line: E2eUpload = {
        check: "k-e2e",
        ...upload,
        rate: LINE_RATE,
        kit,
        tree: treeLine,
        boundMs: boundMs(tree, upload.client === "Chromium" ? "page" : "client"),
        ended: outcome.ended,
        ms: outcome.ms,
        attempts: carried(outcome.attempts, proxy.connections.slice(before)),
        asks: outcome.asks,
        versions,
        exit: outcome.exit,
        said: outcome.said,
      };
      console.log(JSON.stringify(line));
    }
    return ranAll;
  } catch (error) {
    console.error(`k-e2e could not run: ${errorText(error)}`);
    return false;
  } finally {
    await proxy?.close();
    await stopStacks(false);
    rmSync(dir, { force: true, recursive: true });
  }
}

const usage = "usage: bun e2e/tools/upload-line/run-e2e.ts [--tree=<root>] [--dry-run]";

/** The command line, or the usage and exit 2. */
function readArguments(): { tree: string; dryRun: boolean } {
  try {
    const { values } = parseArgs({
      options: { tree: { type: "string" }, "dry-run": { type: "boolean" } },
      strict: true,
    });
    const tree = resolve(values.tree ?? KIT_TREE);
    if (!existsSync(join(tree, "packages/envoy-client/bin/dispatch.ts"))) {
      throw new Error(`--tree names no checkout that holds the dispatch command: ${tree}`);
    }
    return { tree, dryRun: values["dry-run"] === true };
  } catch (error) {
    console.error(`${error instanceof Error ? error.message : error}\n${usage}`);
    process.exit(2);
  }
}

if (import.meta.main) {
  const { tree, dryRun } = readArguments();
  console.log(release());
  const inputs = inputsOf(tree);
  const missing = Object.entries(inputs)
    .filter(([, input]) => !input.present)
    .map(([name]) => name);
  if (dryRun) {
    const issue = "<issue>";
    const server = "http://127.0.0.1:<server port>";
    console.log(
      JSON.stringify({
        check: "k-e2e",
        dryRun: true,
        kit: { root: KIT_TREE, commit: commitOf(KIT_TREE) },
        tree: { root: tree, commit: commitOf(tree) },
        inputs,
        missing,
        rate: LINE_RATE,
        bounds: { command: boundMs(tree, "client"), page: boundMs(tree, "page") },
        uploads: UPLOADS.map((upload) => ({
          ...upload,
          argv:
            upload.client === "dispatch command"
              ? commandArgv(tree, upload, issue, `<run dir>/${upload.name}`)
              : pageArgv(upload, issue, server, "127.0.0.1:<proxy port>"),
        })),
      })
    );
    process.exit(0);
  }
  if (missing.length > 0) {
    console.error(
      `k-e2e needs ${missing.map((name) => `${name} (${inputs[name]?.path})`).join(", ")}`
    );
    process.exit(2);
  }
  process.exit((await run(tree)) ? 0 : 1);
}
