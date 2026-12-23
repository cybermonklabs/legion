<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join, sep } from "node:path";
||||||| 31582146
// What the approval reader inventory's client tests share. `captured` reads the answers
// Dispatch's own routes gave (`packages/contracts/fixtures/approval-readers`, which
// `TestTheApprovalReaderFixturesAreThisBuildsAnswers` in `packages/envoy/internal/dispatch/api`
// captures), and `ADDED` is the members a later Dispatch may add that a test lays over them.
// `deployedApprovalReaders` scans one package's deployed sources in the inventory
// (`packages/contracts/testdata/approval-readers.json`). It returns files that name a parser
// without an anchor, and anchors whose text is empty or missing from their file.
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join, sep } from "node:path";
=======
// What the approval reader inventory's client tests share. `captured` reads the answers
// Dispatch's own routes gave (`packages/contracts/fixtures/approval-readers`, which
// `TestTheApprovalReaderFixturesAreThisBuildsAnswers` in `packages/envoy/internal/dispatch/api`
// captures), and `ADDED` is the members a later Dispatch may add that a test lays over them.
import { readFileSync } from "node:fs";
>>>>>>> f18118e6

type Json = Record<string, unknown>;

export function captured(name: string): Record<string, unknown> {
  return JSON.parse(
    readFileSync(
      new URL(`../../contracts/fixtures/approval-readers/${name}`, import.meta.url),
      "utf8"
    )
  ) as Record<string, unknown>;
}

export const ADDED = {
  carried_from_version: 1,
  current_sha256: "a".repeat(64),
  digest_owed: false,
  a_member_no_release_names: { nested: [1, "two", null] },
};

export function withAddedApproval(body: Json): Json {
  const { approval } = body;
  return {
    ...body,
    another_member_no_release_names: true,
    approval: { ...(approval as Json), ...ADDED },
  };
}
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75

interface Inventory {
  readonly readers: readonly {
    readonly id: string;
    readonly anchors: readonly (readonly [string, string])[];
  }[];
  readonly shape_parsers: readonly string[];
  readonly deployed_sources: readonly string[];
}

export interface DeployedApprovalReaders {
  readonly unregistered: readonly string[];
  readonly deadAnchors: readonly string[];
}

const PACKAGES = join(import.meta.dir, "..", "..");

export function deployedApprovalReaders(packageDir: string): DeployedApprovalReaders {
  const inventory = JSON.parse(
    readFileSync(new URL("../../contracts/testdata/approval-readers.json", import.meta.url), "utf8")
  ) as Inventory;
  const roots = inventory.deployed_sources.filter((root) => root.startsWith(`${packageDir}/`));
  if (roots.length === 0) throw new Error(`the inventory scans no tree of ${packageDir}`);
  const anchored = new Set(
    inventory.readers.flatMap((reader) => reader.anchors.map(([file]) => file))
  );
  const parserName = new RegExp(`\\b(${inventory.shape_parsers.join("|")})\\b`);
  const readers = roots.flatMap((root) => {
    const sources = (readdirSync(join(PACKAGES, root), { recursive: true }) as string[])
      .map((file) => `${root}/${file.split(sep).join("/")}`)
      .filter(
        (file) =>
          /\.tsx?$/.test(file) &&
          !/\.test\.tsx?$/.test(file) &&
          !file.includes("/__tests__/") &&
          !file.includes("/test/") &&
          !file.includes("/testdata/")
      );
    if (sources.length === 0) throw new Error(`${root} holds no file the scan reads`);
    return sources.filter((file) => parserName.test(readFileSync(join(PACKAGES, file), "utf8")));
  });
  const deadAnchors = inventory.readers.flatMap((reader) =>
    reader.anchors
      .filter(([file]) => roots.some((root) => file.startsWith(`${root}/`)))
      .filter(([file, text]) => {
        const path = join(PACKAGES, file);
        return text === "" || !existsSync(path) || !readFileSync(path, "utf8").includes(text);
      })
      .map(([file, text]) => `${reader.id}: ${file}: ${JSON.stringify(text)}`)
  );
  return { unregistered: readers.filter((file) => !anchored.has(file)), deadAnchors };
}
||||||| 31582146

/** What the scan reads of the inventory, whose members
 *  `packages/contracts/src/approval-readers.test.ts` describes. */
interface Inventory {
  readonly readers: readonly {
    readonly id: string;
    readonly anchors: readonly (readonly [string, string])[];
  }[];
  readonly shape_parsers: readonly string[];
  readonly deployed_sources: readonly string[];
}

/** What the scan of one package found, each file relative to `packages/`. */
export interface DeployedApprovalReaders {
  /** Each file whose text names a contract parser of the three shapes and that no entry of the
   *  inventory anchors. */
  readonly unregistered: readonly string[];
  /** Each anchor of a file under the package's trees whose text is empty or not in that file, or
   *  whose file is gone, as `<entry id>: <file>: <text as JSON>`. */
  readonly deadAnchors: readonly string[];
}

/** The packages directory, which every path of the inventory is relative to. */
const PACKAGES = join(import.meta.dir, "..", "..");

/**
 * The inventory's completeness scan of `packageDir`, a directory of `packages/` such as
 * `claude-envoy`: every `.ts` and `.tsx` file under each of its trees in `deployed_sources`, but a
 * test file (`*.test.ts`, `*.test.tsx`) and anything under a `__tests__`, `test` or `testdata`
 * directory, that names one of `shape_parsers` as a word. A package that holds none of those
 * trees, and a tree that holds no file the scan reads, are refused, since the scan would pass
 * without reading anything. It also reads the file of each entry's anchor under those trees,
 * whether or not the scan above reads it, and returns each anchor whose text is empty or not in
 * its file, or whose file is gone (`deadAnchors`), as the envoy arms fail on such an anchor of an
 * envoy file (`failInvalidAnchors` in `packages/envoy/internal/dispatch/api`).
 */
export function deployedApprovalReaders(packageDir: string): DeployedApprovalReaders {
  const inventory = JSON.parse(
    readFileSync(new URL("../../contracts/testdata/approval-readers.json", import.meta.url), "utf8")
  ) as Inventory;
  const roots = inventory.deployed_sources.filter((root) => root.startsWith(`${packageDir}/`));
  if (roots.length === 0) throw new Error(`the inventory scans no tree of ${packageDir}`);
  const anchored = new Set(
    inventory.readers.flatMap((reader) => reader.anchors.map(([file]) => file))
  );
  const parserName = new RegExp(`\\b(${inventory.shape_parsers.join("|")})\\b`);
  const readers = roots.flatMap((root) => {
    const sources = (readdirSync(join(PACKAGES, root), { recursive: true }) as string[])
      .map((file) => `${root}/${file.split(sep).join("/")}`)
      .filter(
        (file) =>
          /\.tsx?$/.test(file) &&
          !/\.test\.tsx?$/.test(file) &&
          !file.includes("/__tests__/") &&
          !file.includes("/test/") &&
          !file.includes("/testdata/")
      );
    if (sources.length === 0) throw new Error(`${root} holds no file the scan reads`);
    return sources.filter((file) => parserName.test(readFileSync(join(PACKAGES, file), "utf8")));
  });
  const deadAnchors = inventory.readers.flatMap((reader) =>
    reader.anchors
      .filter(([file]) => roots.some((root) => file.startsWith(`${root}/`)))
      .filter(([file, text]) => {
        const path = join(PACKAGES, file);
        return text === "" || !existsSync(path) || !readFileSync(path, "utf8").includes(text);
      })
      .map(([file, text]) => `${reader.id}: ${file}: ${JSON.stringify(text)}`)
  );
  return { unregistered: readers.filter((file) => !anchored.has(file)), deadAnchors };
}
=======
>>>>>>> f18118e6
