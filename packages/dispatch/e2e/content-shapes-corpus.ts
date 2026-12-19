/** The corpus of widened typed blocks the browser rows seed and read: a requirement, a check, a
 *  plan task and a reading whose children keep `block+` and break their type's `paragraph+`, one
 *  file per type and shape, in pmdoc's `testdata/corpus-display` as `typed-kinds.ts` reads it. A
 *  spec reads a file inside its row, never at module level: the harness's default listing loads
 *  every spec module, and its Bazel data holds no file of pmdoc's corpus. The web suites'
 *  `web/src/__tests__/content-shapes.ts` cannot be imported here, since it imports the web build's
 *  JSON schema, which Playwright's loader takes only with an import attribute. */
import { readFileSync } from "node:fs";

/** The one place the browser rows read the corpus from. */
const CONTENT_SHAPES_CORPUS = new URL(
  "../../envoy/internal/dispatch/pmdoc/testdata/corpus-display/",
  import.meta.url
);

/** The corpus file of `type` holding `shape`. */
export function corpusMarkdown(type: string, shape: string): string {
  return readFileSync(
    new URL(`content-versions-${type}-${shape}.md`, CONTENT_SHAPES_CORPUS),
    "utf8"
  );
}
