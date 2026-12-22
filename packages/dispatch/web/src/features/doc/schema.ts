import manifest from "../../../../../envoy/internal/dispatch/pmdoc/schema/blocks.json";
import type { BlockSchema } from "../../api/types";
import { schemaCreatable } from "./schema-creatable";

/**
 * The document schema manifest this page was built with (`pmdoc/schema/blocks.json`, the file the
 * server of the same build embeds): the nodes, marks and typed blocks its editors build, and its
 * version. During a release two builds serve one deployment, so the server that answers the page
 * can be of the other build; the page reads no schema from it. The proof-editor checks the shape
 * when it builds an editor or the headless engine from it.
 */
export const compiledBlockSchema = manifest as unknown as BlockSchema;

/** R for the manifest this page was built with: what its editors may create. */
export const compiledSchemaCreatable = schemaCreatable(compiledBlockSchema);

type ContentVersions = BlockSchema["types"][number]["content_versions"];

/** `versions` with each entry created from `version` read as never created. */
function createdBefore(versions: ContentVersions, version: number): ContentVersions {
  if (versions === undefined) {
    return undefined;
  }
  return Object.fromEntries(
    Object.entries(versions).map(([shape, entry]) => [
      shape,
      entry.creatable_since === version ? { ...entry, creatable_since: null } : entry,
    ])
  );
}

/**
 * R as the page's document connections present it (`schema_creatable`): `schemaCreatable` of the
 * compiled manifest with each content entry its own version first creates read as never created,
 * which is the previous release's R. A process of either build, alone or beside the other, then
 * admits the page writable on every document both builds read. The page gives a document that
 * content only where its latest admission's creation word allows it (`@legion/proof-editor`'s
 * `creation-hold.ts`), which no number it presents could say, since the previous release admits by
 * the numbers and sends no word.
 */
export const presentedSchemaCreatable = schemaCreatable({
  ...compiledBlockSchema,
  nodes: compiledBlockSchema.nodes?.map((node) => ({
    ...node,
    content_versions: createdBefore(node.content_versions, compiledBlockSchema.version),
  })),
  types: compiledBlockSchema.types.map((type) => ({
    ...type,
    content_versions: createdBefore(type.content_versions, compiledBlockSchema.version),
  })),
});
