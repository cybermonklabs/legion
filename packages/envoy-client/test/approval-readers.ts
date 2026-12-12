// What the approval reader inventory's client tests share. `captured` reads the answers
// Dispatch's own routes gave (`packages/contracts/fixtures/approval-readers`, which
// `TestTheApprovalReaderFixturesAreThisBuildsAnswers` in `packages/envoy/internal/dispatch/api`
// captures), and `ADDED` is the members a later Dispatch may add that a test lays over them.
// `deployedApprovalReaders` is the inventory's completeness scan of one package's deployed
// sources: the test of each package that holds a tree of the inventory's `deployed_sources`
// (`packages/contracts/testdata/approval-readers.json`) runs it over that package, in the CI job
// that already runs for those sources, and fails on a file it finds that no entry anchors and on
// an anchor of a file under those trees whose text is empty or not in that file. The other
// packages' tests take it as `@legion/envoy-client/test/approval-readers`.
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join, sep } from "node:path";

type Json = Record<string, unknown>;

/** One captured fixture's answers, by scenario. */
export function captured(name: string): Record<string, unknown> {
  return JSON.parse(
    readFileSync(
      new URL(`../../contracts/fixtures/approval-readers/${name}`, import.meta.url),
      "utf8"
    )
  ) as Record<string, unknown>;
}

/** Members a later Dispatch may add to an approval or a review: the source version of a carried
 *  approval, the verdict on the latest version, and one no release names. */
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
  /** Each file whose text names a contract parser of the three shapes. */
  readonly readers: readonly string[];
  /** Each of those files that no entry of the inventory anchors. */
  readonly unregistered: readonly string[];
  /** Each anchor of a file under the package's trees whose text is empty or not in that file, or
   *  whose file is gone, as `<entry id>: <file>: <text as JSON>`. */
  readonly deadAnchors: readonly string[];
}

/** The packages directory, which every path of the inventory is relative to. */
const PACKAGES = join(import.meta.dir, "..", "..");

/**
 * The inventory's completeness scan of `packageDir`, a directory of `packages/` such as
 * `pi-envoy`: every `.ts` and `.tsx` file under each of its trees in `deployed_sources`, but a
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
  return { readers, unregistered: readers.filter((file) => !anchored.has(file)), deadAnchors };
}
