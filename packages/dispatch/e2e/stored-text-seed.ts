/** The stored texts `e2e/parse-count.e2e.ts` walks every page over (`seedStoredTexts`), and the
 *  words of them that the surfaces of `e2e/stored-text-surfaces.ts` wait for and read. Every seed
 *  marks a word bold and nothing else (`plain`). */
import { expect } from "@playwright/test";

import { listedSession, plannerSession, reviewerSession, setLiveSessions } from "./agents";
import {
  answerAsk,
  createAgentMessage,
  createArtifactComment,
  createAsk,
  createBroadcast,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createPriority,
  createProject,
  createProjectDocument,
  editArtifact,
  getIssueCoverage,
  handAskOn,
  patchIssue,
  putArchitectureSource,
  recordCheckResult,
  replyToMessageDelivery,
  requestApproval,
  reviewArtifact,
  setAgentStreamResponder,
  setGatedSteps,
  syncArchitectureSource,
  uploadAgentPicture,
  withOpenedAsk,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { awaitBlockAsk, HEAD_SHA } from "./issue-layout-seed-support";
import { specBlockRef } from "./issue-layout-seed-text";
import { asRecorder } from "./issue-page-v";
import { sql } from "./psql";
import { searchable } from "./search";

const session = {
  actor: { id: plannerSession.session_id, kind: "session" as const },
  as: "agent" as const,
};

/** The architecture model the fake GitHub serves: one component, whose prose is markdown. */
const architecture = {
  "web.md": "---\ntitle: Web\npaths: [packages/web]\n---\nThe **SPA** every reader opens.\n",
};

/** A word no seeded text holds but the document's and the chosen option of one answered ask, so
 *  the palette's hits are theirs: the document's own, and the ask's, whose status line says
 *  what was chosen. */
export const searchTerm = "astrolabe";

/** The paragraph a block reference cites. Its markdown is the stored text `GET /api/v1/references`
 *  answers for that block, which the hover card over the citing link draws. The link itself
 *  reads as the cited comment's citation, which holds none of these words, so the walk finds it
 *  by its address (`Seeded.quotedReference`). */
export const quotedBlock = "A **quoted** paragraph of its own.";

/** The question of an ask on an issue of its own, which a comment of the issue cites: today's
 *  Artifacts tab lists the ask under References by this question. */
export const hangarQuestion = "Which zeppelin hangar stores the blimps over winter?";

/** The reason the spec's reviewer asked for changes with, which the design gate's line under the
 *  issue header's steps draws on every tab of today's issue page. */
export const gateReason = "Name the **rollback** path before this gate opens.";

/** A reply that is nothing but a reference to a role nobody holds and no collaborator records:
 *  the Replies page draws a card under it, and the role has no title, so the card shows the
 *  reference as the body wrote it. */
export const untitledReference = "dispatch://role/surveyor";

/** The statements of the issue's spec, by block id. The first holds a bold word, and the
 *  Verification document's check, the plan's task and the agent's decision each name it; the
 *  person's two decisions each shape one of the other two, so the Spec view quotes each decision
 *  in a cell of its own beside the statement it shaped. */
export const statements = {
  r1: "Every reading is **level** with the horizon.",
  r2: "Each fix is logged before noon.",
  r3: "The chart is kept dry.",
} as const;

/** The first block under the agent's decision, which the decisions panel draws and its Change
 *  quotes, and its second, bold. */
export const decidedWords = "A **decided** thing.";
const courseBold = "The **helm** stays true while the mast turns.";

/** The option of an ask answered with no words of its own, which the Spec view quotes in place of
 *  an answer. An ask block holds its options' labels as plain text. */
export const brassLabel = "The brass sextant";

/** The open ask handed on to bob, so it is no turn of alice's and her Dashboard's questions tile
 *  counts it. Its link there is its plain projection. */
export const compassQuestion = "Does the **compass** need calibration?";

/** The words of the Verification document's one check, which serves `r1`, and what its one result
 *  observed. */
export const checkWords = "The **plumb** line reads true.";
export const observedWords = "Read **square** at noon.";

/** The words of the plan's one task, which serves `r1`. */
export const taskWords = "Mount the **theodolite** first.";

/** A priority's description, whose closed row draws its plain projection. */
export const priorityDescription = "Keep the **dirigible** fleet aloft through winter.";

/** The spec an approval request asks alice to approve, and the summary its question carries. */
export const approvalSpec = "The **ballast** is trimmed before each flight.";
export const approvalSummary = "The **trim** table is ready for review.";

/** Why an issue of the project is no component's. */
export const groundReason = "A **ground** crew task, not code.";

/** The comment that owns no block of a document but the document itself, in its margin. */
export const marginComment = "A **margin** comment on the document.";

/** The reason a project document's reviewer asked for changes with, in its Reviews dialog. */
export const wordingReason = "Tighten the **wording** first.";

/** A message Dispatch keeps for a session whose stream is off, and the reply it sent through
 *  Dispatch, which its live page draws as the turns it holds. */
export const backfillMessage = "Did the **backfill** finish?";
export const finishedReply = "Yes, **finished** at noon.";

/** A comment alice writes on the issue, which her own page lists by its first line. */
export const logbookComment = "The **logbook** opens at dawn.";

/** A comment longer than `markdownWorkerThreshold` (2,000 characters,
 *  `web/src/features/refs/markdown-worker-threshold.ts`): served no tree, the renderer posts it to
 *  the parse worker rather than parse it on the page's thread, which is what the control's worker
 *  count proves it counts. */
export const lengthyLead = "A **lengthy** log of the voyage.";
const lengthyComment = `${lengthyLead}\n\n${"Each hour the crew wrote the bearing down in the log. ".repeat(60)}`;

/** A session listed live whose stream the fake Envoy answers nothing on, so its live page draws the
 *  messages and replies Dispatch stores and no streamed frame. */
export const keeperSessionID = "01a0e0c1-0000-7000-8000-0000000000c6";

/** The machine `/machines/:machine` is opened on, which no session names. */
export const unknownMachine = "no-such-machine";

/** The document `/unsent-edits/:artifactId` is opened on, of which this browser keeps no row. */
export const unkeptArtifactID = "00000000-0000-4000-8000-000000000000";

/** `markdown` with its marks taken out: the plain words of a seeded passage. Every seed this spec
 *  writes marks a word bold and nothing else. */
export function plain(markdown: string): string {
  return markdown.replaceAll("**", "");
}

/** What the pages this spec opens were seeded with. */
export interface Seeded {
  /** The ask alice answered once, whose answer Done draws in the record of its row. */
  readonly answeredAskID: string;
  /** The approval request's ask, which the Inbox opens by its address. */
  readonly approvalAskID: string;
  readonly broadcastID: string;
  /** The comment beside the reference preview's target, whose id a second comment shares the
   *  first eight characters of, so the address that writes those eight names both. */
  readonly commentID: string;
  readonly documentSlug: string;
  /** The issue that is no component's, which a comment of the issue cites. */
  readonly groundKey: string;
  readonly issueKey: string;
  readonly openAskID: string;
  /** The plan's slug, whose page a comment of the issue cites. */
  readonly planSlug: string;
  /** The address of the block of a comment that another comment cites, which the citing link
   *  carries (`data-dispatch-ref`). */
  readonly quotedReference: string;
  /** The picture in the planner's conversation that a comment of the issue cites. */
  readonly shotSlug: string;
  readonly targetKey: string;
  /** The comment whose id starts with the same eight characters as `commentID`'s. */
  readonly twinID: string;
}

export async function seedStoredTexts(): Promise<Seeded> {
  await createProject({ key: "CORE", name: "Core" });
  await seedFakeGithub({
    "legion/arch": { contents: "read", files: architecture, installation_id: 101 },
  });
  await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });
  const source = await syncArchitectureSource("CORE", "legion/arch");
  expect(source.last_error).toBeNull();

  const target = await createIssue({
    project: "CORE",
    spec: "The **target** issue, which a reference previews.\n",
    title: "Reference target",
  });
  const issue = await createIssue({
    project: "CORE",
    spec: `# Plan\n\nThe **spec** of the issue page.\n\n${Object.entries(statements)
      .map(([block, words]) => `:::requirement{#${block}}\n${words}\n:::`)
      .join("\n\n")}\n`,
    title: "Stored texts",
  });
  const statement = (block: keyof typeof statements) => specBlockRef(issue.key, block);
  // The issue is its tree's root and its project's deployment gates the spec, so its header
  // draws the design gate's step, and the spec's reviewer asked for changes: the line under the
  // step draws the reason, a stored text the issue read carries the tree of.
  await setGatedSteps("CORE", ["spec"]);
  await reviewArtifact(
    issue.primary_artifact_id,
    { reason: gateReason, state: "changes_requested" },
    { login: "alice" }
  );
  const beside = await createComment(
    issue.key,
    { body: `A **comment** body, beside dispatch://${target.key}.` },
    session
  );
  // A second comment whose id starts with the same eight characters as that one's, so an address
  // that writes the id short names both, and the page it opens lists each by its first line. Ids
  // are minted, so the twin is written straight into Postgres as a copy of that comment with an
  // id and a body of its own (`e2e/prefix-links.e2e.ts` makes its twin so).
  const twinID = `${beside.id.slice(0, 8)}-1111-4111-8111-111111111111`;
  await sql(
    `create temporary table twin_comment as select * from comments where id = '${beside.id}'`,
    `update twin_comment set id = '${twinID}', body = 'The **twin** of that comment.', created_at = now()`,
    "insert into comments select * from twin_comment",
    "drop table twin_comment"
  );
  await createMessage(issue.key, { body: "A **message** body." }, session);
  // An open ask, which the Inbox and the Dashboard's waiting list draw.
  const openAsk = await createAsk(issue.key, { question: "An **open** question?" }, session);
  // An open ask handed on to bob: no turn of alice's, so the new page's Dashboard counts it in its
  // questions tile and links it by the plain words of its question, the target's `name_tree`.
  const compass = await createAsk(issue.key, { question: compassQuestion }, session);
  await handAskOn(compass.id, "bob");
  // An ask answered twice, whose options' labels hold markup and a reference, and whose second
  // answer chose the option holding the palette's word. Done's record of the ask lists both
  // answers with the labels they chose; the palette's hit for that word says what was chosen;
  // and the ask's card on the Conversation tab keeps the first answer under "Show 1 earlier
  // answer", drawing the option it chose from the tree of that label, which the answer carries.
  // The labels name the issue the ask is on, so no link to the reference preview's target is
  // added to its page.
  const sextant = `The **sextant**, per dispatch://${issue.key}`;
  const astrolabe = `The **${searchTerm}**, as ${issue.key} keeps it`;
  const instrument = await createAsk(
    issue.key,
    {
      options: [{ label: sextant }, { label: astrolabe }],
      question: "Which **instrument** takes the altitude?",
    },
    session
  );
  const firstAnswer = await answerAsk(instrument.id, {
    expected_edited_at: null,
    selected: [sextant],
    text: "Whichever is **nearest**, for now.",
  });
  await answerAsk(instrument.id, {
    expected_answer_at: firstAnswer.answer?.at ?? null,
    expected_edited_at: null,
    selected: [astrolabe],
    text: "The **brass** one after all.",
  });
  // A reply alice made to that ask: the Activity tab's line for it quotes the question it
  // replies to (`replied to “…”`), and Done's record of the ask lists it among her replies.
  await createComment(issue.key, {
    ask_id: instrument.id,
    body: "Which **mount** does it take?",
  });
  // A comment alice wrote that cites that whole ask: the new page's outline draws a person's
  // comment as a row of its tree (an agent's alone is History's, `agents-only.ts`), names the
  // ask by the target the batched read of the page's references answers, and lists the comment
  // in Contents.
  await createComment(issue.key, {
    body: `The **sighting** question is dispatch://${issue.key}/ask/${instrument.id}.`,
  });
  // A thread alice wrote in that a session replied to: the Replies page draws both bodies, and
  // the card under the second reply, which is nothing but a reference to a role with no title.
  // The new page draws the thread folded, by its one line.
  const thread = await createComment(issue.key, { body: "A **thread** alice opened." });
  await createComment(
    issue.key,
    { body: "A **reply** of the planner's.", reply_to: thread.id },
    session
  );
  await createComment(issue.key, { body: untitledReference, reply_to: thread.id }, session);
  // Alice's page lists what she wrote, each node by its first line and that line's tree.
  await createComment(issue.key, { body: logbookComment });
  // A comment whose second paragraph another comment cites by its block id: a block reference
  // reads `GET /api/v1/references`, and its hover card draws the text that read's node carries.
  const quoted = await createComment(
    issue.key,
    { body: `First, a line of its own.\n\n${quotedBlock}` },
    session
  );
  const quotedReference = `dispatch://${issue.key}/comment/${quoted.id}#b-b2`;
  await createComment(issue.key, { body: `The detail is in ${quotedReference}.` }, session);
  await createComment(issue.key, { body: lengthyComment }, session);
  // A message to an agent, which the Agents page draws, a broadcast for the Broadcasts page and
  // its own page, and a session whose stream is off, whose live page draws the message Dispatch
  // keeps for it and the reply it sent through Dispatch.
  const keeper = listedSession(keeperSessionID, "Keeper");
  await setLiveSessions([plannerSession, reviewerSession, keeper]);
  await createAgentMessage(plannerSession.session_id, {
    body: "A **direct** message.",
    delivery: "aside",
  });
  const broadcast = await createBroadcast({
    body: "A **broadcast** body.",
    delivery: "aside",
    session_ids: [plannerSession.session_id],
  });
  const asked = await createAgentMessage(keeper.session_id, {
    body: backfillMessage,
    delivery: "aside",
  });
  await replyToMessageDelivery(
    asked.id,
    { attempt: 1, body: finishedReply },
    { id: keeper.session_id, kind: "session" }
  );
  await setAgentStreamResponder(keeper.session_id, false);
  // A picture in the planner's conversation, which a comment of the issue cites in the form an
  // agent's document is written (`e2e/reference-kinds.e2e.ts`): the picture's own page lists it.
  const shotSlug = await uploadAgentPicture(plannerSession.session_id, "survey.png");
  await createComment(
    issue.key,
    {
      body: `The **survey** shot is dispatch://agent/${plannerSession.session_id}/artifact/${shotSlug}.`,
    },
    session
  );

  // Two versions of a document, so version 1 is a past one, and the word the palette searches.
  const document = await createProjectDocument("CORE", {
    content: `# Instruments\n\nThe ${searchTerm} measures altitude.\n`,
    name: "instruments.md",
  });
  await editArtifact(
    document.artifact.id,
    { ops: [{ after: "end", markdown: "A **second** version.\n", op: "insert" }] },
    { as: "agent" }
  );
  // A comment the document itself owns, which its current version draws in its margin.
  await createArtifactComment(document.artifact.id, { body: marginComment }, session);
  // What cites the document, which its page lists under the version it shows, in its Referenced
  // by panel: a comment, listed by the head of its body, and a block of another document, listed
  // by the block that holds the mention. Each excerpt is the head the server cut, drawn from the
  // tree the server read of it.
  const cited = `dispatch://CORE/artifact/${document.artifact.slug}`;
  await createComment(issue.key, { body: `The **readings** are in ${cited}.` }, session);
  const logbook = await createProjectDocument("CORE", {
    content: `# Logbook\n\nEach **entry** cites ${cited}.\n`,
    name: "logbook.md",
  });
  // The logbook's reviewer asked for changes, which the project's documents list opens from the
  // logbook's approval chip.
  await reviewArtifact(
    logbook.artifact.id,
    { reason: wordingReason, state: "changes_requested" },
    { login: "alice" }
  );

  // A decision of the issue, which the Decisions tab draws block by block: a `decision` block of
  // a document of its own, holding a paragraph so the tab has a stored text to draw. The planner
  // writes it, so it is the agent's, and it shapes `r1`, so it waits for a review, which the
  // Dashboard lists, the new page's Decisions view offers a Change on and the Spec view quotes.
  // Beside it are two ask blocks that alice answers, which makes each a person's decision, and
  // each shapes one of the other two statements: the Spec view quotes each by that answer.
  await createIssueArtifact(
    issue.key,
    {
      content:
        `:::decision{#d1 shaped="${statement("r1")}"}\n### Store the notices\n\n${decidedWords}\n\n` +
        `${courseBold}\n\nShapes ${statement("r1")}.\n:::\n\n` +
        `:::ask{#q-ship urgency="med" shaped="${statement("r2")}"}\nAn ask question?\n\n- Ship\n- Hold\n:::\n\n` +
        `:::ask{#q-brass urgency="med" shaped="${statement("r3")}"}\nWhich sextant goes aboard?\n\n` +
        `- ${brassLabel}\n- The steel sextant\n:::\n`,
      name: "choices.md",
    },
    session
  );
  // The block ask alice answers once, whose answer Done draws in the record of its row.
  const answeredAskID = await awaitBlockAsk(issue.key, "q-ship");
  await answerAsk(answeredAskID, {
    expected_edited_at: null,
    selected: ["Ship"],
    text: "An **answer** of mine.",
  });
  await answerAsk(await awaitBlockAsk(issue.key, "q-brass"), {
    expected_edited_at: null,
    selected: [brassLabel],
    text: "",
  });

  // The issue's Verification document: one check, which serves `r1`, and one result of it whose
  // observed words are markdown. The result is recorded once the coverage read counts the check,
  // so it is the check's (`e2e/issue-page-v.ts`'s `seedLinkedChecks` waits the same way).
  const verification = await createIssueArtifact(issue.key, {
    content:
      "How the readings are proved.\n\n" +
      `:::check{#c1 serves="${statement("r1")}" surface="browser" run="bun run e2e" when="before_merge"}\n` +
      `${checkWords}\n:::\n`,
    name: "verification.md",
  });
  await expect
    .poll(
      async () =>
        (await getIssueCoverage(issue.key)).requirements?.find((one) => one.block_id === "r1")
          ?.checks,
      { message: `${issue.key}'s coverage counts no check of r1` }
    )
    .toBe(1);
  await recordCheckResult(
    issue.key,
    {
      check: "c1",
      commit: HEAD_SHA,
      negative_control: "Drew no gauge reading and the row failed.",
      observed: observedWords,
      role: "tester",
      run: "bun run e2e",
      surface: "browser",
      verdict: "pass",
    },
    asRecorder
  );
  // A comment that cites that check, which the Verification tab's Referenced by under it lists.
  await createComment(
    issue.key,
    {
      body: `The **gauge** reading is in dispatch://${issue.key}/artifact/${verification.artifact.slug}#b-c1.`,
    },
    session
  );
  // The issue's plan: one task, which serves `r1`, and a comment that cites the plan, which the
  // plan's own page lists under Referenced by.
  const plan = await createIssueArtifact(issue.key, {
    content: `How the readings are planned.\n\n:::plan_task{#t1 serves="${statement("r1")}"}\n${taskWords}\n:::\n`,
    name: "plan.md",
  });
  await createComment(
    issue.key,
    { body: `The **schedule** is in dispatch://${issue.key}/artifact/${plan.artifact.slug}.` },
    session
  );

  // An ask on an issue of its own, which a comment of the issue cites: the issue's Artifacts tab
  // lists it under References by the ask's question.
  const mast = await createIssue({
    project: "CORE",
    spec: "The mast is repainted each spring, before the sailing season.\n",
    title: "Mooring mast paint rota",
  });
  const hangarAsk = await createAsk(
    mast.key,
    { options: [{ label: "North" }, { label: "South" }], question: hangarQuestion },
    session
  );
  await createComment(
    issue.key,
    { body: `The hangar question is dispatch://${mast.key}/ask/${hangarAsk.id}.` },
    session
  );

  // An issue declared no component's, with its reason: the architecture page lists it, its own
  // header draws the reason, and a comment of the issue cites it, which its header's Referenced
  // by lists.
  const ground = await createIssue({ project: "CORE", title: "Ground crew rota" });
  await patchIssue(ground.key, { components: { mode: "none", reason: groundReason } });
  await createComment(issue.key, { body: `The **rota** is in dispatch://${ground.key}.` }, session);

  // An approval request on another issue's spec, whose question and version the Inbox opens.
  const ballast = await createIssue({
    project: "CORE",
    spec: `${approvalSpec}\n`,
    title: "Ballast trim",
  });
  const approval = withOpenedAsk(
    await requestApproval(ballast.primary_artifact_id, { summary: approvalSummary }, session)
  );

  // A priority whose description is markdown, which its closed row draws as plain words.
  await createPriority({ description: priorityDescription, owner: "alice", title: "Winter fleet" });
  // The palette's hits for the term are the document and the ask that chose it, so each is
  // searchable before the palette's row types the term.
  await searchable(searchTerm, "document", document.artifact.id);
  await searchable(searchTerm, "ask", instrument.id);

  return {
    answeredAskID,
    approvalAskID: approval.ask.id,
    broadcastID: broadcast.id,
    commentID: beside.id,
    documentSlug: document.artifact.slug,
    groundKey: ground.key,
    issueKey: issue.key,
    openAskID: openAsk.id,
    planSlug: plan.artifact.slug,
    quotedReference,
    shotSlug,
    targetKey: target.key,
    twinID,
  };
}
