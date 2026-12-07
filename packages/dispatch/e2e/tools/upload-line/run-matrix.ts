/** `bun e2e/tools/upload-line/run-matrix.ts --tree=<root> [--only=<case>]...`: INFRA-5478's check
 *  `k-forced` at one tree, every case of `K_FORCED` through the stand-in Dispatch, one after
 *  another. `--tree` is the root of the checkout whose clients run: a checkout of the head's merge
 *  base with `main` for `main`'s clients, the head for the head's. The kit is this file's own
 *  tree, so the one text of it runs both.
 *
 *  For each case it starts the stand-in (`stand-in.ts`) at the case's rate, stop and route, and
 *  runs the case's driver against it in a process of its own: `drive-client.ts` with the tree's
 *  `DispatchClient` and the case's deadline, or `drive-page.ts` in Chromium on the tree's built web
 *  app (`packages/dispatch/web/dist`, which `bun run build:web` makes there), whose stand-in
 *  serves the issue page of a recording of the stubbed layer (`PAGE_READS`) and which waits for the
 *  upload for the time the line takes to carry it and a minute more (`patienceMs`).
 *
 *  It prints `uname -r` first, since a run is a result only on the kernel the check names, then
 *  one JSON line per case as it ends (`CaseLine`): the case, the kit's and the tree's commits, the
 *  client's silence bound, how the upload ended and how long it took, and each attempt with the
 *  bytes the stand-in read of it and, for one the client cut, how long after the stand-in's last
 *  read it was cut (`cutAfterLastReadMs`). It exits 0 once every case printed its line, 1 where a
 *  driver printed none, and 2 for a bad command line.
 *
 *  One case of your own runs in place of the matrix with `--client=DispatchClient|Chromium
 *  --size=<bytes> --rate=<bytes/s> [--deadline-ms=<ms>] [--stop-after=<bytes>] [--route=404]`.
 *  Its unit rows are e2e/__tests__/upload-line-runner.test.ts. */
import { readFileSync } from "node:fs";
import { release } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

import type { ClientUpload } from "./drive-client";
import type { PageUpload } from "./drive-page";
import { type DriverAsks, type DriverAttempt, KIT_TREE, wholeArgument } from "./kit";
import { type BodyRecord, type ReceivedRoute, startStandIn } from "./stand-in";

const KiB = 1 << 10;
const MiB = 1 << 20;

/** The recording whose issue page the stand-in serves to Chromium: the stubbed layer's row that
 *  opens an issue's Artifacts tab (e2e/project.stub.e2e.ts), and the scene that names its issue. */
export const PAGE_READS = fileURLToPath(
  new URL(
    "../../__recordings__/stub/project/an-issue-s-artifacts-tab-lists-its-reference-closure-and-a-document-page-lists-its-referrers-pr.har",
    import.meta.url
  )
);

const DRIVE_CLIENT = fileURLToPath(new URL("./drive-client.ts", import.meta.url));
const DRIVE_PAGE = fileURLToPath(new URL("./drive-page.ts", import.meta.url));

/** One upload of the check: which client, how many bytes, the line's rate, `DispatchClient`'s call
 *  deadline, where the line stops and what the stand-in's route answers. */
export interface UploadCase {
  readonly id: string;
  readonly client: "DispatchClient" | "Chromium";
  readonly size: number;
  readonly rate: number;
  readonly deadlineMs?: number | undefined;
  readonly stopAfter?: number | undefined;
  readonly route: ReceivedRoute;
}

/** `k-forced`'s matrix (INFRA-8090's verification.md): through `DispatchClient` 12 MiB at 128 and
 *  64 KiB/s with the 300 s deadline, and 5 MiB at 128 KiB/s and 2.5 MiB at 64 KiB/s with the
 *  `dispatch` command's 60 s; through Chromium 12 MiB at 128 and 64 KiB/s; then, for each
 *  client, a line that stops after 2 MiB and a stand-in that answers the route 404, each 12 MiB
 *  at 128 KiB/s. */
export const K_FORCED: readonly UploadCase[] = [
  {
    id: "client-12mib-128kibps-300s",
    client: "DispatchClient",
    size: 12 * MiB,
    rate: 128 * KiB,
    deadlineMs: 300_000,
    route: "count",
  },
  {
    id: "client-12mib-64kibps-300s",
    client: "DispatchClient",
    size: 12 * MiB,
    rate: 64 * KiB,
    deadlineMs: 300_000,
    route: "count",
  },
  {
    id: "client-5mib-128kibps-60s",
    client: "DispatchClient",
    size: 5 * MiB,
    rate: 128 * KiB,
    deadlineMs: 60_000,
    route: "count",
  },
  {
    id: "client-2.5mib-64kibps-60s",
    client: "DispatchClient",
    size: 2.5 * MiB,
    rate: 64 * KiB,
    deadlineMs: 60_000,
    route: "count",
  },
  {
    id: "page-12mib-128kibps",
    client: "Chromium",
    size: 12 * MiB,
    rate: 128 * KiB,
    route: "count",
  },
  { id: "page-12mib-64kibps", client: "Chromium", size: 12 * MiB, rate: 64 * KiB, route: "count" },
  {
    id: "client-stops-after-2mib",
    client: "DispatchClient",
    size: 12 * MiB,
    rate: 128 * KiB,
    deadlineMs: 300_000,
    stopAfter: 2 * MiB,
    route: "count",
  },
  {
    id: "page-stops-after-2mib",
    client: "Chromium",
    size: 12 * MiB,
    rate: 128 * KiB,
    stopAfter: 2 * MiB,
    route: "count",
  },
  {
    id: "client-route-404",
    client: "DispatchClient",
    size: 12 * MiB,
    rate: 128 * KiB,
    deadlineMs: 300_000,
    route: "404",
  },
  { id: "page-route-404", client: "Chromium", size: 12 * MiB, rate: 128 * KiB, route: "404" },
];

/** How long the page driver waits for a case's upload: the time the line takes to carry it, and a
 *  minute more. The page retries a cut attempt for as long as it is let, so this ends the case. */
export function patienceMs(upload: UploadCase): number {
  return Math.ceil((upload.size * 1000) / upload.rate) + 60_000;
}

/** A driver's attempt with what the stand-in read of it: its bytes, its length, the moment of its
 *  last byte, and, for an attempt the client cut (ended `failed: ...`), how long after that last
 *  byte the client cut it. */
export interface PairedAttempt extends DriverAttempt {
  readonly read: number | null;
  readonly length: number | null;
  readonly lastReadAt: number | null;
  readonly cutAfterLastReadMs: number | null;
}

/** Each of `attempts` with the body the stand-in read for it: the attempts under one key and the
 *  bodies under it, each in the order they began, pair one to one. */
export function paired(
  attempts: readonly DriverAttempt[],
  bodies: readonly BodyRecord[]
): PairedAttempt[] {
  const taken = new Map<string, number>();
  return attempts.map((attempt) => {
    const under = bodies.filter((body) => body.key === attempt.key);
    const index = taken.get(attempt.key ?? "") ?? 0;
    taken.set(attempt.key ?? "", index + 1);
    const body = attempt.key === null ? undefined : under[index];
    const lastReadAt = body?.lastReadAt ?? null;
    const cut = attempt.ended?.startsWith("failed") === true;
    return {
      ...attempt,
      read: body?.read ?? null,
      length: body?.length ?? null,
      lastReadAt,
      cutAfterLastReadMs:
        cut && attempt.endedAt !== null && lastReadAt !== null
          ? attempt.endedAt - lastReadAt
          : null,
    };
  });
}

/** One case's line. */
export interface CaseLine {
  readonly case: string;
  readonly client: UploadCase["client"];
  readonly size: number;
  readonly rate: number;
  readonly deadlineMs: number | null;
  readonly stopAfter: number | null;
  readonly route: ReceivedRoute;
  readonly patienceMs: number | null;
  readonly boundMs: number | null;
  readonly kit: { readonly root: string; readonly commit: string | null };
  readonly tree: { readonly root: string; readonly commit: string | null };
  readonly ended: string;
  readonly ms: number | null;
  readonly attempts: readonly PairedAttempt[];
  readonly asks: DriverAsks | null;
  readonly driverExit: number;
  readonly driverError: string | null;
  readonly bodies: readonly BodyRecord[];
}

/** The commit `root` is checked out at, or null where git cannot say. */
function commitOf(root: string): string | null {
  const read = Bun.spawnSync(["git", "-C", root, "rev-parse", "HEAD"], { stderr: "ignore" });
  return read.exitCode === 0 ? read.stdout.toString().trim() : null;
}

/** The page's silence bound in `tree` (`KEYED_SEND_ATTEMPT_MS`, web/src/features/writes/
 *  keyed-write.ts), read from its source rather than loaded, since the module is the page's. */
function pageBoundMs(tree: string): number | null {
  try {
    const source = readFileSync(
      join(tree, "packages/dispatch/web/src/features/writes/keyed-write.ts"),
      "utf8"
    );
    const bound = /export const KEYED_SEND_ATTEMPT_MS = ([\d_]+);/.exec(source)?.[1];
    return bound === undefined ? null : Number(bound.replaceAll("_", ""));
  } catch {
    return null;
  }
}

/** The last line of `output` that is a driver's JSON line, or undefined. */
function driverLine(output: string): ClientUpload | PageUpload | undefined {
  const lines = output.trim().split("\n");
  for (let index = lines.length - 1; index >= 0; index--) {
    let line: ClientUpload | PageUpload | null;
    try {
      line = JSON.parse(lines[index]);
    } catch {
      // Not JSON: a line the driver's runtime printed beside its own.
      continue;
    }
    if (typeof line === "object" && line !== null && "client" in line) return line;
  }
  return undefined;
}

/** Runs `upload` against a stand-in of its own with the clients of `tree`, and answers its line. */
export async function runCase(upload: UploadCase, tree: string, issue: string): Promise<CaseLine> {
  const page = upload.client === "Chromium";
  const standIn = startStandIn({
    rate: upload.rate,
    stopAfter: upload.stopAfter,
    route: upload.route,
    ...(page ? { webDist: join(tree, "packages/dispatch/web/dist"), reads: PAGE_READS } : {}),
  });
  const patience = page ? patienceMs(upload) : null;
  const deadlineMs = upload.deadlineMs ?? 60_000;
  const command = page
    ? [DRIVE_PAGE, `--patience-ms=${patience}`]
    : [DRIVE_CLIENT, `--tree=${tree}`, `--deadline-ms=${deadlineMs}`];
  const driver = Bun.spawn(
    [
      process.execPath,
      ...command,
      `--url=${standIn.url}`,
      `--issue=${issue}`,
      `--size=${upload.size}`,
    ],
    { stdout: "pipe", stderr: "inherit" }
  );
  // The driver ends its own upload: the client at its deadline, the page driver at its patience.
  // Two minutes past that is a driver that hung, which the line then names.
  const hung = setTimeout(() => driver.kill(), (patience ?? deadlineMs) + 120_000);
  const output = await new Response(driver.stdout).text();
  const driverExit = await driver.exited;
  clearTimeout(hung);
  await standIn.stop();
  const line = driverLine(output);
  return {
    case: upload.id,
    client: upload.client,
    size: upload.size,
    rate: upload.rate,
    deadlineMs: page ? null : deadlineMs,
    stopAfter: upload.stopAfter ?? null,
    route: upload.route,
    patienceMs: patience,
    boundMs: page ? pageBoundMs(tree) : line?.client === "DispatchClient" ? line.boundMs : null,
    kit: { root: KIT_TREE, commit: commitOf(KIT_TREE) },
    tree: { root: tree, commit: commitOf(tree) },
    ended: line?.ended ?? "driver printed no line",
    ms: line?.ms ?? null,
    attempts: paired(line?.attempts ?? [], standIn.bodies),
    asks: line?.asks ?? null,
    driverExit,
    driverError: line?.error ?? null,
    bodies: standIn.bodies,
  };
}

/** The issue the page recording reads, which its scene beside it names. */
function recordedIssue(): string {
  const scene: unknown = JSON.parse(
    readFileSync(PAGE_READS.replace(/\.har$/, ".scene.json"), "utf8")
  );
  if (
    typeof scene === "object" &&
    scene !== null &&
    "issue" in scene &&
    typeof scene.issue === "string"
  ) {
    return scene.issue;
  }
  throw new Error(`${PAGE_READS}'s scene names no issue`);
}

const usage =
  "usage: bun e2e/tools/upload-line/run-matrix.ts --tree=<root> [--only=<case>]...\n" +
  "   or: bun e2e/tools/upload-line/run-matrix.ts --tree=<root> --client=DispatchClient|Chromium " +
  "--size=<bytes> --rate=<bytes/s> [--deadline-ms=<ms>] [--stop-after=<bytes>] [--route=404]\n" +
  `  cases: ${K_FORCED.map((upload) => upload.id).join(", ")}`;

/** The tree and the cases the command line names, or the usage and exit 2. */
function readArguments(): { tree: string; cases: readonly UploadCase[] } {
  try {
    const { values } = parseArgs({
      options: {
        tree: { type: "string" },
        only: { type: "string", multiple: true },
        client: { type: "string" },
        size: { type: "string" },
        rate: { type: "string" },
        "deadline-ms": { type: "string" },
        "stop-after": { type: "string" },
        route: { type: "string" },
      },
      strict: true,
    });
    if (values.tree === undefined) throw new Error("--tree names the checkout whose clients run");
    const tree = resolve(values.tree);
    const route = values.route ?? "count";
    if (route !== "count" && route !== "404") throw new Error(`--route takes 404, not ${route}`);
    if (values.client !== undefined) {
      if (values.client !== "DispatchClient" && values.client !== "Chromium") {
        throw new Error(`--client takes DispatchClient or Chromium, not ${values.client}`);
      }
      const deadline = values["deadline-ms"];
      const stopAfter = values["stop-after"];
      const own: UploadCase = {
        id: "own",
        client: values.client,
        size: wholeArgument("size", values.size),
        rate: wholeArgument("rate", values.rate),
        deadlineMs: deadline === undefined ? undefined : wholeArgument("deadline-ms", deadline),
        stopAfter: stopAfter === undefined ? undefined : wholeArgument("stop-after", stopAfter),
        route,
      };
      return { tree, cases: [own] };
    }
    const only = values.only ?? [];
    const unknown = only.filter((id) => !K_FORCED.some((upload) => upload.id === id));
    if (unknown.length > 0) throw new Error(`no case is named ${unknown.join(", ")}`);
    const cases = K_FORCED.filter((upload) => only.length === 0 || only.includes(upload.id));
    return { tree, cases };
  } catch (error) {
    console.error(`${error instanceof Error ? error.message : error}\n${usage}`);
    process.exit(2);
  }
}

if (import.meta.main) {
  const { tree, cases } = readArguments();
  console.log(release());
  const issue = recordedIssue();
  let silent = 0;
  for (const upload of cases) {
    const line = await runCase(upload, tree, issue);
    if (line.ended === "driver printed no line") silent += 1;
    console.log(JSON.stringify(line));
  }
  process.exit(silent === 0 ? 0 : 1);
}
