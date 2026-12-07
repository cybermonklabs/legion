import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import type { DriverAttempt } from "../tools/upload-line/kit";
import type { ConnectionRecord } from "../tools/upload-line/proxy";
import {
  type CarriedAttempt,
  carried,
  LINE_RATE,
  type PlannedUpload,
  UPLOADS,
} from "../tools/upload-line/run-e2e";
import { rowLimit, runBounded } from "./bounded-subprocess";

// The runner of INFRA-5478's check `k-e2e` (e2e/tools/upload-line/run-e2e.ts): its uploads are
// the check's, and it pairs each attempt a client sent with the proxy's connection that carried
// it, timing a cut attempt from that connection's last forwarded byte, which is what the check's
// stopped line is read off.

const KiB = 1 << 10;
const MiB = 1 << 20;
const directory = temporaryDirectories("upload-line-run-result");

/** An upload as the check's sentence names it. */
function named(upload: PlannedUpload): string {
  const stop =
    upload.stopAfter === null ? "" : `, the line stopping after ${upload.stopAfter / MiB} MiB`;
  return `${upload.round}: ${upload.client} ${upload.size / MiB} MiB${stop}`;
}

test("the uploads are k-e2e's: the command's 5 MiB and the page's 12 MiB, then both again on a line that stops after 2 MiB, each under its own name", () => {
  expect(LINE_RATE).toBe(128 * KiB);
  expect(UPLOADS.map(named)).toEqual([
    "line: dispatch command 5 MiB",
    "line: Chromium 12 MiB",
    "stopped: dispatch command 5 MiB, the line stopping after 2 MiB",
    "stopped: Chromium 12 MiB, the line stopping after 2 MiB",
  ]);
  expect(new Set(UPLOADS.map((upload) => upload.name)).size).toBe(UPLOADS.length);
});

/** A connection that forwarded `forwarded` client bytes, the last of them at `lastForwardAt`, on
 *  the check's line: one that carried a megabyte or more reached it 8 s before its last byte where
 *  it carried 2 MiB at 128 KiB/s, which is all a row below gives one. */
function connection(
  n: number,
  forwarded: number,
  lastForwardAt: number,
  stoppedAt: number | null
): ConnectionRecord {
  return {
    connection: n,
    openedAt: lastForwardAt - 20_000,
    forwarded,
    megabyteAt: forwarded >= MiB ? lastForwardAt - ((forwarded - MiB) * 1000) / LINE_RATE : null,
    lastForwardAt,
    stoppedAt,
    returned: 0,
    closedAt: null,
  };
}

/** An attempt of 30 s that ended at `endedAt` as `ended`. */
function attempt(n: number, endedAt: number, ended: string): DriverAttempt {
  return { n, key: "k", startedAt: endedAt - 30_000, endedAt, ended };
}

test("each attempt pairs with the connection that reached a megabyte while it was out, and a cut one is timed from that connection's last forwarded byte", () => {
  // A page's read, an upload's attempt the line stopped, an ask, and the attempt after it.
  const connections = [
    connection(1, 2 * KiB, 1_000, null),
    connection(2, 2 * MiB, 20_000, 20_000),
    connection(3, 4 * KiB, 30_000, null),
    connection(4, 2 * MiB, 60_000, 60_000),
  ];
  const attempts = [
    attempt(1, 34_000, "failed: AbortError: The operation was aborted."),
    attempt(2, 74_500, "failed: net::ERR_ABORTED"),
    attempt(3, 90_000, "answered 201"),
  ];

  const expected: CarriedAttempt[] = [
    {
      ...attempts[0],
      forwarded: 2 * MiB,
      megabyteAt: 12_000,
      lastForwardAt: 20_000,
      stoppedAt: 20_000,
      cutAfterLastForwardMs: 14_000,
      forwardedAfterCutMs: null,
    },
    {
      ...attempts[1],
      forwarded: 2 * MiB,
      megabyteAt: 52_000,
      lastForwardAt: 60_000,
      stoppedAt: 60_000,
      cutAfterLastForwardMs: 14_500,
      forwardedAfterCutMs: null,
    },
    {
      ...attempts[2],
      forwarded: null,
      megabyteAt: null,
      lastForwardAt: null,
      stoppedAt: null,
      cutAfterLastForwardMs: null,
      forwardedAfterCutMs: null,
    },
  ];
  expect(carried(attempts, connections)).toEqual(expected);
});

// Chromium's upload on the stopped line in k-e2e's run at the head (build Job ke2e, its
// output.log line 275, kit 7afa68ec): its five attempts, and the five connections the line held at
// 2 MiB in the order they opened, which is not the order of the attempts they carried. That kit
// paired them by that order and read the cuts as -16 929, -17 984, 77 072 and 14 034 ms. The run
// printed no `megabyteAt`, which that kit's proxy did not record; each is its connection's stop
// less the 8 s the line takes over the second megabyte of the two.
test("the stopped line's Chromium attempts of Job ke2e each take their own connection and read cut about 14 s after its last byte", () => {
  const ended = "failed: net::ERR_ABORTED";
  const attempts: DriverAttempt[] = [
    { n: 1, key: "k", startedAt: 1796650542314, endedAt: 1796650572325, ended },
    { n: 2, key: "k", startedAt: 1796650573325, endedAt: 1796650603336, ended },
    { n: 3, key: "k", startedAt: 1796650605337, endedAt: 1796650635348, ended },
    { n: 4, key: "k", startedAt: 1796650639350, endedAt: 1796650669361, ended },
    { n: 5, key: "k", startedAt: 1796650677362, endedAt: null, ended: null },
  ];
  const connections = [
    1796650589254, 1796650621320, 1796650558276, 1796650655327, 1796650693318,
  ].map((stop, index) => connection(index + 1, 2 * MiB, stop, stop));

  const paired = carried(attempts, connections);

  expect(paired.map((each) => each.lastForwardAt)).toEqual([
    1796650558276, 1796650589254, 1796650621320, 1796650655327, 1796650693318,
  ]);
  expect(paired.map((each) => each.cutAfterLastForwardMs)).toEqual([
    14_049,
    14_082,
    14_028,
    14_034,
    null,
  ]);
  expect(paired.map((each) => each.forwardedAfterCutMs)).toEqual([null, null, null, null, null]);
});

test(
  "the runner prints every diagnostic but fails missing or malformed driver results, not a valid stopped upload",
  async () => {
    const root = directory();
    const e2e = join(root, "packages/dispatch/e2e");
    const tools = join(e2e, "tools/upload-line");
    mkdirSync(tools, { recursive: true });
    mkdirSync(join(root, "packages/envoy-client/bin"), { recursive: true });
    mkdirSync(join(root, "packages/dispatch/web/dist"), { recursive: true });
    const source = join(import.meta.dir, "../tools/upload-line");
    // The runner is unchanged source in a checkout of this row's own. Its stack/API stand in for
    // infrastructure; its real process and each driver subprocess decide the observed status.
    copyFileSync(join(source, "run-e2e.ts"), join(tools, "run-e2e.ts"));
    for (const file of ["kit.ts", "proxy.ts", "run-matrix.ts", "record-attempts.ts"]) {
      symlinkSync(join(source, file), join(tools, file));
    }
    symlinkSync(join(import.meta.dir, "../../node_modules"), join(root, "node_modules"));
    writeFileSync(
      join(root, "packages/envoy-client/bin/dispatch.ts"),
      'console.log("command ran");'
    );
    writeFileSync(join(root, "packages/dispatch/web/dist/index.html"), "");
    writeFileSync(join(root, "pg_ctl"), "");
    writeFileSync(
      join(e2e, "harness-pool.ts"),
      `
      let server;
      export async function startStacks() {
        server = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => new Response("") });
        return [{ env: { DISPATCH_E2E_PORT: String(server.port) } }];
      }
      export async function stopStacks() { server.stop(true); }
    `
    );
    writeFileSync(
      join(e2e, "api.ts"),
      `
      export const baseUrl = "http://127.0.0.1:" + process.env.DISPATCH_E2E_PORT;
      export async function createProject() {}
      export async function createIssue() { return { key: "KE-1" }; }
      export async function listIssueArtifacts() { return []; }
    `
    );
    writeFileSync(
      join(tools, "drive-page.ts"),
      `
      process.stdout.write(process.env.DRIVER_OUTPUT ?? "");
      console.error("driver diagnostic");
    `
    );
    const stopped = JSON.stringify({
      client: "Chromium",
      ended: "unfinished",
      ms: 3,
      error: "the line stopped",
      attempts: [],
      asks: { sent: 0, answered: {}, failed: 0 },
    });
    for (const [output, code] of [
      ["", 1],
      ["null\n", 1],
      ['{"client":"Chromium","ended":"landed","attempts":{}}\n', 1],
      [`${stopped}\nruntime said something afterwards\n`, 0],
    ] as const) {
      const run = await runBounded({
        argv: [process.execPath, join(tools, "run-e2e.ts"), `--tree=${root}`],
        bound: "short",
        env: {
          HOME: root,
          PATH: process.env.PATH,
          TMPDIR: root,
          DISPATCH_E2E_PG_BIN: root,
          DRIVER_OUTPUT: output,
        },
        from: import.meta.url,
      });
      expect({ code: run.code, stderr: run.stderr }).toEqual({ code, stderr: "" });
      const lines = run.stdout
        .trim()
        .split("\n")
        .slice(1)
        .map((line) => JSON.parse(line));
      expect(lines).toHaveLength(UPLOADS.length);
      const pages = lines.filter((line) => line.client === "Chromium");
      expect(pages.map((line) => line.ended)).toEqual(
        code === 0
          ? ["unfinished", "unfinished"]
          : ["driver printed no line", "driver printed no line"]
      );
      expect(pages.map((line) => line.said)).toEqual(
        code === 0
          ? ["the line stopped", "the line stopped"]
          : ["driver diagnostic", "driver diagnostic"]
      );
    }
  },
  rowLimit("short", "short", "short", "short")
);
