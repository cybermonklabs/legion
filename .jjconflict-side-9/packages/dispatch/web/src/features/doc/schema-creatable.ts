import type { BlockElementVersions, BlockSchema } from "../../api/types";

export function schemaCreatable(schema: BlockSchema): number {
  let creatable = 0;
  const count = (element: BlockElementVersions | undefined) => {
    if ((element?.creatable_since ?? 1) <= schema.version) {
      creatable = Math.max(creatable, element?.since ?? 1);
    }
  };
  for (const element of [...(schema.nodes ?? []), ...(schema.marks ?? [])]) {
    count(element);
  }
  for (const type of schema.types) {
    count(type);
    for (const attribute of Object.values(type.attributes)) {
      count(attribute);
      for (const choice of attribute.choices ?? []) {
        count(attribute.choice_versions?.[choice]);
      }
    }
  }
  return creatable;
}
