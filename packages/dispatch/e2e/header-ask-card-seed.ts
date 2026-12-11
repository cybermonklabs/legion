/** The seeds of `header-ask-card.e2e.ts` (dispatch://INFRA-6758, c-fixes and c-quality): each
 *  is made-up data shaped as one of R1's copied issues, since this repository is public and names
 *  no real person or project. Every row seeds its own through these helpers. */
import { deflateSync } from "node:zlib";

import { expect } from "@playwright/test";

import type { Artifact, InboxRow } from "../web/src/api/types";
import { SNOOZE_INDEFINITE } from "../web/src/features/inbox/snooze";
import { type FakeSession, setListsState, setLiveSessions, setSessionState } from "./agents";
import {
  answerAsk,
  changeIssueStatus,
  claimIssue,
  createArtifactAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  createProjectDocument,
  declineAsk,
  editArtifact,
  getArtifact,
  getAsk,
  getDocumentQuestions,
  getInbox,
  getIssue,
  handAskOn,
  listMyAnswers,
  listMyReplies,
  patchIssue,
  putIssueDesignGates,
  putProjectDefaultRepository,
  requestApproval,
  resolveAsk,
  reviewArtifact,
  setGatedSteps,
  snoozeAsk,
  uploadIssueFile,
  userHeaders,
  withOpenedAsk,
} from "./api";
import { indexedBlockAsk } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import {
  agentRowId,
  asSession,
  OTHER_SESSION,
  replyRowId,
  seedAgentThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";

/** The agent that asks, as a Legion role's session asks. */
const asker = {
  actor: { id: "e2e-header-card", kind: "session" as const },
  as: "agent" as const,
};

/** The two options of `seedOpenAsk`'s question, as an answer picks them. */
export const OPTIONS = ["Buy the commitment now", "Hold until the offers settle"] as const;

/** `OPTIONS` as a write sends them: one option each, with no description. */
const OPTION_INPUTS = OPTIONS.map((label) => ({ label }));

/** What `seedOpenAsk`'s question asks unless a row names its own words. */
export const QUESTION =
  "Do we buy the flat commitment now, or hold until the vendor's offers settle?";

/** Who writes reply `index` of the `replies` a seed writes under an ask: the asking agent writes
 *  the last one, and the reader and the agent take turns before it. A person's reply hands the
 *  turn to the agent, and an agent's hands it back (`askReplyTurn`, the server's
 *  `api/comment_create.go`), so a thread that ends on the agent's reply leaves the ask waiting on
 *  the reader, as each of R1's records these seeds are shaped as waits on him. */
function replyAuthor(index: number, replies: number) {
  return (replies - 1 - index) % 2 === 0 ? asker : {};
}

/** `count` replies under the ask `askId` on `issueKey`, reply `n` saying `body(n)`, written by
 *  the writers `replyAuthor` names. */
async function writeReplies(
  issueKey: string,
  askId: string,
  count: number,
  body: (n: number) => string
): Promise<void> {
  for (let index = 0; index < count; index += 1) {
    await createComment(
      issueKey,
      { ask_id: askId, body: body(index + 1) },
      replyAuthor(index, count)
    );
  }
}

/** Writes `markdown` at the end of the document `artifactId` as the agent that asks, which
 *  makes its next version, named `summary`. */
function appendVersion(artifactId: string, markdown: string, summary = "v2") {
  return editArtifact(
    artifactId,
    { ops: [{ after: "end", markdown, op: "insert" }], summary },
    asker
  );
}

/** Checks that the open ask `askId` waits on the reader: its turn is a person's. */
async function expectWaitsOnReader(askId: string): Promise<void> {
  expect((await getAsk(askId)).ask.waiting_on, `${askId} waits on the reader`).toBe("human");
}

let projectMade = false;

/** The project every seed writes into, made once per row (the reset empties it). */
async function project(): Promise<string> {
  if (!projectMade) {
    await createProject({ key: "HAC", name: "Header and card" });
    projectMade = true;
  }
  return "HAC";
}

/** The project `seedGatedTree` writes its issues into: one that publishes the two design-gate
 *  steps a Legion deployment gates, the spec and then the Verification, so its root issue reads
 *  one entry per step and every other issue of it the one chip (root spec v200 R31). HAC, which
 *  every other seed writes into, gates nothing, and so draws the one chip on every issue. */
const GATED_PROJECT = "HACGATE";

let gatedProjectMade = false;

/** The gated project, made once per row (the reset empties it). */
async function gatedProject(): Promise<string> {
  if (!gatedProjectMade) {
    await createProject({ key: GATED_PROJECT, name: "Header and card, gated" });
    await setGatedSteps(GATED_PROJECT, ["spec", "criteria"]);
    gatedProjectMade = true;
  }
  return GATED_PROJECT;
}

/** Forgets the projects between rows: each row starts from an emptied database. */
export function forgetSeedProject(): void {
  projectMade = false;
  gatedProjectMade = false;
}

export interface OpenAskSeed {
  askId: string;
  issueKey: string;
}

/**
 * An open question on an issue, shaped as INFRA-672's ask (the design's 17.1): a backlog issue
 * at P1, a question with two options (`options`, `OPTIONS` with no description unless a row
 * names its own), asked of the reader, with `replies` replies.
 */
export async function seedOpenAsk({
  options = OPTION_INPUTS,
  priority = 1,
  question = QUESTION,
  replies = 0,
  status = "backlog",
  title = "Hold the ledger's cost under its monthly cap before the mirror moves",
  urgency = "high",
}: {
  options?: readonly { description?: string; label: string }[];
  priority?: 0 | 1 | 2 | 3;
  /** What the ask asks, where a row needs words of its own (row 9's three sentences). */
  question?: string;
  replies?: number;
  status?: string;
  title?: string;
  urgency?: "blocking" | "high" | "med" | "low";
} = {}): Promise<OpenAskSeed> {
  const issue = await newIssue(title);
  await patchIssue(issue.key, { priority });
  if (status !== "triage") await patchIssue(issue.key, { status });
  const ask = await createAsk(issue.key, { options: [...options], question, urgency }, asker);
  await writeReplies(
    issue.key,
    ask.id,
    replies,
    (n) => `Reply ${n}: the floor was measured again this week.`
  );
  await expectWaitsOnReader(ask.id);
  return { askId: ask.id, issueKey: issue.key };
}

/** A project document's question, with no issue owner, for the head's navigation (row 81). */
export async function seedProjectDocumentAsk(): Promise<{ askId: string; document: Artifact }> {
  const { artifact: document } = await createProjectDocument(await project(), {
    content: "# Ledger restore\n\nRestart, reseed, reopen.\n",
    name: "Ledger restore runbook",
  });
  const ask = await createArtifactAsk(
    document.id,
    { question: "Who owns the ledger's restore drill?" },
    asker
  );
  return { askId: ask.id, document };
}

/** An answered question with `replies` replies: the card draws its record where the open
 *  question's answer box stood. The reader's answer is her last write in its thread, which takes
 *  the thread out of her Inbox (`inbox-answer-dismisses.e2e.ts`), so it is read where a settled
 *  ask stands, on its own Threads page; `seedAnsweredThread` is the one the Inbox lists. */
export async function seedAnsweredQuestion(replies = 3): Promise<OpenAskSeed> {
  const seed = await seedOpenAsk({ replies });
  await answerAsk(seed.askId, { expected_edited_at: null, selected: [OPTIONS[0]] });
  return seed;
}

/** An answered question as c-fixes row 12 reads it in the Inbox: three replies, the newest the
 *  agent's, written after the reader's answer. Her own write takes a thread out of her Inbox
 *  until somebody else writes (`inbox-answer-dismisses.e2e.ts`), so the agent's reply after the
 *  answer is what brings the question back to her, as her Reply row (`reply:<ask>`): the card
 *  draws its record where the open question's answer box stood, and the thread keeps its own
 *  reply box beside its newest reply. */
export async function seedAnsweredThread(): Promise<OpenAskSeed> {
  const seed = await seedOpenAsk({ replies: 2 });
  await answerAsk(seed.askId, { expected_edited_at: null, selected: [OPTIONS[0]] });
  await replyUnder(seed, "agent", "Reply 3: the floor was measured again this week.");
  await expectReadersThread(seed);
  return seed;
}

/** Row 12's open questions whose turn line is not the bare one of `seedOpenAsk`, each with three
 *  replies, as the row reads them (Verification v94's row 12): `handedBack`, the reader's own
 *  turn after bob handed the question back to her, whose line still names who handed it on and
 *  when; and `othersTurn`, the reader's question handed to bob, whose line names him. */
export async function seedTurnLines(): Promise<{
  handedBack: OpenAskSeed;
  othersTurn: OpenAskSeed;
}> {
  const handedBack = await seedOpenAsk({
    replies: 3,
    title: "The mirror's window, handed back to the reader",
  });
  await handAskOn(handedBack.askId, "bob");
  await handAskOn(handedBack.askId, "alice", { login: "bob" });
  const back = (await getAsk(handedBack.askId)).ask;
  expect(back.waiting_on_person, "the question is the reader's again").toBe("alice");
  expect(back.asked_of_by, "bob handed it back").toBe("bob");
  const othersTurn = await seedOpenAsk({
    replies: 3,
    title: "The mirror's window, handed to bob",
  });
  await handAskOn(othersTurn.askId, "bob");
  expect((await getAsk(othersTurn.askId)).ask.waiting_on_person, "the question is bob's").toBe(
    "bob"
  );
  return { handedBack, othersTurn };
}

/** An open question with three replies, as `seedOpenAsk` writes it, on an issue titled `title`,
 *  whose hand-on to bob row 12 presses in the card and holds while it reads the card: a hand-on
 *  in flight (Verification v94's row 12). Bob has signed in, which the hand-on route requires of
 *  the person it names. */
export async function seedHandOnInFlight(title: string): Promise<OpenAskSeed> {
  const seed = await seedOpenAsk({ replies: 3, title });
  await userHeaders("bob");
  return seed;
}

/** What the reader writes into the answer box in row 17, so the server read can be told from
 *  any seeded text. */
export const ANSWER_NOTE = "The cap holds through the quarter, so we buy it now.";

/** What the reader's settled answer says before row 17 changes it. */
export const SETTLED_NOTE = "The first floor, while the cap holds.";

interface AnswerActsSeed {
  /** The questions the reader has answered, in the order the row changes them. */
  answeredAskIds: readonly string[];
  issueKey: string;
  /** The open questions, in the order the row answers them. */
  openAskIds: readonly string[];
}

/**
 * One issue with `pairs` open questions and `pairs` questions the reader has answered, each
 * with the two options of `seedOpenAsk` (c-fixes row 17). The row answers one open question
 * and changes one settled answer in each view at each width, and answers one more open question
 * for each way it picks an option on the Conversation row itself; a question closes once it is
 * answered, so each pass takes a pair of its own. Both kinds stand on one issue, so one page
 * draws every one of them in its Conversation and in its Decisions view.
 */
export async function seedAnswerActs(pairs: number): Promise<AnswerActsSeed> {
  const issue = await newIssue("Answer the ledger's open questions on the page they were asked on");
  await patchIssue(issue.key, { priority: 1 });
  await patchIssue(issue.key, { status: "backlog" });
  const openAskIds: string[] = [];
  const answeredAskIds: string[] = [];
  for (let index = 0; index < pairs; index += 1) {
    const open = await createAsk(
      issue.key,
      {
        options: OPTION_INPUTS,
        question: `Open question ${index + 1}: do we buy the flat commitment now, or hold until the vendor's offers settle?`,
        urgency: "high",
      },
      asker
    );
    await expectWaitsOnReader(open.id);
    openAskIds.push(open.id);
    const answered = await createAsk(
      issue.key,
      {
        options: OPTION_INPUTS,
        question: `Settled question ${index + 1}: do we buy the second commitment now, or hold it until the floor is measured?`,
        urgency: "med",
      },
      asker
    );
    await answerAsk(answered.id, {
      expected_edited_at: null,
      selected: [OPTIONS[0]],
      text: SETTLED_NOTE,
    });
    answeredAskIds.push(answered.id);
  }
  return { answeredAskIds, issueKey: issue.key, openAskIds };
}

/** A question of several thousand characters, as the longest questions of R1 are (23 to 21,404
 *  characters, the design's 9.2 row 5): made-up sentences about the ledger, so no word of it is
 *  a real person's or company's. */
export const LONG_QUESTION = Array.from(
  { length: 40 },
  (_unused, index) =>
    `Paragraph ${index + 1}. The ledger's monthly cap was measured again this week, and the floor it was measured against has moved twice since the vendor's first offer. Say whether the cap holds through the quarter, and what the mirror does with the rows the move leaves behind.`
).join("\n\n");

interface DecisionsCardsSeed {
  answeredAskId: string;
  issueKey: string;
  /** The question of several thousand characters, which no card cuts. */
  longAskId: string;
  /** The open question with options and three replies. */
  openAskId: string;
}

/**
 * The three questions row 21 reads in the new page's Decisions view, on one issue: an open
 * question with two options and three replies, a question the reader answered, and an open
 * question of several thousand characters (`LONG_QUESTION`). Each is drawn there as the ask
 * card, whole.
 */
export async function seedDecisionsCards(): Promise<DecisionsCardsSeed> {
  const issue = await newIssue("The ledger's decisions, each drawn as the card it is in the Inbox");
  await patchIssue(issue.key, { priority: 1 });
  await patchIssue(issue.key, { status: "backlog" });
  const open = await createAsk(
    issue.key,
    {
      options: OPTION_INPUTS,
      question: QUESTION,
      urgency: "high",
    },
    asker
  );
  await writeReplies(
    issue.key,
    open.id,
    3,
    (n) => `Reply ${n}: the floor was measured again this week.`
  );
  await expectWaitsOnReader(open.id);
  const answered = await createAsk(
    issue.key,
    {
      options: OPTION_INPUTS,
      question: "Which floor does the mirror move to first, the second or the third?",
      urgency: "med",
    },
    asker
  );
  await answerAsk(answered.id, {
    expected_edited_at: null,
    selected: [OPTIONS[0]],
    text: SETTLED_NOTE,
  });
  // The long question is asked by a session whose title is long, so its row's rail is wider
  // than its neighbours': where the rail stands beside the card, that row's card is as narrow
  // as the rail leaves it, which is the triage's item 21 ("one card is about 20 px narrower
  // than its neighbours"). Row 21 reads that every card of the view is one width.
  const implementer = liveSession("hac-decisions-implementer", KEY_ENDED_TITLE);
  await setLiveSessions([implementer]);
  const long = await createAsk(
    issue.key,
    { question: LONG_QUESTION, urgency: "low" },
    asSession(implementer)
  );
  await expectWaitsOnReader(long.id);
  return {
    answeredAskId: answered.id,
    issueKey: issue.key,
    longAskId: long.id,
    openAskId: open.id,
  };
}

/** The nine statuses, in lifecycle order. */
const STATUSES = [
  "triage",
  "icebox",
  "backlog",
  "todo",
  "in_progress",
  "testing",
  "needs_review",
  "retro",
  "done",
] as const;

/** One issue in each status but done, each with an open question, so the Inbox lists one row
 *  for each (a done issue closes its asks); and one done issue, whose header draws its status.
 *  Titles name no status, so a status word on screen can only be the icon's. Each question's id
 *  comes back with its issue: below the Inbox's split width a row carries no status icon (R9),
 *  so the question is opened and the icon read in its card. */
export async function seedEachStatus(): Promise<
  { askId?: string; status: string; issueKey: string }[]
> {
  const made: { askId?: string; status: string; issueKey: string }[] = [];
  for (const [index, status] of STATUSES.entries()) {
    if (status === "done") {
      made.push(await seedClosedIssue());
      continue;
    }
    const seed = await seedOpenAsk({ status, title: `Ledger step ${index + 1} of the move` });
    made.push({ askId: seed.askId, issueKey: seed.issueKey, status });
  }
  return made;
}

/** A done issue, whose header draws its status. Its title names no status, as
 *  `seedEachStatus`'s titles name none. */
export async function seedClosedIssue(): Promise<{ issueKey: string; status: "done" }> {
  const key = await project();
  const issue = await createIssue({ project: key, title: "The ledger's old cap" });
  await patchIssue(issue.key, { status: "done" });
  return { issueKey: issue.key, status: "done" };
}

/** The root's own repository: a name near GitHub's 100-character limit with no space to break
 *  at, so the sidebar's Repository row has to wrap the whole name and still hold its control to
 *  the design's control height. */
const ROOT_REPOSITORY =
  "acme/the-issue-page-redesign-with-an-ordered-body-and-a-header-that-fits-with-nothing-lost";

/** The root's labels: more than the sidebar's Labels group shows while it is closed (10 from
 *  768 px up, 3 on a phone), so the group draws its "+N" pill, which the height audit reads. */
const ROOT_LABELS = Array.from({ length: 12 }, (_, index) => `area-${index + 1}`);

/** An issue shaped as INFRA-1196, the root of a tree: a long title, P0, in progress, with two
 *  children, a long repository of its own and more labels than its sidebar group shows. */
export async function seedRootIssue(): Promise<string> {
  const key = await project();
  const issue = await createIssue({
    project: key,
    spec: "# The page\n\nThe issue page is redesigned from design research.\n",
    title:
      "The issue page is redesigned from design research: an ordered body and a header that fits, with nothing lost",
  });
  await patchIssue(issue.key, { priority: 0 });
  await patchIssue(issue.key, { status: "in_progress" });
  await patchIssue(issue.key, { labels: ROOT_LABELS, repo: ROOT_REPOSITORY });
  for (const title of ["The header and the ask card", "The ask body's first line"]) {
    await createIssue({ parent: issue.key, project: key, title });
  }
  return issue.key;
}

/** An approval request shaped as INFRA-6366's (the design's 17.3): the spec at version 2, with
 *  version 1 approved before it, and `replies` replies under the request. */
export async function seedApprovalWithReplies(replies = 3): Promise<OpenAskSeed> {
  const issue = await newIssue("The ledger's rollout order", {
    spec: "# Rollout\n\nThe ledger moves first.\n",
  });
  await patchIssue(issue.key, { priority: 1 });
  const first = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "The first rollout." }, asker)
  );
  await answerAsk(first.ask.id, { expected_edited_at: null, selected: ["Approve"] });
  await appendVersion(issue.primary_artifact_id, "The mirror follows a day later.");
  const second = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "The mirror's day." }, asker)
  );
  await writeReplies(issue.key, second.ask.id, replies, (n) => `Reply ${n} on the request.`);
  expect(second.ask.kind).toBe("approval");
  await expectWaitsOnReader(second.ask.id);
  return { askId: second.ask.id, issueKey: issue.key };
}

/** How many questions wait on the reader beside the approval request on the issue row 26 reads
 *  the Review group on (`seedApprovalOnALongDashboard`). The Dashboard draws the first five
 *  items of what waits (`dashboard/WaitingList.tsx`'s `WAITING_STEP`) with More under them, so
 *  this is more than the list draws at once, as INFRA-481's own is. */
const LONG_DASHBOARD_ASKS = 8;

/** An approval request that waits on the reader, on an issue whose Dashboard is of real length,
 *  as INFRA-481's copy is: eight questions wait on the reader beside the request, each handed
 *  to her and replied to by the agent that asked, so each is an item of what waits on her and
 *  the Dashboard's list draws its first five with "Show the next five · 4 left" under them
 *  (`dashboard/WaitingList.tsx`). With options to draw, the list fills the column above the
 *  sidebar on a phone, where the sidebar stands after the body (the design's 11.2).
 *  Row 26 reads the Review group's controls on it: at `929e82fb` the group was drawn in the
 *  first quiet moment of that filling and carried thousands of pixels down the page by the rest
 *  of it (dispatch://INFRA-6758/comment/257ac11d-e0e7-474e-a032-1f22161d247e). The glue audit's
 *  own surface reads the control under the list (`header-ask-card.e2e.ts`'s `GLUED_PARTS`). */
export async function seedApprovalOnALongDashboard(): Promise<OpenAskSeed> {
  const issue = await newIssue(
    "The model gateway's first release, with every caller moved behind it",
    { spec: "# The gateway\n\nThe gateway stands in front of every model.\n" }
  );
  await patchIssue(issue.key, { priority: 1 });
  await patchIssue(issue.key, { status: "in_progress" });
  const opened = withOpenedAsk(
    await requestApproval(
      issue.primary_artifact_id,
      { summary: "The gateway's first release." },
      asker
    )
  );
  for (let index = 0; index < LONG_DASHBOARD_ASKS; index += 1) {
    const ask = await createAsk(
      issue.key,
      {
        options: OPTION_INPUTS,
        question: `Question ${index + 1} of the release: which way does the gateway answer a caller whose model has been taken out of the catalogue, and who is told first?`,
        urgency: "high",
      },
      asker
    );
    // Handed to the reader, and the one reply written by the agent that asked, so the turn is
    // hers and the question stands among what waits on her: a question nobody hands on waits on
    // the issue's assignee, and this issue has none, so the Dashboard listed the request alone
    // and drew no "Show the next five".
    await handAskOn(ask.id, "alice");
    await createComment(
      issue.key,
      { ask_id: ask.id, body: `Reply ${index + 1}: the caller is answered from the catalogue.` },
      asker
    );
    await expectWaitsOnReader(ask.id);
  }
  expect(opened.ask.kind).toBe("approval");
  await expectWaitsOnReader(opened.ask.id);
  return { askId: opened.ask.id, issueKey: issue.key };
}

/** An approval request shaped as INFRA-481's sample on the preview (R1's list, item 9): the spec
 *  approved at version 1 by a person, then written again to version 2, a Verification document
 *  at version 1, and one request that covers spec v2 and verification.md v1 together (opened with
 *  `include_verification`), with two replies under it. */
export async function seedApprovalOfTwo(): Promise<OpenAskSeed> {
  const key = await project();
  const issue = await createIssue({
    project: key,
    spec: "# Drain order\n\nThe queue drains before the replica moves.\n",
    title: "The queue's drain order before the replica moves",
  });
  await patchIssue(issue.key, { priority: 1 });
  const spec = issue.primary_artifact_id;
  const first = withOpenedAsk(
    await requestApproval(spec, { summary: "The first drain order." }, asker)
  );
  await answerAsk(first.ask.id, { expected_edited_at: null, selected: ["Approve"] });
  await appendVersion(spec, "The replica waits an hour after the drain.");
  const verification = await createIssueArtifact(issue.key, {
    content: "# Verification\n\nThe replica answers within a minute of the drain.\n",
    name: "verification.md",
  });
  const opened = withOpenedAsk(
    await requestApproval(
      spec,
      { include_verification: true, summary: "The drain first, then the replica's hour." },
      asker
    )
  );
  await writeReplies(issue.key, opened.ask.id, 2, (n) => `Reply ${n} on the two documents.`);
  expect(opened.ask.kind).toBe("approval");
  expect(opened.version).toBe(2);
  expect(opened.ask.approval?.approved).toMatchObject({
    by: { id: "alice", kind: "user" },
    version: 1,
  });
  expect(
    opened.ask.approval?.documents?.map((document) => [document.artifact_id, document.version])
  ).toEqual([
    [spec, 2],
    [verification.artifact.id, 1],
  ]);
  return { askId: opened.ask.id, issueKey: issue.key };
}

/** The three open questions of c-fixes row 11, each made another way, and the issue that holds
 *  them all. */
interface ThreeQuestionsSeed {
  /** The question a document's ask block holds: its `block_artifact` and `block_id` are set. */
  blockAskId: string;
  issueKey: string;
  /** The question a load seeds, as the preview's load seeds one: an agent's question with
   *  options, asked of nobody and written through no block
   *  (`e2e/issue-layout-seed.ts`'s `seedReplyNesting`, LAY-10's question of the owner's
   *  finding). */
  loadedAskId: string;
  /** The question the route `dispatch ask` uses makes, handed to the reader by name. */
  toldAskId: string;
}

/** The id of the ask block `seedThreeOpenQuestions` writes, as the preview's LAY-13 and LAY-2
 *  carry it. */
const OPEN_BLOCK = "q-open";

/** An agent that seeds a question and names no session title, as a load's does. */
const loader = {
  actor: { id: "e2e-load-asker", kind: "session" as const },
  as: "agent" as const,
};

/** Three open questions on one issue, each made the way one of the owner's Inbox held
 *  (dispatch://INFRA-6758, c-fixes row 11): one through the route `dispatch ask` uses, handed to
 *  the reader; one a document's ask block holds; and one a load seeds, an agent's question with
 *  options and no block, under an issue whose thread holds replies, as LAY-10's did. Each waits
 *  on the reader, so the Inbox lists all three. */
export async function seedThreeOpenQuestions(): Promise<ThreeQuestionsSeed> {
  const issue = await newIssue("The mirror's three open questions wait on one issue");
  await patchIssue(issue.key, { priority: 1 });
  const told = await createAsk(
    issue.key,
    {
      options: OPTION_INPUTS,
      question: "Do we move the mirror's window before the cap changes?",
      urgency: "high",
    },
    asker
  );
  await handAskOn(told.id, "alice");
  await createIssueArtifact(
    issue.key,
    {
      content: [
        "# The mirror's window",
        "",
        "The mirror copies the ledger while the ledger is quiet.",
        "",
        `:::ask{#${OPEN_BLOCK} urgency="med" multiple="false" state="open"}`,
        "At which width does the identity block condense?",
        "",
        "- At the split width: The block condenses where the columns do.",
        "- At 1024 px: The block condenses one step earlier.",
        ":::",
        "",
      ].join("\n"),
      name: "mirror-window.md",
    },
    asker
  );
  const block = await indexedBlockAsk(issue.key, OPEN_BLOCK);
  const loaded = await createAsk(
    issue.key,
    {
      options: [{ label: "Left" }, { label: "Right" }],
      question: "Which way does the open question go?",
    },
    loader
  );
  // The thread of the issue the load seeded, as LAY-10's seed writes one: replies under replies,
  // which is what puts such a question in a reader's Inbox as a thread of their own.
  const head = await createComment(issue.key, { body: "The first entry of the thread." }, loader);
  await createComment(issue.key, { body: "An answer to the first entry.", reply_to: head.id });
  expect(block.block_artifact, "the block ask names its document").not.toBeUndefined();
  expect(block.block_id, "the block ask names its block").toBe(OPEN_BLOCK);
  expect(loaded.block_id ?? null, "the loaded question has no block").toBeNull();
  for (const askId of [told.id, block.id, loaded.id]) await expectWaitsOnReader(askId);
  return {
    blockAskId: block.id,
    issueKey: issue.key,
    loadedAskId: loaded.id,
    toldAskId: told.id,
  };
}

/** The id of `seedDecisionBlock`'s block in its document. */
const DECISION_BLOCK = "boot-image";

/** The text of a document that holds one ask block, `blockId`, with two choices: the agent's
 *  `boot-test-envs.md` of LINUX-1622's sample. */
function bootDocument(blockId: string): string {
  return [
    "# Boot test environments",
    "",
    "Each test machine boots from an image before its first run of the day.",
    "",
    `:::ask{#${blockId} urgency="med" multiple="false" state="open"}`,
    "Which image do the test machines boot from?",
    "",
    "- The shared image: One image for every machine, rebuilt each night.",
    "- A machine's own image: Each machine keeps the image it last booted.",
    ":::",
    "",
  ].join("\n");
}

/** The title the asking session gave itself and where it sits in tmux, which the block's "⋯"
 *  menu copies beside its id (the design's Part 2, 9.3 row 12 and 9.4; step 9's review,
 *  fix 26). A seed asks for them with `handles`. */
export const BLOCK_ASK_SESSION = {
  title: "Release planner for the boot image",
  tmux: "dev:4.7",
} as const;

/** A decision asked in a document's ask block: the ask it opened, and where the block stands. */
interface DecisionBlockSeed extends OpenAskSeed {
  blockId: string;
  /** The slug of the document that holds the block, which is not the issue's spec. */
  documentSlug: string;
  /** The id of the session that asked, which the block's "⋯" menu copies. */
  sessionId: string;
}

/** A decision asked in an ask block, shaped as LINUX-1622's sample on the preview (R1's list,
 *  item 10): a document that is not the spec, `boot-test-envs.md`, written by the agent, holds a
 *  block with two choices, and `replies` replies stand under the ask the block opened. With
 *  `handles` the asking session stamps the title it gave itself and its tmux target
 *  (`BLOCK_ASK_SESSION`), which is what the block's head copies. */
export async function seedDecisionBlock({
  handles = false,
  replies = 2,
}: {
  handles?: boolean;
  replies?: number;
} = {}): Promise<DecisionBlockSeed> {
  const writer = handles
    ? {
        ...asker,
        actor: {
          ...asker.actor,
          origin: { session_title: BLOCK_ASK_SESSION.title, tmux: BLOCK_ASK_SESSION.tmux },
        },
      }
    : asker;
  const key = await project();
  const issue = await createIssue({
    project: key,
    spec: "# Boot\n\nThe test machines boot before each run.\n",
    title: "The test machines boot from one image before each run",
  });
  await patchIssue(issue.key, { priority: 2 });
  const document = await createIssueArtifact(
    issue.key,
    {
      content: bootDocument(DECISION_BLOCK),
      name: "boot-test-envs.md",
    },
    writer
  );
  const ask = await indexedBlockAsk(issue.key, DECISION_BLOCK);
  await writeReplies(
    issue.key,
    ask.id,
    replies,
    (n) => `Reply ${n}: the nightly rebuild took an hour this week.`
  );
  expect(ask.block_artifact).toMatchObject({ id: document.artifact.id, primary: false });
  expect(ask.options).toHaveLength(2);
  await expectWaitsOnReader(ask.id);
  return {
    askId: ask.id,
    blockId: DECISION_BLOCK,
    documentSlug: document.artifact.slug,
    issueKey: issue.key,
    sessionId: asker.actor.id,
  };
}

/** The words of the spec that `seedAnchoredAsk`'s question quotes. */
export const ANCHOR_QUOTE = "rebuilds its index overnight";

/** A question anchored to a quote of an issue's spec, shaped as INFRA-1196's margin card on the
 *  preview (R1's list, item 14), so the spec page's comments margin draws it as a card. It has an
 *  issue of its own, so the root's pages that other rows read stay as `seedRootIssue` makes them. */
export async function seedAnchoredAsk(): Promise<OpenAskSeed> {
  const key = await project();
  const issue = await createIssue({
    project: key,
    spec: `# Search\n\nThe search service ${ANCHOR_QUOTE} while the mirror is quiet.\n`,
    title: "The search index's overnight rebuild window",
  });
  await patchIssue(issue.key, { priority: 2 });
  const ask = await createAsk(
    issue.key,
    {
      anchor: { artifact: "spec", quote: ANCHOR_QUOTE },
      options: [{ label: "Keep the overnight window" }, { label: "Move it to the weekend" }],
      question: "Does the rebuild still fit the quiet hours once the mirror doubles?",
    },
    asker
  );
  expect(ask.anchor).toMatchObject({
    artifact_id: issue.primary_artifact_id,
    orphaned: false,
    quote: ANCHOR_QUOTE,
  });
  return { askId: ask.id, issueKey: issue.key };
}

/** The words the margin's open question is anchored to in `margin-anchored-1196-390x844.png`:
 *  a quote of a whole sentence, which the card draws over its question. */
const LONG_ANCHOR_QUOTE =
  "a question anchored to a quote of the design's own picture of a document's comment margin";

/**
 * The margin as `margin-anchored-1196-390x844.png` draws it: two cards on one document - a
 * settled one under "Decided" and an open one under "Needs you" - the open one anchored to a
 * whole sentence and asked of two live sessions, so its answer box says "Reaches 2". Row 66
 * reads the sheet's width on it: with one short card the sheet held every card inside the
 * window, and the picture's card ran past its right edge (the triage's item 14).
 */
export async function seedMarginCards(): Promise<OpenAskSeed & { decidedAskId: string }> {
  // The asker the picture names: a session a Legion claim titles, whose byline reads "Legion
  // architect … · HAC-1196 · asked 2 hours ago" and holds its key whole (row 63), which is the
  // widest run of words in the card.
  const architect = liveSession("hac-margin-architect", KEY_ENDED_TITLE);
  await setLiveSessions([architect, OTHER_SESSION]);
  const asking = asSession(architect);
  const issue = await newIssue(
    "The search index's overnight rebuild window, read from the mirror",
    {
      // A document of real length, as the picture's is: the margin's sheet stands over a page of
      // many blocks, each a place a card could be anchored to, so the sheet's own list and the
      // document under it are both of the preview's size (the triage's item 14).
      spec: [
        "# Search",
        "",
        `The search service ${ANCHOR_QUOTE} while the mirror is quiet.`,
        "",
        `Preview sample: ${LONG_ANCHOR_QUOTE}, read once an hour.`,
        "",
        ...Array.from(
          { length: 24 },
          (_, index) =>
            `Step ${index + 1}: the mirror replays the window it holds, the reader is told what moved, and the next window opens once the replica has caught up.\n`
        ),
      ].join("\n"),
    }
  );
  await patchIssue(issue.key, { priority: 2 });
  const decided = await createAsk(
    issue.key,
    {
      anchor: { artifact: "spec", quote: ANCHOR_QUOTE },
      options: [{ label: "Keep the overnight window" }, { label: "Move it to the weekend" }],
      question: "Does the rebuild still fit the quiet hours once the mirror doubles?",
    },
    asking
  );
  await answerAsk(decided.id, {
    expected_edited_at: null,
    selected: ["Keep the overnight window"],
  });
  const ask = await createAsk(
    issue.key,
    {
      anchor: { artifact: "spec", quote: LONG_ANCHOR_QUOTE },
      options: [{ label: "Read it once an hour" }, { label: "Read it twice an hour" }],
      question: `Preview sample: ${LONG_ANCHOR_QUOTE}, and of the design's picture of a document's comment?`,
    },
    asking
  );
  await createComment(
    issue.key,
    { ask_id: ask.id, body: "The mirror is read from the replica, an hour after the drain." },
    asSession(OTHER_SESSION)
  );
  // A person's reply under the open card: a person's avatar is the round one, as the picture's
  // card draws beside the agent's square one (the design's Part 3, 15.2, Person).
  await createComment(
    issue.key,
    { ask_id: ask.id, body: "Bob: the window still fits, as long as the replica keeps up." },
    { login: "bob" }
  );
  expect(ask.anchor).toMatchObject({
    artifact_id: issue.primary_artifact_id,
    orphaned: false,
    quote: LONG_ANCHOR_QUOTE,
  });
  return { askId: ask.id, decidedAskId: decided.id, issueKey: issue.key };
}

/** R1's shapes at once, for the 1024 px row, the audits and the surface inventory: the root
 *  (INFRA-1196's shape), an open question with two replies (INFRA-672's), an approval with
 *  replies (INFRA-6366's), the approval of two documents (INFRA-481's sample), the decision block
 *  (LINUX-1622's sample), the anchored question (INFRA-1196's margin card), an issue whose
 *  Dashboard holds more items than the list draws at once (INFRA-481's own), the one surface
 *  that draws "Show the next five", and the reader's Reply row and Agent row (`seedThreadRows`),
 *  so the Inbox lists a row of every kind its short rows draw. */
export interface R1Seeds {
  anchored: OpenAskSeed;
  approval: OpenAskSeed;
  approvalOfTwo: OpenAskSeed;
  decision: DecisionBlockSeed;
  /** Every row Done lists once the seeds are in - each ask the reader replied to - by the id
   *  the row is drawn under (`data-inbox-row`). */
  done: readonly string[];
  /** Every row the reader's Inbox lists once the seeds are in - each ask that waits on her, her
   *  Reply row and her Agent row - by the id the row is drawn under (`data-inbox-row`). */
  listed: readonly string[];
  longDashboard: OpenAskSeed;
  question: OpenAskSeed;
  /** The reader's Reply row: the id it is drawn under (`data-inbox-row`), and the name of the
   *  agent that replied, which the phone's row cuts at 390 px beside the issue's key. */
  reply: { name: string; rowId: string };
  root: string;
}

/** R1's question's options: `OPTIONS`, the first with a description under its label, so each
 *  surface that draws the question's card draws an option's description too, and the audits
 *  read the room between the two. */
const R1_OPTIONS = [
  {
    description: "The flat commitment holds this quarter's price for a year.",
    label: OPTIONS[0],
  },
  { label: OPTIONS[1] },
] as const;

export async function seedR1Shapes(): Promise<R1Seeds> {
  // The root makes the project the others write into; each of the others writes an issue of its
  // own, so they go out together.
  const root = await seedRootIssue();
  const [question, approval, approvalOfTwo, decision, anchored, longDashboard, threads] =
    await Promise.all([
      seedOpenAsk({
        options: R1_OPTIONS,
        question: `${QUESTION} Read \`ledger-us-west-2-vcpu-quota-request-details.md\` before the renewal.`,
        replies: 2,
      }),
      seedApprovalWithReplies(3),
      seedApprovalOfTwo(),
      seedDecisionBlock({ replies: 2 }),
      seedAnchoredAsk(),
      seedApprovalOnALongDashboard(),
      seedThreadRows(),
    ]);
  // What the server lists for the reader once every seed is in: the Inbox's asks and her two
  // thread rows, and Done's asks - one row for each ask, however many of her replies it holds
  // (`doneList`, web/src/features/inbox/done.ts).
  const [inbox, answers] = await Promise.all([getInbox(), listMyAnswers()]);
  const listed = [...inbox.map((ask) => ask.id), threads.reply.rowId, threads.agent.rowId];
  const done = [...new Set((answers.rows ?? []).map((entry) => entry.ask_id))];
  expect(done.length, "Done lists the asks the reader replied to").toBeGreaterThan(0);
  return {
    anchored,
    approval,
    approvalOfTwo,
    decision,
    done,
    listed,
    longDashboard,
    question,
    reply: { name: threads.reply.name, rowId: threads.reply.rowId },
    root,
  };
}

// ---------------------------------------------------------------------------
// The inventory rows' seeds (the plan's "What Parts 1 and 2 hold that the builds touch"): the
// card's shapes for its fields, each state of the card's table, and each member of the header's.
// ---------------------------------------------------------------------------

/** Who writes a reply a seed writes: the reader (alice), another person (bob), or the agent that
 *  asked. */
type Writer = "agent" | "bob" | "reader";

/** One reply under the ask `seed`, by `by`. */
async function replyUnder(seed: OpenAskSeed, by: Writer, body: string): Promise<void> {
  await createComment(
    seed.issueKey,
    { ask_id: seed.askId, body },
    by === "agent" ? asker : by === "bob" ? { login: "bob" } : {}
  );
}

/** A new issue of the project, past the possible-duplicate guard: a row's issues are close to
 *  each other on purpose. It is HAC's unless `project` names another. */
async function newIssue(
  title: string,
  { project: inProject, ...more }: { parent?: string; project?: string; spec?: string } = {}
): Promise<{ key: string; primary_artifact_id: string; title: string }> {
  const key = inProject ?? (await project());
  const issue = await createIssue({ force: true, project: key, title, ...more });
  return { key: issue.key, primary_artifact_id: issue.primary_artifact_id, title: issue.title };
}

/** Waits until the reader's unread threads hold the settled ask `seed`: the Inbox then lists it
 *  as a Reply row (`reply:<id>`), and its issue's Dashboard as a thread that waits on her. */
async function expectReadersThread(seed: OpenAskSeed): Promise<void> {
  await expect
    .poll(
      async () =>
        ((await listMyReplies({ issue: seed.issueKey })).rows ?? []).some(
          (row) => row.thread_id === seed.askId
        ),
      { message: `the reader's unread threads hold ${seed.askId}`, timeout: 20_000 }
    )
    .toBe(true);
}

/** The ask `seed` settled by `settle`, then written in by the reader and replied to by the agent
 *  after it, as a settled ask the reader took part in stands for her: a settled ask leaves the
 *  Inbox's asks, and comes back to her as her thread, in the Inbox and on its issue's Dashboard
 *  (`expectReadersThread`). A settled ask takes replies (`takesReply`). */
async function settledAsk<T extends OpenAskSeed>(
  seed: T,
  settle: (seed: T) => Promise<unknown>
): Promise<T> {
  await settle(seed);
  expect((await getAsk(seed.askId)).ask.state, `${seed.askId} is settled`).not.toBe("open");
  await replyUnder(seed, "reader", "The reader's note, written once the question settled.");
  await replyUnder(seed, "agent", "The agent's reply, written after the reader's note.");
  await expectReadersThread(seed);
  return seed;
}

/** Two rows of the reader's Inbox: an open question, and her own thread under a question she
 *  declined - a reply row (`reply:<askId>`), which draws Copy reference among its actions (row
 *  79). */
export async function seedReplyRow(): Promise<{ open: OpenAskSeed; thread: OpenAskSeed }> {
  // One after the other: the first seed makes the rows' project, which two at once both make.
  const open = await seedOpenAsk({ title: "The cap's next review, while the vendor waits" });
  const thread = await settledAsk(await seedOpenAsk({ replies: 1 }), (ask) =>
    declineAsk(ask.askId, { note: SETTLED_WORDS.declined })
  );
  return { open, thread };
}

/** The reader's answer to `seedOpenAsk`'s question: `option`, with `text`. */
function answerWith(seed: OpenAskSeed, option: string, text: string) {
  return answerAsk(seed.askId, { expected_edited_at: null, selected: [option], text });
}

/** Takes the issue's assignee off, so nobody holds it and the card offers Assign to me. */
async function unassign(issueKey: string): Promise<void> {
  await patchIssue(issueKey, { assignee: null });
  expect((await getIssue(issueKey)).assignee, `nobody holds ${issueKey}`).toBeNull();
}

/** A comment on another issue that links the ask `seed`, so the card counts one reference. */
async function referTo(seed: OpenAskSeed): Promise<void> {
  const notes = await newIssue("The cap's notes, which cite the open question");
  await createComment(
    notes.key,
    {
      body: `The cap is asked in [the question](dispatch://${seed.issueKey}/ask/${seed.askId}).`,
    },
    asker
  );
  await expect
    .poll(async () => (await getAsk(seed.askId)).ask.referenced_by_count ?? 0, {
      message: `${seed.askId} is referenced`,
      timeout: 20_000,
    })
    .toBeGreaterThan(0);
}

/** The card's shapes the row "inventory: the card holds each field of Part 2" reads: the open
 *  question with three replies (INFRA-1196's preview sample), referenced once; a settled question
 *  the reader answered; an approval request with three replies (INFRA-6366's sample); a decision
 *  block ask with three replies (LINUX-1622's sample); and the anchored question (INFRA-1196's
 *  margin card), whose quote is what it is about. Nobody holds the open ones' issues, so each
 *  offers Assign to me. */
export interface CardShapes {
  anchored: OpenAskSeed;
  approval: OpenAskSeed;
  decision: DecisionBlockSeed;
  question: OpenAskSeed;
  settled: OpenAskSeed;
}

export async function seedCardShapes(): Promise<CardShapes> {
  // The first makes the project the others write into; each of the others writes an issue of its
  // own, so they go out together.
  const question = await seedOpenAsk({ replies: 3 });
  const [approval, decision, anchored, settled] = await Promise.all([
    seedApprovalWithReplies(3),
    seedDecisionBlock({ replies: 3 }),
    seedAnchoredAsk(),
    seedOpenAsk({ replies: 1, title: "The ledger's cap once the commitment is bought" }).then(
      (seed) =>
        settledAsk(seed, (open) => answerWith(open, OPTIONS[0], "Buy it before the offers move."))
    ),
  ]);
  await Promise.all(
    [question, approval, decision, anchored].map(({ issueKey }) => unassign(issueKey))
  );
  await referTo(question);
  return { anchored, approval, decision, question, settled };
}

/** The cards row 22 reads, "a settled ask names its state once and draws one body": every way
 *  an ask settles, each with the replies `settledAsk` writes, so the Inbox lists each as the
 *  reader's own Reply row (`reply:<ask>`). The open question is read beside them: the row holds
 *  a settled question's words to an open one's, and the quiet controls it names - Decline to
 *  answer, Referenced by N, Show N earlier replies - stand on an open ask (CR-6). The approval
 *  is answered, so its record names the document it covered, which the row reads as a link
 *  (CR-10). */
interface SettledCardsSeed {
  /** The reader's answer, with its chosen option and Change answer. */
  answered: OpenAskSeed;
  /** An approval the reader approved, whose record names spec.md at the version it covered. */
  approval: OpenAskSeed;
  /** One open question for each width the row reads at, which it retracts while its card is
   *  open: the head drops the urgency and Snooze as the question closes (CR-5). Each width
   *  takes its own, since a retraction stands. */
  closing: OpenAskSeed[];
  /** Declined with a note, which the record draws as its reason. */
  declined: OpenAskSeed;
  /** A decision block's question, resolved: the kind that read "Resolved" three times at
   *  390 px (CR-1). */
  decision: DecisionBlockSeed;
  /** The open question the settled ones are read against, referenced once and with three
   *  replies, so its card draws Referenced by 1 and the fold over its earlier reply. */
  open: OpenAskSeed;
  /** Resolved with a reason. */
  resolved: OpenAskSeed;
  /** Retracted with a reason. */
  retracted: OpenAskSeed;
  /** Withdrawn by the close of its issue, which carries no reason. */
  withdrawn: OpenAskSeed;
}

export async function seedSettledCards(): Promise<SettledCardsSeed> {
  // The first makes the project the others write into; each of the others writes an issue of
  // its own, so they go out together.
  const open = await seedOpenAsk({ replies: 3, title: "The ledger's cap while the offers move" });
  const [answered, declined, retracted, resolved, withdrawn, decision, approval, closing] =
    await Promise.all([
      seedOpenAsk({ replies: 1, title: "The commitment's first year, once bought" }).then((seed) =>
        settledAsk(seed, (ask) => answerWith(ask, OPTIONS[0], "Buy it before the offers move."))
      ),
      seedOpenAsk({ replies: 1, title: "The vendor's renewal, before the cap moves" }).then(
        (seed) => settledAsk(seed, (ask) => declineAsk(ask.askId, { note: SETTLED_WORDS.declined }))
      ),
      seedOpenAsk({ replies: 1, title: "The old region's shutdown, asked again" }).then((seed) =>
        settledAsk(seed, (ask) => retractAsk(ask.askId))
      ),
      seedOpenAsk({ replies: 1, title: "The new region's opening, settled elsewhere" }).then(
        (seed) =>
          settledAsk(seed, (ask) =>
            resolveAsk(ask.askId, { kind: "resolved", reason: SETTLED_WORDS.resolved }, asker)
          )
      ),
      seedOpenAsk({ replies: 1, title: "The mirror's first copy, before its issue closed" }).then(
        (seed) => settledAsk(seed, (ask) => patchIssue(ask.issueKey, { status: "done" }))
      ),
      seedDecisionBlock({ replies: 1 }).then((seed) =>
        settledAsk(seed, (ask) =>
          resolveAsk(ask.askId, { kind: "resolved", reason: SETTLED_WORDS.resolved }, asker)
        )
      ),
      seedApproval("The ledger's rollout plan, approved").then((seed) =>
        settledAsk(seed, (ask) => review(ask, "Approve"))
      ),
      Promise.all([
        seedOpenAsk({ title: "The lease's renewal, read at a desk" }),
        seedOpenAsk({ title: "The lease's renewal, read on a phone" }),
      ]),
    ]);
  await unassign(open.issueKey);
  await referTo(open);
  return {
    answered,
    approval,
    closing,
    declined,
    decision,
    open,
    resolved,
    retracted,
    withdrawn,
  };
}

/** The two cards row 23 reads, "the card's box and its bylines": an open question with three
 *  replies, and a settled one with three - the reply it was seeded with, the reader's note and
 *  the agent's answer to it, the last of which the reader has not read, so its byline carries
 *  the unread mark. Nobody holds the open one's issue. */
interface BoxAndBylinesSeed {
  open: OpenAskSeed;
  settled: OpenAskSeed;
}

export async function seedBoxAndBylines(): Promise<BoxAndBylinesSeed> {
  const open = await seedOpenAsk({ replies: 3, title: "The ledger's cap and its three replies" });
  const settled = await seedOpenAsk({
    replies: 1,
    title: "The ledger's cap, answered, and its three replies",
  }).then((seed) =>
    settledAsk(seed, (ask) => answerWith(ask, OPTIONS[0], "Buy it before the offers move."))
  );
  await unassign(open.issueKey);
  return { open, settled };
}

/** The plan's card-states table (design 9.5), by its names: each is one case of the row
 *  "inventory: the card draws each of its states in its frame", which `seedCardState` seeds. */
export const CARD_STATES = [
  "waiting on you",
  "waiting on an agent after an ask-back",
  "waiting on another person",
  "handed on",
  "snoozed for a time, and until cleared",
  "sending",
  "refused, the question changed",
  "refused, the ask closed",
  "a stopped write",
  "the unsent answer",
  "answered",
  "answered and changed",
  "declined",
  "retracted, and resolved with a reason",
  "withdrawn",
  "approval: awaiting, approved, changes requested",
  "approval: changed since its approval",
  "approval: moved by a new Verification version",
  "approval: refused with findings",
  "the three kinds",
  "thread: none; one; two; more than two, folded; folded with an unread reply; opened; oldest first; newest first",
  "sizes: a short question, eight options, a 1,000-character issue title, a session with no title, a project-document ask",
] as const;

export type CardStateName = (typeof CARD_STATES)[number];

/** One state a case of the card's table reads, which picks the words it asserts. */
export type CardCase =
  | "waiting on you"
  | "waiting on an agent"
  | "waiting on another person"
  | "handed on"
  | "snoozed for a time"
  | "snoozed until cleared"
  | "sending"
  | "refused, the question changed"
  | "refused, the ask closed"
  | "a stopped write"
  | "the unsent answer"
  | "answered"
  | "answered and changed"
  | "declined"
  | "retracted"
  | "resolved with a reason"
  | "withdrawn"
  | "approval awaiting"
  | "approval approved"
  | "approval changes requested"
  | "approval changed since"
  | "approval moved"
  | "approval refused with findings"
  | "a question"
  | "an approval request"
  | "a decision block ask"
  | "no replies"
  | "one reply"
  | "two replies"
  | "more than two, folded"
  | "folded with an unread reply"
  | "opened"
  | "oldest first"
  | "newest first"
  | "a short question"
  | "eight options"
  | "a 1,000-character issue title"
  | "a session with no title"
  | "a project-document ask";

/** One ask in one state, as `seedCardState` makes it. */
export interface CardStateSeed extends OpenAskSeed {
  readonly state: CardCase;
  /** Where the case reads it: an open ask in the Inbox pane, a settled one on the new page's
   *  Dashboard, as the plan's card-states table says. */
  readonly host: "dashboard" | "inbox";
  /** The question as the ask read holds it. */
  readonly question: string;
  /** The issue's title, where the state is made of it (a 1,000-character title). */
  readonly title?: string;
  /** The untitled session that asked, where the state is made of it. */
  readonly session?: string;
  /** The project document that owns the ask, where the state is made of it (`issueKey` is ""). */
  readonly document?: { readonly name: string; readonly project: string };
  /** The row the Inbox lists the ask as, where that is not the ask's own id: a settled ask the
   *  reader took part in comes back to her as her Reply row (`reply:<ask>`, `rowId` in
   *  `web/src/features/inbox/list-row.ts`), which the card-fields row opens the settled shape by
   *  too. */
  readonly rowId?: string;
}

async function stand(
  state: CardCase,
  host: CardStateSeed["host"],
  seed: OpenAskSeed,
  more: Pick<CardStateSeed, "document" | "rowId" | "session" | "title"> = {}
): Promise<CardStateSeed> {
  return { ...seed, ...more, host, question: (await getAsk(seed.askId)).ask.question, state };
}

/** An agent session that asks. */
type Agent = { actor: { id: string; kind: "session" }; as: "agent" };

/** A question asked on a new issue by `by`, which waits on the reader. */
async function askOn(
  title: string,
  input: { options?: { label: string }[]; question: string },
  by: Agent = asker
): Promise<OpenAskSeed> {
  const issue = await newIssue(title);
  const ask = await createAsk(issue.key, { urgency: "high", ...input }, by);
  await expectWaitsOnReader(ask.id);
  return { askId: ask.id, issueKey: issue.key };
}

/** An approval request of a new issue's spec at its first version, which waits on the reader. */
async function seedApproval(title: string): Promise<OpenAskSeed & { specId: string }> {
  const issue = await newIssue(title, { spec: `# ${title}\n\nThe ledger moves first.\n` });
  const requested = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "The ledger's order." }, asker)
  );
  expect(requested.ask.kind).toBe("approval");
  await expectWaitsOnReader(requested.ask.id);
  return { askId: requested.ask.id, issueKey: issue.key, specId: issue.primary_artifact_id };
}

/** An approval request answered `selected` by the reader, with `text` as its reason. */
function review(seed: OpenAskSeed, selected: "Approve" | "Request changes", text?: string) {
  return answerAsk(seed.askId, {
    expected_edited_at: null,
    selected: [selected],
    ...(text === undefined ? {} : { text }),
  });
}

/** A question whose thread `writers` wrote, in that order, one reply each. */
async function seedThread(title: string, writers: readonly Writer[]): Promise<OpenAskSeed> {
  const seed = await seedOpenAsk({ title });
  for (const [index, by] of writers.entries()) {
    await replyUnder(seed, by, `Reply ${index + 1}: the floor was measured again this week.`);
  }
  await expectWaitsOnReader(seed.askId);
  return seed;
}

/** Five replies, four of them the reader's own, read, and the agent's last: more than two, so
 *  the earlier ones fold by count alone. */
const FIVE_READ: readonly Writer[] = ["reader", "reader", "reader", "reader", "agent"];

/**
 * A thread of eight replies whose fold holds unread ones: the reader wrote in it, then answered
 * the question - her own write moves her read mark through it (the server's `user_threads_record`,
 * migration 0095) - and six replies of another person's came after, more than the five a thread
 * shows unfolded (`threads/thread-layout.ts`).
 *
 * The ask is settled, which is what makes those replies unread in the Inbox at all: the Inbox
 * reads what the reader has not read from her thread row of `GET /api/v1/me/replies`, and that
 * read leaves out an open ask on an open issue that waits on her, which the Inbox lists under
 * Waiting on you instead (`myRepliesOwner` in the server's `api/replies.go`). So a settled ask,
 * which comes back to her as her own Reply row (`expectReadersThread`), is the one card in the
 * Inbox whose thread knows which of its replies are new.
 */
async function seedUnreadFold(title: string): Promise<OpenAskSeed> {
  const seed = await seedOpenAsk({ title });
  await replyUnder(seed, "reader", "Reply 1: the floor was measured again this week.");
  await replyUnder(seed, "agent", "Reply 2: the floor was measured again this week.");
  await answerWith(seed, OPTIONS[0], "The cap holds until the vendor answers.");
  expect((await getAsk(seed.askId)).ask.state, `${seed.askId} is settled`).toBe("answered");
  for (let index = 3; index <= 8; index += 1) {
    await replyUnder(seed, "bob", `Reply ${index}: the floor was measured again this week.`);
  }
  await expectReadersThread(seed);
  return seed;
}

/** The shortest question of the design's sizes (9.5): 23 characters. */
export const SHORT_QUESTION = "Ship the ledger change?";

/** An issue title of 1,000 characters, the cap (`ISSUE_TITLE_MAX`): "Ledger mirror cap " over
 *  and over, cut at 999 characters inside a word ("…Ledger mi") and ended with an "X". */
export const LONG_TITLE = `${"Ledger mirror cap ".repeat(56).slice(0, 999)}X`;

/** A session that names no title, which the card never names by its id. */
const UNTITLED_SESSION = "0b5e8c2a-4f1d-4c3e-9a7b-6d2e1f0c9b8a";

/** The ask block of `seedCardState`'s project document. */
const PROJECT_BLOCK = "runbook-owner";

/** The words a settled ask's record holds whole: the reader's decline note, and the agent's
 *  reasons for a retraction and a resolution. */
export const SETTLED_WORDS = {
  declined: "The finance owner decides the renewal, not me.",
  resolved: "The finance review settled the date last week.",
  retracted: "A newer question asks this with the new dates.",
} as const;

export async function seedCardState(name: CardStateName): Promise<CardStateSeed[]> {
  switch (name) {
    case "waiting on you":
      return [
        await stand(
          "waiting on you",
          "inbox",
          await seedOpenAsk({ title: "The mirror's nightly copy window" })
        ),
      ];
    case "waiting on an agent after an ask-back": {
      const seed = await seedOpenAsk({ title: "The vendor's offers before the cap moves" });
      await replyUnder(seed, "reader", "Which of the vendor's offers is still open?");
      expect((await getAsk(seed.askId)).ask.waiting_on, "the ask-back hands the turn on").toBe(
        "agent"
      );
      return [await stand("waiting on an agent", "inbox", seed)];
    }
    case "waiting on another person":
    case "handed on": {
      const seed = await seedOpenAsk({ title: "The replica's restore drill" });
      await handAskOn(seed.askId, "bob");
      expect((await getAsk(seed.askId)).ask.waiting_on_person, "the question is bob's").toBe("bob");
      return [await stand(name, "inbox", seed)];
    }
    case "snoozed for a time, and until cleared": {
      const timed = await seedOpenAsk({ title: "The archive's retention window" });
      const cleared = await seedOpenAsk({ title: "The audit log's export format" });
      await snoozeAsk(timed.askId, new Date(Date.now() + 13 * 60 * 60 * 1000).toISOString());
      await snoozeAsk(cleared.askId, SNOOZE_INDEFINITE);
      const rows = await getInbox();
      for (const seed of [timed, cleared]) {
        expect(
          rows.find((row) => row.id === seed.askId)?.snoozed_until ?? null,
          `${seed.askId} is snoozed`
        ).not.toBeNull();
      }
      return [
        await stand("snoozed for a time", "inbox", timed),
        await stand("snoozed until cleared", "inbox", cleared),
      ];
    }
    case "sending":
    case "refused, the question changed":
    case "refused, the ask closed":
    case "a stopped write":
    case "the unsent answer":
      return [
        await stand(name, "inbox", await seedOpenAsk({ title: `The ledger's cap: ${name}` })),
      ];
    case "answered": {
      const seed = await seedOpenAsk({ replies: 1, title: "The commitment's first year" });
      await settledAsk(seed, (open) =>
        answerWith(open, OPTIONS[0], "Buy it before the offers move.")
      );
      return [await stand("answered", "dashboard", seed)];
    }
    case "answered and changed": {
      const seed = await seedOpenAsk({ replies: 1, title: "The commitment's second year" });
      await settledAsk(seed, async (open) => {
        const first = await answerWith(open, OPTIONS[0], "Buy it before the offers move.");
        expect(first.answer, "the first answer is recorded").not.toBeNull();
        await answerAsk(open.askId, {
          expected_answer_at: first.answer?.at ?? null,
          expected_edited_at: null,
          selected: [OPTIONS[1]],
          text: "Hold: the vendor moved its offer.",
        });
      });
      return [await stand("answered and changed", "dashboard", seed)];
    }
    case "declined": {
      const seed = await seedOpenAsk({ replies: 1, title: "The vendor's renewal terms" });
      await settledAsk(seed, (open) => declineAsk(open.askId, { note: SETTLED_WORDS.declined }));
      return [await stand("declined", "dashboard", seed)];
    }
    case "retracted, and resolved with a reason": {
      const retracted = await seedOpenAsk({ replies: 1, title: "The old region's shutdown date" });
      const resolved = await seedOpenAsk({ replies: 1, title: "The new region's opening date" });
      await settledAsk(retracted, (open) => retractAsk(open.askId));
      await settledAsk(resolved, (open) =>
        resolveAsk(open.askId, { kind: "resolved", reason: SETTLED_WORDS.resolved }, asker)
      );
      return [
        await stand("retracted", "dashboard", retracted),
        await stand("resolved with a reason", "dashboard", resolved),
      ];
    }
    case "withdrawn": {
      const seed = await seedOpenAsk({ replies: 1, title: "The mirror's first copy" });
      await settledAsk(seed, (open) => patchIssue(open.issueKey, { status: "done" }));
      return [await stand("withdrawn", "dashboard", seed)];
    }
    case "approval: awaiting, approved, changes requested": {
      const awaiting = await seedApproval("The ledger's rollout plan");
      const approved = await seedApproval("The mirror's rollout plan");
      const changes = await seedApproval("The archive's rollout plan");
      await settledAsk(approved, (open) => review(open, "Approve"));
      await settledAsk(changes, (open) =>
        review(open, "Request changes", "The archive's step needs its own section.")
      );
      return [
        await stand("approval awaiting", "inbox", awaiting),
        await stand("approval approved", "dashboard", approved),
        await stand("approval changes requested", "dashboard", changes),
      ];
    }
    case "approval: changed since its approval": {
      const seed = await seedApproval("The replica's rollout plan");
      await settledAsk(seed, async (open) => {
        await review(open, "Approve");
        await appendVersion(seed.specId, "The replica follows a day later.");
      });
      return [await stand("approval changed since", "dashboard", seed)];
    }
    case "approval: moved by a new Verification version": {
      const issue = await newIssue("The queue's drain order before the move", {
        spec: "# Drain\n\nThe queue drains before the replica moves.\n",
      });
      const verification = await createIssueArtifact(issue.key, {
        content: "# Verification\n\nThe replica answers within a minute of the drain.\n",
        name: "verification.md",
      });
      const requested = withOpenedAsk(
        await requestApproval(
          issue.primary_artifact_id,
          { include_verification: true, summary: "The drain, then the replica." },
          asker
        )
      );
      await appendVersion(verification.artifact.id, "The replica answers its first read.");
      await expect
        .poll(async () => (await getAsk(requested.ask.id)).ask.waiting_on, {
          message: "the new Verification version moves the request back to the agent",
          timeout: 20_000,
        })
        .toBe("agent");
      return [
        await stand("approval moved", "inbox", { askId: requested.ask.id, issueKey: issue.key }),
      ];
    }
    case "approval: refused with findings":
      return [
        await stand(
          "approval refused with findings",
          "inbox",
          await seedApproval("The search index's rollout plan")
        ),
      ];
    case "the three kinds": {
      const question = await seedOpenAsk({ title: "The ledger's kind of question" });
      const approval = await seedApproval("The ledger's kind of request");
      const decision = await seedDecisionBlock({ replies: 0 });
      return [
        await stand("a question", "inbox", question),
        await stand("an approval request", "inbox", approval),
        await stand("a decision block ask", "inbox", decision),
      ];
    }
    case "thread: none; one; two; more than two, folded; folded with an unread reply; opened; oldest first; newest first": {
      const threads: [CardCase, readonly Writer[]][] = [
        ["no replies", []],
        ["one reply", ["agent"]],
        ["two replies", ["reader", "agent"]],
        ["more than two, folded", FIVE_READ],
        ["opened", FIVE_READ],
        ["oldest first", FIVE_READ],
        ["newest first", FIVE_READ],
      ];
      const seeds: CardStateSeed[] = [];
      for (const [state, writers] of threads) {
        seeds.push(
          await stand(state, "inbox", await seedThread(`The ledger's thread: ${state}`, writers))
        );
      }
      // The fold that holds unread replies is the reader's own Reply row: an open ask that waits
      // on her carries no unread set in the Inbox at all (`seedUnreadFold`).
      const unread = await seedUnreadFold("The ledger's thread: folded with an unread reply");
      seeds.push(
        await stand("folded with an unread reply", "inbox", unread, {
          rowId: replyRowId(unread.askId),
        })
      );
      return seeds;
    }
    case "sizes: a short question, eight options, a 1,000-character issue title, a session with no title, a project-document ask": {
      const short = await askOn("The ledger's short question", { question: SHORT_QUESTION });
      expect(SHORT_QUESTION).toHaveLength(23);
      const eight = await seedEightOptions();
      const long = await askOn(LONG_TITLE, {
        options: OPTION_INPUTS,
        question: "Does the long-titled step wait for the mirror?",
      });
      expect((await getIssue(long.issueKey)).title).toHaveLength(1000);
      const untitled = await askOn(
        "The ledger's question from an untitled session",
        { options: OPTION_INPUTS, question: "Do we buy the commitment?" },
        { actor: { id: UNTITLED_SESSION, kind: "session" }, as: "agent" }
      );
      const key = await project();
      const document = await createProjectDocument(
        key,
        {
          content: [
            "# Ledger runbook",
            "",
            "The runbook names who restores the ledger.",
            "",
            `:::ask{#${PROJECT_BLOCK} urgency="high" multiple="false" state="open"}`,
            "Who owns the ledger's restore drill?",
            "",
            "- The platform team: They run the drill each quarter.",
            "- The ledger team: They run the drill after each release.",
            ":::",
            "",
          ].join("\n"),
          name: "Ledger runbook",
        },
        asker
      );
      let projectAskId = "";
      await expect
        .poll(
          async () => {
            projectAskId =
              ((await getDocumentQuestions(document.artifact.id)).questions ?? []).find(
                (question) => question.block_id === PROJECT_BLOCK
              )?.ask ?? "";
            return projectAskId;
          },
          { message: "the project document's ask settles", timeout: 20_000 }
        )
        .not.toBe("");
      const projectSeed = { askId: projectAskId, issueKey: "" };
      expect((await getAsk(projectSeed.askId)).ask.issue_key, "no issue owns it").toBeNull();
      return [
        await stand("a short question", "inbox", short),
        await stand("eight options", "inbox", eight),
        await stand("a 1,000-character issue title", "inbox", long, { title: LONG_TITLE }),
        await stand("a session with no title", "inbox", untitled, { session: UNTITLED_SESSION }),
        await stand("a project-document ask", "inbox", projectSeed, {
          document: { name: document.artifact.name, project: key },
        }),
      ];
    }
  }
}

/** A question with eight options, the server's cap on an ask's options (`asks.go`). */
export async function seedEightOptions(): Promise<OpenAskSeed> {
  const seed = await askOn("The ledger's eight-way choice", {
    options: Array.from({ length: 8 }, (_, index) => ({
      label: `Region ${index + 1}: move the ledger there first`,
    })),
    question: "Which region does the ledger move to first?",
  });
  expect((await getAsk(seed.askId)).ask.options).toHaveLength(8);
  return seed;
}

/** The keys row's Inbox list: two open questions, and a settled one the reader answered and
 *  the agent replied to, which the Inbox lists as her Reply row (`reply:<id>`). */
export async function seedListOfThree(): Promise<{ asks: OpenAskSeed[]; thread: OpenAskSeed }> {
  const first = await seedOpenAsk({ title: "The ledger's first question in the list" });
  const second = await seedOpenAsk({ title: "The ledger's second question in the list" });
  const thread = await settledAsk(
    await seedOpenAsk({ replies: 1, title: "The ledger's settled question in the list" }),
    (open) => answerWith(open, OPTIONS[0], "Buy it before the offers move.")
  );
  return { asks: [first, second], thread };
}

/** Closes the open ask `askId` as the agent that asked it: a retraction, with its reason. */
export async function retractAsk(askId: string): Promise<void> {
  await resolveAsk(askId, { kind: "retracted", reason: SETTLED_WORDS.retracted }, asker);
}

/** The plan's table of the header's fields and states (design 11.1, 11.2, 11.6), by its members:
 *  each is one case of the row "inventory: the header and the sidebar hold each field and state
 *  of Part 2", which `seedHeaderState` seeds. Its last member, a refused write, is held by the two
 *  word-list rows and has no case of its own. */
export const HEADER_STATES = [
  "each field of the header",
  "each group of the sidebar, shown even when empty",
  "no parent; a tree of 11 levels, folded to … N more",
  "no priority; its own; inherited, · from KEY",
  "no pull request; one open; merged; more than one, +N more; a link with no state read",
  "waiting on you; waiting on agents; nothing waits",
  "claimed and running, not running, unresponsive; not claimed",
  "the spec not requested, awaiting, approved, changes requested, changed since",
  "open; closed, with Reopen as the one act",
  "a route that reaches nobody, one whose holder is unresponsive, one whose reach is unknown",
  "a 1,000-character title; 20 labels; 20 blockers; an issue that blocks 20",
] as const;

type HeaderStateName = (typeof HEADER_STATES)[number];

/** One state a case of the header's table reads, which picks what it asserts. */
export type HeaderCase =
  | "every field"
  | "every group"
  | "no parent"
  | "11 levels"
  | "no priority"
  | "own priority"
  | "inherited priority"
  | "no pull request"
  | "one open"
  | "merged"
  | "more than one"
  | "no state read"
  | "waiting on you"
  | "waiting on agents"
  | "nothing waits"
  | "claimed and running"
  | "not running"
  | "unresponsive"
  | "not claimed"
  | "not requested"
  | "awaiting"
  | "approved"
  | "changes requested"
  | "changed since"
  | "open"
  | "closed"
  | "reaches nobody"
  | "holder unresponsive"
  | "reach unknown"
  | "1,000-character title"
  | "20 labels"
  | "20 blockers"
  | "blocks 20";

/** One issue in one state of the header, as `seedHeaderState` makes it. */
export interface HeaderStateSeed {
  readonly state: HeaderCase;
  readonly issueKey: string;
  /** Puts the fake Envoy in the state this case reads and waits until Dispatch reads it so:
   *  the route cases share one listener, so each sets its own before it is read. */
  readonly before?: () => Promise<void>;
  /** The issue's parent, where the case reads the tree or an inherited priority. */
  readonly parent?: { readonly key: string; readonly title: string };
  /** The issue's title, where the case reads it. */
  readonly title?: string;
  /** The number of the pull request the header names, where there is one. */
  readonly pull?: number;
  /** The session that claims the issue, where the case reads the claim. */
  readonly session?: FakeSession;
}

/** A session the fake Envoy lists, seen now. */
function liveSession(id: string, title: string): FakeSession {
  return { last_seen: Date.now(), session_id: id, title };
}

/** The issue's route status once Dispatch has read the listener in the state the case set. */
async function expectRouteStatus(issueKey: string, status: string): Promise<void> {
  await expect
    .poll(async () => (await getIssue(issueKey)).route_status, {
      message: `${issueKey}'s route reads ${status}`,
      timeout: 20_000,
    })
    .toBe(status);
}

export async function seedHeaderState(name: HeaderStateName): Promise<HeaderStateSeed[]> {
  switch (name) {
    case "each field of the header": {
      const parent = await newIssue("The ledger's move to the new region");
      const issue = await newIssue("The ledger's cutover night", { parent: parent.key });
      const repository = `acme/hac-ledger-${crypto.randomUUID().slice(0, 8)}`;
      await seedFakeGithub({
        [repository]: {
          contents: "read",
          installation_id: 721,
          pull_requests: "read",
          pulls: {
            21: { head_sha: "c".repeat(40), state: "open", title: `${issue.key} the cutover` },
          },
        },
      });
      await patchIssue(issue.key, {
        external_links: [{ kind: "github_pr", url: `https://github.com/${repository}/pull/21` }],
        priority: 1,
      });
      await createAsk(
        issue.key,
        {
          options: OPTION_INPUTS,
          question: "Does the cutover wait for the mirror's copy?",
        },
        asker
      );
      const read = await getIssue(issue.key);
      expect(read.parent).toBe(parent.key);
      expect(read.external_links ?? []).toHaveLength(1);
      expect(read.open_asks ?? []).toHaveLength(1);
      return [
        {
          issueKey: issue.key,
          parent: { key: parent.key, title: parent.title },
          pull: 21,
          state: "every field",
          title: issue.title,
        },
      ];
    }
    case "each group of the sidebar, shown even when empty": {
      const issue = await newIssue("The ledger's empty note");
      return [{ issueKey: issue.key, state: "every group" }];
    }
    case "no parent; a tree of 11 levels, folded to … N more": {
      const alone = await newIssue("The ledger's standalone check");
      const chain: { key: string; title: string }[] = [];
      // Eleven ancestors over the issue the case reads (the plan: "a chain of 11 parents").
      for (let level = 1; level <= 12; level += 1) {
        const above = chain.at(-1);
        chain.push(
          await newIssue(
            `Level ${level} of the ledger's tree`,
            above === undefined ? {} : { parent: above.key }
          )
        );
      }
      const [leaf, parent] = [chain.at(-1), chain.at(-2)];
      if (leaf === undefined || parent === undefined) throw new Error("the chain is empty");
      expect((await getIssue(leaf.key)).parent).toBe(parent.key);
      expect((await getIssue(alone.key)).parent).toBeNull();
      return [
        { issueKey: alone.key, state: "no parent" },
        { issueKey: leaf.key, parent, state: "11 levels" },
      ];
    }
    case "no priority; its own; inherited, · from KEY": {
      const none = await newIssue("The ledger's unranked note");
      await patchIssue(none.key, { priority: null });
      const own = await newIssue("The ledger's ranked step");
      await patchIssue(own.key, { priority: 2 });
      const parent = await newIssue("The ledger's ranked parent");
      await patchIssue(parent.key, { priority: 1 });
      const child = await newIssue("The ledger's inheriting child", { parent: parent.key });
      await patchIssue(child.key, { priority: null });
      expect((await getIssue(none.key)).resolved_priority ?? null).toBeNull();
      expect((await getIssue(own.key)).priority).toBe(2);
      expect(await getIssue(child.key)).toMatchObject({
        priority: null,
        priority_from: parent.key,
        resolved_priority: 1,
      });
      return [
        { issueKey: none.key, state: "no priority" },
        { issueKey: own.key, state: "own priority" },
        { issueKey: child.key, parent, state: "inherited priority" },
      ];
    }
    case "no pull request; one open; merged; more than one, +N more; a link with no state read": {
      const suffix = crypto.randomUUID().slice(0, 8);
      const repository = `acme/hac-pulls-${suffix}`;
      const open = (number: number, sha: string) => ({
        head_sha: sha.repeat(40),
        state: "open",
        title: `Pull ${number} of the ledger`,
      });
      await seedFakeGithub({
        [repository]: {
          contents: "read",
          installation_id: 722,
          pull_requests: "read",
          pulls: {
            31: open(31, "a"),
            32: {
              head_sha: "b".repeat(40),
              merge_commit_sha: "b".repeat(40),
              merged: true,
              merged_at: new Date().toISOString(),
              state: "closed",
              title: "Pull 32 of the ledger",
            },
            33: open(33, "c"),
            34: open(34, "d"),
          },
        },
      });
      const link = (number: number, where = repository) => ({
        kind: "github_pr",
        url: `https://github.com/${where}/pull/${number}`,
      });
      const linked = async (
        state: HeaderCase,
        title: string,
        links: { kind: string; url: string }[],
        pull?: number
      ): Promise<HeaderStateSeed> => {
        const issue = await newIssue(title);
        if (links.length > 0) await patchIssue(issue.key, { external_links: links });
        expect((await getIssue(issue.key)).external_links ?? []).toHaveLength(links.length);
        return { issueKey: issue.key, state, ...(pull === undefined ? {} : { pull }) };
      };
      return [
        await linked("no pull request", "The ledger's unlinked step", []),
        await linked("one open", "The ledger's open pull", [link(31)], 31),
        await linked("merged", "The ledger's merged pull", [link(32)], 32),
        await linked("more than one", "The ledger's two pulls", [link(33), link(34)], 34),
        // A repository the App is installed on nowhere: its pull request's state cannot be read.
        await linked(
          "no state read",
          "The ledger's unread pull",
          [link(41, `acme/hac-unread-${suffix}`)],
          41
        ),
      ];
    }
    case "waiting on you; waiting on agents; nothing waits": {
      const you = await seedOpenAsk({ title: "The ledger's question for the reader" });
      const agents = await seedOpenAsk({ title: "The ledger's question back to the agent" });
      await replyUnder(agents, "reader", "Which offers are still open?");
      expect((await getAsk(agents.askId)).ask.waiting_on).toBe("agent");
      const nothing = await newIssue("The ledger's quiet step");
      return [
        { issueKey: you.issueKey, state: "waiting on you" },
        { issueKey: agents.issueKey, state: "waiting on agents" },
        { issueKey: nothing.key, state: "nothing waits" },
      ];
    }
    case "claimed and running, not running, unresponsive; not claimed": {
      const running = liveSession("hac-claim-running", "Planner (header card)");
      const gone = liveSession("hac-claim-gone", "Reviewer (header card)");
      const silent = liveSession("hac-claim-silent", "Tester (header card)");
      await setLiveSessions([running, gone, silent]);
      const claimed: HeaderStateSeed[] = [];
      for (const [state, session] of [
        ["claimed and running", running],
        ["not running", gone],
        ["unresponsive", silent],
      ] as const) {
        const issue = await newIssue(`The ledger's step claimed by ${session.title}`);
        await claimIssue(issue.key, asSession(session));
        expect((await getIssue(issue.key)).claim, `${issue.key} is claimed`).not.toBeNull();
        claimed.push({ issueKey: issue.key, session, state });
      }
      const free = await newIssue("The ledger's unclaimed step");
      // The reviewer's session ends, and the tester's stops answering while it is still listed.
      await setLiveSessions([running, silent]);
      await setSessionState(silent.session_id, "unresponsive");
      const [first, second, third] = claimed;
      if (first === undefined || second === undefined || third === undefined) {
        throw new Error("the claims are missing");
      }
      let runningState: unknown = null;
      await expect
        .poll(
          async () => {
            runningState = (await getIssue(first.issueKey)).holder_state ?? null;
            return runningState;
          },
          { message: "Dispatch reads the running holder", timeout: 20_000 }
        )
        .not.toBeNull();
      for (const other of [second, third]) {
        await expect
          .poll(async () => (await getIssue(other.issueKey)).holder_state, {
            message: `Dispatch reads ${other.issueKey}'s holder as ${other.state}`,
            timeout: 20_000,
          })
          .not.toBe(runningState);
      }
      return [...claimed, { issueKey: free.key, state: "not claimed" }];
    }
    case "the spec not requested, awaiting, approved, changes requested, changed since": {
      const none = await newIssue("The ledger's unreviewed spec", {
        spec: "# Unreviewed\n\nThe ledger moves first.\n",
      });
      const awaiting = await seedApproval("The ledger's awaited spec");
      const approved = await seedApproval("The ledger's approved spec");
      await review(approved, "Approve");
      const changes = await seedApproval("The ledger's returned spec");
      await review(changes, "Request changes", "The cutover needs its own section.");
      const changed = await seedApproval("The ledger's changed spec");
      await review(changed, "Approve");
      await appendVersion(changed.specId, "The mirror follows a day later.");
      for (const seed of [approved, changes, changed]) {
        expect((await getAsk(seed.askId)).ask.state, `${seed.askId} is answered`).not.toBe("open");
      }
      return [
        { issueKey: none.key, state: "not requested" },
        { issueKey: awaiting.issueKey, state: "awaiting" },
        { issueKey: approved.issueKey, state: "approved" },
        { issueKey: changes.issueKey, state: "changes requested" },
        { issueKey: changed.issueKey, state: "changed since" },
      ];
    }
    case "open; closed, with Reopen as the one act": {
      const open = await newIssue("The ledger's open step");
      const closed = await newIssue("The ledger's finished step");
      await patchIssue(closed.key, { status: "done" });
      expect((await getIssue(closed.key)).status).toBe("done");
      return [
        { issueKey: open.key, state: "open" },
        { issueKey: closed.key, state: "closed" },
      ];
    }
    case "a route that reaches nobody, one whose holder is unresponsive, one whose reach is unknown": {
      const holder = liveSession("hac-route-silent", "Router (header card)");
      const listener = liveSession("hac-route-live", "Listener (header card)");
      await setLiveSessions([holder, listener]);
      await setSessionState(holder.session_id, "unresponsive");
      const routed = async (title: string, route: string) => {
        const issue = await newIssue(title);
        await patchIssue(issue.key, { route });
        return issue.key;
      };
      const nobody = await routed("The ledger's unheld route", "session:hac-route-nobody");
      const silent = await routed("The ledger's silent route", `session:${holder.session_id}`);
      const unknown = await routed("The ledger's unread route", `session:${listener.session_id}`);
      const reads = (issueKey: string, lists: "down" | "ok", status: string) => async () => {
        await setListsState(lists);
        await expectRouteStatus(issueKey, status);
      };
      return [
        { before: reads(nobody, "ok", "no_holder"), issueKey: nobody, state: "reaches nobody" },
        {
          before: reads(silent, "ok", "holder_unresponsive"),
          issueKey: silent,
          state: "holder unresponsive",
        },
        // The listener answers no list, so Dispatch cannot judge any route's reach.
        { before: reads(unknown, "down", "unknown"), issueKey: unknown, state: "reach unknown" },
      ];
    }
    case "a 1,000-character title; 20 labels; 20 blockers; an issue that blocks 20": {
      const long = await newIssue(LONG_TITLE);
      expect(long.title).toHaveLength(1000);
      const labelled = await newIssue("The ledger's labelled step");
      const labels = Array.from({ length: 20 }, (_, index) => `ledger-${index + 1}`);
      await patchIssue(labelled.key, { labels });
      expect((await getIssue(labelled.key)).labels ?? []).toHaveLength(20);
      const linked = await Promise.all(
        Array.from({ length: 40 }, (_, index) => newIssue(`The ledger's linked step ${index + 1}`))
      );
      const blocked = await newIssue("The ledger's step behind twenty");
      await patchIssue(blocked.key, { blocked_by: linked.slice(0, 20).map(({ key }) => key) });
      expect((await getIssue(blocked.key)).blocked_by ?? []).toHaveLength(20);
      const blocker = await newIssue("The ledger's step that holds twenty");
      await Promise.all(
        linked.slice(20).map(({ key }) => patchIssue(key, { blocked_by: [blocker.key] }))
      );
      expect((await getIssue(blocker.key)).blocks).toHaveLength(20);
      return [
        { issueKey: long.key, state: "1,000-character title", title: LONG_TITLE },
        { issueKey: labelled.key, state: "20 labels" },
        { issueKey: blocked.key, state: "20 blockers" },
        { issueKey: blocker.key, state: "blocks 20" },
      ];
    }
  }
}

/** A plan task with an anchored comment on the header issue. Editing its row draws the document,
 *  whose mark opens the comment drawer without changing its default width. */
export async function seedHeaderDocumentComment(
  issueKey: string
): Promise<{ readonly commentId: string; readonly markId: string; readonly nodeId: string }> {
  const quote = "the mirror's copy has caught up";
  const { artifact } = await createIssueArtifact(issueKey, {
    content: `:::plan_task{#t-cutover}\nThe switch waits until ${quote}.\n:::\n`,
    name: "plan.md",
  });
  const comment = await createComment(issueKey, {
    anchor: { artifact: artifact.slug, quote },
    body: "Read the copy's row count before the switch.",
  });
  expect(comment.anchor, "the comment is anchored to its quote of the document").toMatchObject({
    artifact_id: artifact.id,
    orphaned: false,
    quote,
  });
  const markId = comment.anchor?.mark_id;
  if (typeof markId !== "string" || markId === "") {
    throw new Error("the header's document comment has no persisted mark");
  }
  return { commentId: comment.id, markId, nodeId: `${artifact.slug}#b-t-cutover` };
}

// ---------------------------------------------------------------------------
// The seeds of the build rows and of the states with timing (the plan's "The rows of the builds
// and of R1's places" and "The states with timing that this part adds"), beside the kept helpers
// those rows also use.
// ---------------------------------------------------------------------------

/** The root of `seedRootIssue` and what the issue page's sidebar reads of it. */
interface RootLinksSeed {
  /** The issue the root blocks, which its Blocks row names. */
  readonly blocked: string;
  /** The issue that blocks the root. */
  readonly blocker: string;
  readonly issueKey: string;
  /** What All under it counts: the sum of the `subtree_done` and `subtree_total` that the
   *  root's read gives each child. */
  readonly underIt: { readonly done: number; readonly total: number };
}

/** The root of `seedRootIssue` (INFRA-1196's shape) with a blocker and an issue it blocks, for
 *  the build rows of today's sidebar and of the new page and for the Collaborators cases. Its
 *  first child has a child of its own and its second child is done, so All under it counts the
 *  subtree, each child's own included: one of three done, where the root has two children. The
 *  reader and the asking agent each wrote a comment on it, so a person and an agent worked it. */
export async function seedRootWithLinks(): Promise<RootLinksSeed> {
  const root = await seedRootIssue();
  const [first, second] = (await getIssue(root)).children ?? [];
  if (first === undefined || second === undefined) throw new Error(`${root} has no two children`);
  await newIssue("The header's tree line", { parent: first.key });
  await patchIssue(second.key, { status: "done" });
  const blocker = await newIssue("The design research the page waits on");
  const blocked = await newIssue("The release notes that wait for the page");
  await patchIssue(root, { blocked_by: [blocker.key] });
  await patchIssue(blocked.key, { blocked_by: [root] });
  await createComment(root, { body: "The header draft is ready to read." });
  await createComment(root, { body: "The sidebar's groups follow the design's order." }, asker);
  const read = await getIssue(root);
  expect(read.blocked_by ?? [], `${blocker.key} blocks ${root}`).toEqual([blocker.key]);
  expect(read.blocks ?? [], `${root} blocks ${blocked.key}`).toEqual([blocked.key]);
  const underIt = (read.children ?? []).reduce(
    (sum, child) => ({
      done: sum.done + child.subtree_done,
      total: sum.total + child.subtree_total,
    }),
    { done: 0, total: 0 }
  );
  expect(underIt, `everything under ${root}`).toEqual({ done: 1, total: 3 });
  return { blocked: blocked.key, blocker: blocker.key, issueKey: root, underIt };
}

/** An issue whose sidebar draws each unit the design's rule 5 names, in the shapes the pictures
 *  caught breaking (`sidebar-1196-new-1440x900-whole-2.png`, `issue-481-today-1440x900.png`). */
interface SidebarUnitsSeed {
  /** The issue the sidebar is read on. */
  readonly issueKey: string;
  /** The issue it waits on, whose title is long enough to wrap in the sidebar's column. */
  readonly blocker: { readonly key: string; readonly title: string };
  /** Its parent, with a status of its own and a title the row draws beside the key. */
  readonly parent: { readonly key: string; readonly title: string };
  /** The pull request's repository and number, as the sidebar's Code group names them. */
  readonly pull: { readonly number: number; readonly repository: string };
}

/** An issue with a parent, a blocker and a pull request, for the units of the sidebar: the
 *  Parent row drew a bare key with no mark and no title, a blocker's key broke inside itself
 *  ("INFRA-" over "4869") and the pull request's number broke after its "#"
 *  (`issue-481-today-1440x900.png`, `sidebar-1196-new-1440x900-whole-2.png`; the triage's
 *  items 25 and 38). Every title here is long, so each wraps in the sidebar's column at every
 *  width this part reads. The repository's name is 41 letters and digits with no hyphen to break
 *  at, too long for the column, so the repository gives way inside its name and only the
 *  number's own run keeps "#2813" whole. No fake GitHub stands behind the link, as none stood
 *  behind the picture's: the repository and the number are the address's own, which the page
 *  draws before any read. */
export async function seedSidebarUnits(): Promise<SidebarUnitsSeed> {
  const parent = await newIssue(
    "The ledger's move to the new region, with the mirror's copy and the cutover night"
  );
  await patchIssue(parent.key, { status: "in_progress" });
  const issue = await newIssue("The cutover night's own run book", { parent: parent.key });
  const blocker = await newIssue(
    "The design research the page waits on, read end to end before the cutover"
  );
  const repository = `cybermonklabs/hacledger${crypto.randomUUID().replaceAll("-", "")}`;
  const number = 2813;
  await patchIssue(issue.key, {
    blocked_by: [blocker.key],
    external_links: [{ kind: "github_pr", url: `https://github.com/${repository}/pull/${number}` }],
  });
  const read = await getIssue(issue.key);
  expect(read.parent, `${issue.key} stands under ${parent.key}`).toBe(parent.key);
  expect(read.blocked_by ?? [], `${blocker.key} blocks ${issue.key}`).toEqual([blocker.key]);
  expect(read.external_links ?? [], `${issue.key} names its pull request`).toHaveLength(1);
  return {
    blocker: { key: blocker.key, title: blocker.title },
    issueKey: issue.key,
    parent: { key: parent.key, title: parent.title },
    pull: { number, repository },
  };
}

/** The steps of `seedLongApproval`'s spec, one paragraph each, which the document draws on one
 *  line: at 40 steps and a 900 px screen its document runs past the screen, so what the pane
 *  draws after it starts below the screen. */
function drainSteps(count: number): string {
  return Array.from(
    { length: count },
    (_, index) => `Step ${index + 1}: the queue drains shard ${index + 1}.`
  ).join("\n\n");
}

/** The steps of a spec whose document is drawn over 100,000 px tall at 1440 px, the length
 *  PreviewSmoke read on a real request (106,972 px; Verification v29 row 18). The editor draws
 *  a one-line paragraph about 40 px tall, so these steps leave room over that 100,000 px. */
export const TALL_DOCUMENT_STEPS = 3000;

/** An approval request of a long spec, shaped as INFRA-6366's (the design's 9.6 and 17.3): the
 *  spec of `steps` drain steps approved at version 1 by the reader, then written again up to
 *  version `versions`, each version adding one line at its end, and one request of its latest
 *  version with `replies` replies under it. The pane's pinned foot reads it with replies and
 *  with none, its version control at version 3, and row 18 at `TALL_DOCUMENT_STEPS`. */
export async function seedLongApproval({
  replies = 0,
  steps = 40,
  versions = 2,
}: {
  replies?: number;
  steps?: number;
  versions?: number;
} = {}): Promise<OpenAskSeed & { specId: string }> {
  const issue = await newIssue("The queue's drain steps, one shard at a time", {
    spec: `# Drain steps\n\n${drainSteps(steps)}\n`,
  });
  await patchIssue(issue.key, { priority: 1 });
  const spec = issue.primary_artifact_id;
  const first = withOpenedAsk(await requestApproval(spec, { summary: "The drain steps." }, asker));
  await answerAsk(first.ask.id, { expected_edited_at: null, selected: ["Approve"] });
  for (let version = 2; version <= versions; version += 1) {
    await appendVersion(
      spec,
      `Version ${version}: the replica waits ${version} hours after the drain.`,
      `v${version}`
    );
  }
  const opened = withOpenedAsk(
    await requestApproval(spec, { summary: "The drain steps, written again." }, asker)
  );
  await writeReplies(issue.key, opened.ask.id, replies, (n) => `Reply ${n} on the drain steps.`);
  expect(opened.ask.kind).toBe("approval");
  expect(opened.version).toBe(versions);
  expect(opened.ask.approval?.approved).toMatchObject({
    by: { id: "alice", kind: "user" },
    version: 1,
  });
  await expectWaitsOnReader(opened.ask.id);
  return { askId: opened.ask.id, issueKey: issue.key, specId: spec };
}

/** An issue with no parent, and the issue a case makes its parent through the header's "⋯" (the
 *  cases of Set the parent). */
export async function seedIssueAndParent(): Promise<{
  issueKey: string;
  parent: { key: string; title: string };
}> {
  const parent = await newIssue("The ledger's move to the new region");
  const issue = await newIssue("The ledger's cutover night");
  expect((await getIssue(issue.key)).parent, `${issue.key} has no parent`).toBeNull();
  return { issueKey: issue.key, parent: { key: parent.key, title: parent.title } };
}

/** A reply thread and an agent message thread in the reader's Inbox, which row 19 reads in the
 *  Inbox's reading pane and in its reading view: a comment thread the reader wrote on an issue
 *  and the session answered, and a one-off message the reader sent a live session that answered
 *  it. Both are seeded through `e2e/inbox-threads.ts`, where every spec's thread rows are
 *  seeded, so what a Reply row and an Agent row are is written once. */
interface ThreadRowsSeed {
  /** The agent message thread: the `?item=` of its row, and the message the reader sent, which
   *  is the first message its conversation holds. */
  agent: { first: string; rowId: string };
  issueKey: string;
  /** The reply thread: the `?item=` of its row, the comment the reader wrote, which is the first
   *  message its thread holds, and the title of the session that answered it. */
  reply: { first: string; name: string; rowId: string };
}

/** The title of the session that answers the reader's comment: too long for the phone row's
 *  line one beside the issue's key at 390 px, so the row cuts it (`readCutAgentName`). The
 *  compact row (spec R9) leaves a short title such as `THREAD_SESSION`'s whole. */
const LONG_REPLIER_TITLE = "Release coordinator of the mirror's nightly window";

export async function seedThreadRows(): Promise<ThreadRowsSeed> {
  const replier = liveSession("hac-reply-long-title", LONG_REPLIER_TITLE);
  await setLiveSessions([THREAD_SESSION, replier]);
  const issue = await newIssue("The mirror's nightly window over the ledger");
  const root = "The mirror's window moved an hour later last night, and nobody said why.";
  const threadId = await seedCommentThread(
    issue.key,
    root,
    "The window moves back once the ledger's cap is read.",
    replier
  );
  const sent = "Take the mirror's window back to its old hour tonight.";
  const messageId = await seedAgentThread({
    body: sent,
    replies: ["The window is back at 02:00 from tonight."],
  });
  return {
    agent: { first: sent, rowId: agentRowId(messageId) },
    issueKey: issue.key,
    reply: { first: root, name: replier.title, rowId: replyRowId(threadId) },
  };
}

/** The three options of `seedAnsweredOptions`, each with a description of two sentences: row 20
 *  reads every word of each description in the answered question's record. */
export const DESCRIBED_OPTIONS = [
  {
    description:
      "The limiter is configuration alone, so it ships this week. It refuses a normal call while a high one is still being served.",
    label: "The limiter alone",
  },
  {
    description:
      "The weaker model serves the next call of a chain instead of refusing it. That move needs a change to the fork, written to be upstreamed.",
    label: "The weaker-model move alone",
  },
  {
    description:
      "The limiter ships this week and the weaker-model move follows it. The two together cost two weeks of the fork's own work.",
    label: "The limiter now, the move after it",
  },
] as const;

/** An answered question whose three options each carry a description of two sentences
 *  (`DESCRIBED_OPTIONS`): the reader picked the second, and row 20 reads the record it left.
 *  Settled, it leaves the Inbox's questions and comes back to her as her Reply row
 *  (`settledAsk`), whose body is the ask's own card, so row 20 opens it there at every width. */
export async function seedAnsweredOptions(): Promise<
  OpenAskSeed & { picked: string; rowId: string }
> {
  const issue = await newIssue("The gateway's limiter and its weaker-model move");
  await patchIssue(issue.key, { priority: 1, status: "backlog" });
  const ask = await createAsk(
    issue.key,
    {
      options: DESCRIBED_OPTIONS.map((option) => ({ ...option })),
      question: "Which of the gateway's two moves ships first?",
      urgency: "high",
    },
    asker
  );
  const picked = DESCRIBED_OPTIONS[1].label;
  await settledAsk({ askId: ask.id, issueKey: issue.key }, (seed) =>
    answerAsk(seed.askId, { expected_edited_at: null, selected: [picked] })
  );
  const read = (await getAsk(ask.id)).ask;
  expect(
    (read.options ?? []).map((option) => option.description),
    "the server holds each option's description"
  ).toEqual(DESCRIBED_OPTIONS.map((option) => option.description));
  expect(read.answer?.selected, "the reader picked the second option").toEqual([picked]);
  return { askId: ask.id, issueKey: issue.key, picked, rowId: replyRowId(ask.id) };
}

/** Two Legion roles' session titles, each 60 characters long and holding an issue key, as a
 *  role's title does: the names c-fixes row 25 reads in the chips that name an agent, where a
 *  name that wrapped broke inside a word and inside the key (INFRA-6757's acceptance,
 *  dispatch://INFRA-6757/comment/3e696175-fcd3-4e44-9bab-6c25fcd75499). */
export const AGENT_TITLES = {
  /** Who asked the question the reader asked back on, and who that question now waits on. */
  askedBack: "Legion reviewer HAC-1196: the header and the ask card, reads",
  /** Who asked the question that waits on the reader. */
  open: "Legion planner HAC-1196: the header and the ask cards, drawn",
} as const;

interface NamedAgentsSeed {
  /** The question the reader asked back on, which waits on the agent that asked it: its card
   *  names that agent twice - in its byline, as who asked, and under its thread, as who it
   *  waits on. */
  askedBackAskId: string;
  issueKey: string;
  /** The question that waits on the reader, asked by the other agent. */
  openAskId: string;
}

/**
 * One issue with two open questions, each asked by an agent whose session title is 60
 * characters long and holds an issue key (`AGENT_TITLES`): one the reader has asked back on,
 * which waits on the agent that asked it, and one that waits on the reader. Both stand on one
 * issue, so one page draws both cards, and every chip of a card that names an agent names one
 * of these two titles (c-fixes row 25).
 */
export async function seedNamedAgents(): Promise<NamedAgentsSeed> {
  const sessions = {
    askedBack: liveSession("hac-named-reviewer", AGENT_TITLES.askedBack),
    open: liveSession("hac-named-planner", AGENT_TITLES.open),
  };
  for (const title of Object.values(AGENT_TITLES)) {
    expect(title.length, `"${title}" is 60 characters long`).toBe(60);
  }
  await setLiveSessions([sessions.askedBack, sessions.open]);
  const issue = await newIssue("Read each agent's name in the cards of the ledger's questions");
  await patchIssue(issue.key, { priority: 1, status: "backlog" });
  const askedBy = async (session: FakeSession, question: string): Promise<string> => {
    const ask = await createAsk(
      issue.key,
      { options: OPTION_INPUTS, question, urgency: "high" },
      asSession(session)
    );
    return ask.id;
  };
  const askedBackAskId = await askedBy(
    sessions.askedBack,
    "Does the cap hold through the quarter, or does the mirror move first?"
  );
  const openAskId = await askedBy(sessions.open, QUESTION);
  await expectWaitsOnReader(openAskId);
  // The reader's question back hands the turn to the agent that asked, which is what puts that
  // agent's name in the card's turn, under its thread (`inbox/ask-turn.ts`).
  await createComment(issue.key, {
    ask_id: askedBackAskId,
    body: "Which of the vendor's offers is still open?",
  });
  expect(
    (await getAsk(askedBackAskId)).ask.waiting_on,
    "the ask-back hands the turn to the agent"
  ).toBe("agent");
  return { askedBackAskId, issueKey: issue.key, openAskId };
}

/** A code block's one line, wider than any phone screen: 200 digits with no space in them, so
 *  nothing wraps it and the block pans sideways inside its own box (the layout rules' point 4,
 *  `web/src/AGENTS.md`). */
const WIDE_CODE_LINE = `legion-ledger replay --mirror=eastern --window=${"0123456789".repeat(20)}`;

/** A reading table of six columns, every cell one word of a name, a column and 50 digits with
 *  no space and no hyphen in it: nothing wraps a cell, so the table holds over 2,000 px across
 *  at the card's type and pans sideways inside its own box at every width the row reads, as the
 *  code block does (`.dispatch-markdown table`, `web/src/styles.css`). A pan of a screen's width
 *  never reaches its far edge, so no pan inside it overscrolls. */
function wideTable(name: string): string {
  const columns = ["window", "opened", "closed", "drift", "cap", "replay"];
  const line = (cells: readonly string[]) => `| ${cells.join(" | ")} |`;
  return [
    line(columns),
    line(columns.map(() => "---")),
    ...[1, 2, 3].map((reading) =>
      line(columns.map((column) => `${name}_${column}_${reading}_${"0123456789".repeat(5)}`))
    ),
  ].join("\n");
}

/** What one of the five swiped items asks: twenty readings, so the opened item is taller than
 *  the screen at both widths the row reads and a scroll of the reader's moves it; and, for the
 *  one item that holds them, a code block and a table, each wider than the screen, at the foot,
 *  below the fold, so a swipe across the middle of the screen lands on the question's words on
 *  every item. */
function swipeQuestion(name: string, wide: boolean): string {
  const parts = [`Do we replay the ${name} mirror now, or wait for the freeze?`];
  for (let reading = 1; reading <= 20; reading += 1) {
    parts.push(
      `Reading ${reading} of the ${name} window: the drift held through the night, and the ledger's cap stood where the last freeze left it.`
    );
  }
  if (wide) parts.push(["```sh", WIDE_CODE_LINE, "```"].join("\n"), wideTable(name));
  return parts.join("\n\n");
}

interface SwipeItemsSeed {
  /** The five questions, in the order they were seeded. */
  readonly asks: readonly OpenAskSeed[];
  /** The one whose question ends in a code block and a table, each wider than the screen. */
  readonly wide: OpenAskSeed;
  /** The two Reply rows of the list, in the order they were seeded: the kind of item the owner
   *  had open when a swipe to the right took him out of it (c-swipe v46). A thread is marked
   *  read as the reader opens it, and the read drops it from the unread state of
   *  `GET /api/v1/me/replies`, which no open question does. */
  readonly replies: readonly string[];
}

/** Five open questions, each taller than a phone's screen and one of them holding a code block
 *  and a table, each wider than it, and the reader's own reply thread: the Inbox a reader swipes
 *  through on a phone and at the middle widths (c-swipe). */
export async function seedSwipeItems(): Promise<SwipeItemsSeed> {
  const names = ["eastern", "northern", "western", "southern", "coastal"];
  const asks: OpenAskSeed[] = [];
  for (const [index, name] of names.entries()) {
    const holdsWideBlocks = index === 2;
    asks.push(
      await seedOpenAsk({
        question: swipeQuestion(name, holdsWideBlocks),
        title: `Hold the ${name} ledger's cost under its monthly cap`,
      })
    );
  }
  const [first, , wide] = asks;
  if (wide === undefined || first === undefined) {
    throw new Error("the five swiped items were not seeded");
  }
  const replies: string[] = [];
  const threads = [
    {
      answer: "The window moves back once the ledger's cap is read.",
      root: "The mirror's window moved an hour later last night, and nobody said why.",
    },
    {
      answer: "The wait is back under the cap from tonight.",
      root: "The replica waited three hours after the drain, against the two the cap allows.",
    },
  ];
  for (const [index, words] of threads.entries()) {
    const thread = await seedCommentThread(
      first.issueKey,
      `${words.root} (${index + 1})`,
      words.answer
    );
    replies.push(replyRowId(thread));
  }
  return { asks, replies, wide };
}

/** The table of the CRC-32 that checks each chunk of a PNG (the PNG specification's sample
 *  code), built once for every picture. */
const CRC_TABLE = Array.from({ length: 256 }, (_, index) => {
  let value = index;
  for (let bit = 0; bit < 8; bit += 1)
    value = value & 1 ? 0xed_b8_83_20 ^ (value >>> 1) : value >>> 1;
  return value >>> 0;
});

/** A PNG of `width` by `height`, grey and uncompressed-in-the-zlib-sense, built here because a
 *  picture whose size is its own is the only one that can move a document when it lands: the
 *  1 by 1 picture the rest of the suite sends grows a column by a pixel. Greyscale, 8 bits a
 *  sample (colour type 0), one zero-filtered row a line, which deflates to a few hundred
 *  bytes whatever the size. */
function pngOf(width: number, height: number): Uint8Array<ArrayBuffer> {
  const crc = (bytes: Uint8Array): number => {
    let value = 0xff_ff_ff_ff;
    for (const byte of bytes) value = (CRC_TABLE[(value ^ byte) & 0xff] ?? 0) ^ (value >>> 8);
    return (value ^ 0xff_ff_ff_ff) >>> 0;
  };
  const chunk = (name: string, body: Uint8Array): Buffer => {
    const typed = Buffer.concat([Buffer.from(name, "ascii"), body]);
    const length = Buffer.alloc(4);
    length.writeUInt32BE(body.length);
    const check = Buffer.alloc(4);
    check.writeUInt32BE(crc(typed));
    return Buffer.concat([length, typed, check]);
  };
  const header = Buffer.alloc(13);
  header.writeUInt32BE(width, 0);
  header.writeUInt32BE(height, 4);
  header[8] = 8;
  header[9] = 0;
  const raw = Buffer.alloc(height * (width + 1));
  return new Uint8Array(
    Buffer.concat([
      Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
      chunk("IHDR", header),
      chunk("IDAT", deflateSync(raw)),
      chunk("IEND", Buffer.alloc(0)),
    ])
  );
}

/** The three pictures the long document holds, each at a size of its own, as a real spec's
 *  screenshots are: wider than the column at 1440 px, and taller than it is wide. */
const DOCUMENT_PICTURES = [
  { height: 760, name: "drain-window.png", width: 1240 },
  { height: 520, name: "replica-lag.png", width: 900 },
  { height: 1180, name: "shard-map.png", width: 820 },
] as const;

/** The title of the issue the long document's references name, long enough that its drawn name
 *  - the key, then the title - is far wider than the key the document holds for it, which is
 *  how a reference whose read lands late moves everything under it. */
const CITED_TITLE =
  "The mirror's move to the new region, shard by shard, with every freeze held under its cap";

/** What a section's references name: the issue the step sits under, the comment that decided
 *  it, and the document it is written against, as a real spec names them. */
interface DocumentReferences {
  readonly comment: string;
  readonly document: string;
  readonly issueKey: string;
}

/** One section of the long document: prose, the references the step rests on, the formula that
 *  bounds it and the command that runs it. A section is about 2,000 px tall at 1440 px, so
 *  `LONG_DOCUMENT_SECTIONS` of them make a document of the order the owner reads (INFRA-481's,
 *  85,156 px at 1440).  */
function documentSection(
  index: number,
  picture: string | undefined,
  cited: DocumentReferences
): string {
  const parts = [
    `## Step ${index}: the ${index % 2 === 0 ? "eastern" : "northern"} shard drains`,
    `The drain of shard ${index} holds the ledger's cap through the night, and the replica waits ${index % 7} hours after it. The mirror is read twice: once as the drain begins and once as the freeze lands, and the two readings are compared against the cap the project set.`,
    `Step ${index} sits under ${cited.issueKey}, after the window ${cited.issueKey} holds, and was decided in ${cited.comment}, against ${cited.document}; ${cited.issueKey} says what the freeze costs.`,
    `The cost of step ${index} is bounded by the formula c(${index}) = (${index} x 4 + 7) / 12, which is the share of the window the shard takes, and by the one before it: c(${index}) <= c(${index - 1}) + 1.`,
    ["```sh", `legion-ledger drain --shard=${index} --window=02:00-04:00 --cap=12000`, "```"].join(
      "\n"
    ),
  ];
  if (picture !== undefined) parts.push(`![${picture.split("/").pop()}](${picture})`);
  return parts.join("\n\n");
}

/** How many times the wrapping run writes the address: no column the row reads holds this many
 *  of them on one line, whatever its width, so a line of that paragraph begins with one. */
const WRAPPING_ADDRESSES = 8;

/** The name of the project document the wrapping run cites, with no hyphen in it: a hyphen is
 *  a line's break opportunity, so an address holding one is broken across two lines wherever
 *  the room on a line is larger than its first piece, and it then begins no line at all. A
 *  comment's address carries the hyphens of its id and an issue's the hyphen of its key, so
 *  the run cites a document of the project, whose address is `dispatch://HAC/artifact/<name>`
 *  and holds none (row 26, read at 1022 px: every address of the run was broken after a
 *  hyphen of its id and the row's reach failed, `logs/infra-6758-e2e-t6-diag-tgpvg.log`). */
const WRAPPING_DOCUMENT = "mirrorwindowreadings.md";

/** Writes the project document `WRAPPING_DOCUMENT` and gives its `dispatch://` address. */
async function wrappingDocumentReference(): Promise<string> {
  const readings = await createProjectDocument(await project(), {
    content: "# The mirror's window\n\nEvery reading the drain was decided on.\n",
    name: WRAPPING_DOCUMENT,
  });
  return `dispatch://${await project()}/artifact/${readings.artifact.slug}`;
}

/**
 * A section whose one paragraph writes the same long `dispatch://` address over and over, with
 * a comma and a space between them. The address is one word with no break in it, and a comma
 * stays with the address before it, so every line break of that paragraph falls right before an
 * address: the words before it end at the line above, and the address stands at the start of
 * the next line while the title's own static place is where those words ended. A title left at
 * that place stands past the pane's edge and widens its scroller
 * (dispatch://INFRA-6758/comment/97381ee6-f55a-4ab6-a83d-38ef3baaa775; c-fixes row 26). Eight
 * of them reach the wrap at every width the row reads, where a run of sentences of different
 * lengths only reaches it at some of them.
 */
function wrappingReferences(address: string): string {
  const readings = Array.from({ length: WRAPPING_ADDRESSES }, () => address).join(", ");
  return [
    "## The readings the drain was decided on",
    `The drain was decided in these readings, in the order they were taken: ${readings}, and the cap held through every one of them.`,
  ].join("\n\n");
}

/** How many sections the long document holds, and which of them draw a picture: the first
 *  section, which stands on the reader's first screen at every width and whose picture the
 *  browser therefore loads, and two further down, which it loads as the reader reaches them. */
const LONG_DOCUMENT_SECTIONS = 120;
const PICTURE_SECTIONS: readonly number[] = [1, 4, 8];

interface LongDocumentSeed extends OpenAskSeed {
  /** What the document's references name: the issue, the comment and the document each
   *  section cites. */
  readonly cited: DocumentReferences;
  /** The document the request covers. */
  readonly specId: string;
  /** Each picture the document draws, by the reference its markdown names. */
  readonly pictures: readonly string[];
}

/**
 * An approval request of a long document shaped as a real one, copied as INFRA-481's
 * `1a3f2c2a` is (`preview-load.ts` writes a copy's documents as their markdown and uploads its
 * pictures as artifacts of the issue, and its approval request over the version that markdown
 * made): `LONG_DOCUMENT_SECTIONS` sections of prose, each with a formula in its words and a
 * code block under it, three pictures of their own sizes among them, approved at version 1 and
 * then written again, with the request over the new version and two replies under it.
 *
 * The parts that draw late are the pictures and the references: a picture lands after the
 * document is drawn and the document grows by what it then takes unless the page gave it its
 * height first, and a reference's title lands with its own read and is drawn in place of the
 * words the document holds, which reflows every paragraph holding one unless the reference
 * keeps its box (c-fixes row 26; the fault INFRA-1196's architect read at 1440, 1022 and
 * 390 px, dispatch://INFRA-6758/comment/b33d8bfe-1490-4b89-ae77-d958102e50c8, fault 3).
 */
export async function seedLongRealDocument(): Promise<LongDocumentSeed> {
  const issue = await newIssue("The queue's drain, shard by shard, through the freeze", {
    spec: "# The drain\n\nThe first version, before the pictures and the steps.\n",
  });
  await patchIssue(issue.key, { priority: 1 });
  const spec = issue.primary_artifact_id;
  const pictures: string[] = [];
  for (const picture of DOCUMENT_PICTURES) {
    const uploaded = await uploadIssueFile(issue.key, {
      bytes: pngOf(picture.width, picture.height),
      contentType: "image/png",
      name: picture.name,
    });
    pictures.push(`dispatch://${issue.key}/artifact/${uploaded.artifact.slug}@v1`);
  }
  // What every section cites, as a real spec cites: an issue whose title is far longer than
  // its key, a comment on it, and a document of it. Three references, written in all 120
  // sections and read once each (`document-references.tsx` reads each distinct one once).
  const under = await newIssue(CITED_TITLE);
  const decided = await createComment(
    under.key,
    { body: "The drain holds the cap, shard by shard, and the freeze moves with it." },
    asker
  );
  const design = await createIssueArtifact(under.key, {
    content: "# The mirror's design\n\nHow the mirror holds its cap through a freeze.\n",
    name: "mirror-design.md",
  });
  const cited: DocumentReferences = {
    comment: `dispatch://${under.key}/comment/${decided.id}`,
    document: `dispatch://${under.key}/artifact/${design.artifact.slug}`,
    issueKey: under.key,
  };
  const sections = Array.from({ length: LONG_DOCUMENT_SECTIONS }, (_, index) =>
    documentSection(index + 1, pictures[PICTURE_SECTIONS.indexOf(index + 1)], cited)
  );
  // The run that reaches the wrap stands after the first section, on the reader's first
  // screens at every width, where its titles are drawn with the document's first frame.
  sections.splice(1, 0, wrappingReferences(await wrappingDocumentReference()));
  await appendVersion(spec, sections.join("\n\n"));
  const first = withOpenedAsk(await requestApproval(spec, { summary: "The drain." }, asker));
  await answerAsk(first.ask.id, { expected_edited_at: null, selected: ["Approve"] });
  await appendVersion(spec, "The freeze moves an hour later from tonight.", "v3");
  const opened = withOpenedAsk(
    await requestApproval(spec, { summary: "The drain, written again." }, asker)
  );
  await writeReplies(issue.key, opened.ask.id, 2, (n) => `Reply ${n} on the drain's steps.`);
  expect(opened.ask.kind).toBe("approval");
  expect(opened.ask.approval?.approved).toMatchObject({ by: { id: "alice", kind: "user" } });
  await expectWaitsOnReader(opened.ask.id);
  return { askId: opened.ask.id, cited, issueKey: issue.key, pictures, specId: spec };
}

/** A parent title of 200 characters, the length INFRA-1196's architect read the fault at: a
 *  copied issue's placeholder title is this long, and real parents carry long titles too
 *  (dispatch://INFRA-6758/comment/b33d8bfe-1490-4b89-ae77-d958102e50c8, fault 4). */
const LONG_PARENT_TITLE =
  "The ledger's move to the new region, shard by shard, with the mirror held at its cap through every freeze "
    .repeat(3)
    .slice(0, 199)
    .concat("X");

/** An issue whose parent's title is 200 characters long, which row 28 reads in the breadcrumb of
 *  the new page. */
export async function seedLongParentTitle(): Promise<{
  issueKey: string;
  parent: { key: string; title: string };
}> {
  const parent = await newIssue(LONG_PARENT_TITLE);
  const issue = await newIssue("The ledger's cutover night", { parent: parent.key });
  expect((await getIssue(issue.key)).parent, `${issue.key} sits under ${parent.key}`).toBe(
    parent.key
  );
  return { issueKey: issue.key, parent: { key: parent.key, title: parent.title } };
}

/** An issue whose own title is 200 characters long, under a parent, which the band that stays
 *  once the header has scrolled away draws cut on one line (row 64). */
export async function seedLongIssueTitle(): Promise<{
  issueKey: string;
  parent: string;
  title: string;
}> {
  const parent = await newIssue("The ledger's cutover, the tree above it");
  const issue = await newIssue(LONG_PARENT_TITLE, { parent: parent.key });
  expect(issue.title.length, "the issue's own title is 200 characters long").toBe(200);
  return { issueKey: issue.key, parent: parent.key, title: issue.title };
}

/** Makes the project whose key is as wide as the pictures' - "HEADERS-1" against a key such as
 *  "ABCDE-123", nine characters each - and gives its key. */
async function headersProject(): Promise<string> {
  await createProject({ key: "HEADERS", name: "The header's own widths" });
  return "HEADERS";
}

/** An issue under a parent in a project whose key is as wide as the pictures' - "HEADERS-1"
 *  against "INFRA-222", nine characters each - so the phone's crumb row holds what the
 *  pictures held: the seed project's own "HAC-12" is four characters narrower, and the row
 *  read it as fitting where "INFRA-222 › INFRA-481" did not
 *  (`header-481-new-390x844-whole-1.png`; row 45). */
export async function seedWideKeyParent(): Promise<{
  issueKey: string;
  parent: { key: string; title: string };
}> {
  const key = await headersProject();
  const parent = await createIssue({ force: true, project: key, title: LONG_PARENT_TITLE });
  const issue = await createIssue({
    force: true,
    parent: parent.key,
    project: key,
    title: "The ledger's cutover night, read on a phone",
  });
  expect(parent.key.length, `${parent.key} is as wide as INFRA-222`).toBeGreaterThanOrEqual(9);
  return { issueKey: issue.key, parent: { key: parent.key, title: parent.title } };
}

/** The document name the phone strip's pill is as wide as, read off
 *  `menu-reading-view-more-390x844-menu.png`: the strip drew "Map-ci-scripts-docs v1" and left
 *  the open item's issue about 55 px, where its key, its title and its mark each wrapped onto a
 *  line of their own (the triage's item 3). */
const WIDE_STRIP_DOCUMENT = "map-ci-scripts-docs.md";

/** An approval request as the phone's strip draws the worst of them, which is the item the
 *  pictures read: a project whose key is as wide as theirs ("HEADERS-1" against "INFRA-6758"),
 *  an issue with a long title and a P1 priority, and a document whose name fills the strip's
 *  pill. Row 69 reads the strip's issue and the card's head on it at 390 px. */
export async function seedWideStripApproval(): Promise<{
  askId: string;
  document: string;
  issueKey: string;
}> {
  const issue = await createIssue({
    force: true,
    project: await headersProject(),
    title: "Phase 0 inventory: CI, scripts, docs, deploy and root files",
  });
  await patchIssue(issue.key, { priority: 1 });
  const mapped = await createIssueArtifact(issue.key, {
    content: "# The map\n\nLane: MapCiScriptsDocs. A factual map, not a redesign.\n",
    name: WIDE_STRIP_DOCUMENT,
  });
  const opened = withOpenedAsk(
    await requestApproval(mapped.artifact.id, { summary: "The map, read once." }, asker)
  );
  await expectWaitsOnReader(opened.ask.id);
  return { askId: opened.ask.id, document: WIDE_STRIP_DOCUMENT, issueKey: issue.key };
}

/** Row 29's Inbox: five open questions, each one short line, so the list of them needs no scroll
 *  at any width the row reads and a key that moves the reader never has to scroll to show where
 *  they went. */
export async function seedFiveItems(): Promise<readonly OpenAskSeed[]> {
  const regions = ["eastern", "northern", "western", "southern", "coastal"];
  const asks: OpenAskSeed[] = [];
  // One at a time: the first makes the project the rest are written into.
  for (const region of regions) {
    asks.push(
      await seedOpenAsk({
        question: `Does the ${region} ledger hold under its cap this month?`,
        title: `Hold the ${region} ledger's cost under its cap`,
      })
    );
  }
  return asks;
}

/** What row 31 reads: one Inbox row of each kind `list-row.ts` lists, by the id the list draws
 *  it under, and what that row is called in a reading. */
interface RowKindsSeed {
  /** The rows, in no order: the list's own order is read off the page. */
  readonly rows: readonly { readonly id: string; readonly kind: string }[];
}

/** One Inbox row of each kind `list-row.ts` lists - a question, a decision block's question, an
 *  approval request, a question on a document, a reply thread and an agent message - each with a
 *  long title and a long text, as c-phone-row's seed shapes them
 *  (`e2e/inbox-layout-widths.e2e.ts`). Row 31 reads each row's height against `main`'s row of
 *  the same item, so every item is one the two builds list alike. */
export async function seedRowKinds(): Promise<RowKindsSeed> {
  await setLiveSessions([THREAD_SESSION]);
  const long = (subject: string) =>
    `${subject}: the mirror replays the ledger twice before it is trusted, the clocks of the two drift by a few seconds an hour, and the audit reads both before it signs the window off.`;
  const question = await newIssue(
    "Lease handover for the eastern mirror region before the audit window closes"
  );
  const asked = await createAsk(question.key, { question: long("Can the lease move now") }, asker);
  await newIssue(
    "Rollout order for the ledger and the mirror across the three regions this quarter",
    {
      spec: [
        "# Rollout order",
        "",
        ':::ask{#rollout-order urgency="med" multiple="false" state="open"}',
        long("Which service moves first"),
        "",
        "- Ledger first",
        "- Mirror first",
        ":::",
        "",
      ].join("\n"),
    }
  );
  const gated = await newIssue(
    "Replay window for the mirror while the backlog clears after the regional move",
    { spec: "# Replay window\n\nThe mirror replays the last hour.\n" }
  );
  const approval = withOpenedAsk(
    await requestApproval(
      gated.primary_artifact_id,
      { summary: long("The replay window draft") },
      asker
    )
  );
  const runbook = await createProjectDocument(await project(), {
    content: "# Runbook\n\nRestart, reseed, reopen.\n",
    name: "Runbook",
  });
  const onDocument = await createArtifactAsk(
    runbook.artifact.id,
    { question: long("Does the runbook keep the old restart order") },
    asker
  );
  const replied = await newIssue(
    "Audit clock for the nightly replay of the ledger and the mirror in every region"
  );
  const thread = await seedCommentThread(
    replied.key,
    "Please fix the flaky clock test before the freeze.",
    long("Done, the clock test is green")
  );
  const message = await seedAgentThread({
    body: "What is the rollout status?",
    replies: [long("Green")],
  });
  // A decision block reaches the Inbox once the server has indexed the spec that holds it.
  let block: InboxRow | undefined;
  await expect
    .poll(async () => {
      block = (await getInbox()).find((ask) => ask.block_id === "rollout-order");
      return block !== undefined;
    })
    .toBe(true);
  if (block === undefined) throw new Error("the decision block's question is not in the Inbox");
  return {
    rows: [
      { id: asked.id, kind: "a question" },
      { id: block.id, kind: "a decision block's question" },
      { id: approval.ask.id, kind: "an approval request" },
      { id: onDocument.id, kind: "a question on a document" },
      { id: replyRowId(thread), kind: "a reply thread" },
      { id: agentRowId(message), kind: "an agent message" },
    ],
  };
}

/** What row 62 reads: row 31's six rows (`seedRowKinds`), and two rows on one issue of their own
 *  whose texts are a few words each. */
interface PhoneRowColumnsSeed extends RowKindsSeed {
  /** The key of the issue the two short rows stand on, which the list draws on both of them. */
  readonly repeatedKey: string;
  /** The two short rows, by the id the list draws each under, and the text each draws whole. */
  readonly short: readonly { readonly id: string; readonly text: string }[];
}

/** Row 31's rows (`seedRowKinds`), unchanged, and two more rows on one new issue: a three-word
 *  question by the asking session and a comment thread whose newest reply, by `THREAD_SESSION`,
 *  is one word. Row 62 reads ages after these short texts as well as after row 31's long ones,
 *  and reads the new issue's key on two rows, a question and a thread, under writers' names of
 *  different lengths. */
export async function seedPhoneRowColumns(): Promise<PhoneRowColumnsSeed> {
  const kinds = await seedRowKinds();
  const issue = await newIssue("Sign-off for the mirror's nightly window after the cutover");
  const question = "Ship it tonight?";
  const asked = await createAsk(issue.key, { question }, asker);
  const reply = "Green";
  const thread = await seedCommentThread(issue.key, "Is the mirror's replay done?", reply);
  return {
    ...kinds,
    repeatedKey: issue.key,
    short: [
      { id: asked.id, text: question },
      { id: replyRowId(thread), text: reply },
    ],
  };
}

/** What row 30 hovers: one open question whose own row names its issue, and whose question names
 *  a reference of each kind the reading pane draws. */
interface HoverRefsSeed {
  readonly askId: string;
  /** The issue the ask stands on, which its Inbox row draws the key of. */
  readonly issueKey: string;
  /** Each reference of the question, by the kind a reading names it. */
  readonly references: readonly { readonly address: string; readonly kind: string }[];
}

/** An open question whose text holds a reference of each kind - an issue, a comment, a document
 *  and an agent - so one hover of each is read in the Inbox's reading pane, beside the issue key
 *  the question's own row draws. The issue the references name carries a title, a spec, a
 *  priority and labels, so its card has parts to lay out. */
export async function seedHoverRefs(): Promise<HoverRefsSeed> {
  const target = await newIssue(
    "Replay the eastern mirror against the ledger before the audit window closes",
    {
      spec: "The replay reads the ledger twice and signs the window off once the clocks agree.",
    }
  );
  await patchIssue(target.key, { labels: ["mirror", "ledger"], priority: 1, status: "todo" });
  const comment = await createComment(
    target.key,
    { body: "The replay ran twice last night and the clocks agreed on the second pass." },
    asker
  );
  const document = await createIssueArtifact(target.key, {
    content: "# Replay runbook\n\nRestart, reseed, reopen.\n",
    name: "replay-runbook.md",
  });
  await setLiveSessions([THREAD_SESSION]);
  const references = [
    { address: `dispatch://${target.key}`, kind: "an issue" },
    { address: `dispatch://${target.key}/comment/${comment.id}`, kind: "a comment" },
    { address: `dispatch://${target.key}/artifact/${document.artifact.slug}`, kind: "a document" },
    { address: `dispatch://agent/${THREAD_SESSION.session_id}`, kind: "an agent" },
  ];
  const host = await newIssue("Hold the eastern ledger's cost under its monthly cap");
  const opened = await createAsk(
    host.key,
    {
      question: [
        "The replay of the eastern mirror is ready to run.",
        ...references.map(({ address, kind }) => `It stands on ${kind}: ${address}.`),
        "Do we run it tonight, or wait for the next freeze?",
      ].join("\n\n"),
    },
    asker
  );
  return { askId: opened.id, issueKey: host.key, references };
}

/** Row 32's project: its keys are wide enough that, at 1440 px on the new page, a key leaves a
 *  status word room to start on its line and too little to end there. */
const BLOCKED_BY_PROJECT = "WAREHOUSE";

/** Row 32's issues: one that waits on two and blocks a third, each blocker in a status of its
 *  own with a title of its own, so the sidebar's Blocked by and Blocks rows draw a status, a
 *  key, a status word and a title for each (Verification v59 row 32; root R13, "what blocks it
 *  and what it blocks with each blocker's title"; the design's Part 2, 11.2). */
export async function seedBlockedBy(): Promise<{
  blockers: readonly { key: string; status: string; title: string }[];
  blocked: { key: string; status: string; title: string };
  issueKey: string;
  spare: string;
}> {
  await createProject({ key: BLOCKED_BY_PROJECT, name: "The sidebar's wide keys" });
  /** A new issue of the project, past the possible-duplicate guard, as `newIssue` makes one. */
  const wideKeyIssue = (title: string) =>
    createIssue({ force: true, project: BLOCKED_BY_PROJECT, title });
  const first = await wideKeyIssue("The ledger's nightly export holds its window");
  await patchIssue(first.key, { status: "in_progress" });
  const second = await wideKeyIssue("The cutover's rollback path is written down");
  await patchIssue(second.key, { status: "testing" });
  const issue = await wideKeyIssue("The ledger's cutover night");
  const blocked = await wideKeyIssue("The ledger's first month under the new rates");
  await patchIssue(blocked.key, { status: "backlog" });
  const spare = await wideKeyIssue("The ledger's second month under the new rates");
  await patchIssue(issue.key, { blocked_by: [first.key, second.key] });
  await patchIssue(blocked.key, { blocked_by: [issue.key] });
  expect(
    (await getIssue(issue.key)).blocked_by,
    `${issue.key} waits on ${first.key} and ${second.key}`
  ).toEqual([first.key, second.key]);
  return {
    blocked: { key: blocked.key, status: "backlog", title: blocked.title },
    blockers: [
      { key: first.key, status: "in_progress", title: first.title },
      { key: second.key, status: "testing", title: second.title },
    ],
    issueKey: issue.key,
    spare: spare.key,
  };
}

/** Row 33's issue: one claimed by a live agent, so the sidebar's People group draws the claim's
 *  Release, in a status of its own, opened by the reader whose login the About group draws. */
export async function seedClaimedIssue(): Promise<{
  issueKey: string;
  openedBy: string;
  status: "in_progress";
}> {
  const holder = liveSession("hac-tooltips-holder", "Implementer (header card)");
  await setLiveSessions([holder]);
  const issue = await newIssue("The ledger's cutover night, claimed");
  await patchIssue(issue.key, { status: "in_progress" });
  await claimIssue(issue.key, asSession(holder));
  const read = await getIssue(issue.key);
  expect(read.claim, `${issue.key} is claimed`).not.toBeNull();
  const opened = read.created_by?.id;
  expect(opened, `${issue.key} names who opened it`).toBeDefined();
  return { issueKey: issue.key, openedBy: opened ?? "", status: "in_progress" };
}

/** An issue claimed by a session whose title runs past the sidebar's value column and ends in an
 *  issue key, as a Legion agent's title does: the shape the sidebar's "Claimed by" drew with its
 *  own "Claimed by" after the row's label, cut inside the key, and with a "·" left alone on a
 *  line (step 9's review, fix 11; c-fixes row 25). */
export async function seedLongClaim(): Promise<{ holder: string; issueKey: string }> {
  const holder = liveSession(
    "hac-long-claim",
    "Legion architect of the ledger's mirror, the step that measures the floor · HAC-2397"
  );
  await setLiveSessions([holder]);
  const issue = await newIssue("The ledger's step, claimed by a name that runs on");
  await claimIssue(issue.key, asSession(holder));
  expect((await getIssue(issue.key)).claim, `${issue.key} is claimed`).not.toBeNull();
  return { holder: holder.title, issueKey: issue.key };
}

/** Gives `issue` a Verification document and puts its two design gates - its spec and its
 *  Verification - with the tree held on the `criteria` step alone, then reads the issue back. */
async function holdOnCriteria(issue: { key: string; primary_artifact_id: string }) {
  const verification = await createIssueArtifact(issue.key, {
    content: "# Verification\n\nThe mirror answers within a minute of the cutover.\n",
    name: "verification.md",
  });
  await putIssueDesignGates(issue.key, [
    { artifact_id: issue.primary_artifact_id, holds: false, step: "spec" },
    { artifact_id: verification.artifact.id, holds: true, step: "criteria" },
  ]);
  return getIssue(issue.key);
}

/** A root issue the deployment's design gate holds, as the Legion daemon records it: an issue
 *  of a project that gates both steps (`GATED_PROJECT`), with its spec and its Verification
 *  document each named by a gate of the issue (`PUT /api/v1/issues/{key}/design-gates`), the
 *  gate holding the tree on the `criteria` step alone and no document approved. The sidebar's
 *  Review group names each of the two and says "The tree waits on its approval." under the step
 *  that holds (step 9's review, fix 13; the design's 11.2, Review): one entry per gated step is
 *  a root's of a project that gates steps (root spec v200 R31), and the issue's own gates say
 *  which step holds. */
export async function seedGatedTree(): Promise<{ issueKey: string }> {
  const issue = await newIssue("The ledger's cutover, held by its design gate", {
    project: await gatedProject(),
  });
  const stored = await holdOnCriteria(issue);
  expect(
    (stored.design_gates ?? []).map((gate) => gate.step).sort(),
    `${issue.key} records its two gates`
  ).toEqual(["criteria", "spec"]);
  return { issueKey: issue.key };
}

/** A gated child under `seedGatedTree`'s root, in the same gated project, with two gates, the
 *  tree held on its Verification, and an open approval request of its spec. Root spec v200 R31
 *  gives one entry per gated step only to a root of a project that gates steps, and the one chip
 *  to every other issue (root Verification v136: "every child carries the one chip"), whatever
 *  gates it carries. The request is what the chip says: a spec nobody asked to approve draws "Not
 *  requested" in the chip's place. */
export async function seedGatedChild(): Promise<{ issueKey: string; parentKey: string }> {
  const { issueKey: parentKey } = await seedGatedTree();
  const issue = await newIssue("Phase 0 of the cutover, held by its own design gate", {
    parent: parentKey,
    project: await gatedProject(),
    spec: "# Phase 0\n\nThe mirror copies the ledger before the cutover.\n",
  });
  const stored = await holdOnCriteria(issue);
  expect(stored.parent, `${issue.key} sits under ${parentKey}, so it is no root`).toBe(parentKey);
  expect(
    (stored.design_gates ?? []).map((gate) => gate.step).sort(),
    `${issue.key} records its two gates`
  ).toEqual(["criteria", "spec"]);
  const requested = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "Phase 0's plan." }, asker)
  );
  expect(requested.ask.kind, `${issue.key}: its spec's approval is asked for`).toBe("approval");
  return { issueKey: issue.key, parentKey };
}

/** Waits until Dispatch holds the document `artifactId`'s approval in `state`, and gives the
 *  approval it read then. */
async function approvalIn(artifactId: string, state: string, message: string) {
  let approval: Artifact["approval"] | undefined;
  await expect
    .poll(
      async () => {
        approval = (await getArtifact(artifactId)).approval;
        return approval?.state;
      },
      { message }
    )
    .toBe(state);
  return approval;
}

/** `seedGatedTree`'s issue with its spec approved and nothing waiting on the reader: the state
 *  the second picture round found the Review group empty-handed in. `main`'s new page drew
 *  Approve and Request changes for the issue's primary document wherever no approval request
 *  waited (`IssueMargin.tsx` on `main`, `actions={!approvalWaits}`), and the chip draws no
 *  Approve for an approved document, so the group draws Request changes beside the Spec step
 *  (the design's 11.2, Review; 9.4 row 2; `sidebar-1196-new-1440x900-whole-2.png`). */
export async function seedGatedApprovals(): Promise<{ issueKey: string }> {
  const { issueKey } = await seedGatedTree();
  const issue = await getIssue(issueKey);
  await reviewArtifact(issue.primary_artifact_id, { state: "approved" }, { login: "alice" });
  await approvalIn(issue.primary_artifact_id, "approved", `${issueKey}: its spec is approved`);
  return { issueKey };
}

/** `seedGatedTree`'s issue with one open approval request that covers its spec and its
 *  Verification document together (`include_verification`), which is the shape the second
 *  picture round found the Review group's chips in: each chip held the whole sentence
 *  "Awaiting approval of spec.md v22 and verification.md v1" and wrapped it over two centred
 *  lines, and the chips of the three steps stood at three different places across the group
 *  (`threads-481-390x844-whole-5.png`, `sidebar-1196-today-1440x900-whole-2.png`; the triage's
 *  items 39 and 40). A request covering one document names none in its chip, so no other seed
 *  of this file draws the sentence. */
export async function seedGatedRequestOfTwo(): Promise<{ issueKey: string }> {
  const { issueKey } = await seedGatedTree();
  const issue = await getIssue(issueKey);
  const opened = withOpenedAsk(
    await requestApproval(
      issue.primary_artifact_id,
      { include_verification: true, summary: "The cutover, then the mirror's minute." },
      asker
    )
  );
  expect(
    opened.ask.approval?.documents?.length,
    `${issueKey}: its one request covers both documents`
  ).toBe(2);
  return { issueKey };
}

/** An issue with two children, one in progress and one blocked by another issue: the outline
 *  draws a row for each (`NodeRow.tsx`'s child row). The second picture round read those rows
 *  as "title, then status word, then the key at the end, with no status mark"
 *  (`conversation-6366-new-1440x900-whole-2.png`; the triage's item 54), where the design
 *  draws an issue as its status mark, its key and its title, in that order (21.2 rule 5). */
export async function seedChildRows(): Promise<{
  readonly blocked: { readonly key: string; readonly title: string };
  readonly issueKey: string;
  readonly running: { readonly key: string; readonly title: string };
}> {
  const parent = await newIssue("The ledger's cutover, with the work under it");
  const running = await newIssue("The mirror's copy, running tonight", { parent: parent.key });
  await patchIssue(running.key, { status: "in_progress" });
  const blocker = await newIssue("The drain the cutover waits on");
  const blocked = await newIssue("The replica's hour, held by the drain", { parent: parent.key });
  await patchIssue(blocked.key, { blocked_by: [blocker.key] });
  await expect
    .poll(async () => (await getIssue(parent.key)).children?.length ?? 0, {
      message: `${parent.key}: both children are under it`,
    })
    .toBe(2);
  return {
    blocked: { key: blocked.key, title: blocked.title },
    issueKey: parent.key,
    running: { key: running.key, title: running.title },
  };
}

/** The repository the project of every seed hands its issues, which no issue of this seed sets
 *  itself: the sidebar's Repository row says it comes "from the project". */
const PROJECT_REPOSITORY = "acme/hac-ledger-default";

/** An issue whose repository is the project's default and none of its own: the row draws the
 *  resolved repository with the words that say where it came from, on both pages (the design's
 *  11.2, Code; `doc-boot-test-envs-390x844-whole-41.png`). */
export async function seedInheritedRepository(): Promise<{ issueKey: string }> {
  const key = await project();
  await putProjectDefaultRepository(key, PROJECT_REPOSITORY);
  const issue = await newIssue("The ledger's mirror, with the project's own repository");
  await expect
    .poll(async () => (await getIssue(issue.key)).resolved_repo, {
      message: `${issue.key}: its repository resolves to the project's default`,
    })
    .toBe(PROJECT_REPOSITORY);
  return { issueKey: issue.key };
}

/** The title a Legion role's claim gives its session, which ends in the issue's key: the name
 *  the pictures show cut as "Legion architect · INFRA-…" and "INFRA-119…"
 *  (`doc-block-ask-linux1622-390x844.png`, `margin-anchored-1196-1440x900.png`). */
export const KEY_ENDED_TITLE = "Legion architect, the header and the ask card · HAC-1196";

/** The block `seedKeyNamedAsks` writes, by its id in the document's text. */
const KEY_NAMED_BLOCK = "key-named";

/** Two questions asked by one session whose title ends in an issue key: one anchored to a quote
 *  of the issue's spec, which the Spec view's comments margin draws as a card, and one a
 *  document's ask block holds. Each card's byline names that session, so a byline too narrow
 *  for the whole name cuts it, and the cut must fall in the role's words (row 63). */
export async function seedKeyNamedAsks(): Promise<{
  anchoredAskId: string;
  blockId: string;
  documentSlug: string;
  issueKey: string;
}> {
  const session = liveSession("hac-key-named-architect", KEY_ENDED_TITLE);
  await setLiveSessions([session]);
  const writer = asSession(session);
  const issue = await newIssue("The ledger's mirror, read by the architect's own session", {
    spec: `# Mirror\n\nThe mirror ${ANCHOR_QUOTE} while the ledger is quiet.\n`,
  });
  await patchIssue(issue.key, { priority: 1 });
  const anchored = await createAsk(
    issue.key,
    {
      anchor: { artifact: "spec", quote: ANCHOR_QUOTE },
      options: [{ label: "Keep the overnight window" }, { label: "Move it to the weekend" }],
      question: "Does the rebuild still fit the quiet hours once the mirror doubles?",
    },
    writer
  );
  const document = await createIssueArtifact(
    issue.key,
    {
      content: bootDocument(KEY_NAMED_BLOCK),
      name: "key-named-boot.md",
    },
    writer
  );
  const block = await indexedBlockAsk(issue.key, KEY_NAMED_BLOCK);
  await expectWaitsOnReader(block.id);
  return {
    anchoredAskId: anchored.id,
    blockId: KEY_NAMED_BLOCK,
    documentSlug: document.artifact.slug,
    issueKey: issue.key,
  };
}

/** A decision block whose ask a session with no title retracted, on an issue that is then
 *  closed: the document's current version draws the ask row's own record there
 *  (`doc/ProofDocument.tsx`'s `rowResolution={isClosed}`), which is the surface the pictures
 *  read "Retracted by session:01a1dd49…" and "LINUX-1622 · comment by session:01a1dd49…" on
 *  (`doc-boot-test-envs-1440x900-whole-19.png`, `-390x844-whole-36.png`). The reason names a
 *  comment that same session wrote, so the record draws that comment's reference and the
 *  reference's own title names its author. */
export async function seedSettledBlockOfClosedIssue(): Promise<{
  askId: string;
  blockId: string;
  documentSlug: string;
  issueKey: string;
}> {
  const seed = await seedDecisionBlock({ replies: 0 });
  const comment = await createComment(
    seed.issueKey,
    { body: "The nightly rebuild settled this elsewhere." },
    asker
  );
  await resolveAsk(
    seed.askId,
    { kind: "retracted", reason: `Settled in dispatch://${seed.issueKey}/comment/${comment.id}.` },
    asker
  );
  await changeIssueStatus(seed.issueKey, { status: "done" });
  await expect
    .poll(async () => (await getIssue(seed.issueKey)).closed_at !== null, {
      message: `${seed.issueKey} is closed, so its document draws the ask row's record`,
    })
    .toBe(true);
  return {
    askId: seed.askId,
    blockId: seed.blockId,
    documentSlug: seed.documentSlug,
    issueKey: seed.issueKey,
  };
}

/** The words that follow the reference in `seedReferenceInProse`'s spec, which a title drawn
 *  over them hid (`issue-1196-today-1440x900-whole-3.png`: "INFRA-1098" overprinting "and of
 *  this"). */
export const WORDS_AFTER_REFERENCE = "and the mirror holds its cap.";

/**
 * A document whose prose holds two inline references and an approval request over it. One names
 * another issue, whose title is far longer than the address it is stored as: the title drawn
 * over that address was cut to its width ("◐ INFRA-6…"). The other names a document of the
 * project, whose title is far shorter than its address: a title drawn over that one left the
 * rest of the address blank behind it (the triage's item 1). Both run before more words, which
 * an overprinting title hid.
 *
 * The reference's own issue and the document's issue are two, so the link reads as a reference
 * to another issue.
 */
export async function seedReferenceInProse(): Promise<{
  askId: string;
  document: { name: string; reference: string };
  issueKey: string;
  specId: string;
  target: { key: string; title: string };
}> {
  const target = await newIssue(
    "The eastern ledger's mirror, read an hour after the drain, with its cap held through the freeze"
  );
  const reference = await wrappingDocumentReference();
  const issue = await newIssue("The cutover's prose, which names another issue in its line", {
    spec: [
      "# Cutover",
      "",
      `The drain runs before dispatch://${target.key} ${WORDS_AFTER_REFERENCE}`,
      "",
      `Every reading stands in ${reference} ${WORDS_AFTER_REFERENCE}`,
      "",
    ].join("\n"),
  });
  const spec = issue.primary_artifact_id;
  const opened = withOpenedAsk(
    await requestApproval(spec, { summary: "The cutover's prose." }, asker)
  );
  await expectWaitsOnReader(opened.ask.id);
  return {
    askId: opened.ask.id,
    document: { name: WRAPPING_DOCUMENT, reference },
    issueKey: issue.key,
    specId: spec,
    target: { key: target.key, title: target.title },
  };
}

/** One of row 34's issues: the state its primary document's approval is in, what the sidebar's
 *  Review group says of it, and which of the two controls the group draws for it. */
interface ReviewStateSeed {
  /** What the row calls this case in a failure's message. */
  readonly named: string;
  readonly issueKey: string;
  /** The words of the group's state chip, or `null` where the group draws no chip and says
   *  "Not requested" in its place, as it does for a document still in draft. */
  readonly chip: string | null;
  /** Whether the group draws Approve. An approved document draws none: the chip itself leaves
   *  Approve out once its version is approved (`doc/ApprovalChip.tsx`), as today's page does. */
  readonly approve: boolean;
  /** Whether the group draws Request changes. */
  readonly requestChanges: boolean;
}

/** The reason a reviewer gives with row 34's change request. */
const REVIEW_CHANGES_REASON = "Name the hour the replica is read from.";

/**
 * Row 34's seven issues, one for each state the sidebar's Review group draws a primary
 * document in (Verification v62 row 34): a request that waits on the reader, a request handed
 * to another person, an approval of an older version, an approved document, one with changes
 * requested, a draft on an issue that holds an open approval request for another of its
 * documents, and a draft with no request anywhere on its issue.
 *
 * The last two are the two sides of today's rule (`IssueHeader.tsx` on `main`): the controls
 * stand for every approval that is not a draft, and for a draft while a request of the issue is
 * open. Both drafts draw neither all the same, because the chip that carries the controls draws
 * nothing at all for a draft (`doc/ApprovalChip.tsx`), which is what today's page does too.
 */
export async function seedReviewStates(): Promise<readonly ReviewStateSeed[]> {
  /** An issue whose spec stands for one case, with that spec's id. */
  const issueWithSpec = async (title: string) => {
    const issue = await newIssue(title, {
      spec: `# ${title}\n\nThe replica is read an hour after the drain.\n`,
    });
    return { key: issue.key, spec: issue.primary_artifact_id };
  };
  /** The state Dispatch holds the document in, waited for so a case is seeded or says so; gives
   *  the approval it read then. */
  const expectState = (spec: string, state: string, named: string) =>
    approvalIn(spec, state, `${named}: its document's approval is ${state}`);

  const asksTheReader = await issueWithSpec("The replica's hour, for the reader to approve");
  const readersRequest = withOpenedAsk(
    await requestApproval(asksTheReader.spec, { summary: "The replica's hour." }, asker)
  );
  await expectWaitsOnReader(readersRequest.ask.id);

  const asksAnother = await issueWithSpec("The replica's hour, for another person to approve");
  const othersRequest = withOpenedAsk(
    await requestApproval(asksAnother.spec, { summary: "The replica's hour." }, asker)
  );
  await handAskOn(othersRequest.ask.id, "bob");
  await expect
    .poll(async () => (await getAsk(othersRequest.ask.id)).ask.asked_of, {
      message: "the second request waits on bob, not on the reader",
    })
    .toBe("bob");

  const stale = await issueWithSpec("The replica's hour, approved and then written again");
  await reviewArtifact(stale.spec, { state: "approved" }, { login: "alice" });
  await appendVersion(stale.spec, "The mirror waits for the replica.");

  const approved = await issueWithSpec("The replica's hour, approved");
  await reviewArtifact(approved.spec, { state: "approved" }, { login: "alice" });

  const changesRequested = await issueWithSpec("The replica's hour, with changes asked for");
  await reviewArtifact(
    changesRequested.spec,
    { reason: REVIEW_CHANGES_REASON, state: "changes_requested" },
    { login: "alice" }
  );

  // A draft spec on an issue that holds an open approval request for another of its documents:
  // the issue's open asks hold an approval, which is the second half of today's rule, and its
  // own spec has never been reviewed or requested.
  const draftWithRequest = await issueWithSpec("The replica's hour, still a draft");
  const other = await createIssueArtifact(draftWithRequest.key, {
    content: "# The mirror's window\n\nThe mirror copies the ledger while it is quiet.\n",
    name: "mirror.md",
  });
  const otherRequest = withOpenedAsk(
    await requestApproval(other.artifact.id, { summary: "The mirror's window." }, asker)
  );
  expect(otherRequest.ask.kind, "the request on the other document opened an approval ask").toBe(
    "approval"
  );

  const draftAlone = await issueWithSpec("The replica's hour, a draft nobody has asked about");

  await expectState(asksTheReader.spec, "awaiting", "the request that waits on the reader");
  await expectState(asksAnother.spec, "awaiting", "the request that waits on another person");
  const staleApproval = await expectState(stale.spec, "stale", "the approval of an older version");
  const approvedApproval = await expectState(approved.spec, "approved", "the approved document");
  await expectState(changesRequested.spec, "changes_requested", "the document with changes asked");
  for (const [spec, named] of [
    [draftWithRequest.spec, "the draft on an issue with an open request"],
    [draftAlone.spec, "the draft with no request"],
  ] as const) {
    await expectState(spec, "draft", named);
  }
  expect(
    approvedApproval?.version,
    "the approved document names the version it was approved at"
  ).toBe(1);
  expect(staleApproval?.version, "the stale approval is of version 1").toBe(1);
  expect(staleApproval?.latest_version, "the stale document is at version 2").toBe(2);

  return [
    {
      approve: true,
      chip: "Awaiting approval",
      issueKey: asksTheReader.key,
      named: "the request that waits on the reader",
      requestChanges: true,
    },
    {
      approve: true,
      chip: "Awaiting approval",
      issueKey: asksAnother.key,
      named: "the request that waits on another person",
      requestChanges: true,
    },
    {
      approve: true,
      chip: "Approved v1 · changed since",
      issueKey: stale.key,
      named: "the approval of an older version",
      requestChanges: true,
    },
    {
      approve: false,
      chip: "Approved v1",
      issueKey: approved.key,
      named: "the approved document",
      requestChanges: true,
    },
    {
      approve: true,
      chip: "Changes requested",
      issueKey: changesRequested.key,
      named: "the document with changes asked for",
      requestChanges: true,
    },
    {
      approve: false,
      chip: null,
      issueKey: draftWithRequest.key,
      named: "the draft on an issue with an open request",
      requestChanges: false,
    },
    {
      approve: false,
      chip: null,
      issueKey: draftAlone.key,
      named: "the draft with no request",
      requestChanges: false,
    },
  ];
}
