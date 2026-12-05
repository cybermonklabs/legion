import { expect, test } from "bun:test";

import type { BlockElementVersions, BlockSchema } from "../../api/types";
import { compiledBlockSchema, editorBlockSchema } from "./schema";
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

/** The manifest without the elements this build introduces, those read from its own version: the
 *  issue tree's criterion block, the attributes the tree adds to the requirement, the plan task and
 *  the check, and the issue item of a plan task's `needs`. */
function withoutTheTreeElements(schema: BlockSchema): BlockSchema {
  const older = (element: BlockElementVersions | undefined) =>
    (element?.since ?? 1) < compiledBlockSchema.version;
  return {
    ...schema,
    types: schema.types.filter(older).map((type) => ({
      ...type,
      attributes: Object.fromEntries(
        Object.entries(type.attributes)
          .filter(([, attribute]) => older(attribute))
          .map(
            ([name, attribute]) =>
              [
                name,
                attribute.items === undefined
                  ? attribute
                  : {
                      ...attribute,
                      items: attribute.items.filter((item) =>
                        older(attribute.item_versions?.[item])
                      ),
                    },
              ] as const
          )
      ),
    })),
  };
}

/** The versions an element of the manifest declares: read from `since` and created from
 *  `creatable_since`, each 1 where the manifest names none, as `schemaCreatable` reads them. */
function versionsOf(element: BlockElementVersions): { creatable: number; since: number } {
  return { creatable: element.creatable_since ?? 1, since: element.since ?? 1 };
}

// The page presents the manifest it was built with: its version V, and R, the highest `since`
// among the elements it may create (`creatable_since` V or less), as Go's `pmdoc.SchemaCreatable`
// computes it. Today's manifest creates every element it reads, and its R is the highest `since`
// of them, whatever that is: the numbers come from the manifest, never from a literal here, so
// raising the manifest does not break this row.
test("the compiled manifest is the page's own, and it creates everything it reads", () => {
  const elements: (BlockElementVersions | undefined)[] = [
    ...(compiledBlockSchema.nodes ?? []),
    ...(compiledBlockSchema.marks ?? []),
    ...compiledBlockSchema.types.flatMap((type) => [
      type,
      ...Object.values(type.attributes).flatMap((attribute) => [
        attribute,
        ...(attribute.choices ?? []).map((choice) => attribute.choice_versions?.[choice]),
        ...(attribute.items ?? []).map((item) => attribute.item_versions?.[item]),
      ]),
    ]),
  ];
  for (const element of elements) {
    expect(element?.creatable_since ?? 1).toBeLessThanOrEqual(compiledBlockSchema.version);
  }
  expect(schemaCreatable(compiledBlockSchema)).toBe(
    Math.max(...elements.map((element) => element?.since ?? 1))
  );
});

// The manifest is at version 15. It reads and creates the issue tree's elements from V - the
// criterion block, the attributes the tree adds to the requirement, the plan task and the check,
// and the issue item kind of a plan task's `needs` (`withoutTheTreeElements`) - so its R is V. It
// reads the plan_role block from V-2 and creates it from V. It reads the decision group - the
// decision and reading blocks and the ask block's `shaped` - from V-3, the version of the build
// that reads it first, and creates it from V-1. It creates `plan_task.merges`, `plan_task.owner`,
// `plan_task.parent`, and `check.subject` and `check.program`, each read from the version before
// the one it is created from, and created by V-3. At V-3 and at V-2, whose builds read the
// decision group and create none of it, R is `merges`'s `since`, the newest of those attributes,
// and each counts toward R: removing the newest created attribute drops R to the next one's
// `since`; there the new blocks, `ask.shaped` and the tree's elements leave R where the same
// manifest without them has it. At V-1, R is the decision group's `since`, V-3, which plan_role
// leaves where it is, and the manifest without the group has R at `merges`'s `since`. At V the
// tree's elements set R at V; without them plan_role sets it at V-2, and without plan_role too the
// decision group holds it at V-3. Beside the manifest's version, the numbers come from the
// manifest, never from a literal here.
test("the compiled manifest is the page's own: it creates the tree's elements from V, plan_role from V after reading it from V-2, the decision group from V-1 after reading it from V-3, and plan_task's merges, owner and parent and check's marks", () => {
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
    "criterion",
  ]);
  const version = compiledBlockSchema.version;
  expect(version).toBe(15);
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
  const ask = compiledBlockSchema.types.find(({ name }) => name === "ask");
  const decision = compiledBlockSchema.types.find(({ name }) => name === "decision");
  const reading = compiledBlockSchema.types.find(({ name }) => name === "reading");
  const planRole = compiledBlockSchema.types.find(({ name }) => name === "plan_role");
  const criterion = compiledBlockSchema.types.find(({ name }) => name === "criterion");
  const shaped = ask?.attributes.shaped;
  if (
    decision === undefined ||
    reading === undefined ||
    planRole === undefined ||
    criterion === undefined ||
    shaped === undefined
  ) {
    throw new Error(
      "the compiled manifest declares the decision, reading, plan_role and criterion blocks and the ask block's shaped"
    );
  }

  // The tree's criterion block is read and created from V; plan_role is read from V-2 and created
  // from V; the decision group is read from V-3 and created from V-1.
  expect(criterion.since).toBe(version);
  expect(criterion.creatable_since).toBe(version);
  expect(planRole.since).toBe(version - 2);
  expect(planRole.creatable_since).toBe(version);
  for (const element of [decision, reading, shaped]) {
    expect(element.since).toBe(version - 3);
    expect(element.creatable_since).toBe(version - 1);
  }
  const withoutTheGroup = (schema: BlockSchema): BlockSchema => {
    const withoutShaped = withoutAttributes(schema, "ask", ["shaped"]);
    return {
      ...withoutShaped,
      types: withoutShaped.types.filter(({ name }) => name !== "decision" && name !== "reading"),
    };
  };
  const withoutPlanRole = (schema: BlockSchema): BlockSchema => ({
    ...schema,
    types: schema.types.filter(({ name }) => name !== "plan_role"),
  });

  expect(merges).toMatchObject({ choices: ["true", "false"], kind: "enum" });
  expect(owner.kind).toBe("string");
  expect(parent.kind).toBe("block[]");
  for (const attribute of [merges, owner, parent, subject, program]) {
    const { creatable, since } = versionsOf(attribute);
    expect(creatable).toBeLessThanOrEqual(version - 3);
    expect(since).toBe(creatable - 1);
  }
  expect(versionsOf(program).since).toBe(versionsOf(subject).since);

  // At V-3, the build that reads the decision group first, and at V-2, the build that reads
  // plan_role first, R is `merges`'s `since`, each created attribute counts toward it, and the new
  // blocks, `ask.shaped` and the tree's elements count for nothing.
  const newestFirst = ["merges", "owner", "parent"];
  const nextCreated = [owner, parent, subject];
  for (const reads of [version - 3, version - 2]) {
    const schema: BlockSchema = { ...compiledBlockSchema, version: reads };
    expect(schemaCreatable(schema)).toBe(versionsOf(merges).since);
    expect(schemaCreatable(schema)).toBeLessThan(version - 3);
    for (const [index, name] of newestFirst.entries()) {
      const creatable = schemaCreatable(
        withoutAttributes(schema, "plan_task", newestFirst.slice(0, index + 1))
      );
      expect(creatable).toBeLessThan(versionsOf(task.attributes[name]).since);
      expect(creatable).toBe(versionsOf(nextCreated[index]).since);
    }
    expect(schemaCreatable(schema)).toBe(
      schemaCreatable(withoutPlanRole(withoutTheGroup(withoutTheTreeElements(schema))))
    );
  }

  // At V-1, the decision group sets R at V-3 and plan_role counts for nothing; without the group,
  // R is `merges`'s `since`, below V-3.
  const createsTheGroup: BlockSchema = { ...compiledBlockSchema, version: version - 1 };
  expect(schemaCreatable(createsTheGroup)).toBe(version - 3);
  expect(schemaCreatable(withoutPlanRole(createsTheGroup))).toBe(version - 3);
  expect(schemaCreatable(withoutTheGroup(createsTheGroup))).toBe(versionsOf(merges).since);

  // At V, the tree's elements set R at V; without them plan_role sets it at V-2, and without
  // plan_role too the decision group holds it at V-3.
  expect(schemaCreatable(compiledBlockSchema)).toBe(version);
  const beforeTheTree = withoutTheTreeElements(compiledBlockSchema);
  expect(schemaCreatable(beforeTheTree)).toBe(version - 2);
  expect(schemaCreatable(withoutPlanRole(beforeTheTree))).toBe(version - 3);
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

// A document of an issue whose tree read answers `view_of` is edited under a schema in which a
// requirement may not be created, by the type's own `creatable_since`, and nothing else differs;
// every other document is edited under the compiled manifest itself.
test("a view's document gets a schema that may not create a requirement, every other document the compiled one", () => {
  const view = editorBlockSchema("CORE-1");
  const requirement = view.types.find(({ name }) => name === "requirement");
  const compiled = compiledBlockSchema.types.find(({ name }) => name === "requirement");
  expect(requirement).toBeDefined();
  expect(requirement?.creatable_since ?? 1).toBeGreaterThan(view.version);
  expect(compiled?.creatable_since ?? 1).toBeLessThanOrEqual(compiledBlockSchema.version);
  expect({ ...requirement, creatable_since: undefined }).toEqual({
    ...compiled,
    creatable_since: undefined,
  });
  expect(view.types.filter(({ name }) => name !== "requirement")).toEqual(
    compiledBlockSchema.types.filter(({ name }) => name !== "requirement")
  );
  expect({ ...view, types: [] }).toEqual({ ...compiledBlockSchema, types: [] });
  for (const viewOf of [null, undefined, ""]) {
    expect(editorBlockSchema(viewOf)).toBe(compiledBlockSchema);
  }
});
