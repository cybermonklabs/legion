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
// computes it. It reads the decision group - the decision and reading blocks, every attribute of
// decision and the ask block's `shaped` - from G, the version of the build that reads it first,
// and creates it from a later version no later than V, so the page writes it. It reads the
// plan_role block, then the check block's `ci_repo`, then the check block's `branches`, each from
// a version after G and no later than V, and creates each from V+1, so the page writes none of
// them. It creates `plan_task.merges`, `plan_task.owner`, `plan_task.parent`, and `check.subject`
// and `check.program`, each read from the version before the one it is created from, and created
// by G. At G and at the versions that read plan_role and `ci_repo` first, whose builds create none
// of the decision group, R is `merges`'s `since`, the newest of those attributes, and each counts
// toward R: removing the newest created attribute drops R to the next one's `since`; there the new
// blocks, `ask.shaped`, `ci_repo` and `branches` leave R where the same manifest without them has
// it. At V, R is G, which plan_role, `ci_repo` and `branches` leave where it is, and the manifest
// without the group has R below G. In the manifest at V+1, `branches` sets R; without `branches`,
// `ci_repo` sets it; without both, plan_role sets it; and without all three, the decision group
// holds R at G. Every number comes from the manifest, never from a literal here.
test("the compiled manifest is the page's own: it creates plan_task's merges, owner and parent and check's marks, creates the decision group it read first, and reads plan_role, check's ci_repo and check's branches, in that order, before creating them from V+1", () => {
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
  const branches = check?.attributes.branches;
  if (
    check === undefined ||
    subject === undefined ||
    program === undefined ||
    ciRepo === undefined ||
    branches === undefined
  ) {
    throw new Error(
      "the compiled manifest declares the check block's subject, program, ci_repo and branches"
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

  // The decision group is read from G and created after G, by V; plan_role, check's ci_repo and
  // check's branches are read in that order, after G and by V, and each is created from V+1.
  const group = versionsOf(decision);
  for (const element of [decision, reading, shaped, ...Object.values(decision.attributes)]) {
    expect(versionsOf(element)).toEqual(group);
  }
  expect(group.since).toBeLessThan(group.creatable);
  expect(group.creatable).toBeLessThanOrEqual(version);
  const staged = [planRole, ciRepo, branches].map(versionsOf);
  let readBefore = group.since;
  for (const element of staged) {
    expect(element.creatable).toBe(version + 1);
    expect(element.since).toBeGreaterThan(readBefore);
    expect(element.since).toBeLessThanOrEqual(version);
    readBefore = element.since;
  }
  const [planRoleSince = 0, ciRepoSince = 0, branchesSince = 0] = staged.map(({ since }) => since);
  expect(ciRepoSince).toBeLessThan(group.creatable);
  const withoutBranches = (schema: BlockSchema): BlockSchema =>
    withoutAttributes(schema, "check", ["branches"]);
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
  const withoutTheStaged = (schema: BlockSchema): BlockSchema =>
    withoutBranches(withoutCIRepo(withoutPlanRole(schema)));

  expect(merges).toMatchObject({ choices: ["true", "false"], kind: "enum" });
  expect(owner.kind).toBe("string");
  expect(parent.kind).toBe("block[]");
  expect(ciRepo.kind).toBe("string");
  expect(branches.kind).toBe("string");
  for (const attribute of [merges, owner, parent, subject, program]) {
    const { creatable, since } = versionsOf(attribute);
    expect(creatable).toBeLessThanOrEqual(group.since);
    expect(since).toBe(creatable - 1);
  }
  expect(versionsOf(program).since).toBe(versionsOf(subject).since);

  // At G, the build that reads the decision group first, at the build that reads plan_role first,
  // and at the build that reads `ci_repo` first, R is `merges`'s `since`, each created attribute
  // counts toward it, and the new blocks, `ask.shaped`, `ci_repo` and `branches` count for nothing.
  const newestFirst = ["merges", "owner", "parent"];
  const nextCreated = [owner, parent, subject];
  for (const reads of [group.since, planRoleSince, ciRepoSince]) {
    const schema: BlockSchema = { ...compiledBlockSchema, version: reads };
    expect(schemaCreatable(schema)).toBe(versionsOf(merges).since);
    expect(schemaCreatable(schema)).toBeLessThan(group.since);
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

  // At V, the decision group sets R at G, and plan_role, `ci_repo` and `branches` count for
  // nothing; without the group, R is `merges`'s `since`, below G.
  expect(schemaCreatable(compiledBlockSchema)).toBe(group.since);
  expect(schemaCreatable(withoutTheStaged(compiledBlockSchema))).toBe(group.since);
  expect(schemaCreatable(withoutTheGroup(compiledBlockSchema))).toBe(versionsOf(merges).since);

  // At V+1, `branches` sets R; without it, `ci_repo` sets R; without both, plan_role sets R;
  // without all three, the decision group holds R at G.
  const next = raisedByOne(compiledBlockSchema);
  expect(schemaCreatable(next)).toBe(branchesSince);
  expect(schemaCreatable(withoutBranches(next))).toBe(ciRepoSince);
  expect(schemaCreatable(withoutCIRepo(withoutBranches(next)))).toBe(planRoleSince);
  expect(schemaCreatable(withoutTheStaged(next))).toBe(group.since);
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
