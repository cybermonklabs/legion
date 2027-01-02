import { describe, expect, test } from "bun:test";
import {
  breaches,
  type Cruise,
  compare,
  deadPublicFiles,
  type Entry,
  FEATURE_CYCLE,
  featureCycles,
  folderEdgesInto,
  prune,
  type Rule,
  rewrite,
  touches,
} from "../web/scripts/check-modules";

const F = "packages/dispatch/web/src/features";

function cruise(modules: Cruise["modules"]): Cruise {
  return { modules, summary: { totalCruised: modules.length } };
}

function dep(resolved: string, extra: Partial<Cruise["modules"][0]["dependencies"][0]> = {}) {
  return { module: resolved, resolved, dependencyTypes: ["local"], valid: true, ...extra };
}

describe("breaches", () => {
  test("one entry per error rule of an invalid dependency, a package by its written name", () => {
    const found = breaches(
      cruise([
        {
          source: "packages/dispatch/web/src/components/A.tsx",
          dependencies: [
            dep(`${F}/inbox/Inbox.tsx`, {
              valid: false,
              rules: [{ name: "shared-imports-no-feature", severity: "error" }],
            }),
            dep("node_modules/.bun/react-dom@19+abc/node_modules/react-dom/index.js", {
              module: "react-dom",
              dependencyTypes: ["npm"],
              valid: false,
              rules: [{ name: "data-draws-nothing", severity: "error" }],
            }),
            dep("packages/dispatch/web/src/lib/ok.ts"),
          ],
        },
      ])
    );
    expect(found).toEqual([
      {
        rule: "shared-imports-no-feature",
        from: "packages/dispatch/web/src/components/A.tsx",
        to: `${F}/inbox/Inbox.tsx`,
      },
      {
        rule: "data-draws-nothing",
        from: "packages/dispatch/web/src/components/A.tsx",
        to: "react-dom",
      },
    ]);
  });

  test("a relative import that leaves its package is a breach even when it resolves to nothing", () => {
    const found = breaches(
      cruise([
        {
          source: `${F}/doc/schema.ts`,
          dependencies: [
            dep("../../../../../envoy/x/blocks.json", { couldNotResolve: true }),
            dep("../inner", { couldNotResolve: true }),
          ],
        },
      ])
    );
    expect(found).toEqual([
      {
        rule: "no-relative-package-exit",
        from: `${F}/doc/schema.ts`,
        to: "../../../../../envoy/x/blocks.json",
      },
    ]);
  });
});

describe("breaches of a written name", () => {
  const editorRule: Rule = {
    name: "editor-stack-in-widget",
    severity: "error",
    from: {
      path: "^packages/dispatch/web/src/",
      pathNot: ["^packages/dispatch/web/src/features/doc/editor\\.ts$"],
    },
    to: { path: "(^|(^|/)node_modules/)(yjs|prosemirror-[^/]+)(/|$)" },
  };
  const alias = dep("packages/proof-editor/src/document-json.ts", { module: "yjs" });

  test("a bare name that an alias resolves elsewhere breaks a rule whose to.path it matches", () => {
    expect(
      breaches(cruise([{ source: `${F}/zz/zz.ts`, dependencies: [alias] }]), [editorRule])
    ).toEqual([
      {
        rule: "editor-stack-in-widget",
        from: `${F}/zz/zz.ts`,
        to: "packages/proof-editor/src/document-json.ts",
      },
    ]);
  });

  test("from.pathNot, a relative name and a rule with a condition other than a path add none", () => {
    const circular: Rule = {
      name: "no-circular",
      severity: "error",
      from: {},
      to: { path: "yjs", circular: true },
    };
    const found = breaches(
      cruise([
        { source: `${F}/doc/editor.ts`, dependencies: [alias] },
        {
          source: `${F}/zz/zz.ts`,
          dependencies: [dep("packages/zz/yjs/a.ts", { module: "../yjs/a" })],
        },
        { source: `${F}/zz/zy.ts`, dependencies: [alias] },
      ]),
      [{ ...editorRule, from: { ...editorRule.from, pathNot: [`^${F}/(doc|zz)/`] } }, circular]
    );
    expect(found).toEqual([]);
  });

  test("a $1 in to is the group that from.path matched", () => {
    const rule: Rule = {
      name: "zz-own-folder",
      severity: "error",
      from: { path: `^${F}/([^/]+)/` },
      to: { path: "^@zz/", pathNot: "^@zz/$1$" },
    };
    const found = breaches(
      cruise([
        {
          source: `${F}/inbox/a.ts`,
          dependencies: [dep("x.ts", { module: "@zz/inbox" }), dep("y.ts", { module: "@zz/doc" })],
        },
      ]),
      [rule]
    );
    expect(found.map((entry) => entry.to)).toEqual(["@zz/doc"]);
  });
});

describe("featureCycles", () => {
  test("the edges inside a cycle of feature folders, and no edge outside it", () => {
    const found = featureCycles(
      cruise([
        { source: `${F}/a/x.ts`, dependencies: [dep(`${F}/b/y.ts`), dep(`${F}/c/z.ts`)] },
        { source: `${F}/b/y.ts`, dependencies: [dep(`${F}/a/x.ts`)] },
        { source: `${F}/c/z.ts`, dependencies: [] },
        { source: `${F}/c/z.test.ts`, dependencies: [dep(`${F}/a/x.ts`)] },
      ])
    );
    expect(found.map((e) => `${e.from}->${e.to}`).sort()).toEqual(["a->b", "b->a"]);
    expect(found.every((e) => e.rule === FEATURE_CYCLE)).toBe(true);
  });
});

describe("compare", () => {
  const a: Entry = { rule: "r", from: "x", to: "y", owner: "INFRA-1" };
  const b: Entry = { rule: "r", from: "x", to: "z", owner: "INFRA-1" };

  test("clean when each breach has its entry and no count grew", () => {
    expect(compare("list", [a, b], [a, b], [a, b]).problems).toEqual([]);
  });

  test("a new breach, a stale entry and an entry with no owner each fail", () => {
    expect(compare("list", [a, b], [a], undefined).problems).toEqual(["new r: x -> z"]);
    expect(compare("list", [a], [a, b], undefined).stale).toHaveLength(1);
    const noOwner = { rule: "r", from: "x", to: "y" };
    expect(compare("list", [a], [noOwner], undefined).problems[0]).toContain("no owner");
  });

  test("a rule listed more often than at the change base fails, and fewer passes", () => {
    const grew = compare("list", [a, b], [a, b], [a]).problems;
    expect(grew).toEqual([
      "list: r lists 2 entries for the files this change touches, above the 1 at the change base; the list only gets shorter",
    ]);
    expect(compare("list", [a], [a], [a, b]).problems).toEqual([]);
  });

  test("a difference in a file the change does not touch is drift, and the list may record it", () => {
    // Main added breach b of file x; this change touches only file w.
    const isTouched = touches(new Set(["w"]));
    const stays = compare("list", [a, b], [a], [a], isTouched);
    expect(stays.problems).toEqual([]);
    expect(stays.drift).toEqual(["new r: x -> z"]);
    expect(compare("list", [a, b], [a, b], [a], isTouched).problems).toEqual([]);
    // It may not list an entry that is neither at the base nor a breach.
    const made: Entry = { rule: "r", from: "x", to: "made-up", owner: "INFRA-1" };
    expect(compare("list", [a], [a, made], [a], isTouched).problems).toHaveLength(1);
    // The same breach in a file the change touches fails.
    expect(compare("list", [a, b], [a], [a], touches(new Set(["x"]))).problems).toEqual([
      "new r: x -> z",
    ]);
  });

  test("a feature-cycle entry belongs to the files of its first folder", () => {
    const edge: Entry = { rule: FEATURE_CYCLE, from: "inbox", to: "agents", owner: "INFRA-1" };
    expect(touches(new Set([`${F}/inbox/Inbox.tsx`]))(edge)).toBe(true);
    expect(touches(new Set([`${F}/agents/A.tsx`]))(edge)).toBe(false);
  });

  test("an entry whose target file the change adds belongs to the change", () => {
    // An unchanged file's import now resolves to a new file.
    const taken: Entry = { rule: "r", from: "x", to: "new.ts", owner: "INFRA-1" };
    const onlyNew = touches(new Set(["new.ts"]), new Set(["new.ts"]));
    expect(compare("list", [taken], [], [], onlyNew).problems).toEqual(["new r: x -> new.ts"]);
    expect(compare("list", [taken], [], [], touches(new Set(["new.ts"]))).problems).toEqual([]);
  });

  test("a target moved to its folder's index keeps the count of an importer that stays", () => {
    const old: Entry = { rule: "r", from: "importer.ts", to: "x.ts", owner: "INFRA-1" };
    const now: Entry = { ...old, to: "x/index.ts" };
    const moved = new Set([old.to, now.to]);
    const isTouched = touches(moved, new Set([now.to]), new Set(), new Set([old.to]));
    expect(compare("list", [now], [now], [old], isTouched).problems).toEqual([]);
  });

  test("a feature-cycle edge belongs to an added file only through an import of it", () => {
    const added = `${F}/agents/New.tsx`;
    const cruise: Cruise = {
      modules: [
        {
          source: `${F}/inbox/Inbox.tsx`,
          dependencies: [{ module: "../agents/New", resolved: added }],
        },
        {
          source: `${F}/search/S.tsx`,
          dependencies: [{ module: "../agents/A", resolved: `${F}/agents/A.tsx` }],
        },
      ],
      summary: { totalCruised: 2 },
    };
    const edges = folderEdgesInto(cruise, new Set([added]));
    expect([...edges]).toEqual(["inbox -> agents"]);
    const belongs = touches(new Set([added]), new Set([added]), edges);
    const edge = (from: string): Entry => ({
      rule: FEATURE_CYCLE,
      from,
      to: "agents",
      owner: "INFRA-1",
    });
    expect(belongs(edge("inbox"))).toBe(true);
    // An added file that no import of the edge reaches leaves the edge as drift.
    expect(belongs(edge("search"))).toBe(false);
  });

  test("a file moved whole keeps its rule's count", () => {
    const from: Entry = { rule: "r", from: "old.ts", to: "y", owner: "INFRA-1" };
    const to: Entry = { ...from, from: "new.ts" };
    expect(
      compare("list", [to], [to], [from], touches(new Set(["old.ts", "new.ts"]))).problems
    ).toEqual([]);
  });
});

test("a prune takes out each entry that no breach matches, one for one, and changes no other", () => {
  const kept = { rule: "r", from: "x", to: "y", owner: "INFRA-1" };
  const twin = { ...kept, owner: "INFRA-3" };
  const gone = { rule: "r", from: "gone", to: "y", owner: "INFRA-4" };
  expect(prune([{ rule: "r", from: "x", to: "y" }], [gone, kept, twin])).toEqual([kept]);
});

test("a public file of a feature that matches no file is named", () => {
  const live = "^packages/dispatch/web/src/features/agents/AgentsPage\\.tsx$";
  const dead = "^packages/dispatch/web/src/features/agents/zz-none\\.ts$";
  const rule = (pathNot: string[]): Rule => ({
    name: "feature-private",
    from: {},
    to: { pathNot },
  });
  const files = [`${F}/agents/AgentsPage.tsx`];
  expect(deadPublicFiles([rule([`^${F}/$1/`, live, dead])], files)).toEqual([dead]);
  expect(() => deadPublicFiles([rule([`^${F}/$1/`])], files)).toThrow("names no public file");
});

test("a rewrite keeps each surviving entry's owner and drops the stale ones", () => {
  const old: Entry[] = [
    { rule: "no-circular", from: "packages/x", to: "packages/y", owner: "INFRA-9" },
    { rule: "no-circular", from: "packages/gone", to: "packages/y", owner: "INFRA-9" },
  ];
  const found: Entry[] = [
    { rule: "no-circular", from: "packages/x", to: "packages/y" },
    { rule: "no-circular", from: `${F}/issue-page/a.ts`, to: `${F}/doc/b.ts` },
  ];
  expect(rewrite(found, old)).toEqual([
    { rule: "no-circular", from: `${F}/issue-page/a.ts`, to: `${F}/doc/b.ts`, owner: "INFRA-1196" },
    { rule: "no-circular", from: "packages/x", to: "packages/y", owner: "INFRA-9" },
  ]);
});
