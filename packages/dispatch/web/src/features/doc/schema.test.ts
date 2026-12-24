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

function imageAttributes(schema: BlockSchema): Record<string, BlockElementVersions> | undefined {
  return schema.nodes?.find(({ name }) => name === "image")?.attribute_versions;
}

function versionsOf(element: BlockElementVersions): { creatable: number; since: number } {
  return { creatable: element.creatable_since ?? 1, since: element.since ?? 1 };
}

const changeRequest: Record<string, string[]> = {
  check: ["statement", "procedure", "runner", "selector", "job", "time_limit", "base", "removes"],
  component: ["name", "kind", "under", "joins", "base", "removes"],
  conclusion: ["statement", "difference", "no_statement"],
  requirement: ["kind", "under", "supports", "about", "base", "removes"],
};

function withoutChangeRequest(schema: BlockSchema): BlockSchema {
  const stripped = Object.entries(changeRequest).reduce(
    (held, [type, names]) => withoutAttributes(held, type, names),
    schema
  );
  return {
    ...stripped,
    types: stripped.types.filter(({ name }) => name !== "component" && name !== "conclusion"),
  };
}

test("the compiled manifest creates the image's link and link title from 24, and the task's size and issue, plan_role, ci_repo and branches from 19", () => {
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
  expect(version).toBe(24);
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
  const at23: BlockSchema = { ...compiledBlockSchema, version: 23 };
  const withoutImage = withImageAttributes(compiledBlockSchema, undefined);
  expect(schemaCreatable(at23)).toBe(18);
  expect(schemaCreatable(withoutImage)).toBe(18);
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
    ...(compiledBlockSchema.nodes ?? []).flatMap((node) => [
      node,
      ...Object.values(node.attribute_versions ?? {}),
    ]),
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
    Array.from({ length: 28 }, () => 25)
  );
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
  const withoutBranchesAndTaskFields = withoutAttributes(withoutBranches(at23), "plan_task", [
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

  expect(schemaCreatable(at23)).toBe(versionsOf(branches).since);
  expect(schemaCreatable(at23)).toBe(18);
  expect(schemaCreatable(withoutTaskMetadata(at23))).toBe(18);
  expect(schemaCreatable(withoutBranches(at23))).toBe(17);
  expect(schemaCreatable(withoutTaskIssue(withoutBranches(at23)))).toBe(16);
  expect(schemaCreatable(withoutTaskMetadata(withoutTaskIssue(withoutBranches(at23))))).toBe(14);
  expect(
    schemaCreatable(withoutCIRepo(withoutTaskMetadata(withoutTaskIssue(withoutBranches(at23)))))
  ).toBe(13);
  expect(schemaCreatable(withoutTaskMetadata(withoutCreatedFrom19(at23)))).toBe(12);
  expect(schemaCreatable({ ...compiledBlockSchema, version: 19 })).toBe(schemaCreatable(at23));
  expect(schemaCreatable(raisedByOne(compiledBlockSchema))).toBe(
    schemaCreatable(compiledBlockSchema)
  );
});

test("the creatable version of each manifest pmdoc holds SchemaCreatable to is Go's", () => {
  const version = compiledBlockSchema.version;
  const held = imageAttributes(compiledBlockSchema);
  if (held === undefined) {
    throw new Error("the compiled manifest declares the image's attributes");
  }
  const staged = Object.fromEntries(
    Object.keys(held).map((name) => [name, { creatable_since: version + 1, since: version }])
  );
  expect(Object.keys(staged).sort()).toEqual(["link", "linkTitle"]);
  expect(schemaCreatable(compiledBlockSchema)).toBe(24);
  expect(schemaCreatable(withImageAttributes(compiledBlockSchema, undefined))).toBe(18);
  expect(schemaCreatable(withImageAttributes(compiledBlockSchema, staged))).toBe(18);
});

test("the task's pull_request, attests and workspace raise the page's creation version at 25", () => {
  const task = compiledBlockSchema.types.find(({ name }) => name === "plan_task");
  expect(task?.attributes.pull_request).toMatchObject({
    kind: "string",
    since: 20,
    creatable_since: 25,
  });
  expect(task?.attributes.attests).toMatchObject({
    kind: "block[]",
    scope: "document",
    targets: ["plan_task"],
    since: 20,
    creatable_since: 25,
  });
  expect(task?.attributes.workspace).toEqual({
    kind: "enum",
    choices: ["issue", "worktree", "pod"],
    since: 22,
    creatable_since: 25,
  });
  const withoutImage = withImageAttributes(compiledBlockSchema, undefined);
  expect(schemaCreatable({ ...withoutImage, version: 20 })).toBe(18);
  expect(schemaCreatable(withoutImage)).toBe(18);
  expect(schemaCreatable({ ...compiledBlockSchema, version: 23 })).toBe(18);
  const at25 = { ...withoutImage, version: 25 };
  expect(schemaCreatable(at25)).toBe(23);
  expect(schemaCreatable(withoutChangeRequest(at25))).toBe(22);
  expect(
    schemaCreatable(withoutAttributes(withoutChangeRequest(at25), "plan_task", ["workspace"]))
  ).toBe(20);
});

test("the reader release stages the change request types and attributes", () => {
  for (const [name, attributes] of Object.entries(changeRequest)) {
    const type = compiledBlockSchema.types.find(({ name: candidate }) => candidate === name);
    if (name === "component" || name === "conclusion") {
      expect(type).toMatchObject({ since: 23, creatable_since: 25 });
    }
    for (const attribute of attributes) {
      expect(type?.attributes[attribute]).toMatchObject({ since: 23, creatable_since: 25 });
    }
  }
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
