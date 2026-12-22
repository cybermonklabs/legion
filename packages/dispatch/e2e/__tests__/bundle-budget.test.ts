import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import {
  budgetBreaks,
  initialBudgets,
  RAISE_ADVICE,
  routeCounts,
} from "../../web/scripts/bundle-budget";
import type { ManifestChunk } from "../../web/scripts/route-chunks";
import { ROUTES as APP_ROUTES, type RouteEntry } from "../../web/src/route-data";
import { rowLimit, runBounded } from "./bounded-subprocess";
import { ANSWERS, ANSWERS_SRC, chunk, INBOX, ISSUE, lookup, WEB } from "./route-chunk-fixtures";

const SCRIPT = fileURLToPath(new URL("../../web/scripts/bundle-budget.ts", import.meta.url));
const BUDGETS_FILE = fileURLToPath(new URL("../../web/route-budgets.json", import.meta.url));
const scratch = temporaryDirectories("bundle-budget");

// web/scripts/bundle-budget.ts, which scripts/build-checks.sh runs in //packages/dispatch:build:
// each route's raw bytes beyond the entry chunk's static closure, and that closure's own bytes,
// against web/route-budgets.json. The rows hand it small manifests of the shape `readManifest`
// parses, each chunk's modules and each chunk's bytes, written by hand, so each failure is held
// without a build; the last rows run the command over a build directory they write, for what it
// prints and its exit status.

const ROUTES = [ANSWERS, INBOX, ISSUE];
const ROUTE_IDS = ROUTES.map(({ id }) => id);

/** The entry chunk imports the vendor chunk statically and both lazy pages dynamically. The Answers
 *  page imports its own helper and the vendor chunk; the Issue page's shared chunk imports a
 *  helper that imports another, two static steps below the page. */
function manifest(entryImports: string[] = ["_vendor.js"]) {
  return new Map([
    [
      "index.html",
      chunk("assets/index.js", {
        dynamicImports: [ANSWERS_SRC, "_IssuePage.js"],
        imports: entryImports,
        isEntry: true,
        src: "index.html",
      }),
    ],
    ["_vendor.js", chunk("assets/vendor.js")],
    [
      ANSWERS_SRC,
      chunk("assets/AnswersPage.js", {
        imports: ["_answers-helper.js", "_vendor.js"],
        isDynamicEntry: true,
        src: ANSWERS_SRC,
      }),
    ],
    ["_answers-helper.js", chunk("assets/answers-helper.js")],
    ["_IssuePage.js", chunk("assets/IssuePage.js", { imports: ["_tree.js"] })],
    ["_tree.js", chunk("assets/tree.js", { imports: ["_tree-words.js"] })],
    ["_tree-words.js", chunk("assets/tree-words.js")],
  ]);
}

const modulesOf = lookup<readonly string[]>(
  {
    "index.html": [`${WEB}/main.tsx`, `${WEB}/inbox-page.tsx`],
    "_vendor.js": ["node_modules/react/index.js"],
    [ANSWERS_SRC]: [`${WEB}/features/answers/AnswersPage.tsx`],
    "_answers-helper.js": [`${WEB}/features/answers/rows.ts`],
    "_IssuePage.js": [`${WEB}/features/issue-page/IssuePage.tsx`],
    "_tree.js": [`${WEB}/features/issue-page/tree.ts`],
    "_tree-words.js": [`${WEB}/features/issue-page/tree-words.ts`],
  },
  "modules"
);
const bytesOf = lookup(
  {
    "index.html": 1000,
    "_vendor.js": 500,
    [ANSWERS_SRC]: 300,
    "_answers-helper.js": 40,
    "_IssuePage.js": 200,
    "_tree.js": 20,
    "_tree-words.js": 3,
  },
  "bytes"
);
const BUDGETS = { answers: 400, inbox: 0, issue: 300, entry: 1600, other: 0 };

/** The JavaScript files a build of `pages` writes: each chunk's file, with its bytes. */
const writtenBy = (pages: ReadonlyMap<string, ManifestChunk>, bytes: (key: string) => number) =>
  new Map([...pages].map(([key, entry]) => [entry.file, bytes(key)]));

/** The counts of `routes` over the fixture manifest, which every row here expects to exist. */
function counted(routes: readonly RouteEntry[] = ROUTES, entryImports?: string[]) {
  const pages = manifest(entryImports);
  const { counts, breaks, entryKeys } = routeCounts(
    pages,
    routes,
    modulesOf,
    bytesOf,
    writtenBy(pages, bytesOf)
  );
  if (counts === undefined) throw new Error(`nothing was counted: ${breaks.join("; ")}`);
  return { counts, breaks, entryKeys };
}

test("a table within its budgets passes and prints one line per route, then the entry and other, each with its bytes and budget", () => {
  const { counts, breaks, entryKeys } = counted();
  expect(breaks).toEqual([]);
  expect(entryKeys).toEqual(["_vendor.js", "index.html"]);
  const result = budgetBreaks(ROUTE_IDS, counts, BUDGETS);
  expect(result.breaks).toEqual([]);
  expect(result.lines).toEqual([
    "route=answers bytes=340 budget=400",
    "route=inbox bytes=0 budget=0",
    "route=issue bytes=223 budget=300",
    "route=entry bytes=1500 budget=1600",
    "route=other bytes=0 budget=0",
  ]);
});

const { answers: _answers, ...withoutAnswers } = BUDGETS;

test.each([
  {
    name: "a route over its budget fails, naming the route, its bytes and its budget",
    budgets: { ...BUDGETS, issue: 222 },
    line: "route=issue bytes=223 budget=222",
    error: "route issue is over its budget: 223 bytes, budget 222",
    unbudgeted: true,
  },
  {
    name: "the entry over its budget fails, naming the entry",
    budgets: { ...BUDGETS, entry: 1499 },
    line: "route=entry bytes=1500 budget=1499",
    error: "route entry is over its budget: 1500 bytes, budget 1499",
    unbudgeted: true,
  },
  {
    name: "a route with no line in the budgets fails, naming the route",
    budgets: withoutAnswers,
    line: "route=answers bytes=340 budget=none",
    error: "route answers has no budget in web/route-budgets.json",
    unbudgeted: true,
  },
  {
    name: "a line for no route fails, naming its id",
    budgets: { ...BUDGETS, settings: 9 },
    line: "route=entry bytes=1500 budget=1600",
    error: "web/route-budgets.json holds a budget for settings, which no route of ROUTES holds",
    unbudgeted: false,
  },
])("$name", ({ budgets, line, error, unbudgeted }) => {
  const result = budgetBreaks(ROUTE_IDS, counted().counts, budgets);
  expect(result.breaks).toEqual([error]);
  expect(result.unbudgeted).toBe(unbudgeted);
  expect(result.lines).toContain(line);
});

test("a route named as a property every object has gets no budget from the object's prototype", () => {
  const named: RouteEntry = { ...ANSWERS, id: "constructor" };
  const result = budgetBreaks(
    ["constructor", "inbox", "issue"],
    counted([named, INBOX, ISSUE]).counts,
    {
      inbox: 0,
      issue: 300,
      entry: 1600,
      other: 0,
    }
  );
  expect(result.breaks).toEqual(["route constructor has no budget in web/route-budgets.json"]);
});

test("a route-only module moved into the entry chunk's static closure fails the entry line, though every route line passes", () => {
  const budgets = { ...BUDGETS, entry: 1520 };
  expect(budgetBreaks(ROUTE_IDS, counted().counts, budgets).breaks).toEqual([]);
  const { counts, breaks } = counted(ROUTES, ["_vendor.js", "_answers-helper.js"]);
  expect(breaks).toEqual([]);
  const result = budgetBreaks(ROUTE_IDS, counts, budgets);
  expect(result.lines).toContain("route=answers bytes=300 budget=400");
  expect(result.breaks).toEqual(["route entry is over its budget: 1540 bytes, budget 1520"]);
});

test("a chunk that a route's page imports only dynamically counts in other and in no route, and other over its budget fails, naming other", () => {
  const pages = new Map([
    [
      "index.html",
      chunk("assets/index.js", {
        dynamicImports: ["_IssuePage.js"],
        isEntry: true,
        src: "index.html",
      }),
    ],
    [
      "_IssuePage.js",
      chunk("assets/IssuePage.js", { dynamicImports: ["_chart.js"], imports: ["_tree.js"] }),
    ],
    ["_tree.js", chunk("assets/tree.js")],
    ["_chart.js", chunk("assets/chart.js", { isDynamicEntry: true })],
  ]);
  const modules = lookup<readonly string[]>(
    {
      "index.html": [`${WEB}/main.tsx`],
      "_IssuePage.js": [`${WEB}/features/issue-page/IssuePage.tsx`],
      "_tree.js": [`${WEB}/features/issue-page/tree.ts`],
      "_chart.js": [`${WEB}/features/issue-page/chart.ts`],
    },
    "modules"
  );
  const bytes = lookup(
    { "index.html": 1000, "_IssuePage.js": 200, "_tree.js": 20, "_chart.js": 9000 },
    "bytes"
  );
  const { counts, breaks } = routeCounts(pages, [ISSUE], modules, bytes, writtenBy(pages, bytes));
  expect(breaks).toEqual([]);
  expect(counts?.routes.get("issue")).toBe(220);
  expect(counts?.other).toBe(9000);
  if (counts === undefined) return;
  expect(budgetBreaks(["issue"], counts, { issue: 220, entry: 1000, other: 8999 }).breaks).toEqual([
    "route other is over its budget: 9000 bytes, budget 8999",
  ]);
});

test("the entry counts a chunk two static imports below it, and a route that imports that chunk does not", () => {
  const pages = new Map([
    [
      "index.html",
      chunk("assets/index.js", {
        dynamicImports: ["_AnswersPage.js"],
        imports: ["_vendor.js"],
        isEntry: true,
        src: "index.html",
      }),
    ],
    ["_vendor.js", chunk("assets/vendor.js", { imports: ["_react.js"] })],
    ["_react.js", chunk("assets/react.js")],
    ["_AnswersPage.js", chunk("assets/AnswersPage.js", { imports: ["_react.js"] })],
  ]);
  const modules = lookup<readonly string[]>(
    {
      "index.html": [`${WEB}/main.tsx`],
      "_vendor.js": ["node_modules/scheduler/index.js"],
      "_react.js": ["node_modules/react/index.js"],
      "_AnswersPage.js": [`${WEB}/features/answers/AnswersPage.tsx`],
    },
    "modules"
  );
  const bytes = lookup(
    { "index.html": 1000, "_vendor.js": 500, "_react.js": 70, "_AnswersPage.js": 300 },
    "bytes"
  );
  const { counts, breaks } = routeCounts(pages, [ANSWERS], modules, bytes, writtenBy(pages, bytes));
  expect(breaks).toEqual([]);
  expect(counts?.entry).toBe(1570);
  expect(counts?.routes.get("answers")).toBe(300);
});

test("a chunk two lazy routes import statically counts in each route's cold load", () => {
  const priorities: RouteEntry = {
    id: "priorities",
    paths: ["/priorities"],
    module: "features/priorities/PrioritiesPage.tsx",
    component: "PrioritiesPage",
    load: "lazy",
  };
  const priority: RouteEntry = {
    id: "priority",
    paths: ["/priorities/:id"],
    module: "features/priorities/PriorityPage.tsx",
    component: "PriorityPage",
    load: "lazy",
  };
  const pages = new Map([
    [
      "index.html",
      chunk("assets/index.js", {
        dynamicImports: ["_PrioritiesPage.js", "_PriorityPage.js"],
        isEntry: true,
        src: "index.html",
      }),
    ],
    ["_PrioritiesPage.js", chunk("assets/PrioritiesPage.js", { imports: ["_shared.js"] })],
    ["_PriorityPage.js", chunk("assets/PriorityPage.js", { imports: ["_shared.js"] })],
    ["_shared.js", chunk("assets/shared.js")],
  ]);
  const modules = lookup<readonly string[]>(
    {
      "index.html": [`${WEB}/main.tsx`],
      "_PrioritiesPage.js": [`${WEB}/features/priorities/PrioritiesPage.tsx`],
      "_PriorityPage.js": [`${WEB}/features/priorities/PriorityPage.tsx`],
      "_shared.js": [`${WEB}/features/priorities/rows.ts`],
    },
    "modules"
  );
  const bytes = lookup(
    { "index.html": 1000, "_PrioritiesPage.js": 100, "_PriorityPage.js": 10, "_shared.js": 5000 },
    "bytes"
  );
  const { counts, breaks } = routeCounts(
    pages,
    [priorities, priority],
    modules,
    bytes,
    writtenBy(pages, bytes)
  );
  expect(breaks).toEqual([]);
  expect(counts?.routes.get("priorities")).toBe(5100);
  expect(counts?.routes.get("priority")).toBe(5010);
});

test("a page module moved behind lazy() lowers its route's count and raises other by the same bytes", () => {
  const pages = (body: "imports" | "dynamicImports") =>
    new Map([
      [
        "index.html",
        chunk("assets/index.js", {
          dynamicImports: ["_IssuePage.js"],
          isEntry: true,
          src: "index.html",
        }),
      ],
      ["_IssuePage.js", chunk("assets/IssuePage.js", { [body]: ["_IssueBody.js"] })],
      ["_IssueBody.js", chunk("assets/IssueBody.js")],
    ]);
  const modules = lookup<readonly string[]>(
    {
      "index.html": [`${WEB}/main.tsx`],
      "_IssuePage.js": [`${WEB}/features/issue-page/IssuePage.tsx`],
      "_IssueBody.js": [`${WEB}/features/issue-page/IssueBody.tsx`],
    },
    "modules"
  );
  const bytes = lookup(
    { "index.html": 1000, "_IssuePage.js": 100, "_IssueBody.js": 5000 },
    "bytes"
  );
  const counts = (body: "imports" | "dynamicImports") =>
    routeCounts(pages(body), [ISSUE], modules, bytes, writtenBy(pages(body), bytes)).counts;
  const before = counts("imports");
  const after = counts("dynamicImports");
  expect([before?.routes.get("issue"), before?.other]).toEqual([5100, 0]);
  expect([after?.routes.get("issue"), after?.other]).toEqual([100, 5000]);
});

test("a route whose page module no chunk the entry reaches holds by its source map fails, naming the route, and gets no count", () => {
  const ghost: RouteEntry = { ...ANSWERS, id: "ghost", module: "features/ghost/GhostPage.tsx" };
  const { counts, breaks } = counted([...ROUTES, ghost]);
  expect(breaks).toEqual([
    "route ghost: no chunk that the HTML entry chunk reaches holds src/features/ghost/GhostPage.tsx by its source map",
  ]);
  expect(counts.routes.has("ghost")).toBe(false);
  expect(budgetBreaks([...ROUTE_IDS, "ghost"], counts, { ...BUDGETS, ghost: 1 }).breaks).toEqual(
    []
  );
});

test("a JavaScript file the build writes that no manifest chunk names, such as a worker's, counts in other", () => {
  const pages = manifest();
  const written = new Map([...writtenBy(pages, bytesOf), ["assets/markdown-parse.worker.js", 777]]);
  const { counts } = routeCounts(pages, ROUTES, modulesOf, bytesOf, written);
  expect(counts?.other).toBe(777);
  expect(counts?.entry).toBe(1500);
});

test("a route whose id is the other line's fails, naming it", () => {
  const named: RouteEntry = { ...ANSWERS, id: "other" };
  const { counts, breaks } = counted([named, INBOX, ISSUE]);
  expect(breaks).toEqual(["route other: the id names a line of its own, so the route has no line"]);
  expect([...counts.routes.keys()]).toEqual(["inbox", "issue"]);
});

test("a route whose id is the entry's line fails, naming it, leaves the entry's count whole, and its chunks count in other", () => {
  const named: RouteEntry = { ...ANSWERS, id: "entry" };
  const { counts, breaks } = counted([named, INBOX, ISSUE]);
  expect(breaks).toEqual(["route entry: the id names a line of its own, so the route has no line"]);
  expect([...counts.routes.keys()]).toEqual(["inbox", "issue"]);
  expect(counts.entry).toBe(1500);
  expect(counts.other).toBe(340);
});

test("an empty route table is UNKNOWN and fails, and counts nothing", () => {
  const { counts, breaks } = routeCounts(manifest(), [], modulesOf, bytesOf, new Map());
  expect(breaks).toEqual(["UNKNOWN: the route table holds no route, so nothing was counted"]);
  expect(counts).toBeUndefined();
});

test("a manifest with no HTML entry chunk is UNKNOWN and fails, and counts nothing", () => {
  const noEntry = new Map([["_vendor.js", chunk("assets/vendor.js")]]);
  const { counts, breaks } = routeCounts(noEntry, ROUTES, modulesOf, bytesOf, new Map());
  expect(breaks).toEqual([
    "UNKNOWN: the manifest names no HTML entry chunk, so nothing was counted",
  ]);
  expect(counts).toBeUndefined();
});

test("--init sets each line, the entry's included, at its count plus 20,000 bytes", () => {
  expect(initialBudgets(counted().counts)).toEqual({
    answers: 20_340,
    inbox: 20_000,
    issue: 20_223,
    entry: 21_500,
    other: 20_000,
  });
});

/** A `--manifest` build of one HTML entry chunk of `entryBytes` bytes whose source map lists the
 *  page of every route of `routes`, so each of them counts 0 and the entry's line alone decides,
 *  and the files below `assets/` that `more` names, of its bytes, which no manifest chunk names. */
function entryOnlyBuild(
  entryBytes: number,
  routes: readonly RouteEntry[] = APP_ROUTES,
  more: Readonly<Record<string, number>> = {}
): string {
  const out = scratch();
  mkdirSync(join(out, ".vite"));
  mkdirSync(join(out, "assets"));
  mkdirSync(join(out, "source-maps"));
  writeFileSync(
    join(out, ".vite", "manifest.json"),
    JSON.stringify({ "index.html": { file: "assets/index.js", src: "index.html", isEntry: true } })
  );
  writeFileSync(join(out, "assets", "index.js"), "x".repeat(entryBytes));
  for (const [name, bytes] of Object.entries(more)) {
    mkdirSync(dirname(join(out, "assets", name)), { recursive: true });
    writeFileSync(join(out, "assets", name), "x".repeat(bytes));
  }
  writeFileSync(
    join(out, "source-maps", "index.js.map"),
    JSON.stringify({
      version: 3,
      sources: routes.map((route) => `${WEB}/${route.module}`),
      mappings: "",
    })
  );
  return out;
}

async function budgetCommand(
  args: readonly string[]
): Promise<{ code: number; stdout: string; stderr: string }> {
  const { code, stdout, stderr } = await runBounded({
    argv: [process.execPath, SCRIPT, ...args],
    bound: "short",
    from: import.meta.url,
  });
  return { code, stdout, stderr };
}

const { entry: ENTRY_BUDGET } = JSON.parse(readFileSync(BUDGETS_FILE, "utf8")) as {
  entry: number;
};

test(
  "the command exits 0 with the entry at its committed line and 1 one byte over it, naming the entry and how to set its line, and 2 with no build directory",
  async () => {
    expect((await budgetCommand([entryOnlyBuild(ENTRY_BUDGET)])).code).toBe(0);
    const over = await budgetCommand([entryOnlyBuild(ENTRY_BUDGET + 1)]);
    expect(over.stderr).toContain(
      `route entry is over its budget: ${ENTRY_BUDGET + 1} bytes, budget ${ENTRY_BUDGET}`
    );
    expect(over.code).toBe(1);
    expect(over.stderr).toContain(`bundle-budget: ${RAISE_ADVICE}`);
    const usage = await budgetCommand([]);
    expect(usage.stderr).toStartWith("usage: bun web/scripts/bundle-budget.ts");
    expect(usage.code).toBe(2);
  },
  rowLimit("short", "short", "short")
);

test(
  "other counts the build's JavaScript files that no manifest chunk names, and no stylesheet",
  async () => {
    const { code, stdout } = await budgetCommand([
      entryOnlyBuild(ENTRY_BUDGET, APP_ROUTES, { "index.css": 123, "worker/parse.js": 456 }),
    ]);
    expect(stdout).toContain("route=other bytes=456 budget=");
    expect(code).toBe(0);
  },
  rowLimit("short")
);

test(
  "a route that gets no count still lets the command print every line it counted and every error before it exits 1",
  async () => {
    const [lost, ...kept] = APP_ROUTES;
    if (lost === undefined) throw new Error("ROUTES holds no route");
    const { code, stdout, stderr } = await budgetCommand([entryOnlyBuild(ENTRY_BUDGET + 1, kept)]);
    expect(code).toBe(1);
    expect(stdout).toContain(`route=entry bytes=${ENTRY_BUDGET + 1} budget=${ENTRY_BUDGET}`);
    expect(stdout.split("\n").filter((line) => line.startsWith("route="))).toHaveLength(
      kept.length + 2
    );
    expect(stderr).toContain(`route ${lost.id}: no chunk that the HTML entry chunk reaches`);
    expect(stderr).toContain(`route entry is over its budget: ${ENTRY_BUDGET + 1} bytes`);
  },
  rowLimit("short")
);
