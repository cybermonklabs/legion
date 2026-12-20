import { expect, test } from "bun:test";
import { mkdirSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { Plugin } from "vite";
import pageWeightConfig from "../../web/scripts/page-weight.vite.config";
import {
  answer,
  compareReadings,
  decodeLines,
  fillTargets,
  formatComparison,
  type Layout,
  moduleBytes,
  NO_MAP,
  type PageWeightExpectation,
  type PageWeightReading,
  parseExpectations,
  readingOf,
  type Sent,
  UNMAPPED,
  unknownReading,
} from "../../web/scripts/page-weight-readings";
import { rowLimit, runBounded } from "./bounded-subprocess";

const SCRIPT = fileURLToPath(new URL("../../web/scripts/page-weight.ts", import.meta.url));
const scratch = temporaryDirectories("page-weight");

// web/scripts/page-weight.ts (`bun run measure:page-weight`), the measure of dispatch://INFRA-5939's
// page-weight tasks, and the logic it reads its runs with (`page-weight-readings.ts`). A fixture of
// small readings written by hand drives them; no browser. The last rows run the command for its
// refusals and its exit status.

test("decodeLines splits a source map's segments by line", () => {
  // Each segment's fields are deltas: its column, its source, the source's line and column. Line
  // one: column 0 of source 0, then column 2 (E, +2) of source 1 (C, +1). Line two: one field, so
  // no source.
  expect(decodeLines("AAAA,ECAA;A")).toEqual([
    [
      [0, 0],
      [2, 1],
    ],
    [[0, -1]],
  ]);
  expect(() => decodeLines("A!")).toThrow("mappings: no base-64 digit at 1");
});

/** A build directory holding `assets/<name>` with `code`, and its map where `map` is given. */
function chunkFile(name: string, code: string, map?: { sources: string[]; mappings: string }) {
  const out = scratch();
  mkdirSync(join(out, "assets"));
  mkdirSync(join(out, "source-maps"));
  writeFileSync(join(out, "assets", name), code);
  if (map !== undefined) {
    writeFileSync(join(out, "source-maps", `${name}.map`), JSON.stringify({ version: 3, ...map }));
  }
  return out;
}

test("the modules of a file sum to its size", () => {
  // Line one: "a" from the app's module, "b" from React; the break is the bundler's; line two,
  // "cd", from the app's module again (the source index steps back by one).
  const out = chunkFile("x.js", "ab\ncd", {
    mappings: "AAAA,CCAA;ADAA",
    sources: [
      "packages/dispatch/web/src/a.ts",
      "node_modules/.bun/react@19.0.0/node_modules/react/index.js",
    ],
  });
  expect(Object.fromEntries(moduleBytes(out, "assets/x.js"))).toEqual({
    "npm:react/index.js": 1,
    [UNMAPPED]: 1,
    "web/src/a.ts": 3,
  });
  expect(Object.fromEntries(moduleBytes(chunkFile("y.js", "abc"), "assets/y.js"))).toEqual({
    [NO_MAP]: 3,
  });
});

const LAYOUT: Layout = {
  entry: new Set(["assets/index-AbCdEfGh.js"]),
  routes: new Map([["settings", new Set(["assets/SettingsPage-AbCdEfGh.js"])]]),
};

const SETTINGS = { id: "settings", path: "/settings", route: "settings" };

const js = (path: string, bytes: number): Sent => ({ bytes, kind: "js", path, status: 200 });
const read = (path: string, bytes: number, status = 200): Sent => ({
  bytes,
  kind: "api",
  path,
  status,
});

/** A reading of the settings page from `sent`, each file one module named for its chunk, over a
 *  load that settled with no error unless `load` says otherwise. */
function settingsReading(
  sent: Sent[],
  load: Partial<PageWeightReading["load"]> = {}
): PageWeightReading {
  return readingOf(
    SETTINGS,
    sent,
    LAYOUT,
    (file) => new Map([[`web/src/${file.replace(/^assets\/|-[^-]+\.js$/g, "")}.tsx`, 1]]),
    () => 1,
    { broken: [], error: "", ms: 10, settled: true, ...load }
  );
}

/** The base run: the entry, the margin's chunk, one read. */
const BASE = [
  settingsReading([
    js("assets/index-AbCdEfGh.js", 100),
    js("assets/Margin-AbCdEfGh.js", 7),
    read("/api/v1/settings?a=1", 30),
  ]),
];
/** The head run: the margin's chunk gone, the entry one byte larger, the read's query changed. */
const HEAD = [
  settingsReading([js("assets/index-ZzZzZzZz.js", 101), read("/api/v1/settings?a=2", 30)]),
];

/** What `compare` prints and exits with over `base` and `head` under `expectations`. */
function compared(
  expectations: readonly PageWeightExpectation[],
  base: readonly PageWeightReading[] = BASE,
  head: readonly PageWeightReading[] = HEAD
) {
  const comparison = compareReadings(base, head, expectations);
  return { code: comparison.code, lines: formatComparison(comparison) };
}

test("compare names a file that one run fetched and the other did not", () => {
  expect(compared([{ js_delta: { max: -5 }, targets: ["settings"] }])).toEqual({
    code: 0,
    lines: [
      "page-weight target=settings js=107->101 (-6) json=30->30 (0) verdict=PASS",
      "  file only in base: Margin 7",
      "  read only in head: /api/v1/settings?a=2 x1 30",
      "  read only in base: /api/v1/settings?a=1 x1 30",
    ],
  });
});

// A load that reloads fetches the same files twice: no file is only in one run, so the count
// must show it, and the pair cannot be judged until both sides are browsed again to a clean pair,
// so the target is UNKNOWN whatever its expectations, and with none too.
test("a target one run fetched a file more times than the other is UNKNOWN and exits 2", () => {
  const reloaded = [
    settingsReading([
      js("assets/index-AbCdEfGh.js", 100),
      js("assets/Margin-AbCdEfGh.js", 7),
      js("assets/index-AbCdEfGh.js", 100),
      js("assets/Margin-AbCdEfGh.js", 7),
      read("/api/v1/settings?a=1", 30),
    ]),
  ];
  const reason =
    "  UNKNOWN settings: one run fetched 2 files a different number of times (a reload): browse it again on both sides";
  expect(compared([{ js_delta: { min: 0 }, targets: ["settings"] }], BASE, reloaded)).toEqual({
    code: 2,
    lines: [
      "page-weight target=settings js=107->214 (+107) json=30->30 (0) verdict=UNKNOWN",
      "  file fetched 1x in base, 2x in head: index 200",
      "  file fetched 1x in base, 2x in head: Margin 14",
      reason,
    ],
  });
  expect(compared([], BASE, reloaded).code).toBe(2);
});

test("a js_delta expectation outside its range fails and exits 1", () => {
  const { code, lines } = compared([{ js_delta: { min: -5 }, targets: ["settings"] }]);
  expect(code).toBe(1);
  expect(lines).toContain("  FAIL settings: js_delta -6 is outside -5..+∞");
  expect(lines[0]).toEndWith("verdict=FAIL");
});

test("an expectation with two checks fails when either fails", () => {
  const { code, lines } = compared([
    { absent_files: "^Margin-", js_delta: { max: 0 }, targets: ["settings"] },
  ]);
  expect(code).toBe(0);
  const failing = compared([
    { absent_files: "^index-ZzZzZzZz\\.js$", js_delta: { max: 0 }, targets: ["settings"] },
  ]);
  expect(failing.code).toBe(1);
  expect(failing.lines.filter((line) => line.startsWith("  FAIL"))).toEqual([
    "  FAIL settings: absent_files: the head run's index-ZzZzZzZz.js match ^index-ZzZzZzZz\\.js$",
  ]);
  expect(lines.some((line) => line.startsWith("  FAIL"))).toBe(false);
});

test("an absent_modules expectation fails on a module still fetched", () => {
  const { code, lines } = compared([
    { absent_modules: "^web/src/index\\.tsx$", targets: ["settings"] },
  ]);
  expect(code).toBe(1);
  expect(lines).toContain(
    "  FAIL settings: absent_modules: the head run's web/src/index.tsx match ^web/src/index\\.tsx$"
  );
});

test("a read_bytes_max over its cap fails and exits 1", () => {
  const { code, lines } = compared([
    { read_bytes_max: { max: 29, path: "^/api/v1/settings" }, targets: ["settings"] },
  ]);
  expect(code).toBe(1);
  expect(lines).toContain(
    "  FAIL settings: read_bytes_max: the head run's reads of ^/api/v1/settings hold 30, over 29"
  );
});

test("a target missing from one run is UNKNOWN and exits 2", () => {
  const { code, lines } = compared([{ js_delta: { max: 0 }, targets: ["settings"] }], BASE, []);
  expect(code).toBe(2);
  expect(lines).toContain(
    "page-weight target=settings js=107->UNKNOWN (UNKNOWN) json=30->UNKNOWN (UNKNOWN) verdict=UNKNOWN"
  );
  expect(lines).toContain("  UNKNOWN settings: missing from the head run");
});

test("a reading with no 2xx /api/ answer is UNKNOWN, never PASS", () => {
  const refused = [
    settingsReading([js("assets/index-AbCdEfGh.js", 100), read("/api/v1/settings", 30, 403)]),
  ];
  expect(refused[0]?.json.bytes).toBeNull();
  const { code, lines } = compared(
    [{ js_delta: { max: 1_000 }, targets: ["settings"] }],
    BASE,
    refused
  );
  expect(code).toBe(2);
  expect(lines[0]).toEndWith("verdict=UNKNOWN");
});

// A load that broke downloads less and reads less, so its smaller bytes would pass a check that a
// change cut them. The shell's own reads still answer 2xx, so the 2xx test alone cannot see it.
test("a load whose navigation failed is UNKNOWN", () => {
  const failed = [
    settingsReading([js("assets/index-ZzZzZzZz.js", 101), read("/api/v1/settings?a=2", 30)], {
      error: "net::ERR_ABORTED",
    }),
  ];
  const { code, lines } = compared(
    [{ js_delta: { max: 1_000 }, targets: ["settings"] }],
    BASE,
    failed
  );
  expect(code).toBe(2);
  expect(lines).toContain("  UNKNOWN settings: the head run's load failed: net::ERR_ABORTED");
});

test("a load whose page showed the error boundary or threw is UNKNOWN", () => {
  const broken = [
    settingsReading([js("assets/index-ZzZzZzZz.js", 101), read("/api/v1/settings?a=2", 30)], {
      broken: ["Something went wrong"],
    }),
  ];
  const { code, lines } = compared(
    [{ js_delta: { max: 1_000 }, targets: ["settings"] }],
    BASE,
    broken
  );
  expect(code).toBe(2);
  expect(lines).toContain("  UNKNOWN settings: the head run's page broke: Something went wrong");
});

test("a head read refused where the base answered the same read is UNKNOWN", () => {
  const refusedRead = [
    settingsReading([
      js("assets/index-ZzZzZzZz.js", 101),
      read("/api/v1/me/state", 40),
      read("/api/v1/settings?a=1", 0, 500),
    ]),
  ];
  const { code, lines } = compared(
    [{ js_delta: { max: 1_000 }, targets: ["settings"] }],
    BASE,
    refusedRead
  );
  expect(code).toBe(2);
  expect(lines).toContain(
    "  UNKNOWN settings: the head run was refused a read the base run answered: 500 /api/v1/settings?a=1"
  );
});

// A change that adds a query to a read (a page of comments rather than all of them) must still be
// held UNKNOWN when production refuses the new read, or its smaller JSON would pass.
test("a head read refused on a route the base answered with another query is UNKNOWN", () => {
  const base = [
    settingsReading([js("assets/index-AbCdEfGh.js", 100), read("/api/v1/issues/X/comments", 900)]),
  ];
  const head = [
    settingsReading([
      js("assets/index-AbCdEfGh.js", 100),
      read("/api/v1/me/state", 40),
      read("/api/v1/issues/X/comments?artifact=a1&limit=100", 0, 400),
    ]),
  ];
  const { code, lines } = compared(
    [{ absent_reads: "comments$", json_delta: { max: 0 }, targets: ["settings"] }],
    base,
    head
  );
  expect(code).toBe(2);
  expect(lines).toContain(
    "  UNKNOWN settings: the head run was refused a read the base run answered: 400 /api/v1/issues/X/comments?artifact=a1&limit=100"
  );
});

test("a head read refused with another query of the same path is UNKNOWN", () => {
  const head = [
    settingsReading([
      js("assets/index-ZzZzZzZz.js", 101),
      read("/api/v1/me/state", 40),
      read("/api/v1/settings?a=2", 0, 400),
    ]),
  ];
  const { code, lines } = compared(
    [{ js_delta: { max: 1_000 }, targets: ["settings"] }],
    BASE,
    head
  );
  expect(code).toBe(2);
  expect(lines).toContain(
    "  UNKNOWN settings: the head run was refused a read the base run answered: 400 /api/v1/settings?a=2"
  );
});

// Production may refuse one read on both sides, a reference to a block deleted since, while it
// answers that route's other reads: a refusal the base run had too says nothing of the change, so
// a run compared with itself must still pass.
test("a read refused alike in both runs is not held UNKNOWN", () => {
  const both = [
    settingsReading([
      js("assets/index-AbCdEfGh.js", 100),
      read("/api/v1/references?to=a", 30),
      read("/api/v1/references?to=b", 0, 404),
    ]),
  ];
  const { code, lines } = compared([{ js_delta: { max: 0 }, targets: ["settings"] }], both, both);
  expect(code).toBe(0);
  expect(lines).toContain(
    "page-weight target=settings js=100->100 (0) json=30->30 (0) verdict=PASS"
  );
});

test("a target with an unfilled placeholder is skipped as UNKNOWN", () => {
  const [person] = fillTargets([{ id: "person", path: "/people/{login}", route: "person" }], {});
  expect(person).toMatchObject({ missing: ["login"], path: "/people/{login}" });
  const skipped = unknownReading(SETTINGS, "no --login");
  const { code, lines } = compared([{ js_delta: { max: 0 }, targets: ["settings"] }], BASE, [
    skipped,
  ]);
  expect(code).toBe(2);
  expect(lines).toContain("  UNKNOWN settings: UNKNOWN in the head run: no --login");
});

// An expectation that holds no check passes on any run, so it is refused rather than read.
test("an expectation with no check, or a file that is no array, is refused", () => {
  expect(parseExpectations([{ targets: ["settings"] }])).toHaveProperty("error");
  expect(parseExpectations({ settings: {} })).toHaveProperty("error");
});

// A misspelt bound, a range with no bound, a check that is no object, a target list with no
// target and a file with no expectation would each pass on any run, so each is refused, and
// `compare` exits 2 on it (the command row below).
test("a check with an unknown key, no bound or a value that is not an object is refused and exits 2", () => {
  for (const expectations of [
    [],
    [{ js_delta: { mn: 200000 }, targets: ["settings"] }],
    [{ js_delta: { mn: -100 }, targets: ["settings"] }],
    [{ read_bytes_max: { mx: 1, path: "^/api" }, targets: ["settings"] }],
    [{ read_bytes_max: { path: "^/api/" }, targets: ["settings"] }],
    [{ js_delta: {}, targets: ["settings"] }],
    [{ js_delta: 200000, targets: ["settings"] }],
    [{ js_delta: 5, targets: ["settings"] }],
    [{ js_delta: { max: 0 }, targets: [] }],
    [{ js_delta: { max: 0 }, targets: [""] }],
    [{ absent_files: "(", targets: ["settings"] }],
    [{ js_dleta: { max: 0 }, targets: ["settings"] }],
  ]) {
    expect(parseExpectations(expectations), JSON.stringify(expectations)).toHaveProperty("error");
  }
  expect(
    parseExpectations([{ js_delta: { min: 200000 }, targets: ["settings"] }])
  ).not.toHaveProperty("error");
});

/** The run's key, which the browser's context holds as a cookie, and the host it serves on. */
const KEY = "run-key";
const HOST = "local";
const KEYED = `page-weight-key=${KEY}; s=1`;

/** The server's answer to `request` over a build of one entry file, what it recorded, and what
 *  it sent on to Dispatch. */
async function served(request: Request, forwarding = true) {
  const out = chunkFile("index-AbCdEfGh.js", "entry();");
  writeFileSync(join(out, "index.html"), "<!doctype html>");
  const recorded: Sent[] = [];
  const forwarded: Array<{ path: string; headers: Record<string, string> }> = [];
  const response = await answer(
    request,
    {
      forward: forwarding
        ? async (path, headers) => {
            forwarded.push({ headers, path });
            return Response.json({ ok: true }, { headers: { etag: '"1"' } });
          }
        : undefined,
      host: HOST,
      key: KEY,
      login: "alice",
      outDir: out,
    },
    (sent) => recorded.push(sent)
  );
  return { forwarded, recorded, response };
}

// The server reads Dispatch as this session through the proxy's socket, so only the browser this
// run started may use it: any other process on the host, or a page whose name a DNS rebinding
// points at 127.0.0.1, gets 403 and nothing is sent.
test("a read without the run's key, or for another host, is refused with 403 and never sent", async () => {
  for (const request of [
    new Request(`http://${HOST}/api/v1/issues/CORE-1`, { headers: { cookie: "s=1" } }),
    new Request(`http://${HOST}/api/v1/issues/CORE-1`, {
      headers: { cookie: "page-weight-key=other" },
    }),
    new Request("http://rebound.example/api/v1/issues/CORE-1", { headers: { cookie: KEYED } }),
    new Request("http://rebound.example/", { headers: { cookie: KEYED } }),
  ]) {
    const refused = await served(request);
    expect(refused.response.status, request.url).toBe(403);
    expect(refused.forwarded, request.url).toEqual([]);
    expect(refused.recorded, request.url).toEqual([]);
  }
});

test("the server sends Dispatch each read with its own headers and refuses a write without sending it", async () => {
  const reading = await served(
    new Request(`http://${HOST}/api/v1/issues/CORE-1?x=1`, {
      headers: { accept: "application/json", cookie: KEYED, "dispatch-trees": "1" },
    })
  );
  expect(reading.forwarded).toEqual([
    {
      headers: { accept: "application/json", "dispatch-trees": "1" },
      path: "/api/v1/issues/CORE-1?x=1",
    },
  ]);
  expect(reading.recorded).toEqual([
    { bytes: 11, kind: "api", path: "/api/v1/issues/CORE-1?x=1", status: 200 },
  ]);
  const write = await served(
    new Request("http://local/api/v1/issues", {
      body: "{}",
      headers: { cookie: KEYED },
      method: "POST",
    })
  );
  expect(write.response.status).toBe(405);
  expect(write.forwarded).toEqual([]);
  expect(write.recorded).toEqual([
    { bytes: 0, kind: "refused", path: "POST /api/v1/issues", status: 405 },
  ]);
  expect(await (await served(new Request("http://local/auth/whoami"))).response.json()).toEqual({
    event_head: "0",
    kind: "user",
    login: "alice",
    origins: [],
  });
});

async function command(args: readonly string[]) {
  return runBounded({
    argv: [process.execPath, SCRIPT, ...args],
    bound: "short",
    from: import.meta.url,
  });
}

test(
  "an --out outside $TMPDIR is refused",
  async () => {
    const outside = await command([
      "browse",
      scratch(),
      "--login",
      "alice",
      "--out",
      "/proc/page-weight",
    ]);
    expect(outside.stderr).toContain(`--out must be a directory under ${tmpdir()}`);
    expect(outside.code).toBe(2);
    const noLogin = await command(["browse", scratch()]);
    expect(noLogin.stderr).toContain("browse needs --login");
    expect(noLogin.code).toBe(2);
  },
  rowLimit("short", "short")
);

// A run that failed would leave an earlier run's readings there for `compare` to judge, so a
// directory that holds files is refused before any browser starts, and nothing in it is touched.
test(
  "an --out that exists and is not empty is refused with exit 2, and its files are unchanged",
  async () => {
    const used = scratch();
    const readings = join(used, "readings.json");
    writeFileSync(readings, "[]");
    const before = statSync(readings).mtimeMs;
    const reused = await command(["browse", scratch(), "--login", "alice", "--out", used]);
    expect(reused.stderr).toContain("--out already holds files");
    expect(reused.code).toBe(2);
    expect(readdirSync(used)).toEqual(["readings.json"]);
    expect(readFileSync(readings, "utf8")).toBe("[]");
    expect(statSync(readings).mtimeMs).toBe(before);
  },
  rowLimit("short")
);

// An error compare does not expect (a missing run, a missing expectation file) would otherwise
// exit 1, which says an expectation failed, and a control that must exit 1 would pass unread.
test(
  "compare over a missing readings.json exits 2",
  async () => {
    const missing = await command(["compare", join(scratch(), "nothing"), join(scratch(), "none")]);
    expect(missing.stdout + missing.stderr).toContain("UNKNOWN:");
    expect(missing.code).toBe(2);
  },
  rowLimit("short")
);

// `chains` answers "no static chain" only for a module the build holds: a misspelt name would
// otherwise read as proof that the module left the entry.
test(
  "chains prints each matching module's chain, and a name no module matches exits 2",
  async () => {
    const out = scratch();
    writeFileSync(
      join(out, "module-graph.json"),
      JSON.stringify({
        "/x/packages/dispatch/web/index.html": {
          imported: ["/x/packages/dispatch/web/src/main.tsx"],
        },
        "/x/packages/dispatch/web/src/lazy-tools.ts": { imported: [] },
        "/x/packages/dispatch/web/src/main.tsx": {
          imported: [
            "/x/packages/dispatch/web/src/tools.ts",
            "/x/packages/dispatch/web/src/tools-constants.ts",
          ],
        },
        "/x/packages/dispatch/web/src/tools-constants.ts": { imported: [] },
        "/x/packages/dispatch/web/src/tools.ts": { imported: [] },
      })
    );
    const found = await command(["chains", out, "tools"]);
    expect(found.code).toBe(0);
    expect(found.stdout).toContain("tools: /x/packages/dispatch/web/src/tools.ts");
    expect(found.stdout).toContain("tools: /x/packages/dispatch/web/src/tools-constants.ts");
    const unreached = await command(["chains", out, "lazy-tools"]);
    expect(unreached.stdout).toContain("lazy-tools: no static chain from the entry");
    expect(unreached.code).toBe(0);
    const misspelt = await command(["chains", out, "toolz"]);
    expect(misspelt.stdout).toContain("UNKNOWN toolz: no module of the graph matches");
    expect(misspelt.code).toBe(2);
  },
  rowLimit("short", "short", "short")
);

// The row above writes the graph by hand, so it would still pass where the plugin of
// page-weight.vite.config.ts wrote another shape, or put a dynamic import among the static ones.
test(
  "chains reads the module graph that page-weight.vite.config.ts writes",
  async () => {
    const generateBundle = pageWeightConfig.plugins?.find(
      (option: unknown): option is Plugin =>
        typeof option === "object" &&
        option !== null &&
        "name" in option &&
        option.name === "page-weight-module-graph"
    )?.generateBundle;
    if (typeof generateBundle !== "function") {
      throw new Error("page-weight.vite.config.ts holds no page-weight-module-graph plugin");
    }
    const web = "/x/packages/dispatch/web";
    // Each module's static imports, then its dynamic ones.
    const imports: Record<string, [string[], string[]]> = {
      [`${web}/index.html`]: [[`${web}/src/main.tsx`], []],
      [`${web}/src/lazy-tools.ts`]: [[], []],
      [`${web}/src/main.tsx`]: [[`${web}/src/tools.ts`], [`${web}/src/lazy-tools.ts`]],
      [`${web}/src/tools.ts`]: [[], []],
    };
    const emitted: { fileName?: string; source?: unknown }[] = [];
    await Reflect.apply(
      generateBundle,
      {
        getModuleIds: () => Object.keys(imports).values(),
        getModuleInfo: (id: string) => ({
          importedIds: imports[id][0],
          dynamicallyImportedIds: imports[id][1],
        }),
        emitFile: (file: { fileName?: string; source?: unknown }) => {
          emitted.push(file);
          return "module-graph";
        },
      },
      [{}, {}, true]
    );
    expect(emitted.map((file) => file.fileName)).toEqual(["module-graph.json"]);
    const out = scratch();
    writeFileSync(join(out, "module-graph.json"), String(emitted[0]?.source));
    const found = await command(["chains", out, "tools"]);
    expect(found.code).toBe(0);
    expect(found.stdout).toContain(`tools: ${web}/src/tools.ts`);
    const lazy = await command(["chains", out, "lazy-tools"]);
    expect(lazy.stdout).toContain("lazy-tools: no static chain from the entry");
    expect(lazy.code).toBe(0);
  },
  rowLimit("short", "short")
);

test(
  "an unknown key exits 2",
  async () => {
    const runs = scratch();
    for (const [side, readings] of [
      ["base", BASE],
      ["head", HEAD],
    ] as const) {
      mkdirSync(join(runs, side));
      writeFileSync(join(runs, side, "readings.json"), JSON.stringify(readings));
    }
    const run = async (expectations: unknown) => {
      writeFileSync(join(runs, "expect.json"), JSON.stringify(expectations));
      return command([
        "compare",
        join(runs, "base"),
        join(runs, "head"),
        "--expect",
        join(runs, "expect.json"),
      ]);
    };
    expect((await run([{ js_delta: { max: -5 }, targets: ["settings"] }])).code).toBe(0);
    expect((await run([{ js_delta: { max: -10 }, targets: ["settings"] }])).code).toBe(1);
    const misspelt = await run([{ js_dleta: { max: 0 }, targets: ["settings"] }]);
    expect(misspelt.stderr).toContain("js_dleta");
    expect(misspelt.code).toBe(2);
    const inner = await run([{ js_delta: { mn: 0 }, targets: ["settings"] }]);
    expect(inner.stderr).toContain("mn");
    expect(inner.code).toBe(2);
  },
  rowLimit("short", "short", "short", "short")
);

// A misspelt option would run `compare` with no expectations at all and exit 0.
test(
  "compare with an option it does not take exits 2",
  async () => {
    const runs = scratch();
    for (const side of ["base", "head"]) {
      mkdirSync(join(runs, side));
      writeFileSync(join(runs, side, "readings.json"), JSON.stringify(BASE));
    }
    writeFileSync(join(runs, "expect.json"), "[]");
    const misspelt = await command([
      "compare",
      join(runs, "base"),
      join(runs, "head"),
      "--expects",
      join(runs, "expect.json"),
    ]);
    expect(misspelt.stderr).toContain("usage:");
    expect(misspelt.code).toBe(2);
    const browse = await command(["browse", scratch(), "--login", "alice", "--isue", "CORE-1"]);
    expect(browse.stderr).toContain("usage:");
    expect(browse.code).toBe(2);
  },
  rowLimit("short", "short")
);
