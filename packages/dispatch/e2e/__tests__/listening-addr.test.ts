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

import { rowLimit, runBounded } from "./bounded-subprocess";
import { dispatchPackage, printed, said } from "./production-look-fixture";

const directories = temporaryDirectories("listening-addr");
const library = join(dispatchPackage, "e2e/acceptance/lib-baseline.sh");
const fixture = (form: "json" | "text") =>
  fileURLToPath(new URL(`./fixtures/dispatch-listening/${form}.stderr`, import.meta.url));

/** What `listening_addr` prints for `log`, then `found`, or `none` where it fails. */
async function listeningAddr(log: string) {
  return printed(
    await runBounded({
      argv: [
        "bash",
        "-c",
        'source "$1"; if listening_addr "$2"; then echo found; else echo none; fi',
        "listening-addr",
        library,
        log,
      ],
      bound: "short",
      from: import.meta.url,
    })
  );
}

test(
  "the listening address reads the text and the JSON line",
  async () => {
    for (const [form, address] of [
      ["text", "127.0.0.1:17431"],
      ["json", "127.0.0.1:17432"],
    ] as const) {
      const looked = await listeningAddr(fixture(form));
      expect(looked.code, said(looked)).toBe(0);
      expect(looked.lines, form).toEqual([address, "found"]);
    }
  },
  rowLimit("short")
);

test(
  "no address is read from another message, a JSON line still being written or a missing log",
  async () => {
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
      const looked = await listeningAddr(path);
      expect(looked.code, said(looked)).toBe(0);
      expect(looked.lines, path).toEqual(["none"]);
    }
  },
  rowLimit("short")
);
