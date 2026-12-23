import { expect, test } from "bun:test";
import { copyFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { hostTool, requireHostTools } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";

// `e2e/acceptance/page-weight-rum.sh` over the saved answers of `page-weight-rum.fixture/`, which
// it reads in place of `pup rum aggregate` under FIXTURE. Each case is one view group, /settings:
// `gone` has 30 views whose JavaScript holds no Margin file; `fetched` has 30 views that fetched
// `Margin-AbCdEfGh.js` 5 times (259,420 bytes, p90 51,884); `thin` has 4 views and no Margin file;
// `no-views` has no view at all; `warned` answers its resources with a warning.

const script = fileURLToPath(new URL("../acceptance/page-weight-rum.sh", import.meta.url));
const fixtures = fileURLToPath(new URL("../acceptance/page-weight-rum.fixture", import.meta.url));
const scratch = temporaryDirectories("page-weight-rum");
/** jq itself, linked first on the script's PATH: the script runs with no HOME, where a version
 *  manager's shim of jq finds no version and exits before jq runs. */
const realJq = hostTool("jq");

/** The script over the fixture `name` (or the directory `name` names), asking for no Margin file
 *  under `--expect-none`: its exit status and the lines it printed. */
async function rum(name: string): Promise<{ code: number; lines: string[] }> {
  requireHostTools("jq");
  const bin = scratch();
  if (realJq !== null) symlinkSync(realJq, join(bin, "jq"));
  const { code, stdout } = await runBounded({
    argv: ["bash", script, "--expect-none"],
    bound: "short",
    env: {
      DISPATCH_RUM_APPLICATION_ID: "example-app",
      FILES: "^Margin-",
      FIXTURE: name.startsWith("/") ? name : `${fixtures}/${name}`,
      PATH: `${bin}:${process.env.PATH ?? ""}`,
      VIEWS: "/settings",
    },
    from: import.meta.url,
  });
  return { code, lines: stdout.trimEnd().split("\n") };
}

// RUM returns at most the read's limit of groups and drops the rarest first, so an answer that
// holds the whole limit may have dropped a stale file; the test writes it rather than commit
// 10,000 lines.
test(
  "an answer holding as many groups as the read's limit exits 2",
  async () => {
    const dir = scratch();
    copyFileSync(join(fixtures, "gone", "views.json"), join(dir, "views.json"));
    const buckets = Array.from({ length: 10_000 }, (_, i) => ({
      by: { "@resource.url_path": `/assets/chunk-${i}.js` },
      computes: { c0: 1 },
    }));
    writeFileSync(
      join(dir, "resources-1.json"),
      JSON.stringify({ data: { buckets }, meta: { status: "done" } })
    );
    const { code, lines } = await rum(dir);
    expect(code).toBe(2);
    expect(lines.at(-1)).toBe("UNKNOWN: the read resources-1 came back unfinished or cut short");
  },
  rowLimit("short")
);

test(
  "a group whose loads fetched no matching file holds, and exits 0",
  async () => {
    expect(await rum("gone")).toEqual({
      code: 0,
      lines: ["page-weight-rum view=/settings views=30 events=0 bytes=0 p90=0 files=-"],
    });
  },
  rowLimit("short")
);

test(
  "a matching file some load still fetched exits 1 under --expect-none, with its events and sizes",
  async () => {
    expect(await rum("fetched")).toEqual({
      code: 1,
      lines: [
        "page-weight-rum view=/settings views=30 events=5 bytes=259420 p90=51884 files=Margin-AbCdEfGh.js",
      ],
    });
  },
  rowLimit("short")
);

test(
  "a group with fewer views than MIN_VIEWS cannot show a file is gone, and exits 2",
  async () => {
    const { code, lines } = await rum("thin");
    expect(code).toBe(2);
    expect(lines).toEqual([
      "UNKNOWN /settings: 4 views",
      "page-weight-rum view=/settings views=4 events=0 bytes=0 p90=0 files=-",
      "UNKNOWN: a group has fewer than 20 views, so it cannot show that no load fetched ^Margin-",
    ]);
  },
  rowLimit("short")
);

test(
  "no view in any group exits 2",
  async () => {
    const { code, lines } = await rum("no-views");
    expect(code).toBe(2);
    expect(lines.at(-1)).toBe("UNKNOWN: no view of /settings between 1d and now");
  },
  rowLimit("short")
);

// RUM drops the rarest groups first when it cuts an answer, and those are the stale files
// --expect-none looks for, so an answer that warns, or holds as many groups as were asked for,
// cannot show a file is gone.
test(
  "an answer RUM cut short (a warning, or as many groups as the limit) exits 2",
  async () => {
    const { code, lines } = await rum("warned");
    expect(code).toBe(2);
    expect(lines.at(-1)).toBe("UNKNOWN: the read resources-1 came back unfinished or cut short");
  },
  rowLimit("short")
);
