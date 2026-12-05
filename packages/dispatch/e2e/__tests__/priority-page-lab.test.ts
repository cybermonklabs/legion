/** What `e2e/acceptance/priority-page-lab.sh`, the driver of the check c-paged-page, decides before
 *  it seeds anything: the form in which the checkout's web app reads the in-flight fault list and
 *  `listAll`, which the script's fourth step sends them in. By default the checkout must export
 *  `ISSUE_PAGE_ROWS` from `web/src/api/issue-pages.ts`, and a checkout that does not cannot be
 *  measured, whatever made its import fail; `READS_WHOLE=1`, which only the check's control at the
 *  merge base sets, names the whole form, and a checkout that exports the count cannot be measured
 *  under it.
 *
 *  Every row runs the script from a checkout of its own, which holds what the script reads before
 *  its seed: `package.json`, `e2e/`, `../envoy/` and the row's `web/src/api/issue-pages.ts`, or none.
 *  Stand-ins of `bunx`, `curl`, `go` and `psql` stand ahead of PATH, each of which records its call
 *  and fails; the real `bun`, this run's own, reads the module, as the script reads it in a build
 *  Job. The stand-in `psql` refuses the run's `create database`, so a run that took its form stops
 *  there, at the seed's first step, and exits 2, having printed the form it took. */

import { expect, test } from "bun:test";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readFileSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";
import { dispatchPackage, type Printed, printed, said } from "./production-look-fixture";

const script = join(dispatchPackage, "e2e/acceptance/priority-page-lab.sh");
const directories = temporaryDirectories("priority-page-lab");

/** The tools the script requires that a row stands in for: each records its arguments and fails. */
const standIns = ["bunx", "curl", "go", "psql"] as const;

/** The module of a checkout whose web app asks for pages of 200 rows. */
const paging = "export const ISSUE_PAGE_ROWS = 200;\n";

/** What one run printed, and the arguments of each call of each stand-in, a line each. */
interface Run extends Printed {
  readonly calls: Readonly<Record<(typeof standIns)[number], readonly string[]>>;
}

/** Runs the script, as DISPATCH_E2E_CASE `label`, from a checkout whose
 *  `web/src/api/issue-pages.ts` holds `module`, or that holds none where it is undefined, with
 *  `inputs` beside a loopback DISPATCH_TEST_DATABASE_URL. */
async function run(
  label: string,
  module: string | undefined,
  inputs: Readonly<Record<string, string>> = {}
): Promise<Run> {
  const dir = directories();
  const checkout = join(dir, "dispatch");
  mkdirSync(join(checkout, "e2e"), { recursive: true });
  mkdirSync(join(dir, "envoy"));
  writeFileSync(join(checkout, "package.json"), "{}\n");
  if (module !== undefined) {
    mkdirSync(join(checkout, "web/src/api"), { recursive: true });
    writeFileSync(join(checkout, "web/src/api/issue-pages.ts"), module);
  }
  const bin = join(dir, "bin");
  mkdirSync(bin);
  symlinkSync(process.execPath, join(bin, "bun"));
  for (const name of standIns) {
    const path = join(bin, name);
    writeFileSync(
      path,
      `#!/bin/bash\nprintf '%s\\n' "$*" >>'${join(dir, `${name}-calls`)}'\necho 'stand-in ${name}' >&2\nexit 1\n`
    );
    chmodSync(path, 0o755);
  }
  const tmp = join(dir, "tmp");
  mkdirSync(tmp);
  const result = await runBounded({
    argv: ["bash", script],
    bound: "short",
    cwd: checkout,
    env: {
      DISPATCH_E2E_CASE: label,
      DISPATCH_TEST_DATABASE_URL: "postgres://lab@127.0.0.1:5432/postgres",
      HOME: process.env.HOME ?? "",
      PATH: `${bin}:${process.env.PATH ?? "/usr/bin:/bin"}`,
      TMPDIR: tmp,
      ...inputs,
    },
    from: import.meta.url,
  });
  const callsOf = (name: string) => {
    const file = join(dir, `${name}-calls`);
    return existsSync(file) ? readFileSync(file, "utf8").split("\n").filter(Boolean) : [];
  };
  return {
    ...printed(result),
    calls: {
      bunx: callsOf("bunx"),
      curl: callsOf("curl"),
      go: callsOf("go"),
      psql: callsOf("psql"),
    },
  };
}

/** What a run that took its form shows: its first line, and that its one step after the form was
 *  the seed's `create database`, which the stand-in `psql` refused. */
const tookForm = (looked: Run) => ({
  code: looked.code,
  first: looked.lines[0],
  seeded: looked.calls.psql.map((call) => /create database priority_page_lab_/.test(call)),
  sent: looked.calls.bunx.length + looked.calls.curl.length + looked.calls.go.length,
});

/** What a run that cannot measure its form shows: its exit code, whether its stderr says `reason`,
 *  and that it printed nothing and started no step after the form. */
const refused = (looked: Run, reason: string) => ({
  code: looked.code,
  reason: looked.stderr.includes(reason),
  lines: looked.lines,
  started: Object.values(looked.calls).flat(),
});

test(
  "a checkout that exports ISSUE_PAGE_ROWS is read a page of that many rows at a time, and the run goes on to the seed",
  async () => {
    const looked = await run("paging", paging);
    expect(tookForm(looked), said(looked)).toEqual({
      code: 2,
      first:
        "reads: the in-flight fault list and listAll a page of 200 rows at a time (ISSUE_PAGE_ROWS)",
      seeded: [true],
      sent: 0,
    });
  },
  rowLimit("short")
);

for (const [label, module] of [
  ["a checkout with no web/src/api/issue-pages.ts", undefined],
  ["a renamed constant", "export const ISSUE_PAGE_LIMIT = 200;\n"],
  [
    "a module whose import fails",
    'throw new Error("broken");\nexport const ISSUE_PAGE_ROWS = 200;\n',
  ],
  ["a constant that counts no rows", 'export const ISSUE_PAGE_ROWS = "a page";\n'],
] as const) {
  test(
    `without READS_WHOLE, ${label} cannot be measured, and nothing is seeded`,
    async () => {
      const looked = await run(label, module);
      expect(
        refused(looked, "web/src/api/issue-pages.ts exports no ISSUE_PAGE_ROWS count of rows"),
        said(looked)
      ).toEqual({ code: 2, reason: true, lines: [], started: [] });
      expect(looked.stderr).toContain("bun printed");
    },
    rowLimit("short")
  );
}

test(
  "READS_WHOLE=1 at a checkout with no such module reads both whole, and the run goes on to the seed",
  async () => {
    const looked = await run("whole", undefined, { READS_WHOLE: "1" });
    expect(tookForm(looked), said(looked)).toEqual({
      code: 2,
      first: "reads: the in-flight fault list and listAll whole (READS_WHOLE=1)",
      seeded: [true],
      sent: 0,
    });
  },
  rowLimit("short")
);

test(
  "READS_WHOLE=1 at a checkout that exports ISSUE_PAGE_ROWS cannot be measured, and nothing is seeded",
  async () => {
    const looked = await run("whole-at-paging", paging, { READS_WHOLE: "1" });
    expect(refused(looked, "exports ISSUE_PAGE_ROWS = 200"), said(looked)).toEqual({
      code: 2,
      reason: true,
      lines: [],
      started: [],
    });
  },
  rowLimit("short")
);

test(
  "READS_WHOLE=true cannot be measured, and nothing is seeded",
  async () => {
    const looked = await run("whole-true", undefined, { READS_WHOLE: "true" });
    expect(refused(looked, "READS_WHOLE is true: only 1 sets it"), said(looked)).toEqual({
      code: 2,
      reason: true,
      lines: [],
      started: [],
    });
  },
  rowLimit("short")
);

/** Exercise the driver's real held-page verdict step without its database/server setup. */
async function heldCase(whole: number, failed: number): Promise<Printed> {
  const dir = directories();
  const file = join(dir, "browser.json");
  writeFileSync(
    file,
    JSON.stringify({
      waiting: {
        sorted: { held: ["CORE-9"], after: ["CORE-9"], says: null, heldRequests: 0 },
        filtered: { held: ["CORE-5"], after: ["CORE-5"], says: null, heldRequests: 0 },
      },
    })
  );
  return printed(
    await runBounded({
      argv: [
        "bash",
        "-c",
        'source "$1"; held_pages_line "$2" "$3" CORE-9 CORE-5 "$4"; exit "$failed"',
        "held-pages",
        join(dispatchPackage, "e2e/acceptance/lib.sh"),
        file,
        String(whole),
        String(failed),
      ],
      bound: "short",
      from: import.meta.url,
    })
  );
}

test(
  "a paged held-pages case with zero held requests cannot measure",
  async () => {
    const looked = await heldCase(0, 0);
    expect(looked.code, said(looked)).toBe(2);
    expect(looked.stderr).toContain("cannot measure");
    expect(looked.stderr).toContain("held no whole read");
  },
  rowLimit("short")
);

test(
  "the whole-read control may have zero held requests",
  async () => {
    const looked = await heldCase(1, 0);
    expect(looked.code, said(looked)).toBe(0);
    expect(looked.stdout).toContain("show no partial result, then the whole result");
  },
  rowLimit("short")
);

test(
  "zero held requests do not replace an earlier defect with a harness exception",
  async () => {
    const looked = await heldCase(0, 1);
    expect(looked.code, said(looked)).toBe(1);
    expect(looked.stdout).toContain("an earlier check failed");
    expect(looked.stderr).not.toContain("cannot measure");
  },
  rowLimit("short")
);
