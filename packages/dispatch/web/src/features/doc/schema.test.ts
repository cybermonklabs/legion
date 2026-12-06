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

// The page presents the manifest it was built with: its version V, and R, the highest `since`
// among the elements it may create (`creatable_since` V or less), as Go's `pmdoc.SchemaCreatable`
// computes it. The manifest is at version 16. It reads the math_inline and math_block nodes from
// V and creates them from V+1, so the page writes neither: creation belongs to the page's own
// manifest, never to whichever server answers it during a rolling release. It reads the decision
// group - the decision and reading blocks, every attribute of decision and the ask block's
// `shaped` - from V-4, the version of the build that reads it first, and creates it from V-1, so
// the page writes it. It reads the plan_role block from V-3 and the check block's `ci_repo` from
// V-2 and creates each from V+1, so the page writes neither. It creates `plan_task.merges`,
// `plan_task.owner`, `plan_task.parent`, and `check.subject` and `check.program`, each read from
// the version before the one it is created from, and created by V-4. At V-4, V-3 and V-2, whose
// builds read the decision group and create none of it, R is `merges`'s `since`, the newest of
// those attributes, and each counts toward R: removing the newest created attribute drops R to the
// next one's `since`; there the new blocks, `ask.shaped`, `ci_repo` and the math nodes leave R
// where the same manifest without them has it. At V, R is the decision group's `since`, V-4, which
// plan_role, `ci_repo` and the math nodes leave where it is, and the manifest without the group has
// R below V-4. In the manifest at V+1, the math nodes, read from V, set R; without them, `ci_repo`,
// read from V-2, sets it; without `ci_repo` too, plan_role, read from V-3, sets it; and without all
// of them, the decision group holds R at V-4. Beside the manifest's version, the numbers come from
// the manifest, never from a literal here.
test("the compiled manifest is the page's own: it creates plan_task's merges, owner and parent and check's marks, creates the decision group from V-1 after reading it from V-4, and reads plan_role from V-3, check's ci_repo from V-2 and the math nodes from V before creating them from V+1", () => {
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
  expect(version).toBe(16);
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
  const ciRepo = check?.attributes.ci_repo;
  if (
    check === undefined ||
    subject === undefined ||
    program === undefined ||
    ciRepo === undefined
  ) {
    throw new Error(
      "the compiled manifest declares the check block's subject, program and ci_repo"
    );
  }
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
  const mathNames = ["math_inline", "math_block"];
  const math = mathNames.map((name) => {
    const node = compiledBlockSchema.nodes?.find((node) => node.name === name);
    if (node === undefined) throw new Error(`the compiled manifest declares the ${name} node`);
    return node;
  });

  // The decision group is read from V-4 and created from V-1; plan_role is read from V-3, check's
  // ci_repo from V-2 and the math nodes from V, and each of those is created from V+1.
  for (const element of [decision, reading, shaped, ...Object.values(decision.attributes)]) {
    expect(versionsOf(element)).toEqual({ creatable: version - 1, since: version - 4 });
  }
  expect(versionsOf(planRole)).toEqual({ creatable: version + 1, since: version - 3 });
  expect(versionsOf(ciRepo)).toEqual({ creatable: version + 1, since: version - 2 });
  for (const node of math) {
    expect(versionsOf(node)).toEqual({ creatable: version + 1, since: version });
  }
  const withoutCIRepo = (schema: BlockSchema): BlockSchema =>
    withoutAttributes(schema, "check", ["ci_repo"]);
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
  const withoutMath = (schema: BlockSchema): BlockSchema => ({
    ...schema,
    nodes: schema.nodes?.filter(({ name }) => !mathNames.includes(name)),
  });
  const withoutTheStaged = (schema: BlockSchema): BlockSchema =>
    withoutMath(withoutCIRepo(withoutPlanRole(schema)));

  expect(merges).toMatchObject({ choices: ["true", "false"], kind: "enum" });
  expect(owner.kind).toBe("string");
  expect(parent.kind).toBe("block[]");
  expect(ciRepo.kind).toBe("string");
  for (const attribute of [merges, owner, parent, subject, program]) {
    const { creatable, since } = versionsOf(attribute);
    expect(creatable).toBeLessThanOrEqual(version - 4);
    expect(since).toBe(creatable - 1);
  }
  expect(versionsOf(program).since).toBe(versionsOf(subject).since);

  // At V-4, the build that reads the decision group first, at V-3, the build that reads plan_role
  // first, and at V-2, the build that reads `ci_repo` first, R is `merges`'s `since`, each created
  // attribute counts toward it, and the new blocks, `ask.shaped`, `ci_repo` and the math nodes
  // count for nothing.
  const newestFirst = ["merges", "owner", "parent"];
  const nextCreated = [owner, parent, subject];
  for (const reads of [version - 4, version - 3, version - 2]) {
    const schema: BlockSchema = { ...compiledBlockSchema, version: reads };
    expect(schemaCreatable(schema)).toBe(versionsOf(merges).since);
    expect(schemaCreatable(schema)).toBeLessThan(version - 4);
    for (const [index, name] of newestFirst.entries()) {
      const creatable = schemaCreatable(
        withoutAttributes(schema, "plan_task", newestFirst.slice(0, index + 1))
      );
      expect(creatable).toBeLessThan(versionsOf(task.attributes[name]).since);
      expect(creatable).toBe(versionsOf(nextCreated[index]).since);
    }
    expect(schemaCreatable(schema)).toBe(
      schemaCreatable(withoutTheStaged(withoutTheGroup(schema)))
    );
  }

  // At V, the decision group sets R at V-4, and plan_role, `ci_repo` and the math nodes count for
  // nothing; without the group, R is `merges`'s `since`, below V-4.
  expect(schemaCreatable(compiledBlockSchema)).toBe(version - 4);
  expect(schemaCreatable(withoutTheStaged(compiledBlockSchema))).toBe(version - 4);
  expect(schemaCreatable(withoutTheGroup(compiledBlockSchema))).toBe(versionsOf(merges).since);

  // At V+1, the math nodes set R at V; without them, `ci_repo` sets R at V-2; without it too,
  // plan_role sets R at V-3; without all of them, the decision group holds R at V-4.
  const next = raisedByOne(compiledBlockSchema);
  expect(schemaCreatable(next)).toBe(version);
  expect(schemaCreatable(withoutMath(next))).toBe(version - 2);
  expect(schemaCreatable(withoutCIRepo(withoutMath(next)))).toBe(version - 3);
  expect(schemaCreatable(withoutTheStaged(next))).toBe(version - 4);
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
