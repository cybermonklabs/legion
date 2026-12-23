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

// R is the newest `since` among elements this page may create, not the manifest's version. The
// image's `link` and `linkTitle` are read and created from V, 23, while the image node keeps the
// versions it had, so R is V: a page built before them presents an earlier version, below the R
// of every process of this build, which admits it read-only. At 22, and without the image's link,
// R is 18, check's branches; the task's issue, size, plan_role and ci_repo, read from earlier
// versions, are created from 19 too; the task's pull_request and attests, read from 20, and its
// workspace, read from 22, are created from 24. Removing the newest element the page creates drops
// R to the next one's `since`.
test("the compiled manifest creates the image's link and link title from 23, and the task's size and issue, plan_role, ci_repo and branches from 19", () => {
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
  expect(version).toBe(23);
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
  // The build of 22, the release before: it reads no image link, so it creates what this build
  // creates but the link.
  const at22: BlockSchema = { ...compiledBlockSchema, version: 22 };
  const withoutImage = withImageAttributes(compiledBlockSchema, undefined);
  expect(schemaCreatable(at22)).toBe(18);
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
  // The manifest stages three elements, each created only after this version: the task's attests,
  // pull_request and workspace, each from 24, in the attributes' order. The issue-tree form of
  // needs stages apart (issue_tree_creatable_since).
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
  expect(creatableVersions.filter((creates) => creates > version)).toEqual([24, 24, 24]);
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
  // At versions 17 and 18, size cannot be created and does not raise R without skills and docs.
  for (const reads of [17, 18]) {
    const schema = { ...compiledBlockSchema, version: reads };
    expect(schemaCreatable(withoutAttributes(schema, "plan_task", ["skills", "docs"]))).toBe(12);
  }
  // At 19, size becomes creatable. Without the newer branches and issue it raises R to 16;
  // removing size too exposes ci_repo at 14.
  const withoutBranchesAndTaskFields = withoutAttributes(withoutBranches(at22), "plan_task", [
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

  // At 22, `branches` sets R to 18, with or without task metadata; without `branches`, the task's
  // issue sets R at 17; without both, task metadata sets R at 16. Removing those exposes ci_repo,
  // then plan_role, then the decision group, in their reader order. Version 19 has that R too.
  // pull_request, attests and workspace, created from 24, raise R at no version below 24. At 23,
  // the image's link sets R at 23, and a version above keeps that R.
  expect(schemaCreatable(at22)).toBe(versionsOf(branches).since);
  expect(schemaCreatable(at22)).toBe(18);
  expect(schemaCreatable(withoutTaskMetadata(at22))).toBe(18);
  expect(schemaCreatable(withoutBranches(at22))).toBe(17);
  expect(schemaCreatable(withoutTaskIssue(withoutBranches(at22)))).toBe(16);
  expect(schemaCreatable(withoutTaskMetadata(withoutTaskIssue(withoutBranches(at22))))).toBe(14);
  expect(
    schemaCreatable(withoutCIRepo(withoutTaskMetadata(withoutTaskIssue(withoutBranches(at22)))))
  ).toBe(13);
  expect(schemaCreatable(withoutTaskMetadata(withoutCreatedFrom19(at22)))).toBe(12);
  expect(schemaCreatable({ ...compiledBlockSchema, version: 19 })).toBe(schemaCreatable(at22));
  expect(schemaCreatable(raisedByOne(compiledBlockSchema))).toBe(
    schemaCreatable(compiledBlockSchema)
  );
});

// The browser's R is Go's for the same manifest: pmdoc's manifest_test.go holds
// `pmdoc.SchemaCreatable` to these three manifests and these numbers. The shipped one creates up
// to its version, since it creates the image's link; the one whose image gives no attribute
// versions, and the one whose image's link and link title are read at its version and created
// only from the next, each create up to the `since` of check's branches.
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
  expect(schemaCreatable(compiledBlockSchema)).toBe(23);
  expect(schemaCreatable(withImageAttributes(compiledBlockSchema, undefined))).toBe(18);
  expect(schemaCreatable(withImageAttributes(compiledBlockSchema, staged))).toBe(18);
});

// Without the image's link, which sets R at 23, the task's pull_request, attests and workspace
// show they raise R only from 24, the version that creates them: workspace, read from 22, sets R
// there, and without it pull_request and attests set it at their since, 20.
test("the task's pull_request, attests and workspace raise the page's creation version at 24", () => {
  const task = compiledBlockSchema.types.find(({ name }) => name === "plan_task");
  expect(task?.attributes.pull_request).toMatchObject({
    kind: "string",
    since: 20,
    creatable_since: 24,
  });
  expect(task?.attributes.attests).toMatchObject({
    kind: "block[]",
    scope: "document",
    targets: ["plan_task"],
    since: 20,
    creatable_since: 24,
  });
  expect(task?.attributes.workspace).toEqual({
    kind: "enum",
    choices: ["issue", "worktree", "pod"],
    since: 22,
    creatable_since: 24,
  });
  const withoutImage = withImageAttributes(compiledBlockSchema, undefined);
  expect(schemaCreatable({ ...withoutImage, version: 20 })).toBe(18);
  expect(schemaCreatable(withoutImage)).toBe(18);
  const at24 = { ...withoutImage, version: 24 };
  expect(schemaCreatable(at24)).toBe(22);
  expect(schemaCreatable(withoutAttributes(at24, "plan_task", ["workspace"]))).toBe(20);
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
