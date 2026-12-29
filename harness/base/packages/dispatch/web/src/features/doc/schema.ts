import manifest from "../../../../../envoy/internal/dispatch/pmdoc/schema/blocks.json";
import type { BlockSchema } from "../../api/types";
import { schemaCreatable } from "./schema-creatable";

export const compiledBlockSchema = manifest as unknown as BlockSchema;

export const compiledSchemaCreatable = schemaCreatable(compiledBlockSchema);
