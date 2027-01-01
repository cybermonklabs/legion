import { afterEach, describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { withoutGitVariables } from "../web/scripts/census/git";
import {
  entriesOf,
  type Files,
  judge,
  type RatchetEntry,
  type RatchetReader,
  type Read,
} from "../web/scripts/ratchets/ratchets";
import biomeIgnore from "../web/scripts/ratchets/readers/biome-ignore";
import biomeLimits from "../web/scripts/ratchets/readers/biome-limits";
import eslintSuppressions from "../web/scripts/ratchets/readers/eslint-suppressions";
import knownViolations from "../web/scripts/ratchets/readers/known-violations";

const COMMAND = join(import.meta.dir, "../web/scripts/ratchets/ratchets.ts");
const READERS = "packages/dispatch/web/scripts/ratchets/readers";
const RATCHETS = "packages/dispatch/web/scripts/ratchets/ratchets.ts";
const ENTRIES = "zz-entries.json";
const YOUNGER = "so this rule is younger than the base";

// A reader that gives the entries of zz-entries.json at the tree's root, or null where it has none.
const PROBE = `import { readFileSync } from "node:fs";
import { join } from "node:path";
export default {
  name: "zz-probe",
  async read(root) {
    try {
      return JSON.parse(readFileSync(join(root, "${ENTRIES}"), "utf8"));
    } catch (error) {
      if (error.code === "ENOENT") return null;
      throw error;
    }
  },
};
`;

const made: string[] = [];

afterEach(() => {
  for (const directory of made.splice(0)) rmSync(directory, { recursive: true, force: true });
});

function scratch(): string {
  const directory = mkdtempSync(join(tmpdir(), "ratchets-test-"));
  made.push(directory);
  return directory;
}

function write(root: string, files: Record<string, string>): void {
  for (const [path, text] of Object.entries(files)) {
    mkdirSync(dirname(join(root, path)), { recursive: true });
    writeFileSync(join(root, path), text);
  }
}

function git(root: string, ...args: string[]): string {
  const run = Bun.spawnSync(["git", ...args], { cwd: root, env: withoutGitVariables(process.env) });
  if (run.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${run.stderr.toString()}`);
  return run.stdout.toString().trim();
}

// A repository with one commit of files, the base, whose readers directory holds the probe and
// which holds the ratchets command; a file given as null is left out.
function repository(files: Record<string, string | null>): string {
  const root = scratch();
  const all = { [`${READERS}/zz-probe.ts`]: PROBE, [RATCHETS]: "// zz\n", ...files };
  for (const [path, text] of Object.entries(all)) {
    if (text !== null) write(root, { [path]: text });
  }
  git(root, "init", "-q");
  git(root, "add", "-A");
  git(root, "-c", "user.name=zz", "-c", "user.email=zz@example.com", "commit", "-qm", "base");
  return root;
}

const entries = (...list: object[]) => JSON.stringify(list);

function ratchets(root: string, args: string[], env: Record<string, string | undefined> = {}) {
  const environment = { ...withoutGitVariables(process.env), ...env };
  delete environment.LEGION_BASE_REQUIRED;
  for (const [key, value] of Object.entries(env)) {
    if (value === undefined) delete environment[key];
  }
  const run = Bun.spawnSync(["bun", COMMAND, ...args], { cwd: root, env: environment });
  return { status: run.exitCode, output: `${run.stdout.toString()}${run.stderr.toString()}` };
}

// Stages files in the head of root and runs the command against its commit.
function staged(root: string, files: Record<string, string>) {
  write(root, files);
  git(root, "add", "-A");
  return ratchets(root, ["--base", "HEAD"]);
}

describe("judge", () => {
  const ONE: RatchetEntry = { rule: "zz", owner: "INFRA-1", key: "a" };
  const NO_FILES: Files = { base: new Set(), head: new Set() };
  const read = (base: RatchetEntry[] | null, head: RatchetEntry[] | null): Read => ({
    name: "zz-probe",
    base,
    head,
  });

  test("the same entries print one row per rule and owner with both counts, and pass", () => {
    const list = [ONE, { ...ONE, key: "b" }, { ...ONE, owner: null }];
    const { status, lines } = judge([read(list, list)], [], NO_FILES);
    expect(status).toBe(0);
    expect(lines).toContain("| zz-probe | zz | INFRA-1 | 2 | 2 | same |");
    expect(lines).toContain("| zz-probe | zz | none | 1 | 1 | same |");
    expect(lines.at(-1)).toBe("ratchets: PASS, 2 rows of 1 reader, none above its base");
  });

  test("a count above its base fails and names the rule, move or no move", () => {
    for (const moves of [[], ["tools/moves/registry/zz"]]) {
      const { status, lines } = judge([read([ONE], [ONE, { ...ONE, key: "b" }])], moves, NO_FILES);
      expect(status).toBe(1);
      expect(lines).toContain(
        "fail (count above the base): zz-probe | zz | INFRA-1: base 1, head 2"
      );
    }
  });

  test("an entry with no equal at the base fails, unless a move applies", () => {
    const moved = read([ONE], [{ ...ONE, key: "b" }]);
    const still = judge([moved], [], NO_FILES);
    expect(still.status).toBe(1);
    expect(still.lines).toContain(
      "fail (entry with no equal at the base): zz-probe | zz | b: base 0, head 1"
    );
    expect(judge([moved], ["tools/moves/registry/zz"], NO_FILES).status).toBe(0);
  });

  describe("a file that moved", () => {
    const at = (file: string, rest = "zz reason", size?: number): RatchetEntry => ({
      ...ONE,
      key: `${file}:${rest}`,
      place: { files: [file], rest },
      size,
    });
    const edge = (from: string, to: string): RatchetEntry => ({
      ...ONE,
      key: `${from}>${to}`,
      place: { files: [from, to], rest: "" },
    });
    const files = (base: string[], head: string[]) => ({
      base: new Set(base),
      head: new Set(head),
    });
    const NO_EQUAL = "fail (entry with no equal at the base): zz-probe | zz | ";

    test("its entry passes at the new path, once for each entry of the old one", () => {
      const moved = files(["a/x.ts"], ["b/x.ts"]);
      expect(judge([read([at("a/x.ts")], [at("b/x.ts")])], [], moved).status).toBe(0);
      const spare = at("c/other.ts", "zz spare");
      const twice = judge(
        [read([at("a/x.ts"), spare], [at("b/x.ts"), at("b/x.ts")])],
        [],
        files(["a/x.ts", "c/other.ts"], ["b/x.ts"])
      );
      expect(twice.status).toBe(1);
      expect(twice.lines).toContain(`${NO_EQUAL}b/x.ts:zz reason: base 0, head 2`);
    });

    test("its entry passes at a new path with a new name", () => {
      const moved = files(["a/x.ts"], ["b/z.ts"]);
      expect(judge([read([at("a/x.ts")], [at("b/z.ts")])], [], moved).status).toBe(0);
    });

    test("one more entry at the new path fails", () => {
      const { status, lines } = judge(
        [read([at("a/x.ts")], [at("b/x.ts"), at("b/x.ts", "zz second")])],
        [],
        files(["a/x.ts"], ["b/x.ts"])
      );
      expect(status).toBe(1);
      expect(lines).toContain(`${NO_EQUAL}b/x.ts:zz second: base 0, head 1`);
      expect(lines).not.toContain(`${NO_EQUAL}b/x.ts:zz reason: base 0, head 1`);
    });

    test("an entry fails at a new path while its old file stands, where the rest of its key differs, or where the new path stood before", () => {
      const stays = files(["a/x.ts"], ["a/x.ts", "b/x.ts"]);
      expect(judge([read([at("a/x.ts")], [at("b/x.ts")])], [], stays).status).toBe(1);
      const gone = files(["a/x.ts"], ["b/x.ts"]);
      expect(judge([read([at("a/x.ts")], [at("b/x.ts", "zz other")])], [], gone).status).toBe(1);
      const stood = files(["a/x.ts", "b/x.ts"], ["b/x.ts"]);
      expect(judge([read([at("a/x.ts")], [at("b/x.ts")])], [], stood).status).toBe(1);
    });

    test("its size is held to the size at the old path", () => {
      const moved = files(["a/x.ts", "a/y.ts"], ["b/x.ts", "b/y.ts"]);
      const base = [at("a/x.ts", "", 400), at("a/y.ts", "", 600)];
      const same = read(base, [at("b/x.ts", "", 400), at("b/y.ts", "", 600)]);
      expect(judge([same], [], moved).status).toBe(0);
      const { status, lines } = judge(
        [read(base, [at("b/x.ts", "", 401), at("b/y.ts", "", 600)])],
        [],
        moved
      );
      expect(status).toBe(1);
      expect(lines).toContain(
        "moved files: 1 entry of zz-probe passes at a new path, since the old file is gone at the head"
      );
      expect(lines).toContain(
        "fail (size above the base): zz-probe | zz | b/x.ts:: base 400, head 401"
      );
    });

    test("an import passes where the importer, the target or both moved under their own names", () => {
      const base = ["a/x.ts", "a/y.ts"];
      for (const [from, to] of [
        ["b/x.ts", "a/y.ts"],
        ["a/x.ts", "b/y.ts"],
        ["b/x.ts", "c/y.ts"],
      ]) {
        const moved = read([edge("a/x.ts", "a/y.ts")], [edge(from, to)]);
        expect(judge([moved], [], files(base, [from, to])).status).toBe(0);
      }
    });

    test("an import fails where the file at the new path has another name or stood there before, or its other end differs", () => {
      const base = [edge("a/x.ts", "a/y.ts")];
      const renamed = read(base, [edge("b/z.ts", "a/y.ts")]);
      expect(judge([renamed], [], files(["a/x.ts", "a/y.ts"], ["b/z.ts", "a/y.ts"])).status).toBe(
        1
      );
      const stood = read(base, [edge("b/x.ts", "a/y.ts")]);
      expect(
        judge([stood], [], files(["a/x.ts", "a/y.ts", "b/x.ts"], ["b/x.ts", "a/y.ts"])).status
      ).toBe(1);
      const other = read(base, [edge("b/x.ts", "a/q.ts")]);
      const both = files(["a/x.ts", "a/y.ts", "a/q.ts"], ["b/x.ts", "a/y.ts", "a/q.ts"]);
      expect(judge([other], [], both).status).toBe(1);
      const named = read([edge("a/x.ts", "@zz/y")], [edge("b/x.ts", "@qq/y")]);
      expect(judge([named], [], files(["a/x.ts"], ["b/x.ts"])).status).toBe(1);
    });
  });

  test("a size above its base fails, and a smaller one passes", () => {
    const larger = judge([read([{ ...ONE, size: 400 }], [{ ...ONE, size: 401 }])], [], NO_FILES);
    expect(larger.status).toBe(1);
    expect(larger.lines).toContain(
      "fail (size above the base): zz-probe | zz | a: base 400, head 401"
    );
    expect(
      judge([read([{ ...ONE, size: 400 }], [{ ...ONE, size: 399 }])], [], NO_FILES).status
    ).toBe(0);
  });

  test("a reader that read nothing at the base prints new and passes; nothing at the head fails", () => {
    const fresh = judge([read(null, [ONE])], [], NO_FILES);
    expect(fresh.status).toBe(0);
    expect(fresh.lines).toContain("| zz-probe | zz | INFRA-1 | - | 1 | new |");
    const gone = judge([read([ONE], null)], [], NO_FILES);
    expect(gone.status).toBe(1);
    expect(gone.lines).toContain(
      "fail (reader read nothing at the head): zz-probe: base 1 entry, head null"
    );
  });

  test("0 rules is UNKNOWN, also where the head reads nothing and the base read an empty list", () => {
    for (const reads of [[read([], []), read(null, null)], [read([], null)]]) {
      const { status, lines } = judge(reads, [], NO_FILES);
      expect(status).toBe(2);
      expect(lines.at(-1)).toContain("UNKNOWN");
    }
  });

  test("entriesOf refuses one rule and key given twice while an entry of them has a size", async () => {
    const reader: RatchetReader = {
      name: "zz-probe",
      read: async () => [
        { ...ONE, key: "k", size: 400 },
        { ...ONE, key: "k", size: 500 },
      ],
    };
    await expect(entriesOf(reader, scratch(), "head")).rejects.toThrow(
      "the reader zz-probe gave 2 entries of the rule zz and the key k over the head"
    );
  });
});

describe("the ratchets command against a commit", () => {
  const ONE = { rule: "zz", owner: "INFRA-1", key: "a" };

  test("an unchanged head prints its rows and passes", () => {
    const { status, output } = ratchets(repository({ [ENTRIES]: entries(ONE) }), [
      "--base",
      "HEAD",
    ]);
    expect(status).toBe(0);
    expect(output).toContain("| zz-probe | zz | INFRA-1 | 1 | 1 | same |");
  });

  test("a staged growth fails and names the rule", () => {
    const root = repository({ [ENTRIES]: entries(ONE) });
    const { status, output } = staged(root, { [ENTRIES]: entries(ONE, { ...ONE, key: "b" }) });
    expect(status).toBe(1);
    expect(output).toContain("fail (count above the base): zz-probe | zz | INFRA-1");
  });

  test("a base with no ratchets command is older than the rule: it passes and says so, with a growth", () => {
    const grown = { [ENTRIES]: entries(ONE, { ...ONE, key: "b" }) };
    const older = staged(repository({ [ENTRIES]: entries(ONE), [RATCHETS]: null }), grown);
    expect(older.status).toBe(0);
    expect(older.output).toContain(
      `ratchets: PASS, compared no baseline: the base holds no ${RATCHETS}, ${YOUNGER}`
    );
    expect(older.output).not.toContain("fail (");
    const held = staged(repository({ [ENTRIES]: entries(ONE) }), grown);
    expect(held.status).toBe(1);
    expect(held.output).not.toContain(YOUNGER);
    expect(held.output).toContain(
      "fail (count above the base): zz-probe | zz | INFRA-1: base 1, head 2"
    );
  });

  test("a sparse checkout that leaves the command out still compares with a base commit that holds it", () => {
    const root = repository({ [ENTRIES]: entries(ONE) });
    git(root, "sparse-checkout", "set", "--no-cone", "/*", `!/${RATCHETS}`);
    const { status, output } = staged(root, { [ENTRIES]: entries(ONE, { ...ONE, key: "b" }) });
    expect(status).toBe(1);
    expect(output).not.toContain(YOUNGER);
    expect(output).toContain(
      "fail (count above the base): zz-probe | zz | INFRA-1: base 1, head 2"
    );
  });

  test("a staged registry directory is a move, so a new key passes", () => {
    const root = repository({ [ENTRIES]: entries(ONE) });
    const { status, output } = staged(root, {
      [ENTRIES]: entries({ ...ONE, key: "b" }),
      "tools/moves/registry/zz-probe/README.md": "zz\n",
    });
    expect(status).toBe(0);
    expect(output).toContain("move: applies, the head adds tools/moves/registry/zz-probe");
  });

  describe("with the reader of biome-ignore", () => {
    const WEB = "packages/dispatch/web/src";
    const READER = {
      [`${READERS}/zz-probe.ts`]: `export { default } from ${JSON.stringify(join(import.meta.dir, "../web/scripts/ratchets/readers/biome-ignore.ts"))};\n`,
    };
    const ignore = (rule: string) => `// biome-ignore ${rule}: zz reason\n`;
    const FILE = `${ignore("lint/style/noRestrictedImports")}export const zz = 1;\n`;

    function renamed(text: string) {
      const root = repository({ ...READER, [`${WEB}/features/zz/a.ts`]: FILE });
      git(root, "rm", "-q", `${WEB}/features/zz/a.ts`);
      return staged(root, { [`${WEB}/lib/a.ts`]: text });
    }

    const grown = (rule: string) =>
      staged(repository({ ...READER, [`${WEB}/a.ts`]: FILE }), {
        [`${WEB}/b.ts`]: `${ignore(rule)}export const zz = 2;\n`,
      });

    test("a file renamed with its directive passes, and says so", () => {
      const { status, output } = renamed(FILE);
      expect(output).toContain("moved files: 1 entry of biome-ignore passes at a new path");
      expect(status).toBe(0);
    });

    test("a directive of a file that is gone fails in a file that stood before", () => {
      const root = repository({
        ...READER,
        [`${WEB}/a.ts`]: FILE,
        [`${WEB}/b.ts`]: "export const zz = 2;\n",
      });
      git(root, "rm", "-q", `${WEB}/a.ts`);
      const { status, output } = staged(root, { [`${WEB}/b.ts`]: FILE });
      expect(status).toBe(1);
      expect(output).not.toContain("moved files:");
      expect(output).toContain(
        "fail (entry with no equal at the base): biome-ignore | lint/style/noRestrictedImports"
      );
    });

    test("a file renamed with one more directive fails", () => {
      const { status, output } = renamed(`${ignore("lint/suspicious/noDebugger")}${FILE}`);
      expect(status).toBe(1);
      expect(output).toContain(
        "fail (count above the base): biome-ignore | lint/suspicious/noDebugger"
      );
    });

    test("a new directive in a new file fails", () => {
      const refused = grown("lint/style/noRestrictedImports");
      expect(refused.status).toBe(1);
      expect(refused.output).toContain(
        "fail (count above the base): biome-ignore | lint/style/noRestrictedImports | none: base 1, head 2"
      );
    });

    test("a new directive of the design check's plugin in a new file passes", () => {
      expect(grown("lint/plugin/native-control").status).toBe(0);
    });
  });

  test("a bad command line or a ref that names no commit exits 2", () => {
    const root = repository({ [ENTRIES]: entries() });
    expect(ratchets(root, ["--base"]).status).toBe(2);
    expect(ratchets(root, ["HEAD"]).status).toBe(2);
    const missing = ratchets(root, ["--base", "zz-no-such-ref"]);
    expect(missing.status).toBe(2);
    expect(missing.output).toContain("--base zz-no-such-ref names no commit");
  });
});

describe("the ratchets command against a change base", () => {
  function changeBase(state: string, files?: Record<string, string>): string {
    const repository = scratch();
    writeFileSync(join(repository, "state"), `${state}\n`);
    if (files !== undefined) {
      const staging = join(repository, "files");
      write(staging, files);
      const tar = Bun.spawnSync(["tar", "-cf", join(repository, "files.tar"), "-C", staging, "."]);
      expect(tar.exitCode).toBe(0);
      rmSync(staging, { recursive: true });
    }
    return join(repository, "state");
  }

  test("state base: the head is compared with the files of files.tar", () => {
    const root = repository({ [ENTRIES]: entries({ rule: "zz", owner: null, key: "a" }) });
    const base = changeBase("base", { [ENTRIES]: entries(), [RATCHETS]: "// zz\n" });
    const { status, output } = ratchets(root, [], { RATCHETS_BASE_STATE: base, TEST_SRCDIR: "" });
    expect(status).toBe(1);
    expect(output).toContain("the change base snapshot");
    expect(output).not.toContain(YOUNGER);
    expect(output).toContain("fail (count above the base): zz-probe | zz | none: base 0, head 1");
  });

  test("state base with no ratchets command in files.tar: the base is older than the rule, so it passes", () => {
    const root = repository({ [ENTRIES]: entries({ rule: "zz", owner: null, key: "a" }) });
    const base = changeBase("base", { [ENTRIES]: entries() });
    const { status, output } = ratchets(root, [], { RATCHETS_BASE_STATE: base, TEST_SRCDIR: "" });
    expect(status).toBe(0);
    expect(output).toContain("the change base snapshot");
    expect(output).toContain(
      `ratchets: PASS, compared no baseline: the base holds no ${RATCHETS}, ${YOUNGER}`
    );
    expect(output).not.toContain("fail (");
  });

  test("state none compares no baseline and passes; state unset exits 2 and names LEGION_BASE_SHA", () => {
    const root = repository({ [ENTRIES]: entries() });
    const none = ratchets(root, [], { RATCHETS_BASE_STATE: changeBase("none"), TEST_SRCDIR: "" });
    expect(none.status).toBe(0);
    expect(none.output).toContain("compared no baseline");
    const unset = ratchets(root, [], { RATCHETS_BASE_STATE: changeBase("unset"), TEST_SRCDIR: "" });
    expect(unset.status).toBe(2);
    expect(unset.output).toContain("LEGION_BASE_SHA");
  });

  test("no --base and no RATCHETS_BASE_STATE prints the usage and exits 2", () => {
    const root = repository({ [ENTRIES]: entries() });
    const { status, output } = ratchets(root, [], { RATCHETS_BASE_STATE: undefined });
    expect(status).toBe(2);
    expect(output).toContain("usage: bun run ratchets -- --base <ref>");
  });
});

describe("the readers", () => {
  test("known-violations: an entry per known breach, with its owner; null where neither list exists", async () => {
    const root = scratch();
    expect(await knownViolations.read(root)).toBeNull();
    write(root, {
      ".dependency-cruiser-known-violations.json": JSON.stringify([
        { rule: "no-circular", from: "a.ts", to: "b.ts", owner: "INFRA-1" },
      ]),
      ".dependency-cruiser-known-feature-cycles.json": JSON.stringify([
        { rule: "feature-cycle", from: "x", to: "y" },
      ]),
    });
    expect(await knownViolations.read(root)).toEqual([
      {
        rule: "no-circular",
        owner: "INFRA-1",
        key: "no-circular\ta.ts\tb.ts",
        place: { files: ["a.ts", "b.ts"], rest: "" },
      },
      {
        rule: "feature-cycle",
        owner: null,
        key: "feature-cycle\tx\ty",
        place: { files: ["x", "y"], rest: "" },
      },
    ]);
  });

  test("biome-limits: each list under lint/biome-limits/, a file length with its ceiling as the size, a count as that many entries; null where absent", async () => {
    const root = scratch();
    expect(await biomeLimits.read(root)).toBeNull();
    write(root, { "lint/biome-limits/README.md": "no list\n" });
    expect(await biomeLimits.read(root)).toBeNull();
    write(root, {
      "lint/biome-limits/dispatch-web.json": JSON.stringify({
        "a.ts": {
          "style/noExcessiveLinesPerFile": { count: 1, lines: 512 },
          "complexity/noExcessiveCognitiveComplexity": { count: 2 },
        },
      }),
      "lint/biome-limits/other.json": JSON.stringify({
        "a.ts": { "style/noExcessiveLinesPerFile": { count: 1, lines: 600 } },
      }),
    });
    const list = "lint/biome-limits/dispatch-web.json";
    const web = `${list}:a.ts`;
    const place = (rest: string) => ({ files: ["a.ts"], rest });
    expect(await biomeLimits.read(root)).toEqual([
      {
        rule: "style/noExcessiveLinesPerFile",
        owner: null,
        key: web,
        place: place(list),
        size: 512,
      },
      {
        rule: "complexity/noExcessiveCognitiveComplexity",
        owner: null,
        key: `${web}#1`,
        place: place(`${list}#1`),
      },
      {
        rule: "complexity/noExcessiveCognitiveComplexity",
        owner: null,
        key: `${web}#2`,
        place: place(`${list}#2`),
      },
      {
        rule: "style/noExcessiveLinesPerFile",
        owner: null,
        key: "lint/biome-limits/other.json:a.ts",
        place: place("lint/biome-limits/other.json"),
        size: 600,
      },
    ]);
  });

  test("eslint-suppressions: each breach with the owner of its rule and file; null where absent", async () => {
    const root = scratch();
    expect(await eslintSuppressions.read(root)).toBeNull();
    const src = "packages/dispatch/web/src";
    write(root, {
      "packages/dispatch/eslint-suppressions.json": JSON.stringify({
        [`${src}/features/issue-page/Page.tsx`]: { "react-hooks/refs": { count: 1 } },
        [`${src}/features/issue-page/Page.test.tsx`]: { "react-hooks/refs": { count: 1 } },
        [`${src}/features/doc/ProofDocument.tsx`]: {
          "@typescript-eslint/switch-exhaustiveness-check": { count: 1 },
        },
        [`${src}/lib/a.ts`]: {
          "react-hooks/rules-of-hooks": { count: 1 },
          "no-console": { count: 1 },
        },
      }),
    });
    const owners = (await eslintSuppressions.read(root))?.map(({ key, owner }) => [key, owner]);
    expect(owners).toEqual([
      [`${src}/features/issue-page/Page.tsx::react-hooks/refs#1`, "INFRA-7106"],
      [`${src}/features/issue-page/Page.test.tsx::react-hooks/refs#1`, "INFRA-7736"],
      [
        `${src}/features/doc/ProofDocument.tsx::@typescript-eslint/switch-exhaustiveness-check#1`,
        "INFRA-7133",
      ],
      [`${src}/lib/a.ts::react-hooks/rules-of-hooks#1`, "INFRA-7736"],
      [`${src}/lib/a.ts::no-console#1`, null],
    ]);
  });

  test("biome-ignore: each rule of each directive in a file Biome reads, keyed by file, rule and reason", async () => {
    const root = scratch();
    expect(await biomeIgnore.read(root)).toBeNull();
    write(root, {
      "packages/dispatch/web/src/a.tsx": [
        "// biome-ignore lint/style/noRestrictedImports: zz reason",
        'import { fireEvent } from "@testing-library/react";',
        "// biome-ignore lint/correctness/useExhaustiveDependencies lint/a11y/noAutofocus: two",
        "",
      ].join("\n"),
      "packages/dispatch/web/src/b.css": [
        "/* biome-ignore lint/style/noDescendingSpecificity: css */",
        'a::after { content: "biome-ignore lint/complexity/noImportantStyles: string data"; }',
        "b::after { content: '/* biome-ignore lint/complexity/noImportantStyles: quoted */'; }",
        "",
      ].join("\n"),
      "packages/dispatch/web/src/c.json":
        '{ "zz": "/* biome-ignore lint/style/noRestrictedImports: string data */" }\n',
      "packages/dispatch/web/src/d.html": [
        '<img title="/* biome-ignore lint/a11y/useAltText: attribute data */" src="a.png">',
        "<!-- biome-ignore lint/a11y/useAltText: html -->",
        '<img src="b.png">',
        "",
      ].join("\n"),
      "packages/dispatch/notes.md": "biome-ignore lint/style/noRestrictedImports: not read\n",
    });
    const read = await biomeIgnore.read(root);
    expect(read?.map(({ rule, owner }) => [rule, owner])).toEqual([
      ["lint/style/noRestrictedImports", null],
      ["lint/correctness/useExhaustiveDependencies", "INFRA-7736"],
      ["lint/a11y/noAutofocus", null],
      ["lint/style/noDescendingSpecificity", null],
      ["lint/a11y/useAltText", null],
    ]);
    expect(read?.[0]?.place).toEqual({
      files: ["packages/dispatch/web/src/a.tsx"],
      rest: "zz reason",
    });
    expect(read?.[0]?.key).toBe(
      JSON.stringify([
        "packages/dispatch/web/src/a.tsx",
        "lint/style/noRestrictedImports",
        "zz reason",
      ])
    );
  });

  test("biome-ignore: an HTML script of a JavaScript type is JavaScript, a style is CSS, other content holds no comment", async () => {
    const root = scratch();
    write(root, {
      "packages/dispatch/web/src/e.html": [
        '<script>const sample = "<tag"; const zz = "// biome-ignore lint/suspicious/noDebugger: string data";</script>',
        "<!-- biome-ignore lint/a11y/useAltText: after a script -->",
        '<img src="c.png">',
        '<script type="module">',
        "// biome-ignore lint/suspicious/noDebugger: script line",
        "debugger;",
        "</script>",
        '<script>const other = "</scripture";</script >',
        "<!-- biome-ignore lint/a11y/useAltText: after scripture -->",
        '<img src="d.png">',
        '<script>const nbsp = "</script\u00a0x";</script>',
        "<!-- biome-ignore lint/a11y/useAltText: after a space that is not ASCII -->",
        '<img src="e.png">',
        '<script>const longS = "</\u017fcript x";</script>',
        "<!-- biome-ignore lint/a11y/useAltText: after a long s -->",
        '<img src="f.png">',
        '<script TYPE="Application/JavaScript">',
        "// biome-ignore lint/suspicious/noDebugger: javascript type",
        "debugger;",
        "</script>",
        '<script type="text/plain">',
        "// biome-ignore lint/suspicious/noDebugger: plain text",
        "debugger;",
        "</script>",
        '<script type="application/json">',
        "// biome-ignore lint/suspicious/noDuplicateObjectKeys: json",
        '{ "a": 1, "a": 2 }',
        "</script>",
        "<STYLE>",
        'a::after { content: "/* biome-ignore lint/complexity/noImportantStyles: css string */"; }',
        "/* biome-ignore lint/suspicious/noDuplicateProperties: style block */",
        "a { color: red; color: blue; }",
        "</STYLE>",
        '<style lang="scss">',
        "/* biome-ignore lint/suspicious/noDuplicateProperties: scss */",
        "</style>",
        "<textarea><!-- biome-ignore lint/a11y/useAltText: textarea text --></textarea>",
        "",
      ].join("\n"),
    });
    expect((await biomeIgnore.read(root))?.map(({ key }) => JSON.parse(key).slice(1))).toEqual([
      ["lint/a11y/useAltText", "after a script"],
      ["lint/suspicious/noDebugger", "script line"],
      ["lint/a11y/useAltText", "after scripture"],
      ["lint/a11y/useAltText", "after a space that is not ASCII"],
      ["lint/a11y/useAltText", "after a long s"],
      ["lint/suspicious/noDebugger", "javascript type"],
      ["lint/suspicious/noDuplicateProperties", "style block"],
    ]);
  });

  test("biome-ignore leaves out a plugin's rule of a plain directive, and counts it in biome-ignore-all and biome-ignore-start", async () => {
    const root = scratch();
    write(root, {
      "packages/dispatch/web/src/a.ts": [
        "// biome-ignore lint/plugin: zz every plugin",
        "// biome-ignore lint/plugin/native-control lint/a11y/noAutofocus: zz two",
        "// biome-ignore-all lint/plugin: zz all",
        "// biome-ignore-start lint/plugin/literal-style: zz start",
        "export const zz = 1;",
        "",
      ].join("\n"),
    });
    expect((await biomeIgnore.read(root))?.map(({ rule }) => rule)).toEqual([
      "lint/a11y/noAutofocus",
      "lint/plugin",
      "lint/plugin/literal-style",
    ]);
  });

  test("biome-ignore refuses a rule part that holds ( and names the file, the line and the directive", async () => {
    const root = scratch();
    write(root, {
      "packages/dispatch/web/src/a.test.ts": [
        "export const zz = 1;",
        '// biome-ignore lint/correctness/useExhaustiveDependencies(options["a:b"]) format: keep',
        "",
      ].join("\n"),
    });
    expect(biomeIgnore.read(root)).rejects.toThrow(
      'packages/dispatch/web/src/a.test.ts:2: the directive biome-ignore lint/correctness/useExhaustiveDependencies(options["a'
    );
  });
});
