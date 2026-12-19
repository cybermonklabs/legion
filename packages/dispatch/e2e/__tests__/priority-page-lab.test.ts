/** What `e2e/acceptance/priority-page-lab.sh`, the driver of the check c-paged-page, decides before
 *  it seeds anything: the form in which the checkout's web app reads the in-flight fault list,
 *  which the script's fourth step sends it in (`listAll` is the whole read in both forms). By
 *  default the checkout must export `ISSUE_PAGE_ROWS` from `web/src/api/issue-pages.ts`, and a
 *  checkout that does not cannot be measured, whatever made its import fail; `READS_WHOLE=1`,
 *  which only the check's control at the merge base sets, names the whole form, and a checkout
 *  that exports the count cannot be measured under it.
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
import {
  dispatchPackage,
  type Encoding,
  type Printed,
  printed,
  requestLine,
  said,
} from "./production-look-fixture";

const script = join(dispatchPackage, "e2e/acceptance/priority-page-lab.sh");
const directories = temporaryDirectories("priority-page-lab");

/** The tools the script requires that a row stands in for: each records its arguments and fails. */
const standIns = ["bunx", "curl", "go", "psql"] as const;

/** The module of a checkout whose web app draws a first page of 200 rows beside its whole read. */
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
  "a checkout that exports ISSUE_PAGE_ROWS draws a first page of that many rows beside the whole read, and the run goes on to the seed",
  async () => {
    const looked = await run("paging", paging);
    expect(tookForm(looked), said(looked)).toEqual({
      code: 2,
      first:
        "reads: the in-flight fault list draws a first page of 200 rows (ISSUE_PAGE_ROWS) beside its whole read; listAll is the whole read",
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

/** Exercise the driver's real verdict on the table while the whole read is held
 *  (`held_whole_read_line`), without its database/server setup. */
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
        'source "$1"; held_whole_read_line "$2" "$3" CORE-9 CORE-5 "$4"; exit "$failed"',
        "held-whole-read",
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
  "a paged load that held no whole read cannot measure",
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

/** Runs `body` in bash with the driver's lib.sh sourced, `most_rows` 200, `work` a directory of
 *  its own and `args` as its positional arguments. */
async function libCase(body: string, ...args: string[]): Promise<Printed> {
  return printed(
    await runBounded({
      argv: [
        "bash",
        "-c",
        `source "$1"; work="$2"; most_rows=200; shift 2; ${body}`,
        "lab-lib",
        join(dispatchPackage, "e2e/acceptance/lib.sh"),
        directories(),
        ...args,
      ],
      bound: "short",
      from: import.meta.url,
    })
  );
}

test(
  "a first-page read is a read from offset 0 whose limit is at most 200, and every load must send one",
  async () => {
    const looked = await libCase(
      'for url in "$@"; do if first_page_read "$url"; then echo "yes $url"; else echo "no $url"; fi; done; paged_line 0 20; paged_line 20 20',
      "/api/v1/issues?advances=priority-01&limit=200&offset=0",
      "/api/v1/issues?advances=priority-01&limit=200",
      "/api/v1/issues?advances=priority-01",
      "/api/v1/issues?advances=priority-01&limit=500&offset=0",
      "/api/v1/issues?advances=priority-01&limit=200&offset=200",
      "/api/v1/issues?advances=priority-01&limit=0&offset=0"
    );
    expect(looked.code, said(looked)).toBe(0);
    expect(looked.lines).toEqual([
      "yes /api/v1/issues?advances=priority-01&limit=200&offset=0",
      "yes /api/v1/issues?advances=priority-01&limit=200",
      "no /api/v1/issues?advances=priority-01",
      "no /api/v1/issues?advances=priority-01&limit=500&offset=0",
      "no /api/v1/issues?advances=priority-01&limit=200&offset=200",
      "no /api/v1/issues?advances=priority-01&limit=0&offset=0",
      "paged: every load sent a first-page read with a limit of at most 200 that answered 200",
      "paged: 20 of 20 loads sent no first-page read with a limit of at most 200 that answered 200",
    ]);
  },
  rowLimit("short")
);

// A first-page read the server refused is no first page: the whole read draws the rows, and the
// load does not show that the page reads in pages. Any read of a load that answered other than 200
// is named, and the driver fails the run on it.
test(
  "a load's first-page read counts only where it answered 200, and each read of a load that answered otherwise is named",
  async () => {
    const first = "/api/v1/issues?advances=priority-01&open=true&limit=200&offset=0";
    const whole = "/api/v1/issues?advances=priority-01&open=true";
    const looked = await libCase(
      [
        'agent_prefix=priority-page-lab; jq -n --arg a "$1" --arg b "$2" "{sent: [\\$a, \\$b]}" >"$work/load.json"',
        'printf "priority-page-lab/1/0 503 12\\npriority-page-lab/1/1 200 40\\n" >"$work/reads"',
        // biome-ignore lint/suspicious/noTemplateCurlyInString: a bash array expansion, not a template's
        'load_reads 1; echo "first=$load_first lines=${load_lines[*]}"; printf "%s\\n" "${load_refused[@]}"',
        'printf "priority-page-lab/1/0 200 12\\npriority-page-lab/1/1 200 40\\n" >"$work/reads"',
        // biome-ignore lint/suspicious/noTemplateCurlyInString: a bash array expansion, not a template's
        'load_reads 1; echo "first=$load_first refused=${#load_refused[@]}"',
      ].join("; "),
      first,
      whole
    );
    expect(looked.code, said(looked)).toBe(0);
    expect(looked.lines).toEqual([
      "first=0 lines=503 12 200 40",
      `read 0 503 ${first}`,
      "first=1 refused=0",
    ]);
  },
  rowLimit("short")
);

// A read the browser cut before the server answered it is logged as closed by its client, 499
// (`StatusClientClosed`): it answered other than 200, so `load_reads` names it as it names any
// refused read, a cut first page is no first page, and the driver fails the run on it. The
// browser run waits for each read of a load to settle before it closes the load, so a correct page
// logs no 499 line; no rule here forgives one.
test(
  "a read logged 499, closed by its client, is a read that did not answer 200: it is named, and a cut first page is no first page",
  async () => {
    const first = "/api/v1/issues?advances=priority-01&open=true&limit=200&offset=0";
    const whole = "/api/v1/issues?advances=priority-01&open=true";
    // biome-ignore lint/suspicious/noTemplateCurlyInString: a bash array expansion, not a template's
    const named = 'load_reads 1; echo "first=$load_first"; printf "%s\\n" "${load_refused[@]}"';
    const looked = await libCase(
      [
        'agent_prefix=priority-page-lab; jq -n --arg a "$1" --arg b "$2" "{sent: [\\$a, \\$b]}" >"$work/load.json"',
        'printf "priority-page-lab/1/0 200 12\\npriority-page-lab/1/1 499 40\\n" >"$work/reads"',
        named,
        'printf "priority-page-lab/1/0 499 12\\npriority-page-lab/1/1 200 40\\n" >"$work/reads"',
        named,
      ].join("; "),
      first,
      whole
    );
    expect(looked.code, said(looked)).toBe(0);
    expect(looked.lines).toEqual([
      "first=1",
      `read 1 499 ${whole}`,
      "first=0",
      `read 0 499 ${first}`,
    ]);
  },
  rowLimit("short")
);

/** A line of the lab server's access log for a read of the issue list by the user agent `agent`,
 *  in `encoding`, JSON unless given (`requestLine`, whose time is 2026-11-25T09:00:00Z). */
function labLine(
  agent: string,
  status: number,
  elapsed: number,
  { method = "GET", encoding = "json" }: { method?: string; encoding?: Encoding } = {}
): string {
  return requestLine(
    {
      method,
      route: "/api/v1/issues",
      path: "/api/v1/issues",
      callerKind: "shared-token",
      caller: "",
      agent,
      status,
      elapsed,
      bytes: 3400,
    },
    encoding
  );
}

// The lab server writes each access line as one JSON object among its other lines, which stay
// slog text, and a build before it, which a rollback runs, writes it as a text line. `lab_reads`
// reads both by their members' names, so neither a user agent that holds the lab's prefix only
// inside its text nor a field a quoted user agent seems to hold is a lab read's.
test(
  "the lab's reads come from the server's own log in both forms of its access line, each member read by its name, among the server's other lines",
  async () => {
    const log = [
      'time=2026-11-25T08:59:59.000Z level=INFO msg="dispatch: listening" address=127.0.0.1:8777',
      labLine("priority-page-lab/1/0", 200, 12),
      labLine("priority-page-lab/1/1", 499, 40, { encoding: "text" }),
      labLine("x priority-page-lab/1/2", 200, 9000),
      labLine("x user_agent=priority-page-lab/1/3 status=200 elapsed_ms=1", 200, 9000, {
        encoding: "text",
      }),
      labLine("priority-page-lab/setup", 201, 30, { method: "POST" }),
      labLine("priority-page-lab/parked/1", 200, 55),
      JSON.stringify({
        time: "2026-11-25T09:00:07Z",
        severity: "WARN",
        message: "dispatch: request used the previous shared token",
        user_agent: "priority-page-lab/1/4",
      }),
      "2026/11/25 09:00:08 http: TLS handshake error from 127.0.0.1:5002: EOF",
    ];
    const looked = await libCase(
      'printf "%s\\n" "$@" >"$work/server.log"; agent_prefix=priority-page-lab; lab_reads "$work/server.log"; cat "$work/reads"',
      ...log
    );
    expect(looked.code, said(looked)).toBe(0);
    expect(looked.lines).toEqual([
      "priority-page-lab/1/0 200 12",
      "priority-page-lab/1/1 499 40",
      "priority-page-lab/parked/1 200 55",
    ]);
  },
  rowLimit("short")
);

for (const [encoding, torn, at] of [
  [
    "text",
    labLine("priority-page-lab/2/0", 200, 40, { encoding: "text" }).replace(/ elapsed_ms=\d+/, ""),
    "2026-11-25T09:00:00.000Z",
  ],
  [
    "json",
    labLine("priority-page-lab/2/0", 200, 40).replace(/,"elapsed_ms":\d+/, ""),
    "2026-11-25T09:00:00Z",
  ],
] as const) {
  test(
    `a lab read's access line that holds no elapsed_ms cannot be measured, and is named by its time: a ${encoding} line`,
    async () => {
      const looked = await libCase(
        'printf "%s\\n" "$1" >"$work/server.log"; agent_prefix=priority-page-lab; lab_reads "$work/server.log"; echo unreached',
        torn
      );
      expect(
        {
          code: looked.code,
          reason: looked.stderr.includes(`the access log line at ${at} holds no elapsed_ms`),
          lines: looked.lines,
        },
        said(looked)
      ).toEqual({ code: 2, reason: true, lines: [] });
    },
    rowLimit("short")
  );
}

test(
  "the listAll timing is information: a run over 1.10 times main's single read prints it and does not fail",
  async () => {
    const looked = await libCase(
      'seq 20 >"$work/listall-span"; failed=0; listall_line 126 110 48 120 108 gke-node-a; echo "rc=$? failed=$failed"; listall_line 70 74 25 68 72 gke-node-b; echo "rc=$? failed=$failed"; listall_line 74 "" "" 72 "" gke-node-c; echo "rc=$? failed=$failed"'
    );
    expect(looked.code, said(looked)).toBe(0);
    expect(looked.lines).toEqual([
      "listAll timing (information): p90 126 ms over 20 runs, 1.15 times main's single read p90 of 110 ms; server p90 120 ms against 108 ms; first page p90 48 ms; node gke-node-a",
      "rc=0 failed=0",
      "listAll timing (information): p90 70 ms over 20 runs, 0.95 times main's single read p90 of 74 ms; server p90 68 ms against 72 ms; first page p90 25 ms; node gke-node-b",
      "rc=0 failed=0",
      "listAll timing (information): p90 74 ms over 20 runs of main's single read alone; server p90 72 ms; node gke-node-c",
      "rc=0 failed=0",
    ]);
  },
  rowLimit("short")
);

/** A request the stand-in Dispatch of `standInDispatch` answered. */
interface Seen {
  readonly agent: string;
  readonly path: string;
  readonly bearer: string | null;
}

/** A stand-in Dispatch on a loopback port that answers priority-01's 450 issues, whole or a page
 *  at a time, each answer after `delayMs`, and records each request it answered. */
function standInDispatch(delayMs = 0) {
  const seen: Seen[] = [];
  const rows = (from: number, count: number) =>
    Array.from({ length: count }, (_, index) => ({ key: `LAB-${from + index}` }));
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      seen.push({
        agent: request.headers.get("user-agent") ?? "",
        path: url.pathname + url.search,
        bearer: request.headers.get("authorization"),
      });
      await Bun.sleep(delayMs);
      if (!url.searchParams.has("limit")) return Response.json(rows(0, 450));
      const limit = Number(url.searchParams.get("limit"));
      const offset = Number(url.searchParams.get("offset") ?? "0");
      const count = Math.max(0, Math.min(limit, 450 - offset));
      return Response.json({ issues: rows(offset, count), total: 450, limit, offset });
    },
  });
  return { seen, server, base: `http://127.0.0.1:${server.port}` };
}

/** Runs the driver's real `listall_spans` over `api`, a checkout's web/src/api, in `form`, three
 *  runs for priority-01 against `base`, with a bearer of `lab-token`, and then, in the paged form,
 *  its real `listall_check` over the requests the runs recorded; and the directory it wrote. */
async function listAllTimed(
  api: string,
  form: "paged" | "whole",
  base: string
): Promise<{ readonly looked: Printed; readonly dir: string }> {
  const dir = directories();
  writeFileSync(join(dir, "auth"), "Authorization: Bearer lab-token\n");
  const looked = printed(
    await runBounded({
      argv: [
        "bash",
        "-c",
        'source "$1"; work="$2"; base="$3"; agent_prefix=priority-page-lab; listall_spans "$4" "$5" 3 priority-01; [[ "$5" != paged ]] || listall_check "/api/v1/issues?advances=priority-01"',
        "listall-spans",
        join(dispatchPackage, "e2e/acceptance/lib.sh"),
        dir,
        base,
        api,
        form,
      ],
      bound: "short",
      from: import.meta.url,
    })
  );
  return { looked, dir };
}

/** A checkout's web/src/api whose `listAll` (`everyAdvancesIssue`) reads its listing in pages of
 *  200: one after another, or its first page and then every later page at once. Its client sends
 *  `main`'s single read, and its `advancesIssuePage` the first page. */
function pagingApi(listAll: "one after another" | "the rest at once"): string {
  const api = directories();
  writeFileSync(
    join(api, "client.ts"),
    [
      "export const api = {",
      "  listIssues: async (query: { advances: string[] }) =>",
      '    (await fetch("/api/v1/issues?advances=" + query.advances[0])).json(),',
      "};",
      "",
    ].join("\n")
  );
  writeFileSync(
    join(api, "queries.ts"),
    [
      "const page = async (advances: string, offset: number) =>",
      '  (await fetch("/api/v1/issues?advances=" + advances + "&limit=200&offset=" + offset)).json();',
      "export const advancesIssuePage = (listing: { advances: string }, _open: boolean) =>",
      "  page(listing.advances, 0);",
      ...(listAll === "one after another"
        ? [
            "export async function everyAdvancesIssue(listing: { advances: string }) {",
            "  const rows: unknown[] = [];",
            "  for (let offset = 0; ; ) {",
            "    const read = await page(listing.advances, offset);",
            "    rows.push(...read.issues);",
            "    offset += read.issues.length;",
            "    if (read.issues.length === 0 || offset >= read.total) return rows;",
            "  }",
            "}",
          ]
        : [
            "export async function everyAdvancesIssue(listing: { advances: string }) {",
            "  const first = await page(listing.advances, 0);",
            "  const later: Promise<{ issues: unknown[] }>[] = [];",
            "  for (let offset = first.issues.length; offset < first.total; offset += 200)",
            "    later.push(page(listing.advances, offset));",
            "  return [first, ...(await Promise.all(later))].flatMap((read) => read.issues);",
            "}",
          ]),
      "",
    ].join("\n")
  );
  return api;
}

/** What `listall_check` prints for a `listAll` that read priority-01's 450 issues in three pages. */
const threePages =
  "listAll: the table actions send other reads than the whole read timed here (/api/v1/issues?advances=priority-01&limit=200&offset=0 /api/v1/issues?advances=priority-01&limit=200&offset=200 /api/v1/issues?advances=priority-01&limit=200&offset=400 )";

/** The spans `listall_spans` wrote to `file` of `dir`, in ms. */
const spansOf = (dir: string, file: string) =>
  readFileSync(join(dir, file), "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .map(Number);

test(
  "listAll is timed where the app calls it: main's single read alone, then the checkout's own listAll beside its own first page",
  async () => {
    const { seen, server, base } = standInDispatch();
    try {
      const { looked, dir } = await listAllTimed(
        join(dispatchPackage, "web/src/api"),
        "paged",
        base
      );
      expect(looked.code, said(looked)).toBe(0);
      expect(looked.lines).toEqual([
        "listAll: the table actions send only the whole read timed here",
      ]);
      for (const file of ["listall-span", "listall-single-span", "listall-first-span"])
        expect(readFileSync(join(dir, file), "utf8"), file).toMatch(/^(\d+\n){3}$/);
      expect(readFileSync(join(dir, "listall-failed"), "utf8")).toBe("");
      const whole = "/api/v1/issues?advances=priority-01";
      const asked = seen.map(({ agent, path }) => `${agent} ${path}`);
      expect([...asked].sort()).toEqual(
        [1, 2, 3]
          .flatMap((run) => [
            `priority-page-lab/listall-single/${run} ${whole}`,
            `priority-page-lab/listall/${run} ${whole}`,
            `priority-page-lab/listall/${run}/first ${whole}&limit=200&offset=0`,
          ])
          .sort()
      );
      for (const run of [1, 2, 3])
        expect(asked.indexOf(`priority-page-lab/listall-single/${run} ${whole}`)).toBeLessThan(
          asked.indexOf(`priority-page-lab/listall/${run} ${whole}`)
        );
      expect(new Set(seen.map(({ bearer }) => bearer))).toEqual(new Set(["Bearer lab-token"]));
    } finally {
      await server.stop(true);
    }
  },
  rowLimit("short")
);

test(
  "the whole form times main's single read alone",
  async () => {
    const { seen, server, base } = standInDispatch();
    try {
      const { looked, dir } = await listAllTimed(
        join(dispatchPackage, "web/src/api"),
        "whole",
        base
      );
      expect(looked.code, said(looked)).toBe(0);
      expect(spansOf(dir, "listall-span")).toHaveLength(3);
      expect(spansOf(dir, "listall-single-span")).toEqual([]);
      expect(spansOf(dir, "listall-first-span")).toEqual([]);
      expect(seen.map(({ agent, path }) => `${agent} ${path}`)).toEqual(
        [1, 2, 3].map(
          (run) => `priority-page-lab/listall/${run} /api/v1/issues?advances=priority-01`
        )
      );
    } finally {
      await server.stop(true);
    }
  },
  rowLimit("short")
);

test(
  "a listAll that reads its listing one page after another fails the check",
  async () => {
    const { server, base } = standInDispatch();
    try {
      const { looked } = await listAllTimed(pagingApi("one after another"), "paged", base);
      expect(looked.code, said(looked)).toBe(0);
      expect(looked.lines).toEqual([threePages]);
    } finally {
      await server.stop(true);
    }
  },
  rowLimit("short")
);

test(
  "a listAll that reads its first page and then every later page at once fails the check, timed from its first request to its last answer",
  async () => {
    const { seen, server, base } = standInDispatch(40);
    try {
      const { looked, dir } = await listAllTimed(pagingApi("the rest at once"), "paged", base);
      expect(looked.code, said(looked)).toBe(0);
      expect(looked.lines).toEqual([threePages]);
      expect(
        seen
          .filter(({ agent }) => agent === "priority-page-lab/listall/1")
          .map(({ path }) => path)
          .sort()
      ).toEqual([
        "/api/v1/issues?advances=priority-01&limit=200&offset=0",
        "/api/v1/issues?advances=priority-01&limit=200&offset=200",
        "/api/v1/issues?advances=priority-01&limit=200&offset=400",
      ]);
      // Two answers one after the other, each 40 ms or more after its request.
      for (const span of spansOf(dir, "listall-span")) expect(span).toBeGreaterThanOrEqual(80);
    } finally {
      await server.stop(true);
    }
  },
  rowLimit("short")
);
