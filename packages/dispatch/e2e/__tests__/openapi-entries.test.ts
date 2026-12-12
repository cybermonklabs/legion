/** `readOpenApiEntries` answers what `openAPISource` assembles: for each document, the paths and
 *  the component members the assembled document holds, in the order it holds them, without the
 *  sections it holds empty. The reader copies `openAPISource`'s file rules
 *  (`packages/contracts/scripts/openapi-files.ts`) rather than running them, so a change to either
 *  side's rules would otherwise leave the tab-work measure's operation map
 *  (`e2e/tab-work/reads.ts`) and the data census reading other entries than the served document.
 *
 *  It reads the assembled document rather than running `openAPISource`: the harness lane
 *  assembles both documents before its tests run (GEN_API in `packages/dispatch/BUILD.bazel`),
 *  and this program cannot import `openAPISource`, since `e2e/tsconfig.json` is a composite
 *  program rooted at `e2e/`.
 */

import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import {
  CONTRACT_SCHEMAS,
  OPENAPI_DOCUMENTS,
  readOpenApiEntries,
} from "../../web/scripts/openapi-entries";

/** The members of an assembled document this test reads. */
interface AssembledDocument {
  readonly paths: Readonly<Record<string, unknown>>;
  readonly components: Readonly<Record<string, Readonly<Record<string, unknown>>>>;
}

for (const name of OPENAPI_DOCUMENTS) {
  test(`the entries of ${name} answer the paths and components its document holds`, () => {
    const document = JSON.parse(
      readFileSync(join(CONTRACT_SCHEMAS, `${name}.json`), "utf8")
    ) as AssembledDocument;
    // The reader leaves out a section with no member, which the document holds as `{}`.
    const components = Object.fromEntries(
      Object.entries(document.components).filter(([, members]) => Object.keys(members).length > 0)
    );
    const directory = join(CONTRACT_SCHEMAS, name);

    // `toEqual` ignores the order of an object's keys, so each object's keys are compared too.
    const entries = readOpenApiEntries(directory);
    expect(Object.keys(entries.paths)).toEqual(Object.keys(document.paths));
    expect(entries.paths).toEqual(document.paths);
    expect(Object.keys(entries.components)).toEqual(Object.keys(components));
    for (const [section, members] of Object.entries(components)) {
      expect(Object.keys(entries.components[section]), section).toEqual(Object.keys(members));
    }
    expect(entries.components).toEqual(components);

    const pathsAlone = readOpenApiEntries(directory, { components: false });
    expect(Object.keys(pathsAlone.paths)).toEqual(Object.keys(document.paths));
    expect(pathsAlone.paths).toEqual(document.paths);
    expect(pathsAlone.components).toEqual({});
  });
}
