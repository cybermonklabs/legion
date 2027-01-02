import type { BlockSchema } from "@legion/contracts";
import manifest from "../../../../../envoy/internal/dispatch/pmdoc/schema/blocks.json" with {
  type: "json",
};
import { schemaCreatable } from "./schema-creatable";

export const compiledBlockSchema = manifest as unknown as BlockSchema;

export const compiledSchemaCreatable = schemaCreatable(compiledBlockSchema);
