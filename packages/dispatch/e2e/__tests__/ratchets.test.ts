/** The `ratchets` command, `web/scripts/ratchets/ratchets.ts` (INFRA-7726's R5 and its D9), over
 *  fixture repositories and fixture readers.
 *
 *  Each row makes a repository of its own (`ratchet-repository.ts`) whose base commit holds
 *  fixture readers. Each reader gives the list that a JSON file of the tree it is given holds,
 *  `entries/<name>.json`, or null where that tree holds no such file. The row then changes that
 *  file in the working tree, the head, so one reader gives the base's entries over the base tree
 *  and the head's over the head, and runs the command with `--base` at the base commit. A move is
 *  a new directory under `tools/moves/registry/` that git tracks, which the row stages. Each row
 *  reads what a user of the command reads: its exit status, its table, its failure lines and its
 *  summary.
 */

import { expect, test } from "bun:test";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import type { RatchetEntry } from "../../web/scripts/ratchets/ratchets";
import { rowLimit } from "./bounded-subprocess";
import {
  type Files,
  failuresOf,
  ratchetRepository,
  readersDirectory,
  tableOf,
} from "./ratchet-repository";

const scratch = temporaryDirectories("ratchets");

/** The file of a move's new directory, that move, and a move whose directory the base holds. */
const movePath = "tools/moves/registry/zz-probe/README.md";
const move = { [movePath]: "A move.\n" };
const heldMove = { "tools/moves/registry/held/README.md": "A move the base holds.\n" };

/** A reader named `name`, which gives `entries/<name>.json` of the tree it reads, or null where
 *  that tree holds no such file. */
function reader(name: string): Files {
  const text = [
    'import { readFile } from "node:fs/promises";',
    'import { join } from "node:path";',
    "export default {",
    `  name: ${JSON.stringify(name)},`,
    "  async read(treeRoot) {",
    "    try {",
    `      return JSON.parse(await readFile(join(treeRoot, "entries", "${name}.json"), "utf8"));`,
    "    } catch (error) {",
    '      if (error.code === "ENOENT") return null;',
    "      throw error;",
    "    }",
    "  },",
    "};",
    "",
  ].join("\n");
  return { [`${readersDirectory}/${name}.ts`]: text };
}

/** The file the reader `name` reads, holding `entries`, or removed where they are null. */
function entries(name: string, list: readonly RatchetEntry[] | null): Files {
  return { [`entries/${name}.json`]: list === null ? null : `${JSON.stringify(list, null, 2)}\n` };
}

/** Entries of one rule, `r`: each is `owner/key`, or `owner/key/size`. */
function of(...texts: string[]): RatchetEntry[] {
  return texts.map((text) => {
    const [owner, key, size] = text.split("/");
    return {
      rule: "r",
      owner: owner === "none" ? null : owner,
      key,
      ...(size === undefined ? {} : { size: Number(size) }),
    };
  });
}

/** A repository whose base holds the reader `counts` and its entries `base`. */
function countsRepository(base: readonly RatchetEntry[] | null) {
  return ratchetRepository(import.meta.url, scratch, {
    ...reader("counts"),
    ...entries("counts", base),
    ...heldMove,
  });
}

test(
  "no reader file at all prints UNKNOWN and exits 2, and so does a reader that reads nothing at either side",
  async () => {
    const repository = await ratchetRepository(import.meta.url, scratch, { "README.md": "A.\n" });
    const noReader = await repository.ratchets();
    repository.write(reader("counts"));
    const nothingRead = await repository.ratchets();
    expect({
      noReader: [noReader.code, noReader.stdout.includes("ratchets: UNKNOWN, no reader file in")],
      nothingRead: [nothingRead.code, nothingRead.stdout.split("\n").at(-2)],
    }).toEqual({
      noReader: [2, true],
      nothingRead: [2, "ratchets: UNKNOWN, the 1 reader read 0 rules at the head and at the base"],
    });
  },
  rowLimit("short", "short", "short")
);

test(
  "a count above its base fails naming its reader, rule and owner, and still fails with a staged new registry directory",
  async () => {
    const repository = await countsRepository(of("A/k1", "A/k2"));
    repository.write(entries("counts", of("A/k1", "A/k2", "A/k3")));
    const outsideMove = await repository.ratchets();
    repository.write(move);
    await repository.git("add", movePath);
    const onMove = await repository.ratchets();
    const count = "fail (count above the base): counts | r | A: base 2, head 3";
    expect([outsideMove, onMove].map((run) => [run.code, tableOf(run.stdout)])).toEqual([
      [1, [["counts", "r", "A", "2", "3", "more"]]],
      [1, [["counts", "r", "A", "2", "3", "more"]]],
    ]);
    expect([failuresOf(outsideMove.stdout), failuresOf(onMove.stdout)]).toEqual([
      [count, "fail (entry with no equal at the base): counts | r | k3: base 0, head 1"],
      [count],
    ]);
  },
  rowLimit("short", "short", "short", "short")
);

test(
  "a count is per owner: one rule owned A, A, B at the base and A, B, B at the head fails naming B",
  async () => {
    const repository = await countsRepository(of("A/k1", "A/k2", "B/k3"));
    repository.write(entries("counts", of("A/k1", "B/k2", "B/k3")));
    const run = await repository.ratchets();
    expect([run.code, tableOf(run.stdout), failuresOf(run.stdout)]).toEqual([
      1,
      [
        ["counts", "r", "A", "2", "1", "fewer"],
        ["counts", "r", "B", "1", "2", "more"],
      ],
      ["fail (count above the base): counts | r | B: base 1, head 2"],
    ]);
  },
  rowLimit("short", "short")
);

test(
  "an entry replaced by another at an equal count fails naming the key, and passes only with a staged new registry directory",
  async () => {
    const repository = await countsRepository(of("A/k1", "A/k2"));
    repository.write(entries("counts", of("A/k1", "A/k3")));
    const outsideMove = await repository.ratchets();
    // A new file in a directory the base holds is no move, and neither is an untracked one.
    repository.write({ "tools/moves/registry/held/NOTES.md": "More.\n", ...move });
    await repository.git("add", "tools/moves/registry/held/NOTES.md");
    const untracked = await repository.ratchets();
    await repository.git("add", movePath);
    const onMove = await repository.ratchets();
    const noEqual = "fail (entry with no equal at the base): counts | r | k3: base 0, head 1";
    expect(
      [outsideMove, untracked, onMove].map((run) => [
        run.code,
        run.stdout.split("\n").find((line) => line.startsWith("move: ")),
        failuresOf(run.stdout),
      ])
    ).toEqual([
      [
        1,
        "move: does not apply, the head adds no directory under tools/moves/registry/",
        [noEqual],
      ],
      [
        1,
        "move: does not apply, the head adds no directory under tools/moves/registry/",
        [noEqual],
      ],
      [
        0,
        "move: applies, the head adds tools/moves/registry/zz-probe, so an entry with no equal at the base passes",
        [],
      ],
    ]);
    expect(tableOf(onMove.stdout)).toEqual([["counts", "r", "A", "2", "2", "same"]]);
  },
  rowLimit("short", "short", "short", "short", "short", "short")
);

test(
  "a size above its base fails, also with a staged new registry directory, and an equal or smaller size passes",
  async () => {
    const repository = await countsRepository(of("none/a/400"));
    repository.write(entries("counts", of("none/a/401")));
    const raised = await repository.ratchets();
    repository.write(move);
    await repository.git("add", movePath);
    const raisedOnMove = await repository.ratchets();
    repository.write(entries("counts", of("none/a/400")));
    const equal = await repository.ratchets();
    repository.write(entries("counts", of("none/a/399")));
    const lowered = await repository.ratchets();
    const larger = "fail (size above the base): counts | r | a: base 400, head 401";
    expect(
      [raised, raisedOnMove, equal, lowered].map((run) => [run.code, failuresOf(run.stdout)])
    ).toEqual([
      [1, [larger]],
      [1, [larger]],
      [0, []],
      [0, []],
    ]);
    expect(tableOf(lowered.stdout)).toEqual([["counts", "r", "none", "1", "1", "same"]]);
  },
  rowLimit("short", "short", "short", "short", "short", "short")
);

test(
  "a size is per key: a at 400 and b at 500 at the base, a at 401 and b at 499 at the head, fails naming a",
  async () => {
    const repository = await countsRepository(of("none/a/400", "none/b/500"));
    repository.write(entries("counts", of("none/a/401", "none/b/499")));
    const run = await repository.ratchets();
    expect([run.code, failuresOf(run.stdout)]).toEqual([
      1,
      ["fail (size above the base): counts | r | a: base 400, head 401"],
    ]);
  },
  rowLimit("short", "short")
);

test(
  "one rule and key twice with a size exits 2 naming the reader, side, rule and key, at the head and at the base, and twice with no size counts as two entries",
  async () => {
    const repository = await countsRepository(of("none/a", "none/a"));
    const unsized = await repository.ratchets();
    repository.write(entries("counts", of("none/a", "none/a", "none/a")));
    const unsizedAbove = await repository.ratchets();
    repository.write(entries("counts", of("none/a/400", "none/a/500")));
    const atHead = await repository.ratchets();
    const sizedBase = await countsRepository(of("none/a/400", "none/a/400"));
    sizedBase.write(entries("counts", of("none/a/400")));
    const atBase = await sizedBase.ratchets();
    expect(
      [unsized, unsizedAbove].map((run) => [run.code, tableOf(run.stdout), failuresOf(run.stdout)])
    ).toEqual([
      [0, [["counts", "r", "none", "2", "2", "same"]], []],
      [
        1,
        [["counts", "r", "none", "2", "3", "more"]],
        [
          "fail (count above the base): counts | r | none: base 2, head 3",
          "fail (entry with no equal at the base): counts | r | a: base 2, head 3",
        ],
      ],
    ]);
    const twice = (side: string) =>
      `ratchets: the reader counts gave 2 entries of the rule r and the key a over the ${side}, and a rule and key with a size may have only one`;
    expect(
      [atHead, atBase].map((run) => [run.code, tableOf(run.stdout), run.output.split("\n").at(-2)])
    ).toEqual([
      [2, [], twice("head")],
      [2, [], twice("base")],
    ]);
  },
  rowLimit("short", "short", "short", "short", "short", "short")
);

test(
  "a reader that gives null at the base prints its rows new and passes",
  async () => {
    const repository = await countsRepository(null);
    repository.write(entries("counts", of("A/k1", "none/k2/900")));
    const run = await repository.ratchets();
    expect([run.code, tableOf(run.stdout), failuresOf(run.stdout)]).toEqual([
      0,
      [
        ["counts", "r", "A", "-", "1", "new"],
        ["counts", "r", "none", "-", "1", "new"],
      ],
      [],
    ]);
  },
  rowLimit("short", "short")
);

test(
  "a reader that gives null at the head after a list at the base fails naming the reader, an empty list included",
  async () => {
    const repository = await ratchetRepository(import.meta.url, scratch, {
      ...reader("one"),
      ...entries("one", of("A/k1")),
      ...reader("two"),
      ...entries("two", []),
    });
    repository.write({ ...entries("one", null), ...entries("two", null) });
    const run = await repository.ratchets();
    expect([run.code, tableOf(run.stdout), failuresOf(run.stdout)]).toEqual([
      1,
      [["one", "r", "A", "1", "0", "fewer"]],
      [
        "fail (reader read nothing at the head): one: base 1 entry, head null",
        "fail (reader read nothing at the head): two: base 0 entries, head null",
      ],
    ]);
  },
  rowLimit("short", "short")
);

test(
  "a row only the base has prints head 0 and passes",
  async () => {
    const repository = await countsRepository([
      ...of("A/k1"),
      { rule: "q", owner: "B", key: "k2" },
    ]);
    repository.write(entries("counts", of("A/k1")));
    const run = await repository.ratchets();
    expect([run.code, tableOf(run.stdout), run.stdout.split("\n").at(-2)]).toEqual([
      0,
      [
        ["counts", "q", "B", "1", "0", "fewer"],
        ["counts", "r", "A", "1", "1", "same"],
      ],
      "ratchets: PASS, 2 rows of 1 reader, none above its base",
    ]);
  },
  rowLimit("short", "short")
);

test(
  "a missing --base, an unknown flag and a flag with no value print the usage, and an unknown ref is named, each exiting 2",
  async () => {
    const repository = await countsRepository(of("A/k1"));
    const runs = [[], ["--bass", repository.base], ["--base"], ["--base", "no-such-ref"]];
    const outputs: [number, string][] = [];
    for (const args of runs) {
      const run = await repository.ratchets(args);
      outputs.push([run.code, run.output]);
    }
    const usage = "usage: bun run ratchets -- --base <ref>\n";
    expect(outputs).toEqual([
      [2, usage],
      [2, usage],
      [2, usage],
      [2, "ratchets: --base no-such-ref names no commit\n"],
    ]);
  },
  rowLimit("short", "short", "short", "short", "short")
);

test(
  "a reader file that default-exports no reader, and a reader that throws, each exit 2 naming it",
  async () => {
    const repository = await countsRepository(of("A/k1"));
    const file = `${repository.root}/${readersDirectory}/broken.ts`;
    repository.write({ [`${readersDirectory}/broken.ts`]: 'export default { name: "broken" };\n' });
    const noReader = await repository.ratchets();
    repository.write({
      [`${readersDirectory}/broken.ts`]:
        'export default { name: "broken", async read() { throw new Error("no tree for me"); } };\n',
    });
    const throws = await repository.ratchets();
    expect([noReader, throws].map((run) => [run.code, run.output.split("\n").at(-2)])).toEqual([
      [2, `ratchets: ${file} default-exports no reader: { name: string, read: function }`],
      [2, "ratchets: the reader broken threw over the head: no tree for me"],
    ]);
  },
  rowLimit("short", "short", "short")
);

test(
  "the base tree is under TMPDIR and gone, and git lists the repository's worktree alone, after a pass and after a failure",
  async () => {
    const repository = await countsRepository(of("A/k1"));
    const runs = [];
    const listings = [];
    for (const head of [of("A/k1"), of("A/k1", "A/k2")]) {
      repository.write(entries("counts", head));
      runs.push(await repository.ratchets());
      listings.push(await repository.git("worktree", "list", "--porcelain"));
    }
    const tree = `${repository.temporary}/ratchets-base-`;
    expect({
      codes: runs.map((run) => run.code),
      underTemporary: runs.map((run) =>
        /checked out at (.+)$/m.exec(run.stdout)?.[1]?.startsWith(tree)
      ),
      left: runs.map((run) => run.left),
      worktrees: listings.map((listing) =>
        listing.split("\n").filter((line) => line.startsWith("worktree "))
      ),
    }).toEqual({
      codes: [0, 1],
      underTemporary: [true, true],
      left: [[], []],
      worktrees: [[`worktree ${repository.root}`], [`worktree ${repository.root}`]],
    });
  },
  rowLimit("short", "short", "short", "short", "short")
);

test(
  "an empty readers directory in the working repository prints UNKNOWN",
  async () => {
    const marker = `${readersDirectory}/README.md`;
    const repository = await ratchetRepository(import.meta.url, scratch, { [marker]: "Empty.\n" });
    repository.write({ [marker]: null });
    const run = await repository.ratchets();
    expect([run.code, run.stdout.split("\n").at(-2)]).toEqual([
      2,
      `ratchets: UNKNOWN, no reader file in ${repository.root}/${readersDirectory}`,
    ]);
  },
  rowLimit("short", "short")
);

test(
  "the head reader reads the root it receives and no readers from the command's checkout run",
  async () => {
    const repository = await ratchetRepository(import.meta.url, scratch, {
      ...reader("only-fixture"),
      ...entries("only-fixture", of("A/k")),
    });
    repository.write(entries("only-fixture", []));
    const run = await repository.ratchets();
    expect([
      run.code,
      tableOf(run.stdout),
      run.stdout.split("\n").find((line) => line.startsWith("readers:")),
    ]).toEqual([0, [["only-fixture", "r", "A", "1", "0", "fewer"]], "readers: only-fixture"]);
  },
  rowLimit("short", "short")
);

test(
  "a reader added at the head still compares its input against the base",
  async () => {
    const repository = await ratchetRepository(
      import.meta.url,
      scratch,
      entries("new-code", of("A/k"))
    );
    repository.write({ ...reader("new-code"), ...entries("new-code", of("A/k", "A/added")) });
    const run = await repository.ratchets();
    expect([run.code, tableOf(run.stdout), failuresOf(run.stdout)]).toEqual([
      1,
      [["new-code", "r", "A", "1", "2", "more"]],
      [
        "fail (count above the base): new-code | r | A: base 1, head 2",
        "fail (entry with no equal at the base): new-code | r | added: base 0, head 1",
      ],
    ]);
  },
  rowLimit("short", "short")
);

test(
  "a second copy of an unsized key needs another equal at the base except on a move",
  async () => {
    const repository = await countsRepository(of("A/A", "A/B"));
    repository.write(entries("counts", of("A/A", "A/A")));
    const plain = await repository.ratchets();
    repository.write(move);
    await repository.git("add", movePath);
    const moved = await repository.ratchets();
    const row = [["counts", "r", "A", "2", "2", "same"]];
    expect(
      [plain, moved].map((run) => [run.code, tableOf(run.stdout), failuresOf(run.stdout)])
    ).toEqual([
      [1, row, ["fail (entry with no equal at the base): counts | r | A: base 1, head 2"]],
      [0, row, []],
    ]);
  },
  rowLimit("short", "short", "short", "short")
);

test(
  "a move does not allow a count to grow for one owner or a size to grow for one key",
  async () => {
    const repository = await countsRepository(of("A/k1/400", "A/k2/500", "B/k3/300"));
    repository.write({ ...entries("counts", of("A/k1/401", "B/k2/499", "B/k3/300")), ...move });
    await repository.git("add", movePath);
    const run = await repository.ratchets();
    expect([run.code, tableOf(run.stdout), failuresOf(run.stdout)]).toEqual([
      1,
      [
        ["counts", "r", "A", "2", "1", "fewer"],
        ["counts", "r", "B", "1", "2", "more"],
      ],
      [
        "fail (count above the base): counts | r | B: base 1, head 2",
        "fail (size above the base): counts | r | k1: base 400, head 401",
      ],
    ]);
  },
  rowLimit("short", "short", "short")
);

const sized = of("A/a/400", "A/a/500");
const mixed = of("A/a", "A/a/400");
const single = of("A/a");
const duplicateSizeCases = [
  ["both sides repeat sizes", sized, of("A/a/401", "A/a/500"), "head"],
  ["base alone mixes sized and unsized", mixed, single, "base"],
  ["head alone mixes sized and unsized", single, mixed, "head"],
  ["head repeats sizes, base is null", null, sized, "head"],
  ["base repeats sizes, head is null", sized, null, "base"],
  ["head mixes sized and unsized, base is null", null, mixed, "head"],
  ["base mixes sized and unsized, head is null", mixed, null, "base"],
] as const;

for (const [name, base, head, side] of duplicateSizeCases) {
  test(
    `a repeated sized key is refused on and off a move: ${name}`,
    async () => {
      const repository = await countsRepository(base);
      repository.write(entries("counts", head));
      const plain = await repository.ratchets();
      repository.write(move);
      await repository.git("add", movePath);
      const moved = await repository.ratchets();
      const error = `ratchets: the reader counts gave 2 entries of the rule r and the key a over the ${side}, and a rule and key with a size may have only one`;
      expect(
        [plain, moved].map((run) => [run.code, tableOf(run.stdout), run.output.split("\n").at(-2)])
      ).toEqual([
        [2, [], error],
        [2, [], error],
      ]);
    },
    rowLimit("short", "short", "short", "short")
  );
}

const violations = ".dependency-cruiser-known-violations.json";
const cycles = ".dependency-cruiser-known-feature-cycles.json";
const baselineOwner = "INFRA-123";

function violation(from: string, to: string) {
  return {
    type: "cycle",
    from,
    to,
    unresolvedTo: to,
    dependencyTypes: ["local", "import"],
    rule: { name: "no-circular", severity: "error" },
    cycle: [to, from].map((name) => ({ name, dependencyTypes: ["local", "import"] })),
    owner: baselineOwner,
  };
}

async function knownRepository(files: Files) {
  const actualReader = new URL(
    "../../web/scripts/ratchets/readers/known-violations.ts",
    import.meta.url
  );
  const knownFiles = new URL("../../web/scripts/known-files.ts", import.meta.url);
  return ratchetRepository(import.meta.url, scratch, {
    [`${readersDirectory}/known-violations.ts`]: await Bun.file(actualReader).text(),
    "packages/dispatch/web/scripts/known-files.ts": await Bun.file(knownFiles).text(),
    ...files,
  });
}

for (const present of [true, false]) {
  test(
    `the real known reader compares an empty baseline and introduces an absent one (${present ? "empty" : "absent"})`,
    async () => {
      const repository = await knownRepository(
        present ? { [violations]: "[]", [cycles]: "[]" } : {}
      );
      repository.write({ [violations]: JSON.stringify([violation("a.ts", "b.ts")]) });
      const plain = await repository.ratchets();
      repository.write(move);
      await repository.git("add", movePath);
      const moved = await repository.ratchets();
      const row = [
        "known-violations",
        "no-circular",
        baselineOwner,
        present ? "0" : "-",
        "1",
        present ? "more" : "new",
      ];
      expect([plain, moved].map((run) => [run.code, tableOf(run.stdout)])).toEqual([
        [present ? 1 : 0, [row]],
        [present ? 1 : 0, [row]],
      ]);
      expect(failuresOf(moved.stdout)).toEqual(
        present
          ? [
              `fail (count above the base): known-violations | no-circular | ${baselineOwner}: base 0, head 1`,
            ]
          : []
      );
    },
    rowLimit("short", "short", "short", "short")
  );
}

const singleFileBaselines = [
  [violations, "no-circular", violation("a.ts", "b.ts"), violation("c.ts", "d.ts")],
  [
    cycles,
    "no-feature-cycle",
    { from: "a", to: "b", owner: baselineOwner },
    { from: "b", to: "a", owner: baselineOwner },
  ],
] as const;

for (const [file, rule, first, second] of singleFileBaselines) {
  test(
    `the real known reader holds counts when the base has only ${file}`,
    async () => {
      const repository = await knownRepository({ [file]: JSON.stringify([first]) });
      repository.write({ [file]: JSON.stringify([first, second]) });
      const run = await repository.ratchets();
      expect([run.code, tableOf(run.stdout)]).toEqual([
        1,
        [["known-violations", rule, baselineOwner, "1", "2", "more"]],
      ]);
      expect(failuresOf(run.stdout)).toContain(
        `fail (count above the base): known-violations | ${rule} | ${baselineOwner}: base 1, head 2`
      );
    },
    rowLimit("short", "short")
  );
}
