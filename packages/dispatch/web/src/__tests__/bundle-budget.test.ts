import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { basename, dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import type { ManifestChunk } from "../build-manifest-in-build";
import { bundleBudgetReport } from "../bundle-budget-in-build";
import type { RouteEntry } from "../route-data";
import capturedBuild from "./fixtures/bundle-budget-build.json";

const directory = temporaryDirectories("dispatch-bundle-budget-");

const PAGE: RouteEntry = {
  id: "page",
  paths: ["/page", "/page/:tab"],
  module: "Page.tsx",
  component: "Page",
  load: "lazy",
};
const INBOX: RouteEntry = {
  id: "inbox",
  paths: ["/"],
  module: "Inbox.tsx",
  component: "Inbox",
  load: "eager",
};

interface FixtureChunk extends Partial<ManifestChunk> {
  file: string;
  bytes: number;
  sources: string[];
}

/** Writes a real manifest, raw files of the stated byte lengths, maps and a budgets file. */
function buildWith(
  chunks: Record<string, FixtureChunk>,
  budgets: Record<string, number>
): { distDir: string; budgetsFile: string } {
  const root = directory();
  const distDir = join(root, "dist");
  mkdirSync(join(distDir, ".vite"), { recursive: true });
  mkdirSync(join(distDir, "source-maps"), { recursive: true });
  const manifest: Record<string, Partial<ManifestChunk>> = {};
  for (const [key, { bytes, sources, ...entry }] of Object.entries(chunks)) {
    manifest[key] = entry;
    const path = join(distDir, entry.file);
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, new Uint8Array(bytes));
    writeFileSync(
      join(distDir, "source-maps", `${basename(entry.file)}.map`),
      JSON.stringify({ version: 3, file: basename(entry.file), sources, names: [], mappings: "" })
    );
  }
  writeFileSync(join(distDir, ".vite", "manifest.json"), JSON.stringify(manifest));
  const budgetsFile = join(root, "route-budgets.json");
  writeFileSync(budgetsFile, JSON.stringify(budgets));
  return { distDir, budgetsFile };
}

test("a lazy route counts its page and transitive static imports once, even through a cycle", () => {
  const { distDir, budgetsFile } = buildWith(
    {
      "index.html": {
        file: "assets/index.js",
        bytes: 101,
        sources: ["packages/dispatch/web/src/Inbox.tsx"],
        dynamicImports: ["page"],
      },
      page: {
        file: "assets/page.js",
        bytes: 11,
        sources: ["packages/dispatch/web/src/Page.tsx"],
        imports: ["_left", "_right"],
      },
      _left: {
        file: "assets/left.js",
        bytes: 13,
        sources: ["packages/dispatch/web/src/left.ts"],
        imports: ["_shared"],
      },
      _right: {
        file: "assets/right.js",
        bytes: 17,
        sources: ["packages/dispatch/web/src/right.ts"],
        imports: ["_shared"],
      },
      _shared: {
        file: "assets/shared.js",
        bytes: 19,
        sources: ["packages/dispatch/web/src/shared.ts"],
        imports: ["_left"],
      },
    },
    { page: 60 }
  );
  // 11 + 13 + 17 + 19, independent of the traversal's order.
  expect(bundleBudgetReport(distDir, [PAGE], budgetsFile)).toEqual({
    lines: ["bundle-budget page /page,/page/:tab 60 of 60 ok"],
    diagnostics: [],
    exitCode: 0,
  });
});

test("no route counts index.html or its transitive static imports, even when its page imports them", () => {
  const { distDir, budgetsFile } = buildWith(
    {
      "index.html": {
        file: "assets/index.js",
        bytes: 101,
        sources: ["packages/dispatch/web/src/Inbox.tsx"],
        imports: ["_entry"],
        dynamicImports: ["page"],
      },
      _entry: {
        file: "assets/entry.js",
        bytes: 103,
        sources: ["packages/dispatch/web/src/entry.ts"],
        imports: ["_entry-transitive"],
      },
      "_entry-transitive": {
        file: "assets/entry-transitive.js",
        bytes: 107,
        sources: ["packages/dispatch/web/src/entry-transitive.ts"],
      },
      page: {
        file: "assets/page.js",
        bytes: 11,
        sources: ["packages/dispatch/web/src/Page.tsx"],
        imports: ["index.html", "_entry", "_entry-transitive", "_own"],
      },
      _own: {
        file: "assets/own.js",
        bytes: 13,
        sources: ["packages/dispatch/web/src/own.ts"],
        imports: ["_entry-transitive"],
      },
    },
    { page: 24 }
  );
  // Only the page's 11 bytes and its own dependency's 13 bytes remain.
  expect(bundleBudgetReport(distDir, [PAGE], budgetsFile)).toEqual({
    lines: ["bundle-budget page /page,/page/:tab 24 of 24 ok"],
    diagnostics: [],
    exitCode: 0,
  });
});

test("chunks reached only by dynamic imports from the entry, page or its static imports count zero", () => {
  const { distDir, budgetsFile } = buildWith(
    {
      "index.html": {
        file: "assets/index.js",
        bytes: 101,
        sources: ["packages/dispatch/web/src/Inbox.tsx"],
        dynamicImports: ["page", "_entry-later"],
      },
      page: {
        file: "assets/page.js",
        bytes: 11,
        sources: ["packages/dispatch/web/src/Page.tsx"],
        imports: ["_static"],
        dynamicImports: ["_dynamic"],
      },
      _static: {
        file: "assets/static.js",
        bytes: 13,
        sources: ["packages/dispatch/web/src/static.ts"],
        dynamicImports: ["_nested-dynamic"],
      },
      _dynamic: {
        file: "assets/dynamic.js",
        bytes: 1_000,
        sources: ["packages/dispatch/web/src/dynamic.ts"],
        imports: ["_dynamic-leaf"],
      },
      "_dynamic-leaf": {
        file: "assets/dynamic-leaf.js",
        bytes: 2_000,
        sources: ["packages/dispatch/web/src/dynamic-leaf.ts"],
      },
      "_nested-dynamic": {
        file: "assets/nested-dynamic.js",
        bytes: 3_000,
        sources: ["packages/dispatch/web/src/nested-dynamic.ts"],
      },
      "_entry-later": {
        file: "assets/entry-later.js",
        bytes: 4_000,
        sources: ["packages/dispatch/web/src/entry-later.ts"],
      },
    },
    { page: 24 }
  );
  expect(bundleBudgetReport(distDir, [PAGE], budgetsFile)).toEqual({
    lines: ["bundle-budget page /page,/page/:tab 24 of 24 ok"],
    diagnostics: [],
    exitCode: 0,
  });
});

test("an eager route counts zero and route lines keep the supplied order", () => {
  const { distDir, budgetsFile } = buildWith(
    {
      "index.html": {
        file: "assets/index.js",
        bytes: 101,
        sources: ["packages/dispatch/web/src/app.tsx"],
        imports: ["_inbox"],
        dynamicImports: ["page"],
      },
      _inbox: {
        file: "assets/inbox.js",
        bytes: 103,
        sources: ["packages/dispatch/web/src/Inbox.tsx"],
      },
      page: {
        file: "assets/page.js",
        bytes: 17,
        sources: ["packages/dispatch/web/src/Page.tsx"],
      },
    },
    { inbox: 0, page: 17 }
  );
  expect(bundleBudgetReport(distDir, [PAGE, INBOX], budgetsFile)).toEqual({
    lines: ["bundle-budget page /page,/page/:tab 17 of 17 ok", "bundle-budget inbox / 0 of 0 ok"],
    diagnostics: [],
    exitCode: 0,
  });
});

test("a lazy page inside a shared chunk with no src key is found by its source map", () => {
  const { distDir, budgetsFile } = buildWith(
    {
      "index.html": {
        file: "assets/index.js",
        bytes: 101,
        sources: ["packages/dispatch/web/src/Inbox.tsx"],
        dynamicImports: ["_shared-page"],
      },
      "_shared-page": {
        file: "assets/shared-page.js",
        bytes: 17,
        sources: ["packages/dispatch/web/src/OtherPage.tsx", "packages/dispatch/web/src/Page.tsx"],
        imports: ["_dependency"],
      },
      _dependency: {
        file: "assets/dependency.js",
        bytes: 19,
        sources: ["packages/dispatch/web/src/dependency.ts"],
      },
    },
    { page: 36 }
  );
  expect(bundleBudgetReport(distDir, [PAGE], budgetsFile)).toEqual({
    lines: ["bundle-budget page /page,/page/:tab 36 of 36 ok"],
    diagnostics: [],
    exitCode: 0,
  });
});

test("a second isEntry chunk is not part of the entry set", () => {
  const { distDir, budgetsFile } = buildWith(
    {
      "index.html": {
        file: "assets/index.js",
        bytes: 101,
        sources: ["packages/dispatch/web/src/Inbox.tsx"],
        src: "index.html",
        isEntry: true,
        dynamicImports: ["page", "sdk"],
      },
      page: {
        file: "assets/page.js",
        bytes: 11,
        sources: ["packages/dispatch/web/src/Page.tsx"],
        imports: ["sdk"],
      },
      sdk: {
        file: "assets/sdk.js",
        bytes: 13,
        sources: ["packages/dispatch/web/src/sdk.ts"],
        src: "src/sdk.ts",
        isEntry: true,
      },
    },
    { page: 24 }
  );
  expect(bundleBudgetReport(distDir, [PAGE], budgetsFile)).toEqual({
    lines: ["bundle-budget page /page,/page/:tab 24 of 24 ok"],
    diagnostics: [],
    exitCode: 0,
  });
});

test("a second HTML entry broadens neither index.html's entry set nor its source-map lookup", () => {
  const { distDir, budgetsFile } = buildWith(
    {
      "index.html": {
        file: "assets/index.js",
        bytes: 101,
        sources: ["packages/dispatch/web/src/Inbox.tsx"],
        src: "index.html",
        isEntry: true,
        dynamicImports: ["page"],
      },
      page: {
        file: "assets/page.js",
        bytes: 11,
        sources: ["packages/dispatch/web/src/Page.tsx"],
        imports: ["_shared"],
      },
      _shared: {
        file: "assets/shared.js",
        bytes: 13,
        sources: ["packages/dispatch/web/src/shared.ts"],
      },
      "second.html": {
        file: "assets/second.js",
        bytes: 107,
        sources: ["packages/dispatch/web/src/second.ts"],
        src: "second.html",
        isEntry: true,
        imports: ["_shared", "_only-second"],
      },
      "_only-second": {
        file: "assets/only-second.js",
        bytes: 109,
        sources: ["packages/dispatch/web/src/Page.tsx"],
      },
    },
    { page: 24 }
  );
  expect(bundleBudgetReport(distDir, [PAGE], budgetsFile)).toEqual({
    lines: ["bundle-budget page /page,/page/:tab 24 of 24 ok"],
    diagnostics: [],
    exitCode: 0,
  });
});

test("a route one byte over its budget fails and names the route, while the exact boundary passes", () => {
  const { distDir, budgetsFile } = buildWith(
    {
      "index.html": {
        file: "assets/index.js",
        bytes: 101,
        sources: ["packages/dispatch/web/src/Inbox.tsx"],
        dynamicImports: ["page"],
      },
      page: {
        file: "assets/page.js",
        bytes: 17,
        sources: ["packages/dispatch/web/src/Page.tsx"],
      },
    },
    { page: 16 }
  );
  expect(bundleBudgetReport(distDir, [PAGE], budgetsFile)).toEqual({
    lines: ["bundle-budget page /page,/page/:tab 17 of 16 over"],
    diagnostics: [expect.stringMatching(/^bundle-budget:.*\bpage\b/)],
    exitCode: 1,
  });
  writeFileSync(budgetsFile, JSON.stringify({ page: 17 }));
  expect(bundleBudgetReport(distDir, [PAGE], budgetsFile)).toEqual({
    lines: ["bundle-budget page /page,/page/:tab 17 of 17 ok"],
    diagnostics: [],
    exitCode: 0,
  });
});

test("a route with no budget prints its real count, fails and names the route", () => {
  const { distDir, budgetsFile } = buildWith(
    {
      "index.html": {
        file: "assets/index.js",
        bytes: 101,
        sources: ["packages/dispatch/web/src/Inbox.tsx"],
        dynamicImports: ["page"],
      },
      page: {
        file: "assets/page.js",
        bytes: 17,
        sources: ["packages/dispatch/web/src/Page.tsx"],
      },
    },
    { inbox: 0 }
  );
  expect(bundleBudgetReport(distDir, [PAGE, INBOX], budgetsFile)).toEqual({
    lines: ["bundle-budget page /page,/page/:tab 17 of none", "bundle-budget inbox / 0 of 0 ok"],
    diagnostics: [expect.stringMatching(/^bundle-budget:.*\bpage\b/)],
    exitCode: 1,
  });
});

test("an absent budgets file still measures each route, without inventing budgets", () => {
  const { distDir, budgetsFile } = buildWith(
    {
      "index.html": {
        file: "assets/index.js",
        bytes: 101,
        sources: ["packages/dispatch/web/src/Inbox.tsx"],
        dynamicImports: ["page"],
      },
      page: {
        file: "assets/page.js",
        bytes: 17,
        sources: ["packages/dispatch/web/src/Page.tsx"],
      },
    },
    {}
  );
  expect(
    bundleBudgetReport(distDir, [PAGE, INBOX], join(dirname(budgetsFile), "absent-budgets.json"))
  ).toEqual({
    lines: ["bundle-budget page /page,/page/:tab 17 of none", "bundle-budget inbox / 0 of none"],
    diagnostics: [
      expect.stringMatching(/^bundle-budget:.*\bpage\b/),
      expect.stringMatching(/^bundle-budget:.*\binbox\b/),
    ],
    exitCode: 1,
  });
});

test("a budget id absent from the routes fails and names the id", () => {
  const { distDir, budgetsFile } = buildWith(
    {
      "index.html": {
        file: "assets/index.js",
        bytes: 101,
        sources: ["packages/dispatch/web/src/Inbox.tsx"],
        dynamicImports: ["page"],
      },
      page: {
        file: "assets/page.js",
        bytes: 17,
        sources: ["packages/dispatch/web/src/Page.tsx"],
      },
    },
    { page: 17, retired: 23 }
  );
  expect(bundleBudgetReport(distDir, [PAGE], budgetsFile)).toEqual({
    lines: ["bundle-budget page /page,/page/:tab 17 of 17 ok"],
    diagnostics: [expect.stringMatching(/^bundle-budget:.*\bretired\b/)],
    exitCode: 1,
  });
});

test("a missing lazy module gets only a named diagnostic, and other routes are still measured", () => {
  const { distDir, budgetsFile } = buildWith(
    {
      "index.html": {
        file: "assets/index.js",
        bytes: 101,
        sources: ["packages/dispatch/web/src/Inbox.tsx"],
        dynamicImports: ["src/Page.tsx"],
      },
      "src/Page.tsx": {
        file: "assets/not-page.js",
        bytes: 17,
        sources: ["packages/dispatch/web/src/OtherPage.tsx"],
        src: "src/Page.tsx",
        isDynamicEntry: true,
      },
      _unreachable: {
        file: "assets/unreachable.js",
        bytes: 19,
        sources: ["packages/dispatch/web/src/Page.tsx"],
      },
    },
    { page: 17, inbox: 0 }
  );
  expect(bundleBudgetReport(distDir, [PAGE, INBOX], budgetsFile)).toEqual({
    lines: ["bundle-budget inbox / 0 of 0 ok"],
    diagnostics: [expect.stringMatching(/^bundle-budget:(?=.*\bpage\b)(?=.*Page\.tsx)/)],
    exitCode: 1,
  });
});

test("all budget failures are reported after the route lines, without stopping at the first", () => {
  const { distDir, budgetsFile } = buildWith(
    {
      "index.html": {
        file: "assets/index.js",
        bytes: 101,
        sources: ["packages/dispatch/web/src/Inbox.tsx"],
        dynamicImports: ["page"],
      },
      page: {
        file: "assets/page.js",
        bytes: 17,
        sources: ["packages/dispatch/web/src/Page.tsx"],
      },
    },
    { page: 16, retired: 23 }
  );
  expect(bundleBudgetReport(distDir, [PAGE, INBOX], budgetsFile)).toEqual({
    lines: ["bundle-budget page /page,/page/:tab 17 of 16 over", "bundle-budget inbox / 0 of none"],
    diagnostics: [
      expect.stringMatching(/^bundle-budget:.*\bpage\b/),
      expect.stringMatching(/^bundle-budget:.*\binbox\b/),
      expect.stringMatching(/^bundle-budget:.*\bretired\b/),
    ],
    exitCode: 1,
  });
});

test("an empty route list prints UNKNOWN and exits 2", () => {
  const { distDir, budgetsFile } = buildWith(
    {
      "index.html": {
        file: "assets/index.js",
        bytes: 101,
        sources: ["packages/dispatch/web/src/Inbox.tsx"],
      },
    },
    {}
  );
  expect(bundleBudgetReport(distDir, [], budgetsFile)).toEqual({
    lines: [],
    diagnostics: [
      expect.stringMatching(
        /^bundle-budget:\s*UNKNOWN\b(?=.*\broutes?\b)(?=.*\b(?:empty|no|zero)\b)/
      ),
    ],
    exitCode: 2,
  });
});

test("a manifest with no index.html prints UNKNOWN and exits 2, even with another HTML entry", () => {
  const { distDir, budgetsFile } = buildWith(
    {
      "second.html": {
        file: "assets/second.js",
        bytes: 17,
        sources: ["packages/dispatch/web/src/Page.tsx"],
        src: "second.html",
        isEntry: true,
      },
    },
    { page: 17 }
  );
  expect(bundleBudgetReport(distDir, [PAGE], budgetsFile)).toEqual({
    lines: [],
    diagnostics: [expect.stringMatching(/^bundle-budget:\s*UNKNOWN\b.*index\.html/)],
    exitCode: 2,
  });
});

test("the captured build gives each of four routes the sum of its own chunks", () => {
  const routes = [
    {
      id: "answers",
      paths: ["/answers"],
      module: "features/answers/AnswersPage.tsx",
      component: "AnswersPage",
      load: "lazy",
    },
    {
      id: "issue",
      paths: ["/issues/:key/*"],
      module: "features/issue-page/IssuePage.tsx",
      component: "IssuePage",
      load: "lazy",
    },
    {
      id: "settings",
      paths: ["/settings"],
      module: "features/settings/SettingsPage.tsx",
      component: "SettingsPage",
      load: "lazy",
    },
    {
      id: "inbox",
      paths: ["/", "/credentials/*"],
      module: "inbox-page.tsx",
      component: "InboxPage",
      load: "eager",
    },
  ] as const satisfies readonly RouteEntry[];

  // The captured index has no static imports, so E holds only index.html. These literal lists
  // follow each page's static imports, including ThreadCard's syntax and index dependencies.
  // They exclude the issue page's dynamic imports and the independent RUM SDK entry.
  const expectedChunks: Record<
    (typeof routes)[number]["id"],
    readonly (keyof typeof capturedBuild.chunks)[]
  > = {
    answers: ["src/features/answers/AnswersPage.tsx", "_ShowMore-ByO8I826.js"],
    issue: [
      "_IssuePage-QojYynqJ.js",
      "_Tabs-BCewlchN.js",
      "_event-description-C2BIFnLy.js",
      "_activity-model-BczOpZaQ.js",
      "_SubscribedAgents-BjM3m-Og.js",
      "_ArtifactDetails-BIoNEktq.js",
      "_ParentStatusDialog-IvUYog0V.js",
      "_ThreadCard-Cd1snX0a.js",
      "_ReplyTurn-CmIJaB46.js",
      "_TargetedMessageCard-W7qysyH8.js",
      "_TableShell-wWNjiH4H.js",
      "_useParentStatusMove-C1px3Nmt.js",
      "_ArchitectureSourcesSection-D2YizIF-.js",
      "_classes-C_hWhJz1.js",
      "_syntax-47xmdnMM.js",
      "_index-CojsIMZr.js",
    ],
    settings: [
      "src/features/settings/SettingsPage.tsx",
      "_RevocableList-RDj4RFMZ.js",
      "_DeliverySettingsForm-DT3AFVw0.js",
      "_TableShell-wWNjiH4H.js",
      "_classes-C_hWhJz1.js",
      "_ArchitectureSourcesSection-D2YizIF-.js",
    ],
    inbox: [],
  };
  const budgets: Record<string, number> = Object.fromEntries(
    routes.map(({ id }) => [
      id,
      expectedChunks[id].reduce((sum, key) => sum + capturedBuild.chunks[key].bytes, 0),
    ])
  );
  const chunks = Object.fromEntries(
    Object.entries(capturedBuild.chunks).map(([key, chunk]) => [
      key,
      { ...chunk.entry, bytes: chunk.bytes, sources: chunk.pageSources },
    ])
  );
  const { distDir, budgetsFile } = buildWith(chunks, budgets);
  expect(bundleBudgetReport(distDir, routes, budgetsFile)).toEqual({
    lines: routes.map(
      ({ id, paths }) =>
        `bundle-budget ${id} ${paths.join(",")} ${budgets[id]} of ${budgets[id]} ok`
    ),
    diagnostics: [],
    exitCode: 0,
  });
});
