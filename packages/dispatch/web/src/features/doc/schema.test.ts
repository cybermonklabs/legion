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

/** The manifest with the image node's attribute versions replaced by `attributes`, or with none
 *  where `attributes` is undefined. */
function withImageAttributes(
  schema: BlockSchema,
  attributes: Record<string, BlockElementVersions> | undefined
): BlockSchema {
  return {
    ...schema,
    nodes: (schema.nodes ?? []).map((node) => {
      if (node.name !== "image") return node;
      const { attribute_versions: _held, ...plain } = node;
      return attributes === undefined ? plain : { ...plain, attribute_versions: attributes };
    }),
  };
}

/** The image node's attribute versions in `schema`, or undefined where it gives none. */
function imageAttributes(schema: BlockSchema): Record<string, BlockElementVersions> | undefined {
  return schema.nodes?.find(({ name }) => name === "image")?.attribute_versions;
}

/** The versions an element of the manifest declares: read from `since` and created from
 *  `creatable_since`, each 1 where the manifest names none, as `schemaCreatable` reads them. */
function versionsOf(element: BlockElementVersions): { creatable: number; since: number } {
  return { creatable: element.creatable_since ?? 1, since: element.since ?? 1 };
}

// The page presents the manifest it was built with: its version V, and R, the highest `since`
// among the elements it may create (`creatable_since` V or less), as Go's `pmdoc.SchemaCreatable`
// computes it. Version 14 gives the image node two attributes, `link` and `linkTitle`, each read
// and created from V while the image node itself keeps the versions it had, so R is V: a page built
// before them presents version 13, below the R of every process of this build, which admits it
// read-only. The manifest stages the decision, reading and plan_role blocks and the ask block's
// `shaped`: it reads plan_role from the version before and the others from two versions before, and
// creates each only from the next version, so the page writes no such block. It creates
// `plan_task.merges`, `plan_task.owner`, `plan_task.parent`, and `check.subject` and
// `check.program`, each read from the version before the one it is created from. Without the
// image's attributes, R is `merges`'s `since`, the newest of those, and each counts toward R:
// removing the newest created attribute drops R to the next one's `since`. So the new blocks and
// `ask.shaped` leave R where the same manifest without them has it. In the manifest at the next
// version the image's link still sets R; without it, `plan_role`, read from the version before,
// sets R, and the group counts toward it: that manifest without them has R below that. Beside the
// manifest's version, the numbers come from the manifest, never from a literal here.
test("the compiled manifest is the page's own: it creates the image's link and link title, plan_task's merges, owner and parent and check's marks, and reads the new blocks before creating them", () => {
  expect(compiledBlockSchema.nodes?.map(({ name }) => name)).toContain("paragraph");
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
  const version = compiledBlockSchema.version;
  expect(version).toBe(14);
  const image = compiledBlockSchema.nodes?.find(({ name }) => name === "image");
  if (image === undefined) {
    throw new Error("the compiled manifest declares the image node");
  }
  expect(versionsOf(image)).toEqual({ creatable: 1, since: 1 });
  expect(image.attribute_versions).toEqual({
    link: { creatable_since: version, since: version },
    linkTitle: { creatable_since: version, since: version },
  });
  expect(schemaCreatable(compiledBlockSchema)).toBe(version);
  const withoutImage = withImageAttributes(compiledBlockSchema, undefined);

  const task = compiledBlockSchema.types.find(({ name }) => name === "plan_task");
  const merges = task?.attributes.merges;
  const owner = task?.attributes.owner;
  const parent = task?.attributes.parent;
  if (task === undefined || merges === undefined || owner === undefined || parent === undefined) {
    throw new Error(
      "the compiled manifest declares the plan_task block's merges, owner and parent"
    );
  }
  const check = compiledBlockSchema.types.find(({ name }) => name === "check");
  const subject = check?.attributes.subject;
  const program = check?.attributes.program;
  if (check === undefined || subject === undefined || program === undefined) {
    throw new Error("the compiled manifest declares the check block's subject and program");
  }
  expect(merges).toMatchObject({ choices: ["true", "false"], kind: "enum" });
  expect(owner.kind).toBe("string");
  expect(parent.kind).toBe("block[]");
  for (const attribute of [merges, owner, parent, subject, program]) {
    const { creatable, since } = versionsOf(attribute);
    expect(creatable).toBeLessThanOrEqual(version);
    expect(since).toBe(creatable - 1);
  }
  expect(schemaCreatable(withoutImage)).toBe(versionsOf(merges).since);
  const newestFirst = ["merges", "owner", "parent"];
  const nextCreated = [owner, parent, subject];
  for (const [index, name] of newestFirst.entries()) {
    const creatable = schemaCreatable(
      withoutAttributes(withoutImage, "plan_task", newestFirst.slice(0, index + 1))
    );
    expect(creatable).toBeLessThan(versionsOf(task.attributes[name]).since);
    expect(creatable).toBe(versionsOf(nextCreated[index]).since);
  }
  expect(versionsOf(program).since).toBe(versionsOf(subject).since);

  const ask = compiledBlockSchema.types.find(({ name }) => name === "ask");
  const decision = compiledBlockSchema.types.find(({ name }) => name === "decision");
  const reading = compiledBlockSchema.types.find(({ name }) => name === "reading");
  const planRole = compiledBlockSchema.types.find(({ name }) => name === "plan_role");
  const shaped = ask?.attributes.shaped;
  if (
    decision === undefined ||
    reading === undefined ||
    planRole === undefined ||
    shaped === undefined
  ) {
    throw new Error(
      "the compiled manifest declares the decision, reading and plan_role blocks and the ask block's shaped"
    );
  }
  expect(planRole.since).toBe(version - 1);
  expect(planRole.creatable_since).toBe(version + 1);
  for (const element of [decision, reading, shaped]) {
    expect(element.since).toBe(version - 2);
    expect(element.creatable_since).toBe(version + 1);
  }
  const withoutTheNewBlocks = (schema: BlockSchema): BlockSchema => {
    const withoutShaped = withoutAttributes(schema, "ask", ["shaped"]);
    return {
      ...withoutShaped,
      types: withoutShaped.types.filter(
        ({ name }) => name !== "decision" && name !== "reading" && name !== "plan_role"
      ),
    };
  };
  expect(schemaCreatable(compiledBlockSchema)).toBe(
    schemaCreatable(withoutTheNewBlocks(compiledBlockSchema))
  );
  expect(schemaCreatable(withoutImage)).toBe(schemaCreatable(withoutTheNewBlocks(withoutImage)));
  expect(schemaCreatable(withoutImage)).toBeLessThan(version);
  expect(schemaCreatable(raisedByOne(compiledBlockSchema))).toBe(version);
  expect(schemaCreatable(raisedByOne(withoutImage))).toBe(planRole.since);
  expect(schemaCreatable(withoutTheNewBlocks(raisedByOne(withoutImage)))).toBeLessThan(
    planRole.since ?? 1
  );
});

// The browser's R is Go's for the same manifest. pmdoc's
// TestTheImagesLinkAndLinkTitleAreNodeAttributesOfVersion14 and
// TestANodeAttributeCountsTowardTheCreatableVersionOnlyWhereCreated hold `pmdoc.SchemaCreatable`
// to these three manifests and these numbers: the shipped one creates up to its version, since it
// creates the image's link; the one whose image gives no attribute versions, and the one whose
// image's link and link title are read at its version and created only from the next, each create
// up to the `since` of plan_task's merges.
test("the creatable version of each manifest pmdoc holds SchemaCreatable to is Go's", () => {
  const version = compiledBlockSchema.version;
  const merges = compiledBlockSchema.types.find(({ name }) => name === "plan_task")?.attributes
    .merges;
  const held = imageAttributes(compiledBlockSchema);
  if (merges === undefined || held === undefined) {
    throw new Error("the compiled manifest declares plan_task's merges and the image's attributes");
  }
  const staged = Object.fromEntries(
    Object.keys(held).map((name) => [name, { creatable_since: version + 1, since: version }])
  );
  expect(Object.keys(staged).sort()).toEqual(["link", "linkTitle"]);
  expect(schemaCreatable(compiledBlockSchema)).toBe(version);
  expect(schemaCreatable(withImageAttributes(compiledBlockSchema, undefined))).toBe(
    versionsOf(merges).since
  );
  expect(schemaCreatable(withImageAttributes(compiledBlockSchema, staged))).toBe(
    versionsOf(merges).since
  );
});

test("an element the page creates counts toward its creatable version, one it only reads does not", () => {
  expect(schemaCreatable(withFutureBlock(true))).toBe(compiledBlockSchema.version + 1);
  expect(schemaCreatable(withFutureBlock(false))).toBe(
    schemaCreatable(raisedByOne(compiledBlockSchema))
  );
});

test("nodes, node attributes, marks, attributes and enum choices each count toward the creatable version", () => {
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
  const held = imageAttributes(compiledBlockSchema) ?? {};
  expect(
    schemaCreatable(
      raisedByOne(
        withImageAttributes(compiledBlockSchema, {
          ...held,
          width: { creatable_since: version, since: version },
        })
      )
    )
  ).toBe(version);
  expect(
    schemaCreatable(
      raisedByOne(
        withImageAttributes(compiledBlockSchema, {
          ...held,
          width: { creatable_since: version + 1, since: version },
        })
      )
    )
  ).toBe(raised);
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
