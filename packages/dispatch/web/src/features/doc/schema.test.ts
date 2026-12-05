import { expect, test } from "bun:test";

import type { BlockElementVersions, BlockSchema } from "../../api/types";
import { compiledBlockSchema } from "./schema";
import { schemaCreatable } from "./schema-creatable";

/** The compiled manifest as the build that introduces one more typed block, "future", declares
 *  it: the version raised by one, and the block read from that version and created from it
 *  (`creatable`) or from the version after it. */
function withFutureBlock(creatable: boolean): BlockSchema {
  const version = compiledBlockSchema.version + 1;
  return {
    ...compiledBlockSchema,
    types: [
      ...compiledBlockSchema.types,
      {
        attributes: {},
        content: "block+",
        creatable_since: creatable ? version : version + 1,
        name: "future",
        render: "host",
        since: version,
      },
    ],
    version,
  };
}

/** The manifest with its version raised by one and nothing else changed: the next release's
 *  build, which creates each element this one reads and creates only from that version. */
function raisedByOne(schema: BlockSchema): BlockSchema {
  return { ...schema, version: schema.version + 1 };
}

/** The manifest with the named attributes of the typed block `type` taken out. */
function withoutAttributes(schema: BlockSchema, type: string, names: string[]): BlockSchema {
  return {
    ...schema,
    types: schema.types.map((declared) =>
      declared.name === type
        ? {
            ...declared,
            attributes: Object.fromEntries(
              Object.entries(declared.attributes).filter(([name]) => !names.includes(name))
            ),
          }
        : declared
    ),
  };
}

/** The versions an element of the manifest declares: read from `since` and created from
 *  `creatable_since`, each 1 where the manifest names none, as `schemaCreatable` reads them. */
function versionsOf(element: BlockElementVersions): { creatable: number; since: number } {
  return { creatable: element.creatable_since ?? 1, since: element.since ?? 1 };
}

// Creation permission belongs to this page's manifest, never whichever server
// happens to answer it during a rolling release.
test("the compiled manifest reads math before creating it and keeps unrelated staged writers off", () => {
  const version = compiledBlockSchema.version;
  expect(version).toBe(15);
  expect(compiledBlockSchema.types.map(({ name }) => name)).toEqual([
    "callout",
    "ask",
    "requirement",
    "plan_task",
    "check",
    "decision",
    "reading",
    "plan_role",
  ]);
  const type = (name: string) => {
    const found = compiledBlockSchema.types.find((type) => type.name === name);
    if (!found) throw new Error(`missing manifest type ${name}`);
    return found;
  };
  const task = type("plan_task");
  const check = type("check");
  const ciRepo = check.attributes.ci_repo;
  expect(versionsOf(ciRepo)).toEqual({ since: 14, creatable: version + 1 });
  const created = [
    task.attributes.merges,
    task.attributes.owner,
    task.attributes.parent,
    check.attributes.subject,
    check.attributes.program,
  ];
  for (const attribute of created) {
    const { since, creatable } = versionsOf(attribute);
    expect(since).toBe(creatable - 1);
    expect(creatable).toBeLessThanOrEqual(version);
  }
  expect(task.attributes.merges).toMatchObject({ choices: ["true", "false"], kind: "enum" });
  expect(task.attributes.owner.kind).toBe("string");
  expect(task.attributes.parent.kind).toBe("block[]");
  expect(ciRepo.kind).toBe("string");
  expect(schemaCreatable(compiledBlockSchema)).toBe(11);
  let withoutNewest = withoutAttributes(compiledBlockSchema, "check", ["ci_repo"]);
  for (const [name, next] of [
    ["merges", 8],
    ["owner", 7],
    ["parent", 6],
  ] as const) {
    expect(schemaCreatable(withoutNewest)).toBe(versionsOf(task.attributes[name]).since);
    withoutNewest = withoutAttributes(withoutNewest, "plan_task", [name]);
    expect(schemaCreatable(withoutNewest)).toBe(next);
  }
  for (const name of ["math_inline", "math_block"]) {
    const node = compiledBlockSchema.nodes?.find((node) => node.name === name);
    expect(node).toBeDefined();
    expect(versionsOf(node ?? {})).toEqual({ since: 15, creatable: 16 });
  }
  for (const name of ["decision", "reading", "plan_role"]) {
    const block = type(name);
    expect(versionsOf(block)).toEqual({
      since: name === "plan_role" ? 13 : 12,
      creatable: version + 1,
    });
  }
  for (const attribute of [
    type("ask").attributes.shaped,
    ...Object.values(type("decision").attributes),
  ]) {
    expect(versionsOf(attribute)).toEqual({ since: 12, creatable: version + 1 });
  }
  expect(schemaCreatable(raisedByOne(compiledBlockSchema))).toBe(version);
});

test("an element the page creates counts toward its creatable version, one it only reads does not", () => {
  expect(schemaCreatable(withFutureBlock(true))).toBe(compiledBlockSchema.version + 1);
  expect(schemaCreatable(withFutureBlock(false))).toBe(
    schemaCreatable(raisedByOne(compiledBlockSchema))
  );
});

test("nodes, marks, attributes and enum choices each count toward the creatable version", () => {
  const version = compiledBlockSchema.version + 1;
  const raised = schemaCreatable(raisedByOne(compiledBlockSchema));
  const ask = compiledBlockSchema.types.find(({ name }) => name === "ask");
  const urgency = ask?.attributes.urgency;
  if (ask === undefined || urgency === undefined) {
    throw new Error("the compiled manifest declares the ask block's urgency");
  }
  const withAsk = (attributes: BlockSchema["types"][number]["attributes"]): BlockSchema => ({
    ...compiledBlockSchema,
    types: compiledBlockSchema.types.map((type) =>
      type.name === "ask" ? { ...ask, attributes: { ...ask.attributes, ...attributes } } : type
    ),
    version,
  });

  expect(
    schemaCreatable({
      ...compiledBlockSchema,
      nodes: [
        ...(compiledBlockSchema.nodes ?? []),
        { creatable_since: version, name: "aside", since: version },
      ],
      version,
    })
  ).toBe(version);
  expect(
    schemaCreatable({
      ...compiledBlockSchema,
      marks: [
        ...(compiledBlockSchema.marks ?? []),
        { creatable_since: version + 1, name: "glow", since: version },
      ],
      version,
    })
  ).toBe(raised);
  expect(
    schemaCreatable(
      withAsk({ due: { creatable_since: version, kind: "timestamp", since: version } })
    )
  ).toBe(version);
  expect(
    schemaCreatable(
      withAsk({
        urgency: {
          ...urgency,
          choice_versions: { critical: { creatable_since: version, since: version } },
          choices: [...(urgency.choices ?? []), "critical"],
        },
      })
    )
  ).toBe(version);
});
