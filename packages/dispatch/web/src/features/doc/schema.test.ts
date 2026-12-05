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
// computes it. Version 16 creates `check.branches`, read from 15, so R is 15. Without it,
// R is 11, from `plan_task.merges`. Removing the newest created attribute drops R to the next
// one's `since`. Version 17 can also create `check.ci_repo`, read from 14, `plan_role`, read from
// 13, and `decision`, `reading`, every attribute of `decision` and `ask.shaped`, read from 12. At
// 17, removing `branches` makes R 14. Removing `ci_repo` too makes R 13, and removing `plan_role`
// as well makes R 12.
test("the compiled manifest creates plan and check attributes and stages new blocks and attributes", () => {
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
  expect(merges).toMatchObject({ choices: ["true", "false"], kind: "enum" });
  expect(owner.kind).toBe("string");
  expect(parent.kind).toBe("block[]");
  expect(merges).toMatchObject({ creatable_since: 12, since: 11 });
  expect(owner).toMatchObject({ creatable_since: 9, since: 8 });
  expect(parent).toMatchObject({ creatable_since: 8, since: 7 });
  expect(ciRepo.kind).toBe("string");
  for (const attribute of [merges, owner, parent, subject, program]) {
    const { creatable, since } = versionsOf(attribute);
    expect(creatable).toBeLessThanOrEqual(version);
    expect(since).toBe(creatable - 1);
  }
  const withoutBranches = withoutAttributes(compiledBlockSchema, "check", ["branches"]);
  expect(schemaCreatable(withoutBranches)).toBe(versionsOf(merges).since);
  const newestFirst = ["merges", "owner", "parent"];
  const nextCreated = [owner, parent, subject];
  for (const [index, name] of newestFirst.entries()) {
    const creatable = schemaCreatable(
      withoutAttributes(withoutBranches, "plan_task", newestFirst.slice(0, index + 1))
    );
    expect(creatable).toBeLessThan(versionsOf(task.attributes[name]).since);
    expect(creatable).toBe(versionsOf(nextCreated[index]).since);
  }
  expect(versionsOf(program).since).toBe(versionsOf(subject).since);
  expect(check.attributes.branches).toMatchObject({
    creatable_since: 16,
    kind: "string",
    since: 15,
  });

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
  expect(versionsOf(ciRepo)).toEqual({ creatable: version + 1, since: 14 });
  expect(planRole.since).toBe(13);
  expect(planRole.creatable_since).toBe(version + 1);
  for (const element of [decision, reading, shaped, ...Object.values(decision.attributes)]) {
    expect(element.since).toBe(12);
    expect(element.creatable_since).toBe(version + 1);
  }
  const withoutCIRepo = (schema: BlockSchema): BlockSchema =>
    withoutAttributes(schema, "check", ["ci_repo"]);
  const withoutTheNewBlocks = (schema: BlockSchema): BlockSchema => {
    const withoutShaped = withoutAttributes(schema, "ask", ["shaped"]);
    return {
      ...withoutShaped,
      types: withoutShaped.types.filter(
        ({ name }) => name !== "decision" && name !== "reading" && name !== "plan_role"
      ),
    };
  };
  const withoutNewBlocks = withoutTheNewBlocks(compiledBlockSchema);
  const withoutPlanRole = {
    ...compiledBlockSchema,
    types: compiledBlockSchema.types.filter(({ name }) => name !== "plan_role"),
  };
  const withoutBranchesOrCIRepo = withoutCIRepo(withoutBranches);
  const withoutBranchesCIRepoOrPlanRole = withoutAttributes(
    withoutCIRepo(withoutPlanRole),
    "check",
    ["branches"]
  );
  const withoutStaged = withoutTheNewBlocks(withoutBranchesOrCIRepo);
  expect(schemaCreatable(compiledBlockSchema)).toBe(15);
  expect(schemaCreatable(raisedByOne(compiledBlockSchema))).toBe(15);
  expect(schemaCreatable(raisedByOne(withoutBranches))).toBe(14);
  expect(schemaCreatable(raisedByOne(withoutBranchesOrCIRepo))).toBe(13);
  expect(schemaCreatable(raisedByOne(withoutPlanRole))).toBe(15);
  expect(schemaCreatable(raisedByOne(withoutBranchesCIRepoOrPlanRole))).toBe(12);
  expect(schemaCreatable(raisedByOne(withoutNewBlocks))).toBe(15);
  expect(schemaCreatable(raisedByOne(withoutStaged))).toBe(versionsOf(merges).since);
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
