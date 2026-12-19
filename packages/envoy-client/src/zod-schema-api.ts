import { type SchemaApi, type ZodBuilderName, zodSchemaApi } from "@legion/contracts";
import { z } from "zod";

/**
 * The spec field builders on this package's own zod, the zod that parses and refuses a call's
 * arguments: this package builds the schema of every Dispatch and Envoy spec through them.
 *
 * `zodSchemaApi` is handed each builder it reads, each read off `z` by name, and never `z`
 * itself; the `satisfies` below fails tsc when one is missing or one is extra. A namespace passed
 * as a value is an object any of whose members the callee may read, so Bun keeps every export of
 * zod's classic build, all its locales included, in each bundle that holds this module, both
 * Oh My Pi plugins among them, and parses and runs all of it at each start.
 */
export const realZodSchemaApi: SchemaApi<z.ZodType> = zodSchemaApi({
  string: z.string,
  number: z.number,
  boolean: z.boolean,
  enum: z.enum,
  literal: z.literal,
  array: z.array,
  unknown: z.unknown,
  object: z.object,
} satisfies Record<ZodBuilderName, unknown>);
