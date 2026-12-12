import { readFileSync } from "node:fs";
import type { components } from "@legion/contracts/dispatch-api";
import { formatBlockReference } from "@legion/contracts/dispatch-block-ref";
import type { Page, TestInfo } from "@playwright/test";
import { z } from "zod";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssueArtifact,
  createMessage,
  dashboardOrigin,
  declineAsk,
  editArtifact,
  editComment,
  getArtifact,
  getArtifactBlocks,
  getCommentBlocks,
  getIssueDecisions,
  getIssueResults,
  getMessageBlocks,
  handAskOn,
  keepDecision,
  listComments,
  listIssueArtifacts,
  listIssueAsks,
  recordCheckResult,
  requestApproval,
  resolveAsk,
  resolveComment,
  userHeaders,
  withOpenedAsk,
} from "../api";
import { seedAddressBounds } from "../fixtures/redesign/address-bound";
import { seedChildren } from "../fixtures/redesign/children";
import { seedDeepThread } from "../fixtures/redesign/deep-thread";
import { seedDocuments } from "../fixtures/redesign/documents";
import { seedLensChain } from "../fixtures/redesign/lens-chain";
import { seedLongExchange } from "../fixtures/redesign/long-exchange";
import { seedMissingEvidence } from "../fixtures/redesign/missing-evidence";
import { seedOutlinePaging } from "../fixtures/redesign/outline-paging";
import { seedPerformance } from "../fixtures/redesign/perf-seed";
import { seedResultPaging } from "../fixtures/redesign/result-paging";
import {
  asFixtureAgent,
  fixtureRequest,
  requirement,
  seedOwner,
  wordsAtLength,
} from "../fixtures/redesign/shape";
import { seedTaskGraph } from "../fixtures/redesign/task-graph";
import { seedThreads } from "../fixtures/redesign/threads";
import { seedVersions } from "../fixtures/redesign/versions";
import { DECISION_VARIANTS } from "./decisions";
import {
  type ExpectedAsk,
  type ExpectedLens,
  type ExpectedNode,
  type FixtureName,
  PendingCapability,
  type ScenarioFixture,
  type ScenarioSource,
} from "./scenario-types";

const capabilityEvidenceSchema = z.record(
  z.string().regex(/^[1-9]\d*$/),
  z.strictObject({
    path: z.string().startsWith("/"),
    property: z.array(z.string()),
    expected: z.json(),
    carryingCommits: z.array(z.string().regex(/^[0-9a-f]{40}$/)),
    readyCases: z.array(z.string().min(1)),
    testedHead: z.string().regex(/^[0-9a-f]{40}$/),
  })
);

function capabilityEvidence(): ScenarioSource["capabilities"] {
  const path = process.env.DISPATCH_E2E_CAPABILITY_EVIDENCE;
  if (path === undefined) return {};
  try {
    return capabilityEvidenceSchema.parse(JSON.parse(readFileSync(path, "utf8")));
  } catch (error) {
    throw new Error(
      `Invalid DISPATCH_E2E_CAPABILITY_EVIDENCE file ${path}: ` +
        (error instanceof Error ? error.message : String(error))
    );
  }
}

type DocumentBlockNodes = (blockId: string) => {
  id: string;
  reference: string;
  block: string;
  artifactId: string;
  slug: string;
};

/** Document metadata supplies the owner-qualified ref_key; the block read supplies stored ids.
 * Authored #b- references stay separate from the store identities used by outline rows. */
async function documentBlockNodes(artifactId: string): Promise<DocumentBlockNodes> {
  const [artifact, blocks] = await Promise.all([
    getArtifact(artifactId),
    getArtifactBlocks(artifactId),
  ]);
  const issue = artifact.issue_key;
  if (!issue || !artifact.ref_key || !Array.isArray(blocks)) {
    throw new Error(
      `document ${artifactId} has no issue, ref_key or block metadata for fixture identities`
    );
  }
  const byId = new Map(blocks.map((block) => [block.id, block]));
  return (blockId: string) => {
    const block = byId.get(blockId);
    if (block === undefined) {
      throw new Error(`document ${artifact.ref_key} has no stored block ${blockId}`);
    }
    return {
      id: `${artifact.ref_key}#${block.id}`,
      block: block.id,
      artifactId: artifact.id,
      slug: artifact.slug,
      reference: formatBlockReference({
        issue,
        document: artifact.slug,
        block: block.id,
      }),
    };
  };
}

async function ordinary(project: string): Promise<ScenarioFixture> {
  const statement = wordsAtLength(2_000, "Amber statement head", "Amber statement tail.");
  const owner = await seedOwner(
    project,
    requirement("r-one", statement) +
      requirement("r-two", "Birch statement has no recorded decision.")
  );
  const reference = `dispatch://${owner.key}/spec#b-r-one`;
  await editArtifact(
    owner.artifact.id,
    {
      ops: [
        {
          after: "end",
          op: "insert",
          markdown: `\n:::decision{#d-one shaped="${reference}" uncertainty="medium" uncertainty_reason="Synthetic measurement may change."}\nCedar recorded decision words.\n:::\n`,
        },
      ],
    },
    asFixtureAgent
  );
  const resource = (
    await createIssueArtifact(owner.key, {
      content: "# Synthetic notes\n\nDune document words.\n",
      name: "synthetic-notes.md",
    })
  ).artifact;
  const open = await createAsk(
    owner.key,
    {
      options: [{ label: "Amber" }, { label: "Birch" }],
      question: "Elm open question?",
      urgency: "med",
    },
    asFixtureAgent
  );
  const answered = await createAsk(
    owner.key,
    { question: "Fern answered question?", urgency: "med" },
    asFixtureAgent
  );
  await answerAsk(answered.id, {
    expected_edited_at: null,
    selected: [],
    text: "Grove recorded answer.",
  });
  const preview = await createAsk(
    owner.key,
    {
      question:
        "Synthetic preview limits: one-node editing comes with the node write path. Node operations, node anchors, criterion write, lens v2, size field, folder resource, the sliced renderer and page width are pending until their supported paths are ready.",
      urgency: "med",
    },
    asFixtureAgent
  );
  const post = await createComment(owner.key, { body: "Heath post words." });
  const reply = await createComment(owner.key, {
    body: "Iris immediate reply words.",
    reply_to: post.id,
  });
  const nested = await createComment(owner.key, {
    body: "Jade deeper reply words.",
    reply_to: reply.id,
  });
  const anchored = await createComment(owner.key, {
    anchor: { artifact: owner.artifact.id, quote: "Amber statement head" },
    body: "Kelp anchored comment words.",
  });
  const verification = (
    await createIssueArtifact(owner.key, {
      name: "verification.md",
      content: `:::check{#c-one serves="${reference} dispatch://${owner.key}/spec#b-r-two" surface="browser" when="before_merge" run="synthetic-read"}\nLime shared check words.\n:::\n`,
    })
  ).artifact;
  await recordCheckResult(
    owner.key,
    {
      check: "c-one",
      commit: "a".repeat(40),
      negative_control: "A mis-parented observation fails.",
      observed: "Moss first observation.",
      role: "tester",
      verdict: "pass",
    },
    asFixtureAgent
  );
  await recordCheckResult(
    owner.key,
    {
      check: "c-one",
      commit: "a".repeat(40),
      negative_control: "A dropped observation fails.",
      observed: "Nutmeg second observation.",
      role: "tester",
      verdict: "fail",
    },
    asFixtureAgent
  );
  const [specNode, checkNode] = await Promise.all([
    documentBlockNodes(owner.artifact.id),
    documentBlockNodes(verification.id),
  ]);
  const node = (id: string, kind: string, words: string, parent?: string): ExpectedNode => ({
    id,
    kind,
    words,
    parent,
  });
  return {
    key: owner.key,
    mode: "document",
    spec: { id: owner.artifact.id, slug: owner.artifact.slug },
    resource: { id: resource.id, name: resource.name, slug: resource.slug },
    statements: [
      { ...specNode("r-one"), kind: "requirement", words: statement },
      {
        ...specNode("r-two"),
        kind: "requirement",
        words: "Birch statement has no recorded decision.",
      },
    ],
    decisions: [
      {
        ...specNode("d-one"),
        kind: "decision",
        words: "Cedar recorded decision words.",
        author: "Synthetic writer",
      },
    ],
    asks: [
      node(open.id, "ask", open.question),
      { ...node(answered.id, "ask", answered.question), answer: "Grove recorded answer." },
    ],
    comments: [
      node(post.id, "comment", post.body),
      node(reply.id, "comment", reply.body, post.id),
      node(nested.id, "comment", nested.body, reply.id),
    ],
    checks: [
      {
        ...checkNode("c-one"),
        kind: "check",
        words: "Lime shared check words.",
        serves: [specNode("r-one").id, specNode("r-two").id],
        results: [],
      },
    ],
    anchored: { ...node(anchored.id, "comment", anchored.body), quote: "Amber statement head" },
    previewQuestion: node(preview.id, "ask", preview.question),
    namedCommit: "a".repeat(40),
  };
}

async function refreshExpected(fixture: ScenarioFixture): Promise<ScenarioFixture> {
  const [comments, asks, results] = await Promise.all([
    listComments(fixture.key),
    listIssueAsks(fixture.key),
    getIssueResults(fixture.key),
  ]);
  const documents = new Map<string, Promise<DocumentBlockNodes>>();
  const references = new Map<string, Promise<string>>();
  const referenceId = (reference: string) => {
    let pending = references.get(reference);
    if (pending === undefined) {
      pending = fixtureRequest<components["schemas"]["GraphReferences"]>(
        `/api/v1/references?from=${encodeURIComponent(reference)}`
      ).then(({ node }) => {
        if (node.kind !== "block" || !node.id) {
          throw new Error(`served reference ${reference} did not resolve to a stored block`);
        }
        return node.id;
      });
      references.set(reference, pending);
    }
    return pending;
  };
  const checks = await Promise.all(
    (results.checks ?? []).map(async (check) => {
      let pending = documents.get(check.artifact_id);
      if (pending === undefined) {
        pending = documentBlockNodes(check.artifact_id);
        documents.set(check.artifact_id, pending);
      }
      const node = (await pending)(check.block_id);
      return {
        ...node,
        reference: check.ref,
        parent: check.issue_key,
        kind: "check",
        words: check.text,
        serves: await Promise.all((check.serves ?? []).map(referenceId)),
        results: (check.results ?? []).map((result) => ({
          id: result.id,
          kind: "result",
          words: result.observed,
          parent: node.id,
          time: result.created_at,
        })),
        total: check.results?.length ?? 0,
      };
    })
  );
  return {
    ...fixture,
    checks,
    comments: comments
      .filter((comment) => comment.anchor === null)
      .map((comment) => ({
        id: comment.id,
        kind: "comment",
        words: comment.body,
        parent: comment.answers ?? comment.reply_to ?? undefined,
        author: comment.author.id,
        time: comment.created_at,
      })),
    asks: asks
      .filter((ask) => ask.id !== fixture.previewQuestion?.id)
      .map((ask) => ({
        ...fixture.asks.find((held) => held.id === ask.id),
        id: ask.id,
        kind: "ask",
        words: ask.question,
        answer: ask.answer?.text ?? undefined,
        state: ask.state,
        selected: ask.answer?.selected ?? [],
      })),
  };
}

async function withPlan(fixture: ScenarioFixture, project: string): Promise<ScenarioFixture> {
  const graph = await seedTaskGraph(fixture.key, project, async (issue, reference) => {
    await fixtureRequest(`/api/v1/issues/${issue}/nodes/${encodeURIComponent(reference)}/state`, {
      state: "overtaken",
    });
  });
  const [planNode, descendantNode] = await Promise.all([
    documentBlockNodes(graph.plan.id),
    documentBlockNodes(graph.descendant.id),
  ]);
  const id = (block: string) => planNode(block).id;
  const descendant = {
    ...descendantNode("t1"),
    parent: graph.child.key,
    kind: "plan_task",
    words: "Synthetic descendant with a shared block id.",
    issue: graph.child.key,
    needs: [],
    serves: fixture.statements.slice(0, 1).map((node) => node.id),
  };
  return {
    ...fixture,
    plan: {
      artifact: { id: graph.plan.id, slug: graph.plan.slug },
      tasks: graph.tasks.map((task) => ({
        ...planNode(task.id),
        parent: task.parent === null ? fixture.key : id(task.parent),
        issue: fixture.key,
        kind: "plan_task",
        words: task.words,
        needs: task.needs.map(id),
        serves: fixture.statements.slice(0, 1).map((node) => node.id),
        state: task.id === "t139" || task.id === "t140" ? "overtaken" : "live",
      })),
      chain: graph.chain.map((task) => id(task.id)),
      cycle: graph.cycle.map(id),
      descendant,
      overtaken: [id("t139"), id("t140")],
    },
  };
}

async function withLenses(fixture: ScenarioFixture, chain: boolean): Promise<ScenarioFixture> {
  const schema =
    await fixtureRequest<components["schemas"]["BlockSchemaRead"]>("/api/v1/schema/blocks");
  const kind = schema.lens_kinds?.find((item) => item.id === "pre-mortem");
  if (kind === undefined) throw new Error("the served catalogue has no pre-mortem kind");
  const first = fixture.statements[0];
  const comment = fixture.comments[0];
  if (first === undefined || comment === undefined) throw new Error("lens fixture has no targets");
  const targets = [
    `dispatch://${fixture.key}/spec#b-r-one`,
    `dispatch://${fixture.key}/comment/${comment.id}`,
    `dispatch://${fixture.key}/artifact/${fixture.resource.slug}`,
    `dispatch://${fixture.key}/comment/${fixture.anchored.id}`,
  ];
  const records: ExpectedLens[] = [];
  for (const on of targets) {
    for (let index = 0; index < 2; index += 1) {
      const lens = await fixtureRequest<components["schemas"]["LensInvoked"]>(
        `/api/v1/issues/${fixture.key}/lenses`,
        {
          on,
          kind: kind.id,
          findings: [`Synthetic finding ${index + 1}.`],
          ...(index === 0 ? { verdict: "Synthetic examination verdict." } : {}),
        }
      );
      records.push({
        id: lens.id,
        reference: lens.address,
        kind: "lens",
        words: lens.verdict ?? "No verdict yet",
        on,
        kindId: kind.id,
        kindWords: kind.words,
        verdict: lens.verdict,
        author: lens.author?.id,
        time: lens.created_at,
        findings: (lens.findings ?? []).map((finding) => ({
          id: finding.id,
          kind: "lens_block",
          words: finding.text,
          parent: lens.id,
        })),
        triggeredBy: [],
        triggered: [],
      });
    }
  }
  const lens = records[0];
  const check = fixture.checks[0];
  if (lens === undefined || check?.reference === undefined) {
    throw new Error("risk fixture has no lens or authoritative check reference");
  }
  const risks = [];
  for (const prevented of [true, false]) {
    const result = await fixtureRequest<components["schemas"]["RiskWritten"]>(
      `/api/v1/issues/${fixture.key}/risks`,
      {
        lens: lens.reference,
        heading: `Synthetic ${prevented ? "covered" : "uncovered"} risk.`,
        early_warning: "Amber early warning.",
        prevention: "Birch prevention.",
        ...(prevented ? { prevented_by: check.reference } : {}),
      }
    );
    risks.push({
      id: result.id,
      kind: "risk",
      words: result.heading,
      lens: lens.id,
      warning: result.early_warning,
      prevention: result.prevention,
      checks: prevented ? [check.id] : [],
    });
  }
  const constraint = await fixtureRequest<components["schemas"]["ConstraintRead"]>(
    `/api/v1/issues/${fixture.key}/constraints`,
    { standard: "Synthetic external standard.", reference: "https://example.com/standard" }
  );
  await fixtureRequest(
    `/api/v1/issues/${fixture.key}/nodes/${encodeURIComponent(targets[0] ?? "")}/pointers`,
    { kind: "constrained_by", action: "append", to: constraint.address }
  );
  const onConstraint = await fixtureRequest<components["schemas"]["LensInvoked"]>(
    `/api/v1/issues/${fixture.key}/lenses`,
    { on: constraint.address, kind: kind.id, findings: ["Synthetic constraint finding."] }
  );
  records.push({
    id: onConstraint.id,
    reference: onConstraint.address,
    kind: "lens",
    words: onConstraint.verdict ?? "No verdict yet",
    on: constraint.address,
    kindId: kind.id,
    kindWords: kind.words,
    verdict: onConstraint.verdict,
    author: onConstraint.author?.id,
    time: onConstraint.created_at,
    findings: (onConstraint.findings ?? []).map((finding) => ({
      id: finding.id,
      kind: "lens_block",
      words: finding.text,
      parent: onConstraint.id,
    })),
    triggeredBy: [],
    triggered: [],
  });
  const constraints = [
    {
      id: constraint.id,
      kind: "constraint",
      words: constraint.standard ?? "",
      reference: constraint.address,
      author: constraint.author?.id,
      time: constraint.created_at,
    },
  ];
  let wholeChain: ExpectedLens[] | undefined;
  if (chain) {
    const seeded = await seedLensChain(fixture.key, targets[0] ?? "", kind.id);
    wholeChain = seeded.lenses.map((item, index) => ({
      id: item.id,
      kind: "lens",
      words: item.verdict ?? "No verdict yet",
      reference: item.address,
      on: item.on,
      kindId: kind.id,
      kindWords: kind.words,
      verdict: item.verdict,
      findings: [],
      triggeredBy: index === 0 ? [] : [seeded.lenses[index - 1]?.address ?? ""],
      triggered:
        index === seeded.lenses.length - 1 ? [] : [seeded.lenses[index + 1]?.address ?? ""],
    }));
  }
  return { ...fixture, lenses: { records, risks, constraints, chain: wholeChain } };
}

async function withCriteria(fixture: ScenarioFixture): Promise<ScenarioFixture> {
  const reference = `dispatch://${fixture.key}/spec#b-r-one`;
  await editArtifact(
    fixture.spec.id,
    {
      ops: [
        {
          after: "end",
          op: "insert",
          markdown:
            `\n:::decision{#d-read shaped="${reference}" uncertainty="low" uncertainty_reason="Synthetic reading base."}\n` +
            "Maple agent decision words.\n" +
            ":::reading{#rd-one}\n" +
            "Oak agent reading words.\n" +
            ":::\n" +
            ":::\n",
        },
      ],
    },
    asFixtureAgent
  );
  const specNode = await documentBlockNodes(fixture.spec.id);
  const decisionNode = specNode("d-read");
  const readingNode = specNode("rd-one");
  return {
    ...fixture,
    decisions: [
      ...fixture.decisions,
      {
        ...decisionNode,
        kind: "decision",
        words: "Maple agent decision words.",
        author: "Synthetic writer",
      },
    ],
    readings: [
      {
        ...readingNode,
        kind: "reading",
        words: "Oak agent reading words.",
        parent: decisionNode.id,
        author: "Synthetic writer",
      },
    ],
  };
}

async function withChildren(fixture: ScenarioFixture, project: string): Promise<ScenarioFixture> {
  const children = await seedChildren(fixture.key, project);
  const other = children.direct[0];
  if (other === undefined) throw new Error("children fixture has no second owner");
  return {
    ...fixture,
    children: {
      direct: children.direct.map((child, index) => ({
        key: child.key,
        title: child.title,
        status: index < 55 ? "done" : child.status,
      })),
      otherKey: other.key,
      progress: children.progress,
    },
  };
}

async function withNodeStates(fixture: ScenarioFixture): Promise<ScenarioFixture> {
  const statement = fixture.statements[0];
  const check = fixture.checks[0];
  const decision = fixture.decisions[0];
  const ask = fixture.asks.find((item) => item.answer === undefined);
  const ancestor = fixture.comments[0];
  if (!statement || !check || !decision || !ask || !ancestor) {
    throw new Error("state fixture requires statements, checks, decisions, questions and comments");
  }
  const proposedAsk = await createAsk(fixture.key, {
    question: "Larch proposed question waiting on the reader?",
    urgency: "med",
  });
  const proposed: ExpectedNode[] = [
    statement,
    check,
    decision,
    { id: proposedAsk.id, kind: "ask", words: proposedAsk.question },
  ];
  const overtakenComment = await createComment(fixture.key, {
    body: "Maple overtaken parent words.",
  });
  const overtakenReply = await createComment(fixture.key, {
    body: "Oak whole child of overtaken words.",
    reply_to: overtakenComment.id,
  });
  const overtakenDecision = (
    await createIssueArtifact(
      fixture.key,
      {
        name: "overtaken-decision.md",
        content: ":::decision{#overtaken}\nPine overtaken decision words.\n:::\n",
      },
      asFixtureAgent
    )
  ).artifact;
  const overtakenNode = (await documentBlockNodes(overtakenDecision.id))("overtaken");
  const overtaken: ExpectedNode[] = [
    ask,
    { id: overtakenComment.id, kind: "comment", words: overtakenComment.body },
    {
      ...overtakenNode,
      kind: "decision",
      words: "Pine overtaken decision words.",
    },
  ];
  for (const [state, nodes] of [
    ["proposed", proposed],
    ["overtaken", overtaken],
  ] as const) {
    for (const node of nodes) {
      if (node.id.includes("#") && node.reference === undefined) {
        throw new Error(`state fixture block ${node.id} has no authoritative reference`);
      }
      const reference = node.reference ?? `dispatch://${fixture.key}/${node.kind}/${node.id}`;
      await fixtureRequest(
        `/api/v1/issues/${fixture.key}/nodes/${encodeURIComponent(reference)}/state`,
        { state }
      );
    }
  }
  const reserved = await createComment(fixture.key, {
    body: "Quartz author-only proposal words.",
    reply_to: ancestor.id,
    visibility: "author",
  });
  await fixtureRequest(
    `/api/v1/issues/${fixture.key}/nodes/` +
      `${encodeURIComponent(`dispatch://${fixture.key}/comment/${reserved.id}`)}/state`,
    { state: "proposed" }
  );
  const visibleChild = await createComment(fixture.key, {
    body: "Reed project-visible child words.",
    reply_to: reserved.id,
    visibility: "project",
  });
  const liveDecision = (
    await createIssueArtifact(
      fixture.key,
      {
        name: "live-state-decision.md",
        content:
          `:::decision{#live shaped="dispatch://${fixture.key}/spec#b-r-two"}\n` +
          "Sage live decision waiting for review.\n:::\n",
      },
      asFixtureAgent
    )
  ).artifact;
  const liveNode = (await documentBlockNodes(liveDecision.id))("live");
  await createComment(fixture.key, {
    body:
      `Names dispatch://${fixture.key}/spec#b-r-one, ` +
      `dispatch://${fixture.key}/comment/${reserved.id}, ` +
      `dispatch://${fixture.key}/comment/${overtakenComment.id} and ` +
      `dispatch://${fixture.key}/ask/${ask.id}.`,
  });
  return {
    ...fixture,
    decisions: [
      ...fixture.decisions,
      {
        ...liveNode,
        kind: "decision",
        words: "Sage live decision waiting for review.",
        state: "live",
      },
    ],
    comments: [
      ...fixture.comments,
      {
        id: overtakenReply.id,
        kind: "comment",
        words: overtakenReply.body,
        parent: overtakenComment.id,
      },
    ],
    nodeStates: {
      proposed: proposed.map((node) => ({ ...node, state: "proposed" })),
      overtaken: overtaken.map((node) => ({ ...node, state: "overtaken" })),
      reserved: { id: reserved.id, kind: "comment", words: reserved.body, state: "proposed" },
      visibleChild: { id: visibleChild.id, kind: "comment", words: visibleChild.body },
      visibleAncestor: ancestor.id,
    },
  };
}

async function withDecisionVariants(fixture: ScenarioFixture): Promise<ScenarioFixture> {
  await userHeaders("bob");
  const answer = "Synthetic controlled answer.";
  const asks: ExpectedAsk[] = [];
  for (const variant of DECISION_VARIANTS.filter((item) => item.startsWith("question-"))) {
    const ask = await createAsk(
      fixture.key,
      {
        asked_of: variant === "question-waiting-other" ? "bob" : "alice",
        question: `Synthetic ${variant}?`,
        urgency: "med",
      },
      asFixtureAgent
    );
    if (variant === "question-handed-on") await handAskOn(ask.id, "bob");
    if (variant === "question-declined") {
      await declineAsk(ask.id, { note: "Synthetic reader declines." });
    }
    if (variant === "question-retracted" || variant === "question-resolved") {
      await resolveAsk(
        ask.id,
        {
          kind: variant === "question-retracted" ? "retracted" : "resolved",
          reason: "Synthetic question closed without an answer.",
        },
        asFixtureAgent
      );
    }
    if (variant === "question-answered") {
      await answerAsk(ask.id, { expected_edited_at: null, selected: [], text: answer });
    }
    asks.push({
      id: ask.id,
      kind: "ask",
      words: ask.question,
      variant,
      answer: variant === "question-answered" ? answer : undefined,
    });
  }
  const approval = withOpenedAsk(await requestApproval(fixture.spec.id, {}, asFixtureAgent));
  asks.push({
    id: approval.ask.id,
    kind: "ask",
    words: approval.ask.question,
    variant: "approval-request",
  });
  const answered = asks.find((ask) => ask.variant === "question-answered");
  if (answered === undefined) throw new Error("decision variants require an answered question");
  const agentVariants = [
    "agent-waiting",
    "agent-kept",
    "agent-changed",
    "agent-replaced",
    "agent-proposed",
    "agent-overtaken",
    "uncertainty-high",
    "uncertainty-medium",
    "uncertainty-low",
  ] as const;
  const words = (variant: string) => `Synthetic ${variant} decision words.`;
  const agent = (
    await createIssueArtifact(
      fixture.key,
      {
        name: "controlled-agent-decisions.md",
        content:
          agentVariants
            .map((variant) => {
              const level = variant.startsWith("uncertainty-")
                ? variant.slice("uncertainty-".length)
                : "medium";
              const replaced = variant === "agent-replaced" ? ' replaced="true"' : "";
              return (
                `:::decision{#${variant} shaped="dispatch://${fixture.key}/spec#b-r-one" ` +
                `uncertainty="${level}" uncertainty_reason="Synthetic ${level} uncertainty."` +
                `${replaced}}\n${words(variant)}\n:::\n`
              );
            })
            .join("\n") +
          `\n:::decision{#restating-block from_ask="dispatch://${fixture.key}/ask/${answered.id}"}\n` +
          `${answer}\n:::\n`,
      },
      asFixtureAgent
    )
  ).artifact;
  const person = (
    await createIssueArtifact(fixture.key, {
      name: "controlled-person-decision.md",
      content: `:::decision{#person-decision}\n${words("person-decision")}\n:::\n`,
    })
  ).artifact;
  const [agentNode, personNode] = await Promise.all([
    documentBlockNodes(agent.id),
    documentBlockNodes(person.id),
  ]);
  const kept = ((await getIssueDecisions(fixture.key)).entries ?? []).find(
    (entry) => entry.document?.artifact_id === agent.id && entry.document.block_id === "agent-kept"
  );
  if (!kept?.text_sha256) throw new Error("controlled kept decision has no canonical text sum");
  await keepDecision(agent.id, "agent-kept", kept.text_sha256);
  await createComment(fixture.key, {
    anchor: { artifact: agent.id, quote: words("agent-changed"), occurrence: 0 },
    body: "Synthetic reader requests a change.",
  });
  for (const state of ["proposed", "overtaken"] as const) {
    const reference = agentNode(`agent-${state}`).reference;
    await fixtureRequest(
      `/api/v1/issues/${fixture.key}/nodes/${encodeURIComponent(reference)}/state`,
      { state }
    );
  }
  const decisions: ExpectedNode[] = agentVariants.map((variant) => ({
    ...agentNode(variant),
    kind: "decision",
    words: words(variant),
    variant,
    actions:
      variant === "agent-waiting" || variant.startsWith("uncertainty-")
        ? ["Keep", "Change"]
        : undefined,
  }));
  decisions.push(
    {
      ...agentNode("restating-block"),
      kind: "decision",
      words: answer,
      variant: "restating-block",
    },
    {
      ...personNode("person-decision"),
      kind: "decision",
      words: words("person-decision"),
      variant: "person-decision",
    }
  );
  const records = [...asks, ...decisions];
  const unavailable: Partial<Record<(typeof DECISION_VARIANTS)[number], string>> = {
    "agent-reserved": "requires the native visibility writer (capability rows 2 and 3)",
    "no-author": "requires legacy or unproven actor state, which supported writers cannot create",
    "no-text-sum": "requires legacy keep state, which supported writers cannot create",
  };
  const missing = DECISION_VARIANTS.filter(
    (variant) => !records.some((record) => record.variant === variant)
  );
  if (missing.length > 0) {
    throw new Error(
      `decisions fixture setup created ${records.length}/${DECISION_VARIANTS.length} variants; ` +
        missing
          .map(
            (variant) => `${variant}: ${unavailable[variant] ?? "no canonical record was produced"}`
          )
          .join("; ")
    );
  }
  return {
    ...fixture,
    asks: [...fixture.asks, ...asks],
    decisions: [...fixture.decisions, ...decisions],
  };
}

async function withDecisionNodes(
  fixture: ScenarioFixture,
  paging = false
): Promise<ScenarioFixture> {
  const count = paging ? 43 : 3;
  const levels = ["high", "medium", "low"] as const;
  const answered = fixture.asks.find((item) => item.answer !== undefined);
  if (answered === undefined) throw new Error("decision fixture requires an answered ask");
  const restated = (
    await createIssueArtifact(
      fixture.key,
      {
        name: "restating-decision.md",
        content:
          `:::decision{#restated from_ask="dispatch://${fixture.key}/ask/${answered.id}"}\n` +
          `${answered.answer}\n:::\n`,
      },
      asFixtureAgent
    )
  ).artifact;
  const comment = await createComment(fixture.key, {
    anchor: { artifact: restated.id, quote: answered.answer ?? "" },
    body: "Spruce comment on the restated answer.",
  });
  const person = (
    await createIssueArtifact(fixture.key, {
      name: "person-decision.md",
      content:
        `:::decision{#person shaped="dispatch://${fixture.key}/spec#b-r-one"}\n` +
        "Tamarack person's whole decision.\n:::\n",
    })
  ).artifact;
  const additional = (
    await createIssueArtifact(
      fixture.key,
      {
        name: "additional-decision.md",
        content:
          `:::decision{#additional from_ask="dispatch://${fixture.key}/ask/${answered.id}" ` +
          `shaped="dispatch://${fixture.key}/spec#b-r-two"}\n` +
          "Umber independently shaping decision.\n:::\n",
      },
      asFixtureAgent
    )
  ).artifact;
  const loose = (
    await createIssueArtifact(
      fixture.key,
      {
        name: "loose-decision.md",
        content: ":::decision{#loose}\nWillow decision with no shaped statement.\n:::\n",
      },
      asFixtureAgent
    )
  ).artifact;
  const paged = (
    await createIssueArtifact(
      fixture.key,
      {
        name: "paged-decisions.md",
        content: Array.from(
          { length: count },
          (_, index) =>
            `:::decision{#paged-${index + 1} shaped="dispatch://${fixture.key}/spec#b-r-one" ` +
            `uncertainty="${levels[index % 3]}" ` +
            `uncertainty_reason="Synthetic ${levels[index % 3]} uncertainty reason."}\n` +
            `Yarrow paged decision ${index + 1}.\n:::\n`
        ).join("\n"),
      },
      asFixtureAgent
    )
  ).artifact;
  const [personNode, restatedNode, additionalNode, looseNode, pagedNode] = await Promise.all([
    documentBlockNodes(person.id),
    documentBlockNodes(restated.id),
    documentBlockNodes(additional.id),
    documentBlockNodes(loose.id),
    documentBlockNodes(paged.id),
  ]);
  return {
    ...fixture,
    decisionNodes: {
      person: {
        ...personNode("person"),
        kind: "decision",
        words: "Tamarack person's whole decision.",
      },
      restating: {
        ...restatedNode("restated"),
        kind: "decision",
        words: answered.answer ?? "",
        ask: answered.id,
        comment: { id: comment.id, kind: "comment", words: comment.body },
      },
      additional: {
        ...additionalNode("additional"),
        kind: "decision",
        words: "Umber independently shaping decision.",
      },
      loose: {
        ...looseNode("loose"),
        kind: "decision",
        words: "Willow decision with no shaped statement.",
      },
      paged: Array.from({ length: count }, (_, index) => ({
        ...pagedNode(`paged-${index + 1}`),
        kind: "decision",
        words: `Yarrow paged decision ${index + 1}.`,
      })),
    },
  };
}

async function withOutline(fixture: ScenarioFixture, project: string): Promise<ScenarioFixture> {
  await seedOutlinePaging(fixture.key, project);
  fixture = await withPlan(fixture, project);
  await editArtifact(fixture.spec.id, {
    ops: [
      {
        before: "start",
        op: "insert",
        markdown:
          ':::callout{#memo kind="note"}\nAmber memo sentence. Birch memo sentence. ' +
          "Cedar memo sentence.\n:::\n",
      },
      {
        after: "end",
        op: "insert",
        markdown: Array.from({ length: 63 }, (_, index) =>
          requirement(`outline-${index + 1}`, `Synthetic paged requirement ${index + 1}.`)
        ).join("\n"),
      },
    ],
  });
  await createIssueArtifact(fixture.key, {
    name: "outline-checks.md",
    content: Array.from(
      { length: 63 },
      (_, index) =>
        `:::check{#outline-check-${index + 1} serves="dispatch://${fixture.key}/spec#b-r-one ` +
        `dispatch://${fixture.key}/spec#b-r-two" surface="browser" ` +
        `when="before_merge" run="synthetic-outline"}\nSynthetic paged check ${index + 1}.\n:::\n`
    ).join("\n"),
  });
  await createIssueArtifact(
    fixture.key,
    {
      name: "outline-decisions.md",
      content: Array.from(
        { length: 63 },
        (_, index) =>
          `:::decision{#outline-decision-${index + 1}}\n` +
          `Synthetic paged decision ${index + 1}.\n:::\n`
      ).join("\n"),
    },
    asFixtureAgent
  );
  for (const [block, state] of [
    ["outline-1", "proposed"],
    ["outline-2", "overtaken"],
  ] as const) {
    await fixtureRequest(
      `/api/v1/issues/${fixture.key}/nodes/` +
        `${encodeURIComponent(`dispatch://${fixture.key}/spec#b-${block}`)}/state`,
      { state }
    );
  }
  return { ...fixture, outlineTotals: { spec: 65, verification: 64, decisions: 67 } };
}

async function withThreads(
  fixture: ScenarioFixture,
  project: string,
  paging: boolean
): Promise<ScenarioFixture> {
  fixture = await withPlan(fixture, project);
  const document = await seedThreads(fixture.key);
  const deep = await seedDeepThread(fixture.key, fixture.spec.id, fixture.anchored.quote);
  const deepWords = `Amber thread level 1. [Synthetic notes](/issues/${fixture.key}/documents).`;
  await editComment(deep.root.id, { body: deepWords });
  const asNode = (item: { id: string; body: string; created_at: string }): ExpectedNode => ({
    id: item.id,
    kind: "comment",
    words: item.body,
    time: item.created_at,
  });
  const first = fixture.statements[0];
  const post = fixture.comments[0];
  const quoted = fixture.comments[1];
  if (!first || !post || !quoted) throw new Error("thread fixture requires a statement and reply");
  const blocks = await getCommentBlocks(post.id);
  const block = blocks.blocks?.[0];
  if (!block) throw new Error("quoted reply fixture has no real block");
  const reply = await createComment(fixture.key, {
    body: "Larch quoted reply thread.",
    reply_to: post.id,
    reply_to_block: block.id,
    quote: post.words,
    occurrence: 0,
  });
  const replyBlocks = await getCommentBlocks(reply.id);
  const replyBlock = replyBlocks.blocks?.[0];
  if (!replyBlock) throw new Error("reply-rooted fixture has no real block");
  const nested = await createComment(fixture.key, {
    body: "Maple thread rooted in a reply.",
    reply_to: reply.id,
    reply_to_block: replyBlock.id,
    quote: reply.body,
    occurrence: 0,
  });
  const message = await createMessage(
    fixture.key,
    {
      body: "Oak message words with a quoted passage.",
    },
    asFixtureAgent
  );
  const messageBlocks = await getMessageBlocks(message.id);
  const messageBlock = messageBlocks.blocks?.[0];
  if (!messageBlock) throw new Error("message-rooted fixture has no real block");
  const messageReply = await createMessage(
    fixture.key,
    {
      body: "Pine quoted message reply.",
      in_reply_to: message.id,
      in_reply_to_block: messageBlock.id,
      quote: "quoted passage",
      occurrence: 0,
    },
    asFixtureAgent
  );
  const agent = await createComment(
    fixture.key,
    {
      anchor: { artifact: fixture.spec.id, quote: "Birch statement" },
      body: "Quartz agent thread.",
      mentions: [{ target: "session:synthetic-reviewer" }],
    },
    asFixtureAgent
  );
  const resolved = await createComment(fixture.key, {
    anchor: { artifact: fixture.spec.id, quote: "Amber statement tail." },
    body: "Reed resolved statement thread.",
  });
  await resolveComment(resolved.id);
  const suggestion = await createComment(fixture.key, {
    anchor: { artifact: fixture.spec.id, quote: "Birch statement" },
    body: "Sage proposed replacement.",
    suggestion: { replace_with: "Willow statement" },
  });
  const repeatedWords = "Yarrow repeats here.\n\nYarrow repeats here.";
  await editArtifact(fixture.spec.id, {
    ops: [
      {
        after: "end",
        op: "insert",
        markdown: requirement("thread-repeat", repeatedWords),
      },
    ],
  });
  const repeatedNode = (await documentBlockNodes(fixture.spec.id))("thread-repeat");
  const repeated = {
    node: { ...repeatedNode, kind: "requirement", words: repeatedWords },
    quote: "Yarrow repeats here.",
    occurrence: 1,
  };
  const decision = fixture.decisions[0];
  const task = fixture.plan?.tasks[0];
  if (!decision || !task) throw new Error("six-view thread fixture lacks a decision or task");
  const decisionThread = await createComment(fixture.key, {
    anchor: { artifact: fixture.spec.id, quote: decision.words },
    body: "Alder thread on a decision.",
  });
  const planThread = await createComment(fixture.key, {
    anchor: { artifact: fixture.plan?.artifact.id ?? "", quote: task.words },
    body: "Birch thread on a task.",
  });
  if (paging) {
    const pages = await seedOutlinePaging(fixture.key, project);
    const late = pages.replies.at(-1);
    if (!late) throw new Error("paged thread fixture has no later reply");
    const lateBlocks = await getCommentBlocks(late.id);
    const lateBlock = lateBlocks.blocks?.[0];
    if (!lateBlock) throw new Error("later-page thread has no block");
    await createComment(fixture.key, {
      reply_to: late.id,
      reply_to_block: lateBlock.id,
      quote: late.body,
      occurrence: 0,
      body: "Zinnia later-page quoted thread.",
    });
  }
  const thread = {
    root: { ...asNode(deep.root), words: "Amber thread level 1. Synthetic notes." },
    replies: deep.entries.slice(1).map(asNode),
    node: first.id,
    quote: deep.quote,
    state: "unresolved" as const,
  };
  const documentThreads = document.roots.map((entry) => {
    const blockId = entry.root.anchor?.block_id;
    if (!document.artifact.ref_key || !blockId) {
      throw new Error(`document thread ${entry.root.id} has no stored artifact/block identity`);
    }
    return {
      root: asNode(entry.root),
      replies: [asNode(entry.reply)],
      // Keep the receipt's block id even for a thread whose block was later removed.
      node: `${document.artifact.ref_key}#${blockId}`,
      quote: entry.quote,
      state: entry.state,
    };
  });
  return {
    ...fixture,
    statements: [...fixture.statements, repeated.node],
    margin: {
      deep: thread,
      records: [
        thread,
        {
          root: asNode(resolved),
          replies: [],
          node: first.id,
          quote: "Amber statement tail.",
          state: "resolved",
        },
        ...documentThreads,
      ],
      views: {
        conversation: {
          root: asNode(reply),
          replies: [],
          node: post.id,
          quote: post.words,
          state: "unresolved",
        },
        spec: thread,
        verification: thread,
        graph: thread,
        decisions: {
          root: asNode(decisionThread),
          replies: [],
          node: decision.id,
          quote: decision.words,
          state: "unresolved",
        },
        plan: {
          root: asNode(planThread),
          replies: [],
          node: task.id,
          quote: task.words,
          state: "unresolved",
        },
      },
      document: {
        id: document.artifact.id,
        slug: document.artifact.slug,
        name: document.artifact.name,
      },
      repeated,
      reply: {
        root: { ...asNode(reply), parent: post.id },
        quoted: asNode(nested),
        quote: reply.body,
        block: replyBlock.id,
      },
      message: {
        root: { id: message.id, kind: "message", words: message.body },
        reply: { id: messageReply.id, kind: "message", words: messageReply.body },
        quote: "quoted passage",
        block: messageBlock.id,
      },
      agent: {
        root: asNode(agent),
        replies: [],
        node: fixture.statements[1]?.id ?? "",
        quote: "Birch statement",
        state: "unresolved",
      },
      suggestion: {
        root: asNode(suggestion),
        replies: [],
        node: fixture.statements[1]?.id ?? "",
        quote: "Birch statement",
        state: "unresolved",
      },
    },
  };
}

export function publicSource(page: Page, info: TestInfo): ScenarioSource {
  const cache = new Map<FixtureName, Promise<ScenarioFixture>>();
  let nextProject = 0;
  const source: ScenarioSource = {
    mode:
      !process.env.PLAYWRIGHT_BASE_URL || process.env.DISPATCH_E2E_STACK === "isolated"
        ? "isolated"
        : "production",
    surface:
      info.project.name === "iphone"
        ? { width: 390, height: 844, hasTouch: true }
        : { width: 1440, height: 900, hasTouch: false },
    capabilities: capabilityEvidence(),
    async record(name, value) {
      await info.attach(name, {
        body: JSON.stringify(value, null, 2),
        contentType: "application/json",
      });
    },
    async request<T>(method: string, path: string, body?: object): Promise<T> {
      const response = await page.request.fetch(path, {
        method,
        data: body,
        headers: { Origin: dashboardOrigin },
      });
      if (!response.ok())
        throw new Error(`${method} ${path}: ${response.status()} ${await response.text()}`);
      return (response.status() === 204 ? undefined : await response.json()) as T;
    },
    load(name) {
      const held = cache.get(name);
      if (held !== undefined) return held;
      const seeded = (async () => {
        // The public build has no native owner loader. Only a real captured manifest supplies it.
        if (name === "native") throw new PendingCapability(1);
        if (name === "performance") {
          const perf = await seedPerformance();
          return {
            key: perf.key,
            mode: "document" as const,
            spec: { id: perf.artifact.id, slug: perf.artifact.slug },
            resource: { id: perf.artifact.id, slug: perf.artifact.slug, name: perf.artifact.name },
            statements: [],
            decisions: [],
            asks: [],
            comments: [],
            checks: [],
            anchored: {
              id: perf.onText.id,
              kind: "comment",
              words: perf.onText.body,
              quote: "Amber statement 1 keeps every word.",
            },
          };
        }
        const project = `TABS${++nextProject}`;
        let fixture = await ordinary(project);
        if (name === "plan") fixture = await withPlan(fixture, project);
        if (name === "lenses" || name === "chain") {
          fixture = await withLenses(fixture, name === "chain");
        }
        if (name === "criteria") fixture = await withCriteria(fixture);
        if (name === "children") fixture = await withChildren(fixture, project);
        if (name === "node-states") fixture = await withNodeStates(fixture);
        if (name === "decisions") fixture = await withDecisionVariants(fixture);
        if (name === "decision-nodes" || name === "decision-paging") {
          fixture = await withDecisionNodes(fixture, name === "decision-paging");
        }
        if (name === "outline") fixture = await withOutline(fixture, project);
        if (name === "documents") {
          const before = await listIssueArtifacts(fixture.key);
          await seedDocuments(fixture.key, before.length);
          const resources = await listIssueArtifacts(fixture.key);
          fixture = {
            ...fixture,
            documents: {
              total: resources.length,
              resources: resources.map((resource) => ({
                id: resource.id,
                slug: resource.slug,
                name: resource.name,
                kind: resource.kind,
                changedAt: resource.versions?.at(-1)?.created_at ?? resource.created_at,
                versions: (resource.versions ?? []).map((version) => version.number),
              })),
            },
          };
        }
        if (name === "threads" || name === "thread-paging") {
          fixture = await withThreads(fixture, project, name === "thread-paging");
        }
        if (name === "versions") await seedVersions(fixture.resource.id);
        if (name === "address") {
          const boundary = await seedAddressBounds(fixture.key);
          const at = boundary.resources[0];
          const over = boundary.resources[1];
          if (at === undefined || over === undefined) throw new Error("missing address boundaries");
          fixture = {
            ...fixture,
            boundary: { at: at.id, over: over.id, long: boundary.longKeyResource.id },
          };
        }
        if (name === "paging") {
          const paging = await seedOutlinePaging(fixture.key, project);
          const exchange = await seedLongExchange(fixture.key);
          const branch = exchange.boundaries.find((item) => item.remaining === 147);
          if (branch?.parent === undefined)
            throw new Error("exchange shape lost its 197-child parent");
          fixture = {
            ...fixture,
            branch: {
              root: branch.parent,
              children: exchange.entries
                .filter((_, index) => exchange.parents[index] === 1)
                .map((entry) => ({
                  id: entry.id,
                  kind: "comment",
                  words: entry.body,
                  parent: branch.parent,
                })),
            },
          };
          await source.record("paging-shape", {
            comments: paging.comments.length,
            exchange: exchange.entries.length,
          });
        }
        if (name === "results") {
          await seedResultPaging(fixture.key);
          fixture = { ...fixture, namedCommit: "a".repeat(40) };
        }
        if (name === "missing") {
          const evidence = await seedMissingEvidence(fixture.key);
          const check = (await documentBlockNodes(evidence.artifact.id))(evidence.changed.block);
          fixture = {
            ...fixture,
            missingEvidence: {
              cut: evidence.historical.number,
              check,
              atCut: evidence.changed.atCut,
              afterCut: evidence.changed.afterCut,
            },
          };
        }
        return refreshExpected(fixture);
      })();
      cache.set(name, seeded);
      return seeded;
    },
  };
  return source;
}
