import { beforeAll, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";
import { committed, type Tree } from "./committed-tree";

// The `design` group of the structure census, run as `bun run census:ui` runs it in
// `packages/dispatch` (CI runs it in //packages/dispatch:census_design), over small repositories
// the rows commit: each holds the app's stylesheet, the design package's theme, a pending list and
// the few source files a row's claim needs. The stylesheet imports Tailwind and the theme by their
// installed paths, since a committed repository has no install of its own.

const script = fileURLToPath(new URL("../../web/scripts/census/census.ts", import.meta.url));
const scratch = temporaryDirectories("census-design");
const themePath = fileURLToPath(new URL("../../../design/src/theme.css", import.meta.url));
const tailwindPath = Bun.resolveSync(
  "tailwindcss/index.css",
  fileURLToPath(new URL("../..", import.meta.url))
);

const WEB = "packages/dispatch/web/src";
const PENDING = "packages/dispatch/web/scripts/design-pending";

/** The files every row's repository holds: the stylesheet the classes compile against, with two
 *  colour tokens of its own, and the theme. */
const base: Tree = {
  [`${WEB}/styles.css`]: `@import ${JSON.stringify(tailwindPath)};\n@import ${JSON.stringify(themePath)};\n\n@theme {\n  --color-surface: #fafaf9;\n  --color-focus: #1d4ed8;\n}\n`,
  "packages/design/src/theme.css": readFileSync(themePath, "utf8"),
};

/** The pending files of a tree, each a list of entries. */
function pending(files: Readonly<Record<string, readonly string[]>>): Tree {
  return Object.fromEntries(
    Object.entries(files).map(([name, entries]) => [
      `${PENDING}/${name}`,
      `${entries.join("\n")}\n`,
    ])
  );
}

const offScale = (className: string) =>
  `export const Box = () => (\n  <div className="${className}" />\n);\n`;

/** `bun run census:ui` (`--group design`) in `repo`'s `packages/dispatch`, with `args` after it:
 *  its exit status and the lines it printed. It prints nothing on stderr. */
async function census(
  repo: string,
  args: readonly string[] = []
): Promise<{ code: number; lines: string[] }> {
  const { code, stderr, stdout } = await runBounded({
    argv: [process.execPath, script, "--group", "design", ...args],
    bound: "short",
    cwd: join(repo, "packages/dispatch"),
    from: import.meta.url,
  });
  expect(stderr).toBe("");
  return { code, lines: stdout.trimEnd().split("\n") };
}

const hits = (lines: readonly string[]) => lines.filter((line) => line.startsWith("hit "));
const pendingLines = (lines: readonly string[]) =>
  lines.filter((line) => line.startsWith("pending "));

// One repository holds a held directory with each kind of finding the rows name, the sidebar and
// the shell under pending entries (one file moved into a directory of its own inside the sidebar),
// and an inner entry inside the shell's.
const mixed: Tree = {
  ...base,
  ...pending({
    "nav.txt": [`${WEB}/features/sidebar/`],
    "tools.txt": [`${WEB}/features/shell/`],
    "inbox.txt": [`${WEB}/features/shell/ViewportAnchor.tsx`],
  }),
  [`${WEB}/features/probe/Padding.tsx`]: offScale("p-[13px]"),
  [`${WEB}/features/probe/HalfStep.tsx`]: offScale("gap-1.5"),
  [`${WEB}/features/probe/OffStep.tsx`]: offScale("p-5"),
  [`${WEB}/features/probe/OnScale.tsx`]: offScale("p-4 pl-indent"),
  [`${WEB}/features/probe/Reasoned.tsx`]:
    'export const Box = () => (\n  // design-allow spacing: the Inbox list keeps its structural minimum\n  <div className="p-[13px]" />\n);\n',
  [`${WEB}/features/probe/Unreasoned.tsx`]:
    'export const Box = () => (\n  // design-allow spacing:\n  <div className="p-[13px]" />\n);\n',
  [`${WEB}/features/probe/Probe.test.tsx`]: offScale("p-5"),
  [`${WEB}/features/sidebar/Sidebar.tsx`]: offScale("p-5"),
  [`${WEB}/features/sidebar/rows/Moved.tsx`]: offScale("gap-1.5"),
  [`${WEB}/features/shell/ViewportAnchor.tsx`]: offScale("p-5"),
  [`${WEB}/features/shell/Other.tsx`]: offScale("rounded-xl"),
};

let run: { code: number; lines: string[] } = { code: -1, lines: [] };
beforeAll(async () => {
  run = await census(committed(scratch, mixed));
}, rowLimit("short"));

test("a new off-scale padding in a held path fails naming its file, line and rule", () => {
  expect(run.code).toBe(1);
  expect(run.lines.filter((line) => line.startsWith("fix: "))).toHaveLength(1);
  expect(hits(run.lines)).toEqual(
    expect.arrayContaining([
      expect.stringMatching(
        new RegExp(`^hit ${WEB}/features/probe/Padding\\.tsx: line 2: spacing: p-\\[13px\\]: `)
      ),
    ])
  );
});

test("a new file in a new directory is held, and only the held findings fail", () => {
  expect([...new Set(hits(run.lines).map((line) => line.split(": line")[0]))].sort()).toEqual([
    `hit ${WEB}/features/probe/HalfStep.tsx`,
    `hit ${WEB}/features/probe/OffStep.tsx`,
    `hit ${WEB}/features/probe/Padding.tsx`,
    `hit ${WEB}/features/probe/Unreasoned.tsx`,
  ]);
});

test("gap-1.5 fails", () => {
  expect(hits(run.lines)).toEqual(
    expect.arrayContaining([
      expect.stringMatching(/^hit .*\/probe\/HalfStep\.tsx: line 2: spacing: gap-1\.5: /),
    ])
  );
});

test("p-5 fails", () => {
  expect(hits(run.lines)).toEqual(
    expect.arrayContaining([
      expect.stringMatching(/^hit .*\/probe\/OffStep\.tsx: line 2: spacing: p-5: /),
    ])
  );
});

test("p-4 and pl-indent pass, and a test file is not read", () => {
  expect(run.lines).toContain("files read: 12");
  expect(run.lines.filter((line) => /OnScale|Probe\.test/.test(line))).toEqual([]);
});

test("a reasoned mark passes", () => {
  expect(run.lines.filter((line) => line.includes("/probe/Reasoned.tsx"))).toEqual([]);
});

test("a mark with no reason fails, and silences nothing", () => {
  expect(
    hits(run.lines)
      .filter((line) => line.includes("Unreasoned.tsx"))
      .map((line) => / line (\d+): ([\w-]+): /.exec(line)?.slice(1).join(" "))
  ).toEqual(["2 design-allow", "3 spacing"]);
});

test("a finding under a pending entry is printed and does not fail", () => {
  expect(pendingLines(run.lines)).toContain(
    `pending ${WEB}/features/sidebar/ ${WEB}/features/sidebar/Sidebar.tsx: line 2: spacing: p-5`
  );
  expect(hits(run.lines).filter((line) => line.includes("/sidebar/"))).toEqual([]);
});

test("a moved file inside a pending directory passes", () => {
  expect(pendingLines(run.lines)).toContain(
    `pending ${WEB}/features/sidebar/ ${WEB}/features/sidebar/rows/Moved.tsx: line 2: spacing: gap-1.5`
  );
});

test("a path is pending while any entry covers it, and is printed under each", () => {
  const anchor = `${WEB}/features/shell/ViewportAnchor.tsx: line 2: spacing: p-5`;
  expect(pendingLines(run.lines)).toEqual(
    expect.arrayContaining([
      `pending ${WEB}/features/shell/ ${anchor}`,
      `pending ${WEB}/features/shell/ViewportAnchor.tsx ${anchor}`,
    ])
  );
});

test("the run prints each rule's count, each pending entry's count, the callers lists and the files it read", () => {
  expect(run.lines).toEqual(
    expect.arrayContaining([
      "callers of CardHeader: none",
      "callers of Row: none",
      "callers of Tooltip: none",
      "files read: 12",
      "count rule spacing: 7",
      "count rule radius: 1",
      "count rule design-allow: 1",
      "count rule layer: 0",
      `count pending nav.txt ${WEB}/features/sidebar/: 2`,
      `count pending tools.txt ${WEB}/features/shell/: 2`,
      `count pending inbox.txt ${WEB}/features/shell/ViewportAnchor.tsx: 1`,
    ])
  );
  const ruleCounts = run.lines.filter((line) => line.startsWith("count rule "));
  expect(ruleCounts.length).toBeGreaterThan(15);
});

test(
  "removing an outer entry leaves inner entries pending",
  async () => {
    const { "packages/dispatch/web/scripts/design-pending/tools.txt": _outer, ...inner } = mixed;
    const { code, lines } = await census(committed(scratch, inner));
    expect(code).toBe(1);
    expect(hits(lines)).toEqual(
      expect.arrayContaining([
        expect.stringMatching(/^hit .*\/shell\/Other\.tsx: line 2: radius: rounded-xl: /),
      ])
    );
    expect(hits(lines).filter((line) => line.includes("ViewportAnchor"))).toEqual([]);
    expect(pendingLines(lines)).toContain(
      `pending ${WEB}/features/shell/ViewportAnchor.tsx ${WEB}/features/shell/ViewportAnchor.tsx: line 2: spacing: p-5`
    );
  },
  rowLimit("short")
);

test(
  "--paths fails every finding under its prefixes, pending or not, and reads nothing else",
  async () => {
    const { code, lines } = await census(committed(scratch, mixed), [
      "--paths",
      `${WEB}/features/sidebar/`,
    ]);
    expect(code).toBe(1);
    expect(lines).toContain("files read: 2");
    expect(
      hits(lines)
        .map((line) => line.split(": line")[0])
        .sort()
    ).toEqual([
      `hit ${WEB}/features/sidebar/Sidebar.tsx`,
      `hit ${WEB}/features/sidebar/rows/Moved.tsx`,
    ]);
    expect(pendingLines(lines)).toEqual([]);
  },
  rowLimit("short")
);

test(
  "a tree with no finding passes with an empty pending directory, and zero files read is UNKNOWN and fails",
  async () => {
    const clean = await census(committed(scratch, base));
    expect(clean.code).toBe(0);
    expect(clean.lines.filter((line) => line.startsWith("fix: "))).toEqual([]);
    expect(clean.lines).toContain("files read: 2");
    const none = await census(committed(scratch, base), ["--paths", `${WEB}/features/none/`]);
    expect(none.code).toBe(1);
    expect(none.lines).toContain("UNKNOWN: group design read 0 files");
  },
  rowLimit("short", "short")
);

/** The repository's pending files: one for each task that owns entries, which only shrink. */
const PENDING_FILES = [
  "packages/dispatch/web/scripts/design-pending/cards.txt",
  "packages/dispatch/web/scripts/design-pending/editor.txt",
  "packages/dispatch/web/scripts/design-pending/inbox.txt",
  "packages/dispatch/web/scripts/design-pending/issue-page.txt",
  "packages/dispatch/web/scripts/design-pending/issue.txt",
  "packages/dispatch/web/scripts/design-pending/nav.txt",
  "packages/dispatch/web/scripts/design-pending/project.txt",
  "packages/dispatch/web/scripts/design-pending/retire.txt",
  "packages/dispatch/web/scripts/design-pending/settings.txt",
  "packages/dispatch/web/scripts/design-pending/tools.txt",
];

// An entry may name a file a planned pull request creates under a pending directory, so that the
// file stays pending once the directory's own entry goes; an entry outside the roots the group
// reads covers nothing.
test("the repository's pending list is its owners' files, each entry under a root the group reads", () => {
  const root = fileURLToPath(new URL("../../../..", import.meta.url));
  expect(
    readdirSync(join(root, PENDING))
      .map((name) => `${PENDING}/${name}`)
      .sort()
  ).toEqual(PENDING_FILES);
  const entries = PENDING_FILES.flatMap((file) =>
    readFileSync(join(root, file), "utf8")
      .split("\n")
      .filter((entry) => entry !== "")
      .map((entry) => ({ file, entry }))
  );
  expect(entries.length).toBeGreaterThan(PENDING_FILES.length);
  const roots = [
    "packages/dispatch/web/src/",
    "packages/proof-editor/src/",
    "packages/design/src/",
  ];
  expect(entries.filter(({ entry }) => !roots.some((prefix) => entry.startsWith(prefix)))).toEqual(
    []
  );
});
