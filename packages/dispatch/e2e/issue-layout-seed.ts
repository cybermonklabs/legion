import { eventItemId, pinnedItemMarker } from "../web/src/features/issue/pins";
import {
  answerAsk,
  claimIssue,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createPriority,
  createProject,
  declineAsk,
  editArtifact,
  getIssue,
  getIssueDecisions,
  getIssueEvents,
  keepDecision,
  patchIssue,
  putIssueState,
  replyToMessageBlock,
  resolveAsk,
  uploadIssueFile,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import {
  asPlanner,
  awaitBlockAsk,
  awaitSeededCheckStates,
  BASELINE_REPO,
  PLANNER,
  PROJECT,
  REVIEWER,
  seedIssueWithDocuments,
  seedSessions,
  WHOLE_REPO,
} from "./issue-layout-seed-support";
import {
  CITATION_BLOCK_ID,
  checkBlockId,
  citationRequirement,
  OPEN_QUESTION_BLOCK_ID,
  PLAN_ORDER_TASKS,
  planOrderDocument,
  planTaskBlockId,
  requirementBlockId,
  requirementText,
  SPINE_ANSWERED_QUESTION,
  SPINE_CHECK_BLOCK_ID,
  SPINE_DECISION_BLOCK_ID,
  SPINE_REQUIREMENTS,
  SPINE_SPEC,
  SUMMARY_BLOCK_ID,
  specBlockRef,
  specDocument,
  spineDecisionsPart,
  spineVerificationDocument,
} from "./issue-layout-seed-text";
import { ONE_PIXEL_PNG } from "./one-pixel-png";

export interface WholeIssueSeed {
  readonly answeredAskId: string;
  readonly checks: {
    readonly all: readonly string[];
    readonly failed: string;
    readonly noResult: string;
    readonly older: string;
    readonly passed: string;
    readonly uncontrolled: string;
    readonly unmarked: string;
  };
  readonly children: { readonly blocked: string; readonly done: string; readonly keys: string[] };
  readonly comments: {
    readonly anchored: string;
    readonly anchoredBlock: string;
    readonly replies: readonly string[];
    readonly threads: readonly string[];
  };
  readonly decisions: readonly string[];
  readonly documents: {
    readonly cited: string;
    readonly citingBlock: string;
    readonly image: string;
    readonly uncited: string;
  };
  readonly key: string;
  readonly messages: {
    readonly reply: string;
    readonly replyToReply: string;
    readonly root: string;
  };
  readonly openQuestion: { readonly askId: string; readonly blockId: string };
  readonly parentKey: string;
  readonly pinnedEventId: number;
  readonly planArtifactId: string;
  readonly planTasks: readonly string[];
  readonly requirements: readonly string[];
  readonly specArtifactId: string;
  readonly summaryBlockId: string;
  readonly verificationArtifactId: string;
}

export async function seedWholeIssue(): Promise<WholeIssueSeed> {
  const seeded = await seedIssueWithDocuments({
    checks: 6,
    children: 7,
    commentReplies: 3,
    commentThreads: 2,
    decisions: 7,
    planTasks: 9,
    repository: WHOLE_REPO,
    requirements: 12,
    title: "The issue page draws one ordered body",
  });

  const cited = await createIssueArtifact(seeded.key, {
    content: "# Notes\n\nThe measurements behind the first requirement.\n",
    name: "notes.md",
  });
  const uncited = await createIssueArtifact(seeded.key, {
    content: "# Background\n\nNothing cites this document.\n",
    name: "background.md",
  });
  const image = await uploadIssueFile(seeded.key, {
    bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
    contentType: "image/png",
    name: "shot.png",
  });
  await editArtifact(seeded.specArtifactId, {
    ops: [
      {
        after: `block:${requirementBlockId(1)}`,
        markdown: citationRequirement(seeded.key, cited.artifact.slug),
        op: "insert",
      },
    ],
  });

  const anchored = await createComment(seeded.key, {
    anchor: { artifact: "spec", quote: requirementText(2) },
    body: "This requirement is the one the tree reads first.",
  });
  const root = await createMessage(
    seeded.key,
    { body: "The tree is folded to the frontier.\n\nThe fold budget counts no question." },
    asPlanner
  );
  const reply = await replyToMessageBlock(seeded.key, root.id, "b2", {
    body: "Which is why the deepest question is still on the first screen.",
  });
  const replyToReply = await replyToMessageBlock(seeded.key, reply.id, "b1", {
    body: "Read that against the row count with the question left out.",
  });

  const events = await getIssueEvents(seeded.key, { limit: 1 });
  const pinned = events[0];
  if (pinned === undefined) throw new Error(`${seeded.key} recorded no event to pin`);
  await putIssueState(seeded.key, {
    dismissed: [pinnedItemMarker(eventItemId(pinned))],
    pinned: true,
    seq: 1,
  });

  await seedFakeGithub({});
  await awaitSeededCheckStates(seeded.key, 6, false);

  return {
    answeredAskId: seeded.answeredAskId,
    checks: {
      all: seeded.checks,
      failed: checkBlockId(2),
      noResult: checkBlockId(3),
      older: checkBlockId(4),
      passed: checkBlockId(1),
      uncontrolled: checkBlockId(6),
      unmarked: checkBlockId(5),
    },
    children: seeded.children,
    comments: {
      anchored: anchored.id,
      anchoredBlock: requirementBlockId(2),
      replies: seeded.commentReplies,
      threads: seeded.commentThreads,
    },
    decisions: seeded.decisions,
    documents: {
      cited: cited.artifact.slug,
      citingBlock: CITATION_BLOCK_ID,
      image: image.artifact.slug,
      uncited: uncited.artifact.slug,
    },
    key: seeded.key,
    messages: { reply: reply.id, replyToReply: replyToReply.id, root: root.id },
    openQuestion: { askId: seeded.openQuestionAskId, blockId: OPEN_QUESTION_BLOCK_ID },
    parentKey: seeded.parentKey,
    pinnedEventId: pinned.id,
    planArtifactId: seeded.planArtifactId,
    planTasks: Array.from({ length: 9 }, (_, index) => planTaskBlockId(index + 1)),
    requirements: Array.from({ length: 12 }, (_, index) => requirementBlockId(index + 1)),
    specArtifactId: seeded.specArtifactId,
    summaryBlockId: SUMMARY_BLOCK_ID,
    verificationArtifactId: seeded.verificationArtifactId,
  };
}

export interface AdvancingIssueSeed extends WholeIssueSeed {
  readonly priorities: { readonly inherited: string; readonly own: string };
}

export async function seedWholeIssueAdvancing(): Promise<AdvancingIssueSeed> {
  const seeded = await seedWholeIssue();
  const own = await createPriority({ owner: "alice", title: "Ship the redrawn issue page" });
  const inherited = await createPriority({ owner: "alice", title: "Keep every old address" });
  await patchIssue(seeded.key, { advances: [own.id] });
  await patchIssue(seeded.parentKey, { advances: [inherited.id] });
  return { ...seeded, priorities: { inherited: inherited.id, own: own.id } };
}

export interface SpineSeed {
  readonly answeredAskId: string;
  readonly checkServingTwo: string;
  readonly decisionBlockId: string;
  readonly key: string;
  readonly requirements: typeof SPINE_REQUIREMENTS;
  readonly specArtifactId: string;
  readonly verificationArtifactId: string;
}

export async function seedSpineCases(): Promise<SpineSeed> {
  await createProject({ key: PROJECT, name: "Issue layout" });
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    spec: SPINE_SPEC,
    title: "The spine places every node",
  });
  await seedSessions(issue.key, [PLANNER]);
  const answered = await createAsk(issue.key, { question: SPINE_ANSWERED_QUESTION }, asPlanner);
  await answerAsk(answered.id, {
    expected_edited_at: null,
    selected: [],
    text: "The issue itself.",
  });
  await editArtifact(
    issue.primary_artifact_id ?? "",
    {
      ops: [{ after: "end", markdown: spineDecisionsPart(issue.key, answered.id), op: "insert" }],
    },
    asPlanner
  );
  const verification = await createIssueArtifact(issue.key, {
    content: spineVerificationDocument(issue.key),
    name: "verification.md",
  });
  return {
    answeredAskId: answered.id,
    checkServingTwo: SPINE_CHECK_BLOCK_ID,
    decisionBlockId: SPINE_DECISION_BLOCK_ID,
    key: issue.key,
    requirements: SPINE_REQUIREMENTS,
    specArtifactId: issue.primary_artifact_id ?? "",
    verificationArtifactId: verification.artifact.id,
  };
}

export interface PlainIssueSeed {
  readonly key: string;
  readonly requirements: readonly string[];
  readonly specArtifactId: string;
  readonly summaryBlockId: string | null;
}

async function seedPlainIssue(summary: boolean, title: string): Promise<PlainIssueSeed> {
  await createProject({ key: PROJECT, name: "Issue layout" });
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    spec: specDocument({ openQuestion: false, requirements: 3, summary }),
    title,
  });
  return {
    key: issue.key,
    requirements: Array.from({ length: 3 }, (_, index) => requirementBlockId(index + 1)),
    specArtifactId: issue.primary_artifact_id ?? "",
    summaryBlockId: summary ? SUMMARY_BLOCK_ID : null,
  };
}

export async function seedNoChildren(): Promise<PlainIssueSeed> {
  return await seedPlainIssue(true, "This issue has no children");
}

export async function seedNoSummary(): Promise<PlainIssueSeed> {
  return await seedPlainIssue(false, "This spec carries no summary node");
}

export interface ReplyNestingSeed {
  readonly answeredAsk: string;
  readonly first: string;
  readonly head: string;
  readonly key: string;
  readonly openAsk: string;
  readonly resolvedAsk: string;
  readonly second: string;
  readonly third: string;
}

const NESTING_ASKER = {
  actor: { id: "e2e-nesting-asker", kind: "session" as const },
  as: "agent" as const,
};

export async function seedReplyNesting(): Promise<ReplyNestingSeed> {
  await createProject({ key: PROJECT, name: "Issue layout" });
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    title: "A reply of this thread answers another reply",
  });
  const head = await createComment(issue.key, { body: "The first entry of the thread." });
  const first = await createComment(issue.key, {
    body: "An answer to the first entry.",
    reply_to: head.id,
  });
  const second = await createComment(issue.key, {
    body: "An answer to that answer, and not to the entry above it.",
    reply_to: first.id,
  });
  const third = await createComment(issue.key, {
    body: "A third answer, one level deeper again.",
    reply_to: second.id,
  });
  const answered = await createAsk(
    issue.key,
    { options: [{ label: "Yes" }, { label: "No" }], question: "Is the answered question kept?" },
    NESTING_ASKER
  );
  await answerAsk(answered.id, { expected_edited_at: null, selected: ["Yes"] }, { login: "alice" });
  const resolved = await createAsk(
    issue.key,
    { question: "Was the resolved question still worth a reply?" },
    NESTING_ASKER
  );
  await resolveAsk(resolved.id, { kind: "resolved", reason: "Settled elsewhere." }, NESTING_ASKER);
  const open = await createAsk(
    issue.key,
    {
      options: [{ label: "Left" }, { label: "Right" }],
      question: "Which way does the open question go?",
    },
    NESTING_ASKER
  );
  return {
    answeredAsk: answered.id,
    first: first.id,
    head: head.id,
    key: issue.key,
    openAsk: open.id,
    resolvedAsk: resolved.id,
    second: second.id,
    third: third.id,
  };
}

export const UNBROKEN_PATH =
  "packages/dispatch/web/src/features/issue/useIssueHeaderWrites.ts/and/one/more/segment/to/pass/one/hundred.ts";

export async function seedUnbrokenWords(): Promise<PlainIssueSeed> {
  await createProject({ key: PROJECT, name: "Issue layout" });
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    spec: [
      "# A requirement of this issue names a path",
      "",
      ":::requirement{#r-unbroken}",
      `The page reads ${UNBROKEN_PATH} at load.`,
      ":::",
      "",
    ].join("\n"),
    title: "A requirement of this issue names a long path",
  });
  return {
    key: issue.key,
    requirements: ["r-unbroken"],
    specArtifactId: issue.primary_artifact_id ?? "",
    summaryBlockId: null,
  };
}

export interface ChildTitleSeed {
  readonly childKey: string;
  readonly key: string;
}

export async function seedUnbrokenChildTitle(): Promise<ChildTitleSeed> {
  await createProject({ key: PROJECT, name: "Issue layout" });
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    title: "A child of this issue names a long path",
  });
  const child = await createIssue({
    force: true,
    parent: issue.key,
    project: PROJECT,
    title: `Draw ${UNBROKEN_PATH}`,
  });
  return { childKey: child.key, key: issue.key };
}

export interface BaselineSeed {
  readonly checks: readonly string[];
  readonly children: { readonly blocked: string; readonly done: string; readonly keys: string[] };
  readonly comments: { readonly replies: readonly string[]; readonly threads: readonly string[] };
  readonly decisions: readonly string[];
  readonly key: string;
  readonly nodeMultiplier: 1 | 2;
  readonly openQuestionAskId: string;
  readonly planArtifactId: string;
  readonly planTasks: readonly string[];
  readonly references: readonly string[];
  readonly requirements: readonly string[];
  readonly specArtifactId: string;
  readonly verificationArtifactId: string;
}

async function seedBaseline(multiplier: 1 | 2): Promise<BaselineSeed> {
  const requirements = 12 * multiplier;
  const planTasks = 9 * multiplier;
  const seeded = await seedIssueWithDocuments({
    checks: 6 * multiplier,
    children: 7 * multiplier,
    commentReplies: 8 * multiplier,
    commentThreads: 6 * multiplier,
    decisions: 2 * multiplier,
    planTasks,
    repository: BASELINE_REPO,
    requirements,
    title:
      multiplier === 1
        ? "The first load stays inside its request budget"
        : "The same content with twice the nodes",
  });
  const references: string[] = [];
  for (const name of ["notes.md", "measurements.md"]) {
    const cited = await createIssueArtifact(seeded.key, {
      content: `# ${name}\n\nCited from the spec.\n`,
      name,
    });
    await editArtifact(seeded.specArtifactId, {
      ops: [
        {
          after: `block:${requirementBlockId(1)}`,
          markdown: `See dispatch://${seeded.key}/artifact/${cited.artifact.slug}.`,
          op: "insert",
        },
      ],
    });
    references.push(cited.artifact.slug);
  }
  await awaitSeededCheckStates(seeded.key, 6 * multiplier, true);
  return {
    checks: seeded.checks,
    children: seeded.children,
    comments: { replies: seeded.commentReplies, threads: seeded.commentThreads },
    decisions: seeded.decisions,
    key: seeded.key,
    nodeMultiplier: multiplier,
    openQuestionAskId: seeded.openQuestionAskId,
    planArtifactId: seeded.planArtifactId,
    planTasks: Array.from({ length: planTasks }, (_, index) => planTaskBlockId(index + 1)),
    references,
    requirements: Array.from({ length: requirements }, (_, index) => requirementBlockId(index + 1)),
    specArtifactId: seeded.specArtifactId,
    verificationArtifactId: seeded.verificationArtifactId,
  };
}

export async function seedRequestBaseline(): Promise<BaselineSeed> {
  return await seedBaseline(1);
}

export async function seedTwiceTheNodes(): Promise<BaselineSeed> {
  return await seedBaseline(2);
}

export interface ConversationStateSeed extends WholeIssueSeed {
  readonly agentComments: { readonly reply: string; readonly root: string };
  readonly daemonMessage: string;
  readonly statusNote: string;
  readonly uploads: readonly string[];
}

const DAEMON = {
  actor: { id: "legion-daemon", kind: "session" as const, origin: { session_title: "Legion" } },
  as: "agent" as const,
};

const asReviewer = {
  actor: { id: REVIEWER, kind: "session" as const },
  as: "agent" as const,
};

export async function seedConversationState(): Promise<ConversationStateSeed> {
  const seeded = await seedWholeIssue();
  await patchIssue(seeded.key, { status: "in_progress" });
  await claimIssue(seeded.key, asPlanner);
  const daemon = await createMessage(
    seeded.key,
    { body: "The planner's session was replaced; its claim moves to the new one." },
    DAEMON
  );
  const note = await createComment(
    seeded.key,
    { body: "Status: the plan is drafted and waits on its review." },
    asPlanner
  );
  const root = await createComment(
    seeded.key,
    { body: "Reviewer, the plan's third task needs a second look." },
    asPlanner
  );
  const reply = await createComment(
    seeded.key,
    { body: "Looked again: the third task stands as written.", reply_to: root.id },
    asReviewer
  );
  const uploads = ["shot-1.png", "shot-2.png", "shot-3.png"];
  for (const name of uploads) {
    await uploadIssueFile(
      seeded.key,
      {
        bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
        contentType: "image/png",
        name,
      },
      "bob"
    );
  }
  return {
    ...seeded,
    agentComments: { reply: reply.id, root: root.id },
    daemonMessage: daemon.id,
    statusNote: note.id,
    uploads,
  };
}

export interface DecisionsFilterSeed extends WholeIssueSeed {
  readonly declinedAskId: string;
  readonly keptBlock: string;
  readonly newestBlock: string;
  readonly optionedAskId: string;
}

export async function seedDecisionsFilter(): Promise<DecisionsFilterSeed> {
  const seeded = await seedWholeIssue();
  const optioned = await createAsk(
    seeded.key,
    {
      options: [{ label: "Rail" }, { label: "Sidebar" }],
      question: "Which navigation does the issue page keep?",
      urgency: "med",
    },
    asPlanner
  );
  await answerAsk(optioned.id, {
    expected_edited_at: null,
    selected: ["Rail"],
    text: "The rail.\n\n  It is 56 px wide -  no wider.",
  });
  const declined = await createAsk(
    seeded.key,
    { question: "On a phone, where does the box you write in sit?", urgency: "med" },
    asPlanner
  );
  await declineAsk(declined.id, { note: "The release owner decides this one." });
  const keptBlock = seeded.decisions[4] ?? "";
  const kept = ((await getIssueDecisions(seeded.key)).entries ?? []).find(
    (entry) => entry.document?.block_id === keptBlock
  );
  await keepDecision(seeded.specArtifactId, keptBlock, kept?.text_sha256 ?? "");
  await editArtifact(
    seeded.specArtifactId,
    {
      ops: [
        {
          find: "A document is a node under the block that cites it.",
          op: "replace",
          with: "A document is one node under the block that cites it.",
        },
      ],
    },
    asPlanner
  );
  return {
    ...seeded,
    declinedAskId: declined.id,
    keptBlock,
    newestBlock: seeded.decisions[5] ?? "",
    optionedAskId: optioned.id,
  };
}

export interface ReviewListSeed {
  readonly key: string;
  readonly specSlug: string;
  readonly tiedNewer: string;
  readonly tiedOlder: string;
  readonly tiedToNote: string;
  readonly untied: string;
}

export async function seedReviewList(): Promise<ReviewListSeed> {
  await createProject({ key: PROJECT, name: "Issue layout" });
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    spec: specDocument({ openQuestion: true, requirements: 2, summary: true }),
    title: "Only a decision that changed a statement waits",
  });
  const spec = issue.primary_artifact_id ?? "";
  await patchIssue(issue.key, { assignee: "alice" });
  await awaitBlockAsk(issue.key, OPEN_QUESTION_BLOCK_ID);
  await createAsk(issue.key, { question: "Does the foot stay folded?", urgency: "med" }, asPlanner);
  const ref = (block: string) => specBlockRef(issue.key, block);
  const ids = {
    tiedNewer: "d-tied-newer",
    tiedOlder: "d-tied-older",
    tiedToNote: "d-tied-note",
    untied: "d-untied",
  };
  const decision = (id: string, heading: string, shaped: string | null, words: string) =>
    `:::decision{#${id}${shaped === null ? "" : ` shaped="${shaped}"`}}\n### ${heading}\n\n${words}\n:::`;
  const decisions = [
    decision(
      ids.tiedOlder,
      "Tie the first statement",
      ref(requirementBlockId(1)),
      `Shapes ${ref(requirementBlockId(1))}.`
    ),
    decision(
      ids.tiedNewer,
      "Tie the second statement",
      ref(requirementBlockId(2)),
      `Shapes ${ref(requirementBlockId(2))}.`
    ),
    decision(
      ids.tiedToNote,
      "Tie the note",
      ref(SUMMARY_BLOCK_ID),
      `Shapes ${ref(SUMMARY_BLOCK_ID)}.`
    ),
    decision(ids.untied, "Tie nothing", null, "A choice no statement rests on."),
  ];
  await editArtifact(
    spec,
    {
      ops: [
        { after: "end", markdown: `## Decisions\n\n${decisions.join("\n\n")}\n`, op: "insert" },
      ],
    },
    asPlanner
  );
  await editArtifact(
    spec,
    {
      ops: [
        {
          find: `Shapes ${ref(requirementBlockId(2))}.`,
          op: "replace",
          with: `It shapes ${ref(requirementBlockId(2))}.`,
        },
      ],
    },
    asPlanner
  );
  const specSlug =
    ((await getIssue(issue.key)).artifacts ?? []).find((artifact) => artifact.id === spec)?.slug ??
    "";
  return { key: issue.key, specSlug, ...ids };
}

export interface PlanOrderSeed {
  readonly key: string;
  readonly planArtifactId: string;
  readonly specArtifactId: string;
}

/** The plan c-plan-order reads: tasks written in an order their `needs` refuse, two tasks that
 *  need each other, and a task whose `needs` names a task the plan no longer holds. The second
 *  write is what leaves that pointer dangling, and it changes no pointer of its own. With
 *  `sized`, the tasks the order places each hold a size (`planOrderDocument`), as the Plan view's
 *  rows of `e2e/issue-page-k.e2e.ts` read it; without it no task holds one. */
export async function seedPlanOrder(
  options: { readonly sized?: boolean } = {}
): Promise<PlanOrderSeed> {
  await createProject({ key: PROJECT, name: "Issue layout" });
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    spec: specDocument({ openQuestion: false, requirements: 3, summary: true }),
    title: "The plan is drawn as ordered steps",
  });
  const plan = await createIssueArtifact(issue.key, {
    content: planOrderDocument(issue.key, true, options),
    name: "plan.md",
  });
  await editArtifact(plan.artifact.id, {
    ops: [{ block: PLAN_ORDER_TASKS.gone, op: "delete" }],
  });
  return {
    key: issue.key,
    planArtifactId: plan.artifact.id,
    specArtifactId: issue.primary_artifact_id ?? "",
  };
}

export interface WideCodeSeed {
  readonly key: string;
  readonly plain: string;
  readonly wide: string;
}

export async function seedWideCode(): Promise<WideCodeSeed> {
  await createProject({ key: PROJECT, name: "Issue layout" });
  const issue = await createIssue({
    force: true,
    project: PROJECT,
    title: "A comment holds a code block wider than its row",
  });
  const flags = Array.from({ length: 60 }, (_unused, at) => `--flag${at + 1}`).join(" ");
  const line = (cells: readonly string[]) => `| ${cells.join(" | ")} |`;
  const columns = Array.from({ length: 16 }, (_unused, at) => at + 1);
  const table = [
    line(columns.map((column) => `columnheading${column}`)),
    line(columns.map(() => "---")),
    line(columns.map((column) => `value${column}`)),
  ].join("\n");
  const wide = await createComment(issue.key, {
    body: `Run it so:\n\n\`\`\`sh\nbun run e2e ${flags}\n\`\`\`\n\n${table}\n`,
  });
  const plain = await createComment(issue.key, {
    body: "A comment of words alone, which hold no code block and no table.",
  });
  return { key: issue.key, plain: plain.id, wide: wide.id };
}
