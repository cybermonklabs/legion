/**
 * Every page that draws stored text draws the reading Go sent with it, and parses no markdown in
 * either of the browser's engines or in the stored-text reader.
 *
 * Each row here opens every page of the inventory (`e2e/stored-text-pages.ts`), each in a page of
 * its own, waits for the stored texts the walk seeded to be on it - a body formatted, so the row
 * is never a count of a page that drew nothing - and reads the counters `e2e/parse-counting.ts`
 * installs, which say how that count reaches a built page. The second row is the control: the
 * same pages, served with every tree stripped from their answers, draw the same words by parsing
 * the markdown themselves, and the counter sees those parses. The last row holds the counter's
 * record of the scripts each page asks for, which the first row reads.
 *
 * @stack real every row that walks the pages counts what the browser parsed while the page drew a
 * text the live server stored, which is the whole claim: a recording would answer the trees a
 * recording holds rather than the trees this server sends, and its first row seeds the texts the
 * rest of the file counts over, which only a live server does
 */
import { type BrowserContext, expect, type Locator, type Page, test } from "@playwright/test";

import { DECISION_ACT_WORDS } from "../web/src/features/decision-card/decision-card-words";
import { pane } from "./agent-workspace";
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
import { documentEditor } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import { DONE, selectRow } from "./inbox-pane";
import { awaitBlockAsk, HEAD_SHA } from "./issue-layout-seed-support";
import { specBlockRef } from "./issue-layout-seed-text";
import { asRecorder } from "./issue-page-v";
import { modKey } from "./keyboard-palette";
import {
  countParses,
  type ParseCounts,
  readParseCounts,
  readScriptRequests,
  rewrittenParseCallSites,
  rewrittenStoredReaderCallSites,
  storedReaderRequests,
} from "./parse-counting";
import { sql } from "./psql";
import { resetDatabase } from "./reset";
import { searchable } from "./search";
import { type StoredTextSurface, storedTextSurfaces } from "./stored-text-pages";
import { serveWithoutDisplayTrees } from "./strip-trees";
import { asUser } from "./users";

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
const searchTerm = "astrolabe";

/** The paragraph a block reference cites. Its markdown is the stored text `GET /api/v1/references`
 *  answers for that block, which the hover card over the citing link draws. The link itself
 *  reads as the cited comment's citation, which holds none of these words, so the walk finds it
 *  by its address (`Seeded.quotedReference`). */
const quotedBlock = "A **quoted** paragraph of its own.";

/** The question of an ask on an issue of its own, which a comment of the issue cites: today's
 *  Artifacts tab lists the ask under References by this question. */
const hangarQuestion = "Which zeppelin hangar stores the blimps over winter?";

/** The reason the spec's reviewer asked for changes with, which the design gate's line under the
 *  issue header's steps draws on every tab of today's issue page. */
const gateReason = "Name the **rollback** path before this gate opens.";

/** A reply that is nothing but a reference to a role nobody holds and no collaborator records:
 *  the Replies page draws a card under it, and the role has no title, so the card shows the
 *  reference as the body wrote it. */
const untitledReference = "dispatch://role/surveyor";

/** The statements of the issue's spec, by block id. The first holds a bold word, and the
 *  Verification document's check, the plan's task and the agent's decision each name it; the
 *  person's two decisions each shape one of the other two, so the Spec view quotes each decision
 *  in a cell of its own beside the statement it shaped. */
const statements = {
  r1: "Every reading is **level** with the horizon.",
  r2: "Each fix is logged before noon.",
  r3: "The chart is kept dry.",
} as const;

/** The first block under the agent's decision, which the decisions panel draws and its Change
 *  quotes, and its second, bold. */
const decidedWords = "A **decided** thing.";
const courseBold = "The **helm** stays true while the mast turns.";

/** The option of an ask answered with no words of its own, which the Spec view quotes in place of
 *  an answer. An ask block holds its options' labels as plain text. */
const brassLabel = "The brass sextant";

/** The open ask handed on to bob, so it is no turn of alice's and her Dashboard's questions tile
 *  counts it. Its link there is its plain projection. */
const compassQuestion = "Does the **compass** need calibration?";

/** The words of the Verification document's one check, which serves `r1`, and what its one result
 *  observed. */
const checkWords = "The **plumb** line reads true.";
const observedWords = "Read **square** at noon.";

/** The words of the plan's one task, which serves `r1`. */
const taskWords = "Mount the **theodolite** first.";

/** A priority's description, whose closed row draws its plain projection. */
const priorityDescription = "Keep the **dirigible** fleet aloft through winter.";

/** The spec an approval request asks alice to approve, and the summary its question carries. */
const approvalSpec = "The **ballast** is trimmed before each flight.";
const approvalSummary = "The **trim** table is ready for review.";

/** Why an issue of the project is no component's. */
const groundReason = "A **ground** crew task, not code.";

/** The comment that owns no block of a document but the document itself, in its margin. */
const marginComment = "A **margin** comment on the document.";

/** The reason a project document's reviewer asked for changes with, in its Reviews dialog. */
const wordingReason = "Tighten the **wording** first.";

/** A message Dispatch keeps for a session whose stream is off, and the reply it sent through
 *  Dispatch, which its live page draws as the turns it holds. */
const backfillMessage = "Did the **backfill** finish?";
const finishedReply = "Yes, **finished** at noon.";

/** A comment alice writes on the issue, which her own page lists by its first line. */
const logbookComment = "The **logbook** opens at dawn.";

/** A comment longer than `markdownWorkerThreshold` (2,000 characters,
 *  `web/src/features/refs/markdown-worker-threshold.ts`): served no tree, the renderer posts it to
 *  the parse worker rather than parse it on the page's thread, which is what the control's worker
 *  count proves it counts. */
const lengthyLead = "A **lengthy** log of the voyage.";
const lengthyComment = `${lengthyLead}\n\n${"Each hour the crew wrote the bearing down in the log. ".repeat(60)}`;

/** A session listed live whose stream the fake Envoy answers nothing on, so its live page draws the
 *  messages and replies Dispatch stores and no streamed frame. */
const keeperSessionID = "01a0e0c1-0000-7000-8000-0000000000c6";

/** The machine `/machines/:machine` is opened on, which no session names. */
const unknownMachine = "no-such-machine";

/** The document `/unsent-edits/:artifactId` is opened on, of which this browser keeps no row. */
const unkeptArtifactID = "00000000-0000-4000-8000-000000000000";

/** `markdown` with its marks taken out: the plain words of a seeded passage. Every seed this spec
 *  writes marks a word bold and nothing else. */
function plain(markdown: string): string {
  return markdown.replaceAll("**", "");
}

/** What the pages this spec opens were seeded with. */
interface Seeded {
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

async function seedStoredTexts(): Promise<Seeded> {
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

/** One page this spec counts the parses of: its name, what it does to put the stored texts the
 *  walk seeded on the screen, and the words it drew of each. */
interface Surface {
  /** The page's name in the inventory (`storedTextSurfaces`). */
  readonly name: StoredTextSurface;
  readonly show: (page: Page) => Promise<void>;
  /** One entry per seeded stored passage the surface covers, in `seeds`' order: the words, white
   *  space collapsed, of the whole element that holds the passage - the renderer's root, a row's
   *  text, a plain-text projection's element or a named region - never the word `show` waited
   *  for alone. A page that drew a passage from its tree and the same page that parsed its
   *  markdown hold the same words there. */
  readonly words: (page: Page) => Promise<readonly string[]>;
  /** The plain words of each passage's seed, the seed with its marks taken out, which the entry
   *  of `words` in its place holds. */
  readonly seeds: readonly string[];
}

/** The renderer's root, which every body it draws stands in (`markdown-engine.ts`'s
 *  `markdownClassName`), a row's text (`RowText`) included. */
const RENDERED = ".dispatch-markdown";

/** A word a stored text holds in bold: drawn, it is a `strong` of its own, whether the page read
 *  it from a tree or parsed it; undrawn, there is no such element at all. */
function bold(scope: Page | Locator, word: string): Locator {
  return scope
    .locator("strong")
    .filter({ hasText: new RegExp(`^${word}$`) })
    .first();
}

/** `text` with each run of white space one space, as the walks compare the words of a passage. */
function collapsed(text: string): string {
  return text.replace(/\s+/gu, " ").trim();
}

/** The words of `element`, the whole element a passage stands in. */
async function wordsOf(element: Locator): Promise<string> {
  return collapsed(await element.innerText());
}

/** The words of the nearest element around `inner` that `holder` selects: by default the
 *  renderer's root around a bold word of the passage. */
async function wordsAround(inner: Locator, holder = RENDERED): Promise<string> {
  // Every caller reads `words` only after its surface's `show` has awaited the passage drawn, so
  // the element and its holder are already on the page when this probe reads them.
  const text = await inner.evaluate((node, selector) => {
    const held = node.closest(selector);
    // A passage inside a closed disclosure is on the page and not rendered, where `innerText`
    // answers nothing: its text is what it holds.
    if (!(held instanceof HTMLElement)) return null;
    return held.checkVisibility() ? held.innerText : (held.textContent ?? "");
  }, holder);
  if (text === null) throw new Error(`no ${holder} holds the passage`);
  return collapsed(text);
}

/** The words of each passage a walk drew on a view it then left: a click that opens another view
 *  takes them off the page before `words` reads it. */
const leftBehind = new WeakMap<Page, string[]>();

async function keepWords(page: Page, element: Locator): Promise<void> {
  const kept = leftBehind.get(page) ?? [];
  kept.push(await wordsOf(element));
  leftBehind.set(page, kept);
}

function keptWords(page: Page): readonly string[] {
  return leftBehind.get(page) ?? [];
}

/** The first answer of the ask answered twice, as its card on the Conversation tab draws it in
 *  its list of earlier answers, in the commit that draws the option it chose beside it. The
 *  answer's words are what is waited for, since they draw as markup whether the page reads
 *  their tree or parses them, and so does the option it chose. The list is a closed disclosure,
 *  so the answer is on the page and hidden: attached, never visible. */
function earlierAnswer(page: Page): Locator {
  return page.locator("details strong").filter({ hasText: /^nearest$/ });
}

/** The design gate's line under today's issue header, which draws why the spec's reviewer asked
 *  for changes: the header stands over every tab (`IssuePage.tsx` mounts `IssueHeader` outside
 *  the tab panels), so every tab draws it. */
function gateReasonWord(page: Page): Locator {
  return bold(page.locator('[data-approval-step-reason="spec"]'), "rollback");
}

/** A tab of today's issue page that draws no stored text of its own: what it draws is the
 *  header's design-gate reason. */
function headerTab(name: StoredTextSurface, path: string, seeded: Seeded): Surface {
  return {
    name,
    seeds: [plain(gateReason)],
    show: async (page) => {
      await page.goto(`/issues/${seeded.issueKey}/${path}`);
      await expect(gateReasonWord(page)).toBeVisible();
    },
    words: async (page) => [await wordsAround(gateReasonWord(page))],
  };
}

/** A page that draws no stored text, opened at `path` and shown once `landmark` is: its words are
 *  the landmark's own, the one thing the page draws that the walk can name. */
function landmarkPage(
  name: StoredTextSurface,
  path: string,
  landmark: (page: Page) => Locator,
  words: string,
  settled: (page: Page) => Promise<void> = async () => {}
): Surface {
  return {
    name,
    seeds: [words],
    show: async (page) => {
      await page.goto(path);
      await expect(landmark(page)).toBeVisible();
      await settled(page);
    },
    words: async (page) => [await wordsOf(landmark(page))],
  };
}

function surfaces(seeded: Seeded): Surface[] {
  const key = seeded.issueKey;
  return [
    {
      name: "the issue page",
      seeds: [plain("The **spec** of the issue page."), plain(gateReason)],
      show: async (page) => {
        await page.goto(`/issues/${key}`);
        await expect(bold(page, "spec")).toBeVisible();
        await expect(gateReasonWord(page)).toBeVisible();
        // The margin offers Change on the agent's decision once it has its anchor's quote, which
        // with no tree served is the stored-text reader's own read: so the counts are read after
        // that reader's chunk was asked for and ran, however late the Decisions read answers.
        await expect(
          page
            .getByRole("region", { name: "Decisions" })
            .getByRole("button", { exact: true, name: DECISION_ACT_WORDS.change })
        ).toBeVisible();
      },
      words: async (page) => [
        await wordsOf(documentEditor(page)),
        await wordsAround(gateReasonWord(page)),
      ],
    },
    {
      name: "the decisions panel",
      seeds: [plain(decidedWords)],
      show: async (page) => {
        await page.goto(`/issues/${key}/decisions`);
        // The panel lays a decision out block by block, so what it draws is the decision's own
        // tree cut into its top-level blocks: a page that split the markdown instead would
        // parse once per block, and the counter would see every one of them.
        await expect(bold(page, "decided")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(page, "decided"))],
    },
    {
      name: "the Inbox",
      seeds: [plain("An **open** question?")],
      show: async (page) => {
        await page.goto("/");
        // The row is selected by this spec rather than left to the pane's own first choice: the
        // list is fed by two reads (the asks and the reply threads), and whichever lands first
        // decides what the pane opens, so waiting on the ask's question alone is a race this
        // spec would lose about half the time. Selecting it draws the same body deterministically.
        const row = page.locator(`[data-inbox-row="${seeded.openAskID}"]`);
        await expect(row).toBeVisible();
        await row.click();
        await expect(bold(page, "open")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(page, "open"))],
    },
    {
      name: "the activity feed",
      seeds: ["Which instrument takes the altitude?"],
      show: async (page) => {
        await page.goto(`/issues/${key}/activity`);
        // The feed draws each event as a line of its own rather than as a body: the line of
        // alice's reply quotes the question it replies to, from the event's trees.
        await expect(activityLine(page)).toBeVisible();
      },
      // The line's description, without who and when beside it: the time moves between walks.
      words: async (page) => [await wordsOf(activityLine(page).locator(":scope > span").nth(1))],
    },
    {
      name: "a past version",
      seeds: [
        `Instruments The ${searchTerm} measures altitude.`,
        "The readings are in",
        "Each entry cites",
      ],
      show: async (page) => {
        await page.goto(`/projects/CORE/documents/${seeded.documentSlug}?version=1`);
        // The version's own section, not the document around it: the view that draws a past
        // version is what this row counts.
        await expect(versionBody(page, 1).getByText("Instruments")).toBeVisible();
        // The Referenced by panel under the version is a read of its own, which can land after
        // the version's text: the walk waits for both excerpts, the comment's and the logbook
        // block's, so the count is read once they are drawn.
        await expect(
          referencedBy(page)
            .locator("strong")
            .filter({ hasText: /^(readings|entry)$/ })
        ).toHaveCount(2);
      },
      words: async (page) => [
        await wordsOf(versionBody(page, 1)),
        await wordsAround(bold(referencedBy(page), "readings")),
        await wordsAround(bold(referencedBy(page), "entry")),
      ],
    },
    {
      name: "the search palette",
      seeds: [searchTerm],
      show: async (page) => {
        // The key waits for the Inbox's heading: pressed as the page loads, before the shell
        // has registered its keys, it can open nothing.
        await page.goto("/");
        await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
        await page.locator("body").focus();
        await page.keyboard.press(`${await modKey(page)}+k`);
        const search = page.getByRole("combobox", { name: "Search" });
        await search.fill(searchTerm);
        await expect(firstHit(page)).toBeVisible();
      },
      // The hit's snippet: an ask's hit also says when it was answered, which moves.
      words: async (page) => [await wordsOf(firstHit(page).locator(RENDERED).first())],
    },
    {
      name: "a reference preview",
      seeds: [
        "A comment body, beside",
        "The twin of that comment.",
        "A comment body, beside",
        plain("Whichever is **nearest**, for now."),
        plain("The **target** issue, which a reference previews."),
      ],
      show: async (page) => {
        // The reader comes by an address that writes a comment's id short, which names two
        // comments: the page lists each by its first line, and the reader opens the one beside
        // the target, which the Conversation tab then draws. Both pages are one page load, so
        // the count is of both, and the list's lines are kept before the click takes them away.
        const short = seeded.commentID.slice(0, 8);
        await page.goto(`/issues/${key}/comments/${short}`);
        await expect(
          page.getByRole("heading", { name: "Several items match that link" })
        ).toBeVisible();
        await expect(page.getByRole("link", { name: "The twin of that comment." })).toBeVisible();
        const candidate = (id: string) => page.locator(`a[href="/issues/${key}/comments/${id}"]`);
        await keepWords(page, candidate(seeded.commentID));
        await keepWords(page, candidate(seeded.twinID));
        await candidate(seeded.commentID).click();
        await expect(page).toHaveURL(`/issues/${key}/comments/${seeded.commentID}`);
        // The ask cards are a read of their own, which can land after the comment hovered
        // below: the walk waits for the earlier answer one of them keeps, so the count is read
        // once it is drawn.
        await expect(earlierAnswer(page)).toBeAttached();
        await page.getByRole("link", { name: "Reference target" }).first().hover();
        await expect(page.getByRole("tooltip")).toContainText(seeded.targetKey);
        await expect(bold(page.getByRole("tooltip"), "target")).toBeVisible();
      },
      words: async (page) => [
        ...keptWords(page),
        await wordsAround(bold(page, "comment")),
        await wordsAround(earlierAnswer(page)),
        await wordsAround(bold(page.getByRole("tooltip"), "target")),
      ],
    },
    {
      name: "a block reference's card",
      seeds: [plain(lengthyLead), plain(quotedBlock)],
      show: async (page) => {
        await page.goto(`/issues/${key}/conversation`);
        // The ask cards' read, as the row above waits for it.
        await expect(earlierAnswer(page)).toBeAttached();
        // The comment longer than the parse worker's threshold, drawn: served no tree, the page
        // has posted it to the worker by then.
        await expect(bold(page, "lengthy")).toBeVisible();
        // A reference to a block of a comment is the surface `GET /api/v1/references` draws: the
        // card under the link is the text that read's node carries. The link reads as the
        // comment's citation, not the block's words, so it is found by the address it carries.
        await page.locator(`a[data-dispatch-ref="${seeded.quotedReference}"]`).first().hover();
        await expect(bold(page.getByRole("tooltip"), "quoted")).toBeVisible();
      },
      words: async (page) => [
        await wordsAround(bold(page, "lengthy")),
        await wordsAround(bold(page.getByRole("tooltip"), "quoted")),
      ],
    },
    {
      name: "Done",
      seeds: [plain("An **answer** of mine.")],
      show: async (page) => {
        await page.goto(DONE);
        // The answer is drawn in the record of the ask its row opens, chosen here rather than
        // left to the column's own first pick, which is the ask answered last.
        await selectRow(page, seeded.answeredAskID);
        await expect(bold(page, "answer")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(page, "answer"))],
    },
    {
      name: "the Replies page",
      seeds: [plain("A **reply** of the planner's."), untitledReference],
      show: async (page) => {
        await page.goto("/replies");
        await expect(bold(page, "reply")).toBeVisible();
        // The card under the reply that is nothing but a reference to an untitled role, which
        // shows the reference as the body wrote it.
        await expect(
          page.getByRole("region", { name: "References" }).getByText(untitledReference)
        ).toBeVisible();
      },
      words: async (page) => [
        await wordsAround(bold(page, "reply")),
        await wordsOf(page.getByRole("region", { name: "References" })),
      ],
    },
    {
      name: "the Agents page",
      seeds: [plain("A **direct** message.")],
      show: async (page) => {
        await page.goto("/agents");
        // A session's row opens its conversation with Dispatch; the direct message sits behind
        // the broadcast that followed it.
        await page.getByRole("button", { exact: true, name: plannerSession.title }).click();
        await page.getByRole("button", { name: /^Show \d+ older$/ }).click();
        await expect(bold(page, "direct")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(page, "direct"))],
    },
    {
      name: "the Broadcasts page",
      seeds: [plain("A **broadcast** body.")],
      show: async (page) => {
        await page.goto("/agents/broadcasts");
        await expect(bold(page, "broadcast")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(page, "broadcast"))],
    },
    {
      name: "a component's page",
      seeds: [plain("The **SPA** every reader opens.")],
      show: async (page) => {
        await page.goto("/projects/CORE/architecture?component=web");
        await expect(bold(page, "SPA")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(page, "SPA"))],
    },
    {
      name: "the architecture page, into a component",
      seeds: [plain("The **SPA** every reader opens.")],
      show: async (page) => {
        await page.goto("/projects/CORE/architecture");
        // The tree read carries every component's `prose_tree`, and `ComponentDetails` is its
        // one reader, so the row walks the tree into a component the way a person does: the
        // rows themselves draw titles and bars, and the page's stored text is the prose below
        // them. The row above reaches the same component by its URL instead.
        await page
          .getByRole("list", { name: "Components" })
          .getByRole("link", { exact: true, name: "Web" })
          .click();
        await expect(bold(page, "SPA")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(page, "SPA"))],
    },
    {
      name: "the new issue page's tree rows",
      seeds: [
        "The sighting question is",
        "The sighting question is",
        plain("A **thread** alice opened."),
      ],
      show: async (page) => {
        await page.goto(`/issues/${key}/conversation?issue_page=new`);
        // A row's words (`RowText`), the Contents entry of that row (`lineWordsRaw`) and a
        // thread's folded one line (`useNodeLine`): the tree's three readers of a stored text.
        await expect(bold(page, "sighting")).toBeVisible();
        await expect(contentsLine(page, "The sighting question is")).toBeVisible();
        await expect(foldedLine(page, plain("A **thread** alice opened."))).toBeVisible();
        // Until the batched read of the page's references answers, the row draws the ask's
        // address; then it cites the ask (`<KEY> · question by <author>`, `post-citation.ts`), so
        // both walks read its words once it does. The Contents line is cut before the reference
        // either way (`ContentsList`).
        const citedAsk = `${key} · question by ${plannerSession.title}`;
        await expect.poll(() => wordsAround(bold(page, "sighting"))).toContain(citedAsk);
      },
      words: async (page) => [
        await wordsAround(bold(page, "sighting")),
        await wordsOf(contentsLine(page, "The sighting question is")),
        await wordsOf(foldedLine(page, plain("A **thread** alice opened."))),
      ],
    },
    {
      name: "a target's name, on the new issue page's Dashboard",
      seeds: [plain(compassQuestion), plain("An **open** question?"), plain(statements.r1)],
      show: async (page) => {
        // The bare address opens Dashboard (`issue-address.ts`). The questions tile lists what
        // it counts once pressed, each by the name the page's references read answers: an ask's
        // plain words, from its `name_tree`.
        await page.goto(`/issues/${key}?issue_page=new`);
        await page.getByRole("button", { name: /^Questions waiting on others/ }).click();
        await expect(compassLink(page)).toBeVisible();
        await expect(bold(waitingQuestion(page, seeded), "open")).toBeVisible();
        await expect(shapedStatement(page)).toBeVisible();
      },
      words: async (page) => [
        await wordsOf(compassLink(page)),
        await wordsAround(bold(waitingQuestion(page, seeded), "open")),
        await wordsOf(shapedStatement(page)),
      ],
    },
    {
      name: "the spec filter",
      seeds: [
        plain(statements.r1),
        plain(decidedWords),
        plain("An **answer** of mine."),
        brassLabel,
      ],
      show: async (page) => {
        // The statement's words are plain in both walks: served no tree, the row reads the
        // coverage read's plain words of the block (`tree-drafts.ts`), so no `strong` is awaited.
        await page.goto(`/issues/${key}/spec?issue_page=new`);
        await expect(specStatement(page)).toBeVisible();
        await expect(agentQuote(page)).toBeVisible();
        await expect(specQuote(page, plain("An **answer** of mine."))).toBeVisible();
        await expect(specQuote(page, brassLabel)).toBeVisible();
      },
      words: async (page) => [
        await wordsOf(specStatement(page)),
        await wordsOf(agentQuote(page)),
        await wordsOf(specQuote(page, plain("An **answer** of mine."))),
        await wordsOf(specQuote(page, brassLabel)),
      ],
    },
    {
      name: "a decision's Change",
      seeds: [plain(decidedWords)],
      show: async (page) => {
        // The agent's decision waits for a review, since it shapes a statement: its row offers a
        // Change, whose form quotes the words of the decision's first block that is no heading
        // as plain words.
        await page.goto(`/issues/${key}/decisions?issue_page=new`);
        await page.locator('button[data-row-action="change"]').first().click();
        await expect(page.getByTestId("decision-quote")).toContainText(plain(decidedWords));
      },
      words: async (page) => [await wordsOf(page.getByTestId("decision-quote"))],
    },
    {
      name: "the new issue page's Verification filter",
      seeds: [plain(checkWords), plain(observedWords)],
      show: async (page) => {
        // The check's words are plain in both walks, as the Spec view's statement is: served no
        // tree, the row reads the results read's plain words of the block. What its result
        // observed is markdown either way.
        await page.goto(`/issues/${key}/verification?issue_page=new`);
        await expect(checkRow(page)).toBeVisible();
        await expect(bold(page.locator("[data-verification-result]"), "square")).toBeVisible();
      },
      words: async (page) => [
        await wordsOf(checkRow(page)),
        await wordsAround(bold(page.locator("[data-verification-result]"), "square")),
      ],
    },
    {
      name: "the new issue page's Plan filter",
      seeds: [plain(taskWords), plain(taskWords)],
      show: async (page) => {
        // The chart names the task by its one line; Steps draws its row's words.
        await page.goto(`/issues/${key}/plan?issue_page=new`);
        const line = page.locator("[data-plan-bar-row] [data-node-words]").filter({
          hasText: plain(taskWords),
        });
        await expect(line).toBeVisible();
        await keepWords(page, line);
        await page.locator('button[data-plan-view="steps"]').click();
        await expect(bold(page, "theodolite")).toBeVisible();
      },
      words: async (page) => [...keptWords(page), await wordsAround(bold(page, "theodolite"))],
    },
    {
      name: "the new issue page's threads, into a record",
      seeds: [plain("A **thread** alice opened."), plain("A **thread** alice opened.")],
      show: async (page) => {
        // The list names the thread by its first line; its record draws each entry's words.
        await page.goto(`/issues/${key}/threads?issue_page=new`);
        const line = page
          .locator("[data-thread-first-line]")
          .filter({ hasText: plain("A **thread** alice opened.") });
        await expect(line).toBeVisible();
        await keepWords(page, line);
        await line.click();
        await expect(bold(page.locator("[data-thread-entry]"), "thread")).toBeVisible();
      },
      words: async (page) => [
        ...keptWords(page),
        await wordsAround(bold(page.locator("[data-thread-entry]"), "thread")),
      ],
    },
    {
      name: "the new issue page's History",
      seeds: ["A comment body, beside"],
      show: async (page) => {
        await page.goto(`/issues/${key}/activity?issue_page=new`);
        await expect(bold(page.locator("[data-history-item]"), "comment")).toBeVisible();
      },
      words: async (page) => [
        await wordsAround(bold(page.locator("[data-history-item]"), "comment")),
      ],
    },
    {
      name: "a broadcast's page",
      seeds: [plain("A **broadcast** body.")],
      show: async (page) => {
        await page.goto(`/agents/broadcasts/${seeded.broadcastID}`);
        await expect(bold(page, "broadcast")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(page, "broadcast"))],
    },
    {
      name: "the priorities page",
      seeds: [plain(priorityDescription)],
      show: async (page) => {
        // A closed row draws its description's plain projection, in at most two lines.
        await page.goto("/priorities");
        await expect(priorityExcerpt(page)).toBeVisible();
      },
      words: async (page) => [await wordsOf(priorityExcerpt(page))],
    },
    {
      name: "an approval in the Inbox",
      seeds: [plain(approvalSummary), plain(approvalSpec)],
      show: async (page) => {
        // The request opened by its address, among every ask: its question above the version of
        // the document it asks about.
        await page.goto(`/?item=${seeded.approvalAskID}&assignee=everyone`);
        await expect(bold(page.getByTestId("pane-approval-question"), "trim")).toBeVisible();
        await expect(bold(versionBody(page, 1), "ballast")).toBeVisible();
      },
      words: async (page) => [
        await wordsAround(bold(page.getByTestId("pane-approval-question"), "trim")),
        await wordsOf(versionBody(page, 1)),
      ],
    },
    {
      name: "the architecture page's issues outside the model",
      seeds: [plain(groundReason)],
      show: async (page) => {
        await page.goto("/projects/CORE/architecture?view=none");
        await expect(bold(page.getByTestId("not-architectural-list"), "ground")).toBeVisible();
      },
      words: async (page) => [
        await wordsAround(bold(page.getByTestId("not-architectural-list"), "ground")),
      ],
    },
    {
      name: "the issue header's Components line and Referenced by",
      seeds: [plain(groundReason), "The rota is in"],
      show: async (page) => {
        // The issue's Details draw why it is no component's, its Components row, and list what
        // cites it behind the count's own toggle.
        await page.goto(`/issues/${seeded.groundKey}`);
        await page.getByRole("button", { exact: true, name: "Details" }).click();
        await expect(bold(page, "ground")).toBeVisible();
        await page.getByRole("button", { name: /^Referenced by: \d+$/ }).click();
        await expect(bold(referencedBy(page), "rota")).toBeVisible();
      },
      words: async (page) => [
        await wordsAround(bold(page, "ground")),
        await wordsAround(bold(referencedBy(page), "rota")),
      ],
    },
    {
      name: "today's Dashboard tab",
      seeds: [plain("An **open** question?"), plain(statements.r1)],
      show: async (page) => {
        await page.goto(`/issues/${key}/dashboard`);
        await expect(bold(waitingQuestion(page, seeded), "open")).toBeVisible();
        await expect(shapedStatement(page)).toBeVisible();
      },
      words: async (page) => [
        await wordsAround(bold(waitingQuestion(page, seeded), "open")),
        await wordsOf(shapedStatement(page)),
      ],
    },
    {
      name: "today's Plan tab",
      seeds: [plain(taskWords)],
      show: async (page) => {
        // The task is a link labelled by its block's words, from the references read's tree.
        await page.goto(`/issues/${key}/plan`);
        await expect(planTaskLink(page)).toBeVisible();
      },
      words: async (page) => [await wordsOf(planTaskLink(page))],
    },
    {
      name: "today's Verification tab",
      seeds: ["The gauge reading is in"],
      show: async (page) => {
        // The check's own words are drawn as they are written; what cites the check is the
        // stored text, behind its Referenced by.
        await page.goto(`/issues/${key}/verification`);
        await page.getByRole("button", { exact: true, name: "Referenced by" }).click();
        await expect(bold(referencedBy(page), "gauge")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(referencedBy(page), "gauge"))],
    },
    {
      name: "today's Artifacts tab",
      seeds: [hangarQuestion],
      show: async (page) => {
        // What the issue's comments cite, behind its disclosure: the ask of another issue is
        // named by its question, from the references read's `name_tree`.
        await page.goto(`/issues/${key}/artifacts`);
        await page
          .locator("summary")
          .filter({ hasText: /^References \(\d+\)$/ })
          .click();
        await expect(hangarReference(page)).toBeVisible();
      },
      words: async (page) => [await wordsOf(hangarReference(page))],
    },
    {
      name: "an issue artifact's page",
      seeds: ["The schedule is in"],
      show: async (page) => {
        await page.goto(`/issues/${key}/artifacts/${seeded.planSlug}`);
        await expect(bold(referencedBy(page), "schedule")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(referencedBy(page), "schedule"))],
    },
    {
      name: "a document's current version",
      seeds: ["The readings are in", "Each entry cites", plain(marginComment)],
      show: async (page) => {
        await page.goto(`/projects/CORE/documents/${seeded.documentSlug}`);
        await expect(
          referencedBy(page)
            .locator("strong")
            .filter({ hasText: /^(readings|entry)$/ })
        ).toHaveCount(2);
        await expect(bold(page, "margin")).toBeVisible();
      },
      words: async (page) => [
        await wordsAround(bold(referencedBy(page), "readings")),
        await wordsAround(bold(referencedBy(page), "entry")),
        await wordsAround(bold(page, "margin")),
      ],
    },
    {
      name: "an agent's artifact page",
      seeds: ["The survey shot is"],
      show: async (page) => {
        await page.goto(`/agents/${plannerSession.session_id}/artifacts/${seeded.shotSlug}`);
        await expect(bold(referencedBy(page), "survey")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(referencedBy(page), "survey"))],
    },
    {
      name: "the live agent page (stored messages and replies)",
      seeds: [plain(backfillMessage), plain(finishedReply)],
      show: async (page) => {
        // The session streams nothing, so the view holds the turns Dispatch keeps for it.
        await page.goto(`/agents/${keeperSessionID}/live`);
        await expect(bold(page, "backfill")).toBeVisible();
        await expect(bold(page.getByTestId("agent-dispatch-reply"), "finished")).toBeVisible();
      },
      words: async (page) => [
        await wordsAround(bold(page, "backfill")),
        await wordsAround(bold(page.getByTestId("agent-dispatch-reply"), "finished")),
      ],
    },
    headerTab("today's Steps tab", "steps", seeded),
    headerTab("today's Children tab", "children", seeded),
    headerTab("today's Collaborators tab", "collaborators", seeded),
    {
      name: "a project's documents list, into a document's reviews",
      seeds: [plain(wordingReason)],
      show: async (page) => {
        // The logbook's approval chip opens the reviews of it on the list's own page.
        await page.goto("/projects/CORE/documents");
        await page
          .getByRole("listitem", { exact: true, name: "logbook.md" })
          .locator('button[aria-haspopup="dialog"]')
          .click();
        await expect(bold(page.getByRole("dialog", { name: "Reviews" }), "wording")).toBeVisible();
      },
      words: async (page) => [
        await wordsAround(bold(page.getByRole("dialog", { name: "Reviews" }), "wording")),
      ],
    },
    {
      name: "a project's issues board, into an issue preview",
      seeds: [plain("The **target** issue, which a reference previews.")],
      show: async (page) => {
        // The board's card links its issue, and a hover on the link previews the issue's spec.
        await page.goto("/projects/CORE/issues");
        await page.getByRole("button", { exact: true, name: "Board" }).click();
        await page.locator(`a[data-issue-link][href="/issues/${seeded.targetKey}"]`).hover();
        await expect(bold(page.getByRole("tooltip"), "target")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(page.getByRole("tooltip"), "target"))],
    },
    {
      name: "a person's page",
      seeds: [plain(logbookComment)],
      show: async (page) => {
        await page.goto("/people/alice");
        await expect(bold(personLine(page), "logbook")).toBeVisible();
      },
      words: async (page) => [await wordsOf(personLine(page))],
    },
    {
      name: "the agent workspace",
      seeds: [plain(backfillMessage)],
      show: async (page) => {
        // The workspace draws the sessions this tab opened, so the stored session is opened
        // first; the workspace's own address then brings it back in its pane.
        await page.goto(`/agents/${keeperSessionID}/live`);
        await expect(bold(page, "backfill")).toBeVisible();
        await page.goto("/agents/workspace");
        await expect(bold(pane(page, "left"), "backfill")).toBeVisible();
      },
      words: async (page) => [await wordsAround(bold(pane(page, "left"), "backfill"))],
    },
    landmarkPage(
      "the Machines page",
      "/machines",
      (page) => page.getByTestId("machines-page").getByRole("heading", { level: 1 }),
      "Machines"
    ),
    landmarkPage(
      "a machine's page",
      `/machines/${unknownMachine}`,
      (page) => page.getByRole("heading", { level: 1, name: unknownMachine }),
      unknownMachine,
      // The page's state for a machine no session reports, drawn once the registry answered.
      async (page) => {
        await expect(page.getByTestId("machine-unknown")).toBeVisible();
      }
    ),
    landmarkPage(
      "a project's page",
      "/projects/CORE",
      // The project has an architecture source, so its bare address opens its Architecture.
      (page) => page.getByRole("heading", { level: 1, name: "Core" }),
      "Core",
      async (page) => {
        await expect(page).toHaveURL("/projects/CORE/architecture");
      }
    ),
    landmarkPage(
      "the machine login page",
      "/credentials/machine",
      (page) => page.getByRole("heading", { level: 1, name: "Enter machine login code" }),
      "Enter machine login code",
      async (page) => {
        await expect(page.getByLabel("Code shown on the machine")).toBeVisible();
      }
    ),
    landmarkPage(
      "the Settings page",
      "/settings",
      (page) => page.getByRole("heading", { level: 1, name: "Settings" }),
      "Settings",
      // Drawn once `GET /api/v1/whoami` has answered (`e2e/review-routes.ts`).
      async (page) => {
        await expect(page.getByRole("checkbox", { name: "Set P0 (new token)" })).toBeVisible();
      }
    ),
    landmarkPage(
      "the Delivery timeline",
      "/delivery",
      (page) => page.getByRole("heading", { level: 1, name: "Delivery timeline" }),
      "Delivery timeline",
      async (page) => {
        await expect(page.getByText("Loading delivery timeline…")).toHaveCount(0);
      }
    ),
    landmarkPage(
      "the Pipeline page",
      "/pipeline",
      (page) => page.getByRole("heading", { level: 1, name: "Pipeline" }),
      "Pipeline",
      async (page) => {
        await expect(page.getByText("Loading pipeline…")).toHaveCount(0);
      }
    ),
    landmarkPage(
      "the unsent edits page",
      "/unsent-edits",
      (page) =>
        page.getByRole("heading", { level: 1, name: "Unsent edits that could not be sent" }),
      "Unsent edits that could not be sent"
    ),
    // A document this browser keeps no row of: its panel draws nothing under the page's heading
    // and its link back to the list (`KeptEditsPanel`).
    landmarkPage(
      "an unsent document's edits",
      `/unsent-edits/${unkeptArtifactID}`,
      (page) =>
        page.getByRole("heading", { level: 1, name: "Unsent edits that could not be sent" }),
      "Unsent edits that could not be sent",
      async (page) => {
        await expect(page.getByRole("link", { name: "All unsent edits" })).toBeVisible();
      }
    ),
    landmarkPage(
      "the not-found page",
      "/no-such-page",
      (page) => page.getByRole("heading", { name: "Page not found" }),
      "Page not found"
    ),
  ];
}

/** The activity feed's line for alice's reply to the instrument ask. */
function activityLine(page: Page): Locator {
  return page
    .getByRole("list", { name: "Issue activity" })
    .getByRole("listitem")
    .filter({ hasText: "replied to “Which instrument takes the altitude?”" });
}

/** The body of version `version` of a document, as its read-only editor draws it. */
function versionBody(page: Page, version: number): Locator {
  return page
    .getByRole("region", { name: `Document version ${version}` })
    .getByRole("article", { name: "Document" });
}

function referencedBy(page: Page): Locator {
  return page.getByRole("region", { name: "Referenced by" });
}

function firstHit(page: Page): Locator {
  return page.getByRole("dialog", { name: "Search" }).getByRole("option").first();
}

/** The Contents entry whose one line holds `words`. */
function contentsLine(page: Page, words: string): Locator {
  return page.locator("[data-contents-entry] [data-contents-line]").filter({ hasText: words });
}

/** A folded row's one line that holds `words`. */
function foldedLine(page: Page, words: string): Locator {
  return page.locator("[data-node-first-line]").filter({ hasText: words });
}

/** The compass ask's link in the list the questions tile opens. */
function compassLink(page: Page): Locator {
  return page
    .getByRole("list", { name: "Questions waiting on others" })
    .getByRole("listitem")
    .filter({ hasText: plain(compassQuestion) });
}

/** The open ask, as Dashboard's waiting list draws it. */
function waitingQuestion(page: Page, seeded: Seeded): Locator {
  return page.getByTestId(`dashboard-item-question-${seeded.openAskID}`);
}

/** The waiting decision's link to the statement it shaped, by the statement's words. */
function shapedStatement(page: Page): Locator {
  return page
    .locator("[data-decision-statements] a")
    .filter({ hasText: plain(statements.r1) })
    .first();
}

/** The Spec view's row of `r1`, its words as the renderer draws them. */
function specStatement(page: Page): Locator {
  return page
    .locator(`[data-spec-statement] ${RENDERED}`)
    .filter({ hasText: plain(statements.r1) });
}

/** The Spec view's quote of the agent's decision. */
function agentQuote(page: Page): Locator {
  return page.locator('[data-spec-cell][data-said="agent"] [data-spec-quote]').filter({
    hasText: plain(decidedWords),
  });
}

/** The Spec view's quote that holds `words`. */
function specQuote(page: Page, words: string): Locator {
  return page.locator("[data-spec-quote]").filter({ hasText: words });
}

/** The check's words in the Verification view's row of it. */
function checkRow(page: Page): Locator {
  return page
    .locator(`[data-verification-check-words] ${RENDERED}`)
    .filter({ hasText: plain(checkWords) });
}

function priorityExcerpt(page: Page): Locator {
  return page.locator("p[title]").filter({ hasText: plain(priorityDescription) });
}

function planTaskLink(page: Page): Locator {
  return page.getByTestId("plan-task").getByRole("link", { name: plain(taskWords) });
}

/** The References list's row naming the other issue's ask the issue cites. */
function hangarReference(page: Page): Locator {
  return page
    .getByRole("region", { name: "References" })
    .getByRole("link", { exact: true, name: hangarQuestion });
}

/** Alice's comment in her page's list, the line its node is drawn by. */
function personLine(page: Page): Locator {
  return page
    .getByRole("list", { name: "Person nodes" })
    .locator(RENDERED)
    .filter({ hasText: plain(logbookComment) });
}

/** One surface's counts, under its own name: a walk compares whole objects, so the page that
 *  parsed is named in the comparison rather than found by its place in the list. A surface whose
 *  showing failed carries what it failed with beside the counts its page made. */
interface SurfaceParses extends ParseCounts {
  readonly failure?: string;
  /** How many times the page asked for the stored-text reader's chunk. */
  readonly storedReaderRequests: number;
  readonly surface: StoredTextSurface;
}

/** What one surface's page made and drew. */
interface SurfaceWalk {
  readonly parses: SurfaceParses;
  /** How many `/assets/*.js` requests the counter recorded for the page. */
  readonly scripts: number;
  readonly words: readonly string[];
}

/**
 * Opens a page of `context`, shows `surface` on it and answers what it parsed and drew.
 *
 * The surface names itself in whatever showing it fails with, and the walk goes on past it: each
 * walk below is one test over fifty-two pages, so the surface that drew nothing has to be in the
 * failure itself and not only in the line number under it, and a page that drew nothing must not
 * hide what the pages after it did. And the stored text has to stand in place of the document
 * rather than beside an apology for it: a view that gave up and drew its error can still leave the
 * word the walk waits for somewhere else on the page. Both readings hold wherever a surface is
 * opened, with the trees served or stripped, so both are read here.
 */
async function parsesOf(context: BrowserContext, surface: Surface): Promise<SurfaceWalk> {
  const page = await context.newPage();
  try {
    let failure: string | undefined;
    let words: readonly string[] = [];
    try {
      await surface.show(page);
      await expect(
        page.getByText(/Could not load/),
        `${surface.name} drew an error in place of its document`
      ).toHaveCount(0);
      words = await surface.words(page);
    } catch (cause) {
      failure = `drew no stored text: ${cause instanceof Error ? cause.message : String(cause)}`;
    }
    return {
      parses: {
        ...(await readParseCounts(page)),
        ...(failure === undefined ? {} : { failure }),
        storedReaderRequests: storedReaderRequests(page),
        surface: surface.name,
      },
      scripts: readScriptRequests(page).length,
      words,
    };
  } finally {
    await page.close();
  }
}

/** Every surface of `pages`, in order, each in a page of `context` of its own. */
async function walk(context: BrowserContext, pages: readonly Surface[]): Promise<SurfaceWalk[]> {
  const walked: SurfaceWalk[] = [];
  for (const surface of pages) walked.push(await parsesOf(context, surface));
  return walked;
}

/** How long one page of a walk may take on a two-core box: its load, its reads and its waits. */
const PAGE_DEADLINE_MS = 20_000;

/** How long the seed may take: fifty-seven writes, and five waits on the server's indexing among
 *  them (the coverage read, the two ask blocks and the two search hits). */
const SEED_DEADLINE_MS = 60_000;

/** The deadline of a row that seeds once and walks every surface `walks` times. */
function walkDeadline(walks: number): number {
  return SEED_DEADLINE_MS + walks * storedTextSurfaces.length * PAGE_DEADLINE_MS;
}

test.beforeEach(async () => {
  await resetDatabase();
});

// SLOW(>=2s): the seed's fifty-seven writes and fifty-two page loads, each waiting for what it
// draws.
test("no page that draws stored text parses markdown in either browser engine", async ({
  browser,
}, testInfo) => {
  test.skip(testInfo.project.name !== "chromium", "one engine proves what the pages parse");
  test.setTimeout(walkDeadline(1));
  const seeded = await seedStoredTexts();
  const alice = await asUser(browser, "alice");
  await countParses(alice);
  try {
    const pages = surfaces(seeded);
    // Every surface is walked, not merely the ones still in the list: a row that stops reaching
    // its page, or a surface dropped from `surfaces`, leaves the comparison below green over
    // what remains, so the count the claim rests on is pinned here and moves only deliberately,
    // and the names are the inventory's, which holds every route and view to a surface.
    expect(pages).toHaveLength(52);
    expect(pages.map((surface) => surface.name)).toEqual([...storedTextSurfaces]);
    const walked = await walk(alice, pages);
    // One comparison over all fifty-two, so a page that parses, or that drew nothing, is named
    // beside the fifty-one that do not rather than stopping the walk at the first.
    expect(walked.map((one) => one.parses)).toEqual(
      pages.map((surface) => ({
        display: 0,
        editor: 0,
        stored: 0,
        storedReaderRequests: 0,
        surface: surface.name,
        workerRequests: 0,
      }))
    );
    // The recording saw each page: a page whose scripts the counter never saw is one whose
    // zeros say nothing.
    expect(
      walked.filter((one) => one.scripts === 0).map((one) => one.parses.surface),
      "pages the counter recorded no script of"
    ).toEqual([]);
    // The counter is in the build these pages ran: a rename that left it counting nothing would
    // pass every row above.
    expect(rewrittenParseCallSites(alice)).toBeGreaterThan(0);
    expect(rewrittenStoredReaderCallSites(alice)).toBeGreaterThan(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the seed's fifty-seven writes and two walks of fifty-two page loads, one of them
// parsing every stored text it draws.
test("the counter sees the parse a text served with no reading costs", async ({
  browser,
}, testInfo) => {
  test.skip(testInfo.project.name !== "chromium", "the control runs where the rows run");
  test.setTimeout(walkDeadline(2));
  const seeded = await seedStoredTexts();
  const pages = surfaces(seeded);
  // The same list the row above walks, pinned the same way: the control is what says each of
  // those pages falls back to the markdown, so a surface missing from one list is missing from
  // both.
  expect(pages).toHaveLength(52);
  expect(pages.map((surface) => surface.name)).toEqual([...storedTextSurfaces]);
  const servedContext = await asUser(browser, "alice");
  await countParses(servedContext);
  let served: SurfaceWalk[];
  try {
    served = await walk(servedContext, pages);
  } finally {
    await servedContext.close();
  }
  const strippedContext = await asUser(browser, "alice");
  await countParses(strippedContext);
  // Every tree out of the answer, as a server that sends none would: the page then has the
  // markdown alone, which it parses itself.
  await serveWithoutDisplayTrees(strippedContext);
  let stripped: SurfaceWalk[];
  try {
    // The same walk, so a view that refuses an answer carrying no tree, or draws nothing from
    // one, fails under its own surface's name here too: the fallback is a rule of the whole list
    // rather than of the views someone has fixed so far.
    stripped = await walk(strippedContext, pages);
  } finally {
    await strippedContext.close();
  }

  const parsed = (surface: StoredTextSurface): SurfaceParses => {
    const found = stripped.find((one) => one.parses.surface === surface);
    if (found === undefined) throw new Error(`the stripped walk has no ${surface}`);
    return found.parses;
  };
  const failed = (walked: readonly SurfaceWalk[], trees: boolean) =>
    walked.flatMap(({ parses }) =>
      parses.failure === undefined
        ? []
        : [`${parses.surface}, trees ${trees ? "served" : "stripped"}: ${parses.failure}`]
    );
  const words = pages.flatMap((surface, at) => {
    const drawn = served[at]?.words ?? [];
    const read = stripped[at]?.words ?? [];
    return [
      ...(drawn.length === surface.seeds.length
        ? []
        : [`${surface.name}: drew ${drawn.length} passages of the ${surface.seeds.length} seeded`]),
      ...surface.seeds.flatMap((seed, passage) =>
        (drawn[passage] ?? "").includes(seed)
          ? []
          : [`${surface.name}: “${drawn[passage]}”, trees served, holds no “${seed}”`]
      ),
      ...drawn.flatMap((drawnWords, passage) =>
        read[passage] === drawnWords
          ? []
          : [`${surface.name}: “${read[passage]}”, trees stripped, is not “${drawnWords}”`]
      ),
    ];
  });
  // Printed so a run's log shows each page's counts in both walks: display, editor, stored, the
  // stored-text reader's chunk asked for, and bodies posted to the worker.
  const countsOf = (walked: SurfaceWalk | undefined) =>
    walked === undefined
      ? "-"
      : [
          walked.parses.display,
          walked.parses.editor,
          walked.parses.stored,
          walked.parses.storedReaderRequests,
          walked.parses.workerRequests,
        ].join(" ");
  console.log(
    [
      "surface | trees served: display editor stored reader worker | trees stripped: the same",
      ...pages.map(
        (surface, at) => `${surface.name} | ${countsOf(served[at])} | ${countsOf(stripped[at])}`
      ),
    ].join("\n")
  );
  // One comparison, so every page that drew nothing, drew other words with no tree, or parsed
  // nothing where it must have is named at once. Each count is one reader's own: the issue
  // page's spec and gate reason, which it reads either way, and the stored-text reader's chunk,
  // which it loads for the words it reads with no tree; the Inbox's open question, which the
  // renderer parses; the new page's rows, whose Contents lines the stored-text reader reads from
  // its own chunk; the long comment, which goes to the parse worker; and the past version, which
  // the read-only editor takes in as markdown. Each says the zeros the row above counts are pages
  // that could have parsed and did not.
  expect({
    counted: {
      "a block reference's card": parsed("a block reference's card").workerRequests > 0,
      "a past version": parsed("a past version").editor > 0,
      "the Inbox": parsed("the Inbox").display > 0,
      "the issue page":
        parsed("the issue page").display + parsed("the issue page").stored > 0 &&
        parsed("the issue page").storedReaderRequests > 0,
      "the new issue page's tree rows":
        parsed("the new issue page's tree rows").stored > 0 &&
        parsed("the new issue page's tree rows").storedReaderRequests > 0,
    },
    failed: [...failed(served, true), ...failed(stripped, false)],
    words,
  }).toEqual({
    counted: {
      "a block reference's card": true,
      "a past version": true,
      "the Inbox": true,
      "the issue page": true,
      "the new issue page's tree rows": true,
    },
    failed: [],
    words: [],
  });
});

/** The two pages of the recording row, by the scripts each asks for: one each of its own and one
 *  both ask for, so each page's record holds that one apart from the other's. */
const probes: Readonly<Record<string, readonly string[]>> = {
  "/parse-count-probe/one": ["/assets/probe-one.js", "/assets/probe-shared.js"],
  "/parse-count-probe/two": ["/assets/probe-shared.js", "/assets/probe-two.js"],
};

test("each page records every script it requests", async ({ browser }, testInfo) => {
  test.skip(testInfo.project.name !== "chromium", "the recording runs where the rows run");
  const context = await browser.newContext();
  try {
    await countParses(context);
    // Two documents of the harness origin and their three scripts, answered here: these routes
    // are added after the counter's own, so they answer first, and the counter records each
    // request as it records the built app's.
    await context.route(/\/parse-count-probe\/(one|two)$/, (route) =>
      route.fulfill({
        body: `<!doctype html><title>probe</title>${(
          probes[new URL(route.request().url()).pathname] ?? []
        )
          .map((script) => `<script src="${script}"></script>`)
          .join("")}`,
        contentType: "text/html",
      })
    );
    await context.route(/\/assets\/probe-(one|shared|two)\.js$/, (route) =>
      route.fulfill({ body: "void 0;\n", contentType: "text/javascript" })
    );
    // Both at once, so each script request is the page's own whichever page asked first.
    const opened = await Promise.all(
      Object.keys(probes).map(async (path) => {
        const page = await context.newPage();
        const asked: string[] = [];
        page.on("request", (request) => {
          const { pathname } = new URL(request.url());
          if (/^\/assets\/[^/]+\.js$/.test(pathname)) asked.push(pathname);
        });
        await page.goto(path);
        return { asked, page, path };
      })
    );
    for (const { asked, page, path } of opened) {
      // What decides the comparison's scope: the page asked for its own two scripts.
      expect(asked, `${path} asked for its scripts`).toEqual(probes[path]);
      expect(readScriptRequests(page), `the scripts recorded for ${path}`).toEqual(asked);
    }
  } finally {
    await context.close();
  }
});
