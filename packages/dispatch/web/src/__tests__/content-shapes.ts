/**
 * A manifest that reads a list inside a requirement, a check, a plan task and a reading and
 * creates none, as an entry whose creation version is null is read, and the corpus of such blocks,
 * for the web rows that hold the editor's rule for such an entry.
 */

import { readFileSync } from "node:fs";

import type { BlockSchema } from "../api/types";
import { compiledBlockSchema } from "../features/doc/schema";

/** The one place the web suites read the corpus of widened typed blocks from. */
const CONTENT_SHAPES_CORPUS = new URL(
  "../../../../envoy/internal/dispatch/pmdoc/testdata/corpus-display/",
  import.meta.url
);

/** The corpus file of `type` holding `shape`. */
export function corpusMarkdown(type: string, shape: string): string {
  return readFileSync(
    new URL(`content-versions-${type}-${shape}.md`, CONTENT_SHAPES_CORPUS),
    "utf8"
  );
}

/** The shipped manifest with the list-bearing shape of the four types read from the manifest's
 *  version, the release that reads it, and created from `creatableSince`, never where that is
 *  null. */
export function withContentCapability(creatableSince: number | null): BlockSchema {
  return {
    ...compiledBlockSchema,
    types: compiledBlockSchema.types.map((type) =>
      ["requirement", "check", "plan_task", "reading"].includes(type.name)
        ? {
            ...type,
            content_versions: {
              "block+": { creatable_since: creatableSince, since: compiledBlockSchema.version },
            },
          }
        : type
    ),
  };
}

/** A manifest that reads the shape and creates none: its entries' creation version is null. */
export const readerManifest = withContentCapability(null);
