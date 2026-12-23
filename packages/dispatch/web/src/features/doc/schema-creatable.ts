import type { BlockElementVersions, BlockSchema } from "../../api/types";

export function schemaCreatable(schema: BlockSchema): number {
  let creatable = 0;
  const count = (element: BlockElementVersions | undefined) => {
    if ((element?.creatable_since ?? 1) <= schema.version) {
      creatable = Math.max(creatable, element?.since ?? 1);
    }
  };
  const countShapes = (shapes: BlockSchema["types"][number]["content_versions"]) => {
    for (const shape of Object.values(shapes ?? {})) {
      if (shape.creatable_since !== null && shape.creatable_since <= schema.version) {
        creatable = Math.max(creatable, shape.since);
      }
    }
  };
  for (const element of [...(schema.nodes ?? []), ...(schema.marks ?? [])]) {
    count(element);
  }
  for (const node of schema.nodes ?? []) {
    countShapes(node.content_versions);
  }
  for (const type of schema.types) {
    count(type);
    countShapes(type.content_versions);
    for (const attribute of Object.values(type.attributes)) {
      count(attribute);
      for (const choice of attribute.choices ?? []) {
        count(attribute.choice_versions?.[choice]);
      }
    }
  }
  return creatable;
}
