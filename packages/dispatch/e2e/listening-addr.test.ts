/** `listening_addr` of `e2e/acceptance/lib-baseline.sh`, which `baseline_boot` there and
 *  `boot_server` of `lib-processes.sh` wait on: the address a Dispatch server's listening line
 *  names, in slog's text form, which this tree's server writes, and the JSON form of
 *  logging.NewCloudHandler. The rows read the lines captured from two local starts of one tree
 *  (`fixtures/dispatch-listening`). */

import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const directories = temporaryDirectories("listening-addr");
const library = fileURLToPath(new URL("./acceptance/lib-baseline.sh", import.meta.url));

/** What `listening_addr` prints for `log`, then `found`, or `none` where it fails. */
function listeningAddr(log: string) {
  const run = Bun.spawnSync(
    [
      "bash",
      "-c",
      'source "$1"; if listening_addr "$2"; then echo found; else echo none; fi',
      "listening-addr",
      library,
      log,
    ],
    { stderr: "pipe", stdout: "pipe" }
  );
  return {
    code: run.exitCode,
    lines: run.stdout
      .toString()
      .split("\n")
      .filter((line) => line !== ""),
    stderr: run.stderr.toString(),
  };
}

test("the listening address reads the text and the JSON line", () => {
  for (const [form, address] of [
    ["text", "127.0.0.1:17431"],
    ["json", "127.0.0.1:17432"],
  ] as const) {
    const looked = listeningAddr(
      fileURLToPath(new URL(`./fixtures/dispatch-listening/${form}.stderr`, import.meta.url))
    );
    expect(looked.code, looked.stderr).toBe(0);
    expect(looked.lines, form).toEqual([address, "found"]);
  }
});

test("no address is read from another message, a JSON line still being written or a missing log", () => {
  const log = join(directories(), "near.log");
  writeFileSync(
    log,
    [
      'time=2026-12-18T17:50:20.860Z level=INFO msg="dispatch: listening soon" addr=127.0.0.1:1',
      '{"time":"2026-12-18T17:51:17.021222846Z","severity":"INFO","message":"dispatch: listening again","addr":"127.0.0.1:2"}',
      '{"time":"2026-12-18T17:51:17.021222846Z","severity":"INFO","message":"dispatch: listening","addr":"127.0.0.1:3"',
    ].join("\n")
  );
  for (const path of [log, join(directories(), "absent.log")]) {
    const looked = listeningAddr(path);
    expect(looked.code, looked.stderr).toBe(0);
    expect(looked.lines, path).toEqual(["none"]);
  }
});
