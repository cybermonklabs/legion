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

const standIns = ["bunx", "curl", "go", "psql"] as const;

const paging = "export const ISSUE_PAGE_ROWS = 200;\n";

interface Run extends Printed {
  readonly calls: Readonly<Record<(typeof standIns)[number], readonly string[]>>;
}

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

const tookForm = (looked: Run) => ({
  code: looked.code,
  first: looked.lines[0],
  seeded: looked.calls.psql.map((call) => /create database priority_page_lab_/.test(call)),
  sent: looked.calls.bunx.length + looked.calls.curl.length + looked.calls.go.length,
});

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

async function heldCase(failed: number): Promise<Printed> {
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
        "0",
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
    const looked = await heldCase(0);
    expect(looked.code, said(looked)).toBe(2);
    expect(looked.stderr).toContain("cannot measure");
    expect(looked.stderr).toContain("held no whole read");
  },
  rowLimit("short")
);

test(
  "zero held requests do not replace an earlier defect with a harness exception",
  async () => {
    const looked = await heldCase(1);
    expect(looked.code, said(looked)).toBe(1);
    expect(looked.stdout).toContain("an earlier check failed");
    expect(looked.stderr).not.toContain("cannot measure");
  },
  rowLimit("short")
);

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

interface Seen {
  readonly agent: string;
  readonly path: string;
  readonly bearer: string | null;
}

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

async function listAllTimed(
  api: string,
  base: string
): Promise<{ readonly looked: Printed; readonly dir: string }> {
  const dir = directories();
  writeFileSync(join(dir, "auth"), "Authorization: Bearer lab-token\n");
  const looked = printed(
    await runBounded({
      argv: [
        "bash",
        "-c",
        'source "$1"; work="$2"; base="$3"; agent_prefix=priority-page-lab; listall_spans "$4" paged 3 priority-01; listall_check "/api/v1/issues?advances=priority-01"',
        "listall-spans",
        join(dispatchPackage, "e2e/acceptance/lib.sh"),
        dir,
        base,
        api,
      ],
      bound: "short",
      from: import.meta.url,
    })
  );
  return { looked, dir };
}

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

const threePages =
  "listAll: the table actions send other reads than the whole read timed here (/api/v1/issues?advances=priority-01&limit=200&offset=0 /api/v1/issues?advances=priority-01&limit=200&offset=200 /api/v1/issues?advances=priority-01&limit=200&offset=400 )";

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
      const { looked, dir } = await listAllTimed(join(dispatchPackage, "web/src/api"), base);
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
  "a listAll that reads its listing one page after another fails the check",
  async () => {
    const { server, base } = standInDispatch();
    try {
      const { looked } = await listAllTimed(pagingApi("one after another"), base);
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
      const { looked, dir } = await listAllTimed(pagingApi("the rest at once"), base);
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
      for (const span of spansOf(dir, "listall-span")) expect(span).toBeGreaterThanOrEqual(80);
    } finally {
      await server.stop(true);
    }
  },
  rowLimit("short")
);
