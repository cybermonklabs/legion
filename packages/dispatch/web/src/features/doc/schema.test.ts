import { expect, test } from "bun:test";

import type { BlockAttributeKind, BlockElementVersions, BlockSchema } from "../../api/types";
import { compiledBlockSchema } from "./schema";
import { schemaCreatable } from "./schema-creatable";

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

function raisedByOne(schema: BlockSchema): BlockSchema {
  return { ...schema, version: schema.version + 1 };
}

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

function versionsOf(element: BlockElementVersions): { creatable: number; since: number } {
  return { creatable: element.creatable_since ?? 1, since: element.since ?? 1 };
}

function withoutContentShapes(schema: BlockSchema): BlockSchema {
  return {
    ...schema,
    nodes: schema.nodes?.map(({ content_versions: _, ...node }) => node),
    types: schema.types.map(({ content_versions: _, ...type }) => type),
  };
}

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
    "component",
    "conclusion",
  ]);
  const version = compiledBlockSchema.version;
  expect(version).toBe(23);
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

  for (const element of [decision, reading, shaped, ...Object.values(decision.attributes)]) {
    expect(versionsOf(element)).toEqual({ creatable: 15, since: 12 });
  }
  expect(versionsOf(planRole)).toEqual({ creatable: 19, since: 13 });
  expect(versionsOf(ciRepo)).toEqual({ creatable: 19, since: 14 });
  expect(versionsOf(branches)).toEqual({ creatable: 19, since: 18 });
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
  expect(creatableVersions.filter((creates) => creates > version)).toEqual(
    Array.from({ length: 28 }, () => 24)
  );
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
  expect(task.attributes.issue).toEqual({
    kind: "issue",
    since: 17,
    creatable_since: 19,
  });
  for (const reads of [17, 18]) {
    const schema = { ...compiledBlockSchema, version: reads };
    expect(schemaCreatable(withoutAttributes(schema, "plan_task", ["skills", "docs"]))).toBe(12);
  }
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
  expect(schemaCreatable({ ...compiledBlockSchema, version: 15 })).toBe(12);

  const before: BlockSchema = { ...compiledBlockSchema, version: 18 };
  expect(schemaCreatable(before)).toBe(16);
  expect(schemaCreatable(withoutCreatedFrom19(before))).toBe(16);
  expect(schemaCreatable(withoutTaskMetadata(before))).toBe(12);
  expect(schemaCreatable(withoutDecisionGroup(withoutTaskMetadata(before)))).toBe(
    versionsOf(merges).since
  );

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

test("the reader release stages the change request types and attributes", () => {
  const changeRequest = {
    check: ["statement", "procedure", "runner", "selector", "job", "time_limit", "base", "removes"],
    component: ["name", "kind", "under", "joins", "base", "removes"],
    conclusion: ["statement", "difference", "no_statement"],
    requirement: ["kind", "under", "supports", "about", "base", "removes"],
  };
  for (const [name, attributes] of Object.entries(changeRequest)) {
    const type = compiledBlockSchema.types.find(({ name: candidate }) => candidate === name);
    if (name === "component" || name === "conclusion") {
      expect(type).toMatchObject({ since: 23, creatable_since: 24 });
    }
    for (const attribute of attributes) {
      expect(type?.attributes[attribute]).toMatchObject({ since: 23, creatable_since: 24 });
    }
  }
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
