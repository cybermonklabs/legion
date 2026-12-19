/**
 * The manifest of the release that reads a list inside a requirement, a check, a plan task and a
 * reading and creates none, and the corpus of such blocks, for the web rows of the editor's
 * content shapes. It is the shipped manifest itself once that ships the same entries.
 */

import { readFileSync } from "node:fs";

import type { BlockSchema } from "../api/types";
import { compiledBlockSchema } from "../features/doc/schema";

/** The one place the web suites read the corpus of widened typed blocks from. */
const CONTENT_SHAPES_CORPUS = new URL(
  "../../../../envoy/internal/dispatch/pmdoc/testdata/content-versions/",
  import.meta.url
);

/** The corpus file of `type` holding `shape`. */
export function corpusMarkdown(type: string, shape: string): string {
  return readFileSync(
    new URL(`content-versions-${type}-${shape}.md`, CONTENT_SHAPES_CORPUS),
    "utf8"
  );
}

/** The version from which that release reads the shape. */
const SINCE = 19;

/** The shipped manifest with the list-bearing shape of the four types read from 19 and created
 *  from `creatableSince`, never where that is null; where the shipped manifest is below 19, each
 *  element it stages at 19 is staged at 20, as that release stages them. */
export function withContentCapability(creatableSince: number | null): BlockSchema {
  const stage = compiledBlockSchema.version < SINCE;
  const staged = <T extends { readonly creatable_since?: number }>(element: T): T =>
    stage && element.creatable_since === SINCE
      ? { ...element, creatable_since: SINCE + 1 }
      : element;
  return {
    ...compiledBlockSchema,
    marks: compiledBlockSchema.marks?.map(staged),
    nodes: compiledBlockSchema.nodes?.map(staged),
    types: compiledBlockSchema.types.map((type) =>
      staged({
        ...type,
        attributes: Object.fromEntries(
          Object.entries(type.attributes).map(([name, attribute]) => [name, staged(attribute)])
        ),
        ...(["requirement", "check", "plan_task", "reading"].includes(type.name)
          ? { content_versions: { "block+": { creatable_since: creatableSince, since: SINCE } } }
          : {}),
      })
    ),
    version: Math.max(compiledBlockSchema.version, SINCE),
  };
}

/** The manifest of the release that reads the shape and creates none. */
export const readerManifest = withContentCapability(null);
