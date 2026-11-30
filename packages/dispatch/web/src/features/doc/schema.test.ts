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

/** The manifest without the elements read from version `from` or later, as the build before that
 *  version declares it: from 12, the component and conclusion blocks and the change request's
 *  attributes of the requirement and the check. */
function withoutElementsSince(schema: BlockSchema, from: number): BlockSchema {
  const older = (element: BlockElementVersions | undefined) => (element?.since ?? 1) < from;
  return {
    ...schema,
    types: schema.types.filter(older).map((type) => ({
      ...type,
      attributes: Object.fromEntries(
        Object.entries(type.attributes).filter(([, attribute]) => older(attribute))
      ),
    })),
  };
}

/** The manifest without the plan task's `merges`, read from version 11 and created from 12. */
function withoutMerges(schema: BlockSchema): BlockSchema {
  return {
    ...schema,
    types: schema.types.map((type) =>
      type.name === "plan_task"
        ? {
            ...type,
            attributes: Object.fromEntries(
              Object.entries(type.attributes).filter(([name]) => name !== "merges")
            ),
          }
        : type
    ),
  };
}

// The page presents the manifest it was built with: its version V, and R, the highest `since`
// among the elements it may create (`creatable_since` V or less), as Go's `pmdoc.SchemaCreatable`
// computes it. A new element is read one release before it is created. The manifest of version 11
// read `merges` and created it from 12. Version 12 creates `merges`, and reads from 12 and creates
// from 13 the component and conclusion blocks and the change request's attributes of the
// requirement and the check. So this manifest's R is 11, which `merges` sets, and the version 12
// elements count toward no R until the manifest of version 13, which creates them.
test("the page's compiled manifest creates merges, and reads the change request's elements without creating them", () => {
  expect(compiledBlockSchema.nodes?.map(({ name }) => name)).toContain("paragraph");
  expect(compiledBlockSchema.types.map(({ name }) => name)).toEqual([
    "callout",
    "ask",
    "requirement",
    "plan_task",
    "check",
    "component",
    "conclusion",
  ]);
  const version = compiledBlockSchema.version;
  expect(version).toBe(12);
  const typeNamed = (name: string) => {
    const type = compiledBlockSchema.types.find((candidate) => candidate.name === name);
    if (type === undefined) {
      throw new Error(`the compiled manifest declares ${name}`);
    }
    return type;
  };
  const task = typeNamed("plan_task");
  expect(task.attributes.parent).toMatchObject({ creatable_since: 8, kind: "block[]", since: 7 });
  expect(task.attributes.owner).toMatchObject({ creatable_since: 9, kind: "string", since: 8 });
  expect(task.attributes.merges).toMatchObject({
    choices: ["true", "false"],
    creatable_since: version,
    kind: "enum",
    since: version - 1,
  });
  for (const name of ["component", "conclusion"]) {
    expect(typeNamed(name)).toMatchObject({ creatable_since: version + 1, since: version });
  }
  const changeRequest: Record<string, readonly string[]> = {
    check: ["statement", "procedure", "runner", "selector", "job", "time_limit", "base", "removes"],
    component: ["name", "kind", "under", "joins", "base", "removes"],
    conclusion: ["statement", "difference", "no_statement"],
    requirement: ["kind", "under", "supports", "about", "base", "removes"],
  };
  for (const [name, attributes] of Object.entries(changeRequest)) {
    for (const attribute of attributes) {
      expect(typeNamed(name).attributes[attribute]).toMatchObject({
        creatable_since: version + 1,
        since: version,
      });
    }
  }

  // This manifest: the version 12 elements count toward nothing, and `merges` puts R at 11.
  expect(schemaCreatable(compiledBlockSchema)).toBe(version - 1);
  expect(schemaCreatable(compiledBlockSchema)).toBe(
    schemaCreatable(withoutElementsSince(compiledBlockSchema, version))
  );
  expect(schemaCreatable(withoutMerges(compiledBlockSchema))).toBeLessThan(version - 1);
  // The same manifest at version 11 only reads `merges`, so its R stands below 11.
  expect(schemaCreatable({ ...compiledBlockSchema, version: version - 1 })).toBeLessThan(
    version - 1
  );
  // The manifest raised to 13 creates the version 12 elements, which put its R at 12.
  const raised = raisedByOne(compiledBlockSchema);
  expect(schemaCreatable(raised)).toBe(version);
  expect(schemaCreatable(withoutElementsSince(raised, version))).toBeLessThan(version);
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
