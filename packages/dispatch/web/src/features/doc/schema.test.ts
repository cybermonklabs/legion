import { expect, test } from "bun:test";

import type { BlockAttributeKind, BlockElementVersions, BlockSchema } from "../../api/types";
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

/** The manifest with every content shape of its nodes and typed blocks taken out. */
function withoutContentShapes(schema: BlockSchema): BlockSchema {
  return {
    ...schema,
    nodes: schema.nodes?.map(({ content_versions: _, ...node }) => node),
    types: schema.types.map(({ content_versions: _, ...type }) => type),
  };
}

// R is the newest `since` among elements this page may create, not the manifest's version. At the
// manifest's version it is that version, the lists of the four typed blocks, read and created from
// it. Without those content shapes it is 18, check's branches, as at 19; the task's issue, size,
// plan_role and ci_repo, read from earlier versions, are created from 19 too. Removing the newest
// element the page creates drops R to the next one's `since`.
test("the compiled manifest creates the task's size and issue, plan_role, ci_repo and branches from 19", () => {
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

  // The decision group has been creatable since 15. Each element below was read from an earlier
  // version and is created from 19.
  for (const element of [decision, reading, shaped, ...Object.values(decision.attributes)]) {
    expect(versionsOf(element)).toEqual({ creatable: 15, since: 12 });
  }
  expect(versionsOf(planRole)).toEqual({ creatable: 19, since: 13 });
  expect(versionsOf(ciRepo)).toEqual({ creatable: 19, since: 14 });
  expect(versionsOf(branches)).toEqual({ creatable: 19, since: 18 });
  // The manifest stages three elements, plan_task's attests, pull_request and workspace, created
  // from the version after its own; every other node, mark, type, attribute or choice is created
  // from 19 or earlier. The issue-tree form of needs stages apart (issue_tree_creatable_since).
  const creatableVersions = [
    ...(compiledBlockSchema.nodes ?? []),
    ...(compiledBlockSchema.marks ?? []),
    ...compiledBlockSchema.types.flatMap((type) => [
      type,
      ...Object.values(type.attributes).flatMap((attribute) => [
        attribute,
        ...Object.values(attribute.choice_versions ?? {}),
      ]),
    ]),
  ].map((element) => versionsOf(element).creatable);
  expect(creatableVersions.filter((creates) => creates > version)).toEqual([
    version + 1,
    version + 1,
    version + 1,
  ]);
  expect(Math.max(...creatableVersions.filter((creates) => creates <= version))).toBe(19);
  const withoutBranches = (schema: BlockSchema): BlockSchema =>
    withoutAttributes(schema, "check", ["branches"]);
  const withoutCIRepo = (schema: BlockSchema): BlockSchema =>
    withoutAttributes(schema, "check", ["ci_repo"]);
  const withoutDecisionGroup = (schema: BlockSchema): BlockSchema => {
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
  const withoutTaskMetadata = (schema: BlockSchema): BlockSchema =>
    withoutAttributes(schema, "plan_task", ["size", "skills", "docs"]);
  const withoutTaskIssue = (schema: BlockSchema): BlockSchema =>
    withoutAttributes(schema, "plan_task", ["issue"]);
  const withoutCreatedFrom19 = (schema: BlockSchema): BlockSchema =>
    withoutTaskIssue(withoutBranches(withoutCIRepo(withoutPlanRole(schema))));
  const taskMetadata: [string, BlockAttributeKind, number][] = [
    ["size", "minutes", 19],
    ["skills", "string[]", 16],
    ["docs", "string[]", 16],
  ];
  for (const [name, kind, creatable] of taskMetadata) {
    expect(task.attributes[name]).toEqual({
      kind,
      since: 16,
      creatable_since: creatable,
    });
  }
  // The task's issue is read from 17 and created from 19.
  expect(task.attributes.issue).toEqual({
    kind: "issue",
    since: 17,
    creatable_since: 19,
  });
  // At versions 17 and 18, size cannot be created and does not raise R without skills and docs.
  for (const reads of [17, 18]) {
    const schema = { ...compiledBlockSchema, version: reads };
    expect(schemaCreatable(withoutAttributes(schema, "plan_task", ["skills", "docs"]))).toBe(12);
  }
  // From 19, size is creatable. Without the content shapes, the newer branches and issue it raises
  // R to 16; removing size too exposes ci_repo at 14.
  const elements = withoutContentShapes(compiledBlockSchema);
  const withoutBranchesAndTaskFields = withoutAttributes(withoutBranches(elements), "plan_task", [
    "skills",
    "docs",
    "issue",
  ]);
  expect(schemaCreatable(withoutBranchesAndTaskFields)).toBe(16);
  expect(
    schemaCreatable(withoutAttributes(withoutBranchesAndTaskFields, "plan_task", ["size"]))
  ).toBe(14);

  expect(merges).toMatchObject({ choices: ["true", "false"], kind: "enum" });
  expect(owner.kind).toBe("string");
  expect(parent.kind).toBe("block[]");
  expect(ciRepo.kind).toBe("string");
  expect(branches.kind).toBe("string");
  for (const attribute of [merges, owner, parent, subject, program]) {
    const { creatable, since } = versionsOf(attribute);
    expect(creatable).toBeLessThanOrEqual(12);
    expect(since).toBe(creatable - 1);
  }
  expect(versionsOf(program).since).toBe(versionsOf(subject).since);

  // Before the decision group becomes creatable, each earlier task attribute counts toward R; the
  // elements created from 19 and the decision group count for nothing.
  const newestFirst = ["merges", "owner", "parent"];
  const nextCreated = [owner, parent, subject];
  for (const reads of [12, 13, 14]) {
    const schema: BlockSchema = { ...compiledBlockSchema, version: reads };
    expect(schemaCreatable(schema)).toBe(versionsOf(merges).since);
    expect(schemaCreatable(schema)).toBeLessThan(12);
    for (const [index, name] of newestFirst.entries()) {
      const creatable = schemaCreatable(
        withoutAttributes(schema, "plan_task", newestFirst.slice(0, index + 1))
      );
      expect(creatable).toBeLessThan(versionsOf(task.attributes[name]).since);
      expect(creatable).toBe(versionsOf(nextCreated[index]).since);
    }
    expect(schemaCreatable(schema)).toBe(
      schemaCreatable(withoutCreatedFrom19(withoutDecisionGroup(schema)))
    );
  }
  // Version 15 creates the decision group, whose first reader is version 12.
  expect(schemaCreatable({ ...compiledBlockSchema, version: 15 })).toBe(12);

  // At 18, skills and docs set R at 16; size and the other elements created from 19 count for
  // nothing. Without task metadata, the decision group still sets R at 12; removing that group
  // exposes the previously created task attributes.
  const before: BlockSchema = { ...compiledBlockSchema, version: 18 };
  expect(schemaCreatable(before)).toBe(16);
  expect(schemaCreatable(withoutCreatedFrom19(before))).toBe(16);
  expect(schemaCreatable(withoutTaskMetadata(before))).toBe(12);
  expect(schemaCreatable(withoutDecisionGroup(withoutTaskMetadata(before)))).toBe(
    versionsOf(merges).since
  );

  // At this manifest's version the four content shapes set R to that version. Without them,
  // `branches` sets R to 18, as at 19, with or without task metadata; without `branches`, the
  // task's issue sets R at 17; without both, task metadata sets R at 16. Removing those exposes
  // ci_repo, then plan_role, then the decision group, in their reader order. pull_request, attests
  // and workspace, created from the version after this one, raise R at no version up to it.
  const shapes = compiledBlockSchema.types.flatMap((type) =>
    Object.values(type.content_versions ?? {})
  );
  expect(shapes).toHaveLength(4);
  for (const shape of shapes) {
    expect(shape).toEqual({ creatable_since: version, since: version });
  }
  expect(schemaCreatable(compiledBlockSchema)).toBe(version);
  expect(schemaCreatable(elements)).toBe(versionsOf(branches).since);
  expect(schemaCreatable(elements)).toBe(18);
  expect(schemaCreatable(withoutTaskMetadata(elements))).toBe(18);
  expect(schemaCreatable(withoutBranches(elements))).toBe(17);
  expect(schemaCreatable(withoutTaskIssue(withoutBranches(elements)))).toBe(16);
  expect(schemaCreatable(withoutTaskMetadata(withoutTaskIssue(withoutBranches(elements))))).toBe(
    14
  );
  expect(
    schemaCreatable(withoutCIRepo(withoutTaskMetadata(withoutTaskIssue(withoutBranches(elements)))))
  ).toBe(13);
  expect(schemaCreatable(withoutTaskMetadata(withoutCreatedFrom19(elements)))).toBe(12);
  expect(schemaCreatable({ ...elements, version: 19 })).toBe(schemaCreatable(elements));
  expect(schemaCreatable(raisedByOne(compiledBlockSchema))).toBe(
    schemaCreatable(compiledBlockSchema)
  );
});

test("the task's pull_request, attests and workspace do not raise the page's creation version until the version after the manifest's", () => {
  const next = compiledBlockSchema.version + 1;
  const task = compiledBlockSchema.types.find(({ name }) => name === "plan_task");
  expect(task?.attributes.pull_request).toMatchObject({
    kind: "string",
    since: 20,
    creatable_since: next,
  });
  expect(task?.attributes.attests).toMatchObject({
    kind: "block[]",
    scope: "document",
    targets: ["plan_task"],
    since: 20,
    creatable_since: next,
  });
  expect(task?.attributes.workspace).toEqual({
    kind: "enum",
    choices: ["issue", "worktree", "pod"],
    since: 22,
    creatable_since: next,
  });
  expect(task?.attributes.needs).toMatchObject({ issue_tree_creatable_since: next });
  const elements = withoutContentShapes(compiledBlockSchema);
  expect(schemaCreatable({ ...elements, version: 20 })).toBe(18);
  expect(schemaCreatable(elements)).toBe(18);
  expect(schemaCreatable({ ...elements, version: next })).toBe(22);
});
test("an element the page creates counts toward its creatable version, one it only reads does not", () => {
  expect(schemaCreatable(withFutureBlock(true))).toBe(compiledBlockSchema.version + 1);
  expect(schemaCreatable(withFutureBlock(false))).toBe(
    schemaCreatable(raisedByOne(compiledBlockSchema))
  );
});

/** The compiled manifest at the version after its own, its requirement holding a content shape
 *  read from that version and created from `creatableSince`, or never where that is null. */
function withRequirementShape(creatableSince: number | null): BlockSchema {
  const version = compiledBlockSchema.version + 1;
  return {
    ...compiledBlockSchema,
    types: compiledBlockSchema.types.map((type) =>
      type.name === "requirement"
        ? {
            ...type,
            content_versions: { "block+": { creatable_since: creatableSince, since: version } },
          }
        : type
    ),
    version,
  };
}

test("a content shape created from no version counts nothing, also after an unrelated raise, and one created from the page's version counts its since", () => {
  const since = compiledBlockSchema.version + 1;
  const raisedTwice = raisedByOne(raisedByOne(compiledBlockSchema));
  // Below the shape's since, so a shape counted by mistake would show.
  expect(schemaCreatable(raisedTwice)).toBeLessThan(since);
  expect(schemaCreatable(withRequirementShape(null))).toBe(
    schemaCreatable(raisedByOne(compiledBlockSchema))
  );
  expect(schemaCreatable(raisedByOne(withRequirementShape(null)))).toBe(
    schemaCreatable(raisedTwice)
  );
  expect(schemaCreatable(withRequirementShape(since))).toBe(since);
  expect(schemaCreatable(raisedByOne(withRequirementShape(since)))).toBe(since);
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
