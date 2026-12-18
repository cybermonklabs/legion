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
declare const __DISPATCH_TEST_CREATE_STAGED__: boolean;

const compiled = manifest as unknown as BlockSchema;
export const compiledBlockSchema: BlockSchema =
  typeof __DISPATCH_TEST_CREATE_STAGED__ !== "undefined" && __DISPATCH_TEST_CREATE_STAGED__
    ? {
        ...compiled,
        nodes: compiled.nodes?.map((node) =>
          node.name === "math_inline" || node.name === "math_block"
            ? { ...node, creatable_since: compiled.version }
            : node
        ),
      }
    : compiled;

/** R for the manifest this page was built with, which its document connections present. */
export const compiledSchemaCreatable = schemaCreatable(compiledBlockSchema);
