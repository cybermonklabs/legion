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

// Rollout versions belong to each feature, not to the manifest's current global version.
test("the page's compiled schema keeps each feature's read-before-create rollout", () => {
  const type = (name: string) => {
    const found = compiledBlockSchema.types.find((entry) => entry.name === name);
    if (found === undefined) throw new Error(`compiled schema has no ${name} block`);
    return found;
  };
  const task = type("plan_task");
  const check = type("check");
  const decision = type("decision");
  const reading = type("reading");
  const planRole = type("plan_role");
  const shaped = type("ask").attributes.shaped;
  const ciRepo = check.attributes.ci_repo;
  const targets = ["ci_target", "ci_test", "ci_config"].map((name) => {
    const attribute = check.attributes[name];
    if (attribute === undefined) throw new Error(`compiled check has no ${name}`);
    return attribute;
  });
  if (shaped === undefined || ciRepo === undefined) {
    throw new Error("compiled schema needs ask.shaped and check.ci_repo");
  }
  const decisionGroup = [decision, reading, shaped, ...Object.values(decision.attributes)];
  const rollouts = [
    { elements: decisionGroup, since: 12, creatable: 15 },
    { elements: [planRole], since: 13, creatable: 18 },
    { elements: [ciRepo], since: 14, creatable: 18 },
    { elements: targets, since: 16, creatable: 17 },
  ];
  for (const { elements, since, creatable } of rollouts) {
    for (const element of elements) {
      expect(versionsOf(element)).toEqual({ since, creatable });
      // Exercise the page's eligibility computation with the actual compiled declaration.
      const own: BlockSchema = {
        ...compiledBlockSchema,
        nodes: [],
        marks: [],
        types:
          "kind" in element
            ? [
                {
                  name: "feature",
                  attributes: { feature: element },
                  content: "block+",
                  render: "host",
                },
              ]
            : [element],
        version: creatable - 1,
      };
      expect(schemaCreatable(own)).toBeLessThan(since);
      expect(schemaCreatable({ ...own, version: creatable })).toBe(since);
      expect(schemaCreatable({ ...own, version: compiledBlockSchema.version })).toBe(
        creatable <= compiledBlockSchema.version ? since : 1
      );
    }
  }
  expect(task.attributes.merges).toMatchObject({ choices: ["true", "false"], kind: "enum" });
  expect(task.attributes.owner.kind).toBe("string");
  expect(task.attributes.parent.kind).toBe("block[]");
  expect(ciRepo.kind).toBe("string");
  const newestFirst = ["merges", "owner", "parent"];
  const nextCreated = [task.attributes.owner, task.attributes.parent, check.attributes.subject];
  for (const version of [12, 13, 14]) {
    const schema = { ...compiledBlockSchema, version };
    expect(schemaCreatable(schema)).toBe(versionsOf(task.attributes.merges).since);
    for (const [index] of newestFirst.entries()) {
      expect(
        schemaCreatable(withoutAttributes(schema, "plan_task", newestFirst.slice(0, index + 1)))
      ).toBe(versionsOf(nextCreated[index]).since);
    }
  }
  for (const version of [15, 16]) {
    expect(schemaCreatable({ ...compiledBlockSchema, version })).toBe(12);
  }
  expect(schemaCreatable({ ...compiledBlockSchema, version: 17 })).toBe(16);
  expect(schemaCreatable(compiledBlockSchema)).toBe(16);
  expect(
    schemaCreatable(
      withoutAttributes(compiledBlockSchema, "check", ["ci_target", "ci_test", "ci_config"])
    )
  ).toBe(12);
  expect(
    schemaCreatable({
      ...withoutAttributes(compiledBlockSchema, "check", ["ci_target", "ci_test", "ci_config"]),
      version: 18,
    })
  ).toBe(14);
  expect(
    schemaCreatable({
      ...withoutAttributes(compiledBlockSchema, "check", [
        "ci_target",
        "ci_test",
        "ci_config",
        "ci_repo",
      ]),
      version: 18,
    })
  ).toBe(13);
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
