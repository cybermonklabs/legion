import { readFileSync } from "node:fs";
import { join } from "node:path";
import { createHeadlessProof } from "@legion/proof-editor/headless";
import type { AttributeSpec, MarkType, NodeType } from "prosemirror-model";

const command =
  "cd packages/envoy/internal/dispatch/pmdoc/gen && bun editor-attributes.ts > ../testdata/editor-attributes.json";
const blockSchema = JSON.parse(
  readFileSync(join(import.meta.dir, "..", "schema", "blocks.json"), "utf8")
);
const { schema } = await createHeadlessProof({ blockSchema });
const typedBlocks = new Set<string>(blockSchema.types.map(({ name }: { name: string }) => name));

function declaredAttributes(types: Record<string, NodeType | MarkType>) {
  return Object.fromEntries(
    Object.keys(types)
      .sort()
      .filter((name) => !typedBlocks.has(name))
      .map((name) => {
        const type = types[name];
        if (!type) throw new Error(`Editor attributes fixture: unknown schema type ${name}`);
        const attributes: Record<string, AttributeSpec> = type.spec.attrs ?? {};
        return [
          name,
          Object.fromEntries(
            Object.keys(attributes)
              .sort()
              .map((key) => {
                const spec = attributes[key];
                if (!spec) throw new Error(`Editor attributes fixture: missing ${name}.${key}`);
                return [
                  key,
                  Object.hasOwn(spec, "default")
                    ? { hasDefault: true, default: spec.default }
                    : { hasDefault: false },
                ];
              })
          ),
        ];
      })
  );
}

console.log(
  JSON.stringify(
    { command, nodes: declaredAttributes(schema.nodes), marks: declaredAttributes(schema.marks) },
    null,
    2
  )
);
