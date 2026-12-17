import { expect, test } from "bun:test";

import { budgetBreaks, initialBudgets, routeCounts } from "../../web/scripts/bundle-budget";
import type { ManifestChunk } from "../../web/scripts/route-chunks";
import type { RouteEntry } from "../../web/src/route-data";

// web/scripts/bundle-budget.ts, which scripts/build-checks.sh runs in //packages/dispatch:build:
// each route's raw bytes beyond the entry chunk's static closure, and that closure's own bytes,
// against web/route-budgets.json. The rows hand it small manifests of the shape `readManifest`
// parses, each chunk's modules and each chunk's bytes, written by hand, so each failure is held
// without a build.

function chunk(file: string, fields: Partial<ManifestChunk> = {}): ManifestChunk {
  return {
    dynamicImports: [],
    file,
    imports: [],
    isDynamicEntry: false,
    isEntry: false,
    src: null,
    ...fields,
  };
}

function lookup<T>(table: Readonly<Record<string, T>>, what: string) {
  return (key: string): T => {
    const value = table[key];
    if (value === undefined)
      throw new Error(`the count read the ${what} of ${key}, which the row gives none for`);
    return value;
  };
}

const ANSWERS: RouteEntry = {
  id: "answers",
  paths: ["/answers"],
  module: "features/answers/AnswersPage.tsx",
  component: "AnswersPage",
  load: "lazy",
};
const INBOX: RouteEntry = {
  id: "inbox",
  paths: ["/"],
  module: "inbox-page.tsx",
  component: "InboxPage",
  load: "eager",
};
const ISSUE: RouteEntry = {
  id: "issue",
  paths: ["/issues/:key/*"],
  module: "features/issue-page/IssuePage.tsx",
  component: "IssuePage",
  load: "lazy",
};
const ROUTES = [ANSWERS, INBOX, ISSUE];

const ANSWERS_SRC = "src/features/answers/AnswersPage.tsx";
const WEB = "packages/dispatch/web/src";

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

const MODULES: Record<string, readonly string[]> = {
  "index.html": [`${WEB}/main.tsx`, `${WEB}/inbox-page.tsx`],
  "_vendor.js": ["node_modules/react/index.js"],
  [ANSWERS_SRC]: [`${WEB}/features/answers/AnswersPage.tsx`],
  "_answers-helper.js": [`${WEB}/features/answers/rows.ts`],
  "_IssuePage.js": [`${WEB}/features/issue-page/IssuePage.tsx`],
  "_tree.js": [`${WEB}/features/issue-page/tree.ts`],
  "_tree-words.js": [`${WEB}/features/issue-page/tree-words.ts`],
};
const BYTES: Record<string, number> = {
  "index.html": 1000,
  "_vendor.js": 500,
  [ANSWERS_SRC]: 300,
  "_answers-helper.js": 40,
  "_IssuePage.js": 200,
  "_tree.js": 20,
  "_tree-words.js": 3,
};

const modulesOf = lookup(MODULES, "modules");
const bytesOf = lookup(BYTES, "bytes");
const BUDGETS = { answers: 400, inbox: 0, issue: 300, entry: 1600 };

function counted(routes: readonly RouteEntry[] = ROUTES, entryImports?: string[]) {
  return routeCounts(manifest(entryImports), routes, modulesOf, bytesOf);
}

test("a table within its budgets passes and prints one line per route, then the entry, each with its bytes and budget", () => {
  const { counts, breaks } = counted();
  expect(breaks).toEqual([]);
  const result = budgetBreaks(counts, BUDGETS);
  expect(result.breaks).toEqual([]);
  expect(result.lines).toEqual([
    "route=answers bytes=340 budget=400",
    "route=inbox bytes=0 budget=0",
    "route=issue bytes=223 budget=300",
    "route=entry bytes=1500 budget=1600",
  ]);
});

test("a route over its budget fails, naming the route, its bytes and its budget", () => {
  const { counts } = counted();
  const result = budgetBreaks(counts, { ...BUDGETS, issue: 222 });
  expect(result.breaks).toEqual(["route issue is over its budget: 223 bytes, budget 222"]);
  expect(result.lines).toContain("route=issue bytes=223 budget=222");
});

test("the entry over its budget fails, naming the entry", () => {
  const { counts } = counted();
  const result = budgetBreaks(counts, { ...BUDGETS, entry: 1499 });
  expect(result.breaks).toEqual(["route entry is over its budget: 1500 bytes, budget 1499"]);
});

test("a route-only module moved into the entry chunk's static closure fails the entry line, though every route line passes", () => {
  const budgets = { ...BUDGETS, entry: 1520 };
  expect(budgetBreaks(counted().counts, budgets).breaks).toEqual([]);
  const { counts, breaks } = counted(ROUTES, ["_vendor.js", "_answers-helper.js"]);
  expect(breaks).toEqual([]);
  const result = budgetBreaks(counts, budgets);
  expect(result.lines).toContain("route=answers bytes=300 budget=400");
  expect(result.breaks).toEqual(["route entry is over its budget: 1540 bytes, budget 1520"]);
});

test("a route with no line in the budgets fails, naming the route", () => {
  const { counts } = counted();
  const { answers: _answers, ...withoutAnswers } = BUDGETS;
  const result = budgetBreaks(counts, withoutAnswers);
  expect(result.breaks).toEqual(["route answers has no budget in web/route-budgets.json"]);
  expect(result.lines).toContain("route=answers bytes=340 budget=none");
});

test("a line for no route fails, naming its id", () => {
  const { counts } = counted();
  const result = budgetBreaks(counts, { ...BUDGETS, settings: 9 });
  expect(result.breaks).toEqual([
    "web/route-budgets.json holds a budget for settings, which no route of ROUTES holds",
  ]);
});

test("a route whose page module no chunk the entry reaches holds by its source map fails, naming the route, and gets no count", () => {
  const ghost: RouteEntry = { ...ANSWERS, id: "ghost", module: "features/ghost/GhostPage.tsx" };
  const { counts, breaks } = counted([...ROUTES, ghost]);
  expect(breaks).toEqual([
    "route ghost: no chunk that the HTML entry chunk reaches holds src/features/ghost/GhostPage.tsx by its source map",
  ]);
  expect(counts.has("ghost")).toBe(false);
});

test("an empty route table is UNKNOWN and fails", () => {
  const { counts, breaks } = counted([]);
  expect(breaks).toEqual(["UNKNOWN: the route table holds no route, so nothing was counted"]);
  expect(counts.size).toBe(0);
});

test("a manifest with no HTML entry chunk is UNKNOWN and fails", () => {
  const noEntry = new Map([["_vendor.js", chunk("assets/vendor.js")]]);
  const { breaks } = routeCounts(noEntry, ROUTES, modulesOf, bytesOf);
  expect(breaks).toEqual([
    "UNKNOWN: the manifest names no HTML entry chunk, so nothing was counted",
  ]);
});

test("--init sets each line, the entry's included, at its count plus 20,000 bytes", () => {
  const { counts } = counted();
  expect(initialBudgets(counts)).toEqual({
    answers: 20_340,
    inbox: 20_000,
    issue: 20_223,
    entry: 21_500,
  });
});
