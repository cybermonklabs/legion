import { describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { git } from "../web/scripts/census/git";
import {
  breaches,
  type Cruise,
  check,
  compare,
  deadPublicFiles,
  type Entry,
  FEATURE_CYCLE,
  FEATURE_PRIVATE,
  featureCycles,
  flagsOf,
  folderEdgesInto,
  KNOWN,
  KNOWN_CYCLES,
  movesAgainst,
  ownerReport,
  prune,
  ROOTS,
  type Rule,
  rewrite,
  touches,
  unread,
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

describe("breaches in the e2e code", () => {
  test("a file of packages/dispatch/e2e is a root: a relative exit and a cycle name it", () => {
    const e2e = "packages/dispatch/e2e";
    const found = breaches(
      cruise([
        {
          source: `${e2e}/zz-probe.ts`,
          dependencies: [
            dep("../../zz-none/index", { couldNotResolve: true }),
            dep("../web/src/api/client.ts", { couldNotResolve: true }),
            dep(`${e2e}/zz-b.ts`, {
              module: "./zz-b",
              valid: false,
              rules: [{ name: "no-circular", severity: "error" }],
            }),
          ],
        },
      ])
    );
    expect(found).toEqual([
      { rule: "no-relative-package-exit", from: `${e2e}/zz-probe.ts`, to: "../../zz-none/index" },
      { rule: "no-circular", from: `${e2e}/zz-probe.ts`, to: `${e2e}/zz-b.ts` },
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
    expect(compare("list", [a], [a, b], undefined).problems[0]).toStartWith("stale entry in list");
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

  test("under a move a stale entry prints and passes; a new breach and no owner still fail", () => {
    const moved = compare("list", [a], [a, b], [a, b], () => true, true);
    expect(moved.problems).toEqual([]);
    expect(moved.moved).toEqual([
      "stale entry in list: r: x -> z (a move leaves it; the next change deletes it)",
    ]);
    const noOwner = { rule: "r", from: "x", to: "w" };
    const still = compare("list", [a, b], [a, noOwner], [a], () => true, true).problems;
    expect(still).toContain("new r: x -> z");
    expect(still.some((p) => p.includes("no owner"))).toBe(true);
  });
});

describe("prune", () => {
  test("it deletes each stale entry, one for one, and keeps every other entry as it is", () => {
    const kept1 = { rule: "r", from: "x", to: "y", owner: "INFRA-1", note: "kept field" };
    const kept2 = { rule: "r", from: "x", to: "z", owner: "INFRA-2" };
    const twin = { rule: "r", from: "x", to: "y", owner: "INFRA-3" };
    const gone = { rule: "r", from: "gone", to: "y", owner: "INFRA-4" };
    const found: Entry[] = [
      { rule: "r", from: "x", to: "z" },
      { rule: "r", from: "x", to: "y" },
    ];
    const { kept, pruned } = prune(found, [kept1, gone, kept2, twin]);
    expect(kept).toEqual([kept1, kept2]);
    expect(pruned).toEqual([gone, twin]);
    expect(prune(found, [kept1, kept2]).pruned).toEqual([]);
  });
});

describe("deadPublicFiles", () => {
  const rule = (pathNot: string[]): Rule => ({
    name: FEATURE_PRIVATE,
    severity: "error",
    from: { path: `^${F}/([^/]+)/` },
    to: { path: `^${F}/`, pathNot },
  });
  const own = "^packages/dispatch/web/src/features/$1/";
  const live = "^packages/dispatch/web/src/features/agents/AgentsPage\\.tsx$";
  const dead = "^packages/dispatch/web/src/features/agents/zz-none\\.ts$";
  const tracked = [`${F}/agents/AgentsPage.tsx`, "packages/dispatch/web/src/api/zz-none.ts"];

  test("a public file that matches no tracked file under features is named by its path", () => {
    expect(deadPublicFiles([rule([own, live, dead])], tracked)).toEqual([
      `${F}/agents/zz-none.ts (pattern ${dead})`,
    ]);
  });

  test("the feature's own folder and a file outside features match nothing here", () => {
    expect(deadPublicFiles([rule([own, live])], tracked)).toEqual([]);
    const outside = "^packages/dispatch/web/src/api/zz-none\\.ts$";
    expect(deadPublicFiles([rule([live, outside])], tracked)).toEqual([
      `packages/dispatch/web/src/api/zz-none.ts (pattern ${outside})`,
    ]);
  });

  test("rules with no feature-private rule, or one that names no public file, cannot be read", () => {
    expect(() => deadPublicFiles([], tracked)).toThrow(FEATURE_PRIVATE);
    expect(() => deadPublicFiles([rule([own])], tracked)).toThrow("names no public file");
  });
});

test("the owner report prints each entry with its rule and owner, and each owner's count", () => {
  const lines = ownerReport("list", [
    { rule: "r", from: "x", to: "z", owner: "INFRA-2" },
    { rule: "r", from: "x", to: "y", owner: "INFRA-1" },
    { rule: "q", from: "w", to: "y", owner: "INFRA-1" },
  ]);
  expect(lines).toEqual([
    "list: 3 entries",
    "  q  w -> y  owner INFRA-1",
    "  r  x -> y  owner INFRA-1",
    "  r  x -> z  owner INFRA-2",
    "  owners: INFRA-1 2, INFRA-2 1",
  ]);
  expect(ownerReport("list", [])).toEqual(["list: 0 entries", "  owners: none"]);
});

describe("flagsOf", () => {
  test("it reads each mode and option", () => {
    expect(flagsOf([])).toEqual({ mode: "check", report: false });
    expect(flagsOf(["--report", "owners", "--base", "origin/main"])).toEqual({
      mode: "check",
      report: true,
      base: "origin/main",
    });
    expect(flagsOf(["--prune"])).toEqual({ mode: "prune", report: false });
    expect(flagsOf(["--write"])).toEqual({ mode: "write", report: false });
  });

  test("it refuses an unknown option, a missing value and a mode with another option", () => {
    for (const args of [
      ["--report"],
      ["--report", "rules"],
      ["--base"],
      ["--base", "--prune"],
      ["--prune", "--write"],
      ["--prune", "--report", "owners"],
      ["--write", "--base", "main"],
      ["--zz"],
    ]) {
      expect(() => flagsOf(args)).toThrow("usage:");
    }
  });
});

describe("movesAgainst", () => {
  const none = { state: "unset", remove: () => {} };

  // A repository whose first commit holds one registry directory; the head stages a second one.
  async function repository(): Promise<{ root: string; first: string }> {
    const root = mkdtempSync(join(tmpdir(), "check-modules-moves-"));
    const run = (args: string[]) => git(args, root);
    await run(["init", "-q", "-b", "main"]);
    mkdirSync(join(root, "tools/moves/registry/old"), { recursive: true });
    writeFileSync(join(root, "tools/moves/registry/old/manifest.json"), "{}\n");
    await run(["add", "."]);
    await run([
      "-c",
      "user.name=t",
      "-c",
      "user.email=t@t",
      "-c",
      "commit.gpgsign=false",
      "commit",
      "-q",
      "--no-verify",
      "-m",
      "first",
    ]);
    const first = (await run(["rev-parse", "HEAD"])).trim();
    mkdirSync(join(root, "tools/moves/registry/zz-probe"), { recursive: true });
    writeFileSync(join(root, "tools/moves/registry/zz-probe/README.md"), "");
    return { root, first };
  }

  test("a staged registry directory that --base lacks is a move, and an unstaged one is not", async () => {
    const { root, first } = await repository();
    try {
      const unstaged = await movesAgainst(root, none, first);
      expect(unstaged).toMatchObject({ moves: [], judged: true });
      await git(["add", "tools/moves/registry/zz-probe/README.md"], root);
      const staged = await movesAgainst(root, none, first);
      expect(staged.moves).toEqual(["tools/moves/registry/zz-probe"]);
      expect(staged.note).toContain(first);
      await expect(movesAgainst(root, none, "zz-no-such-ref")).rejects.toThrow("names no commit");
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });

  test("with no --base it reads the merge base with origin/main, and grants none without it", async () => {
    const { root, first } = await repository();
    try {
      await git(["add", "."], root);
      const without = await movesAgainst(root, none, undefined);
      expect(without).toEqual({
        moves: [],
        note: "no origin/main, so no move is granted",
        judged: false,
      });
      await git(["update-ref", "refs/remotes/origin/main", first], root);
      const judged = await movesAgainst(root, none, undefined);
      expect(judged.moves).toEqual(["tools/moves/registry/zz-probe"]);
      expect(judged.note).toBe(`at the merge base of HEAD with origin/main, ${first}`);
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });

  test("a change base tree is the base of the move", async () => {
    const { root } = await repository();
    const tree = mkdtempSync(join(tmpdir(), "check-modules-base-"));
    try {
      await git(["add", "."], root);
      mkdirSync(join(tree, "tools/moves/registry/old"), { recursive: true });
      const base = { state: "base", tree, remove: () => {} };
      expect((await movesAgainst(root, base, undefined)).moves).toEqual([
        "tools/moves/registry/zz-probe",
      ]);
      mkdirSync(join(tree, "tools/moves/registry/zz-probe"));
      expect((await movesAgainst(root, base, undefined)).moves).toEqual([]);
    } finally {
      rmSync(root, { recursive: true, force: true });
      rmSync(tree, { recursive: true, force: true });
    }
  });
});

test("a cruise shows nothing where one root gave no file, however many the others gave", () => {
  const files = (root: string, count: number) =>
    Array.from({ length: count }, (_, i) => ({ source: `${root}/${i}.ts`, dependencies: [] }));
  const [web = "", e2e = "", editor = ""] = ROOTS;
  const both = [...files(web, 900), ...files(editor, 200)];
  expect(unread(cruise(both))).toBe(`dependency-cruiser read no file under ${e2e}`);
  expect(unread(cruise([...both, ...files(e2e, 1)]))).toBeUndefined();
  expect(unread(cruise(ROOTS.flatMap((root) => files(root, 10))))).toBe(
    "dependency-cruiser read 30 files"
  );
});

describe("check in a tree with no .git", () => {
  const SCRIPT = "packages/dispatch/web/scripts/check-modules.ts";
  const [live, left] = [`${F}/agents/AgentsPage.tsx`, `${F}/agents/left-behind.ts`];
  const breach: Entry = {
    rule: "no-circular",
    from: "packages/dispatch/e2e/a.ts",
    to: "packages/dispatch/e2e/b.ts",
    owner: "INFRA-1",
  };
  const rules = (...publics: string[]): Rule[] => [
    {
      name: FEATURE_PRIVATE,
      severity: "error",
      from: { path: `^${F}/([^/]+)/` },
      to: { path: `^${F}/`, pathNot: publics.map((path) => `^${path}$`) },
    },
  ];

  async function inTrees(
    run: (head: string, base: string, list: string) => Promise<void>
  ): Promise<void> {
    const trees = mkdtempSync(join(tmpdir(), "check-modules-trees-"));
    try {
      await run(join(trees, "head"), join(trees, "base"), join(trees, "tracked"));
    } finally {
      rmSync(trees, { recursive: true, force: true });
    }
  }

  function write(tree: string, files: Record<string, string>): void {
    for (const [path, text] of Object.entries(files)) {
      mkdirSync(dirname(join(tree, path)), { recursive: true });
      writeFileSync(join(tree, path), text);
    }
  }

  const checked = (
    head: string,
    tree: string,
    list: string,
    found: Entry[],
    publics: string[] = [live]
  ) =>
    check(
      head,
      cruise([]),
      rules(...publics),
      [
        [KNOWN, found],
        [KNOWN_CYCLES, []],
      ],
      { state: "base", tree, remove: () => {} },
      flagsOf([]),
      list
    );

  test("an added entry fails where the change base lost the list, and where its list lacks it", async () => {
    await inTrees(async (head, base, list) => {
      write(head, {
        [KNOWN]: JSON.stringify([breach]),
        [KNOWN_CYCLES]: "[]",
        [live]: "",
        [breach.from]: "",
      });
      writeFileSync(list, `${live}\0`);
      write(base, { [SCRIPT]: "", [KNOWN_CYCLES]: "[]" });
      await expect(checked(head, base, list, [breach])).rejects.toThrow(
        `the change base holds ${SCRIPT} and no ${KNOWN}`
      );
      write(base, { [KNOWN]: "[]" });
      expect(await checked(head, base, list, [breach])).toBe(1);
      write(base, { [KNOWN]: JSON.stringify([breach]) });
      expect(await checked(head, base, list, [breach])).toBe(0);
    });
  });

  test("a base older than the check has no list to compare with, and passes", async () => {
    await inTrees(async (head, base, list) => {
      write(head, { [KNOWN]: JSON.stringify([breach]), [live]: "", [breach.from]: "" });
      write(base, { [live]: "" });
      writeFileSync(list, `${live}\0`);
      expect(await checked(head, base, list, [breach])).toBe(0);
    });
  });

  test("a file that git does not track is no public file", async () => {
    await inTrees(async (head, base, list) => {
      write(head, { [KNOWN]: "[]", [KNOWN_CYCLES]: "[]", [live]: "", [left]: "" });
      write(base, { [SCRIPT]: "", [KNOWN]: "[]", [KNOWN_CYCLES]: "[]" });
      writeFileSync(list, `${live}\0`);
      expect(await checked(head, base, list, [], [live, left])).toBe(1);
      writeFileSync(list, `${live}\0${left}\0`);
      expect(await checked(head, base, list, [], [live, left])).toBe(0);
    });
  });

  test("a registry directory that git does not track is no move", async () => {
    await inTrees(async (head, tree, list) => {
      const manifest = "tools/moves/registry/zz-probe/manifest.json";
      write(head, { [manifest]: "{}" });
      write(tree, { "tools/moves/registry/old/manifest.json": "{}" });
      const base = { state: "base", tree, remove: () => {} };
      writeFileSync(list, "tools/moves/registry/BUILD.bazel\0");
      expect((await movesAgainst(head, base, undefined, list)).moves).toEqual([]);
      writeFileSync(list, `${manifest}\0`);
      expect((await movesAgainst(head, base, undefined, list)).moves).toEqual([
        "tools/moves/registry/zz-probe",
      ]);
    });
  });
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
