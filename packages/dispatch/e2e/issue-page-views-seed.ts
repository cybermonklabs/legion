/*
 * The seed the views rows read (dispatch://INFRA-6968, the design's part 2 and part 8): one tree
 * that holds the largest real issues' counts, written through the API as a person and the agents
 * write it, and a second, small issue that lands at the page's end.
 *
 * - **The parent** holds 44 statements, one of 12,000 words (`LONG_STATEMENT`) and one whose
 *   first line wraps past two lines of a step's line of links in Steps at 390×844
 *   (`WRAPPING_STATEMENT`), and the three sentences of In short. Its Verification document holds
 *   150 checks: 60 serve one statement (`COVERED_STATEMENT`), 85 serve no statement, four serve
 *   one other statement each, and one serves four statements. Those checks hold 1,200 results,
 *   one check 79 of them (`MOST_RESULTS_CHECK`), and stand in six states the server answers -
 *   Passed, Failed, Out of date, Retracted, Cannot tell, No result - and the seventh, Could not
 *   read, which no server of this build sends: a row's context takes `pass_stands` out of the
 *   results answer for `UNREADABLE_CHECK` (`issue-page-views.ts`'s `withViews`), the one way a
 *   page meets a server that does not send it (`issue-page-v.e2e.ts`'s first row does the same).
 * - **Three children**, each with a Verification document whose checks serve the covered
 *   statement, 83 in all, so its coverage counts 143, and each with a plan of its own steps.
 * - **68 plan steps** of the parent, none with a size: a needs chain of 13 (`t1` to `t13`), a
 *   second chain of 7 (`t14` to `t20`) that needs nothing of the first, pairs after that, one step
 *   that serves eight statements, so it stands under one and has seven other parents
 *   (`SEVEN_PARENTS_STEP`), one that serves none, and the one that serves the statement whose
 *   first line wraps (`WRAPPING_STEP`).
 * - **135 asks**, 47 answered: 30 by the reader and 17 by bob. The other 88 are open and handed
 *   to bob, so none waits on the reader and the parent's page opens at its top. One of them is
 *   an `ask` block of the spec, which the reader's first thread quotes. Her fourth thread is
 *   written under another open question, so the outline draws it a level down and Contents
 *   nests its entry under that question's (`contents-entries.ts`); a comment's anchor places
 *   nothing (`tree-drafts.ts`'s `addTurns`), so a quoted thread stands at the first level.
 * - **Decisions** in each part of root R2's Decisions (open questions, waiting for review, the
 *   reader's, others', the agents' that no statement rests on): answered asks and `decision`
 *   blocks of the spec tied to statements in the kinds the design's part 5.2 names (`DECISIONS`).
 * - **600 comments**, three pages of 200: 200 threads the reader began, 78 of them six levels
 *   deep and two five, and one first-level comment of an agent's, longer than any screen, with a
 *   reply of the reader's under it: the outline draws no thread of agents' alone, which is the
 *   history's (`agents-only.ts`'s `historyIds`). Two of the reader's threads open with a first
 *   word wider than an entry's 200 px of text: a 40-character commit hash, which holds no word end
 *   (`HASH_OPENING`), and `theorem-labs/agent-infra#4693`, which holds several
 *   (`WORD_ENDS_OPENING`), for the two cuts of an entry's one line (design part 3.2, row A3).
 * - **The landing issue** (`LANDING_TITLE`): 40 notes of the reader's and, as its last thread, an
 *   open question that waits on the reader, so the page lands at its end (rows A14 and A17).
 * - **A copy of the parent** (`writeViewsCopy`), which a row of B10 to B12 writes for itself
 *   under a title of its own where another session's write cannot be taken back, by the same
 *   writes and at the same counts, so the parent every other row reads stays as written.
 *
 * **Why in a `beforeAll`.** `e2e/seed.ts` empties the database before every row, as the automatic
 * fixture of `e2e/test.ts` runs it, and the suite pays for a costly seed inside the one row
 * that reads it (`scale-seed.ts`, `issue-page-n-header.e2e.ts`). These rows share one seed,
 * so the rows file takes Playwright's own `test`, as the specs that manage their database
 * themselves do (`graph-store.e2e.ts`, `inbox-pane-scroll.e2e.ts`), and its `beforeAll` calls
 * `viewsSeedOnce`: that reads the stack's database back first (`readViewsSeed`), and empties it
 * and writes the seed only where the whole seed is not there, so a worker Playwright restarts
 * after a failed row reads the seed the worker before it wrote rather than writing it again.
 *
 * **What both trees hold.** The seed and the rows run at this part's base on `main` and, carried
 * by a patch, at part N's head (`legion/INFRA-3940`), so this module imports only what both trees
 * hold alike: `e2e/api.ts`, `e2e/seed.ts`, the issue-layout seed's text and support modules, the
 * fake GitHub's seed, `e2e/editor.ts`'s `blockId`, `e2e/issue-page-g.ts`'s `longWords`, and
 * `web/`'s `statement-rules.ts` and the `IssueSummary` type of `api/types.ts`.
 *
 * **The order of the results.** The states stand on the order of the writes, as
 * `issue-layout-seed-support.ts`'s `recordSeededResults` says: every result but the Cannot tell
 * ones is recorded with the App installed, the Out of date checks are reworded after their
 * passes, and a results read with the App installed stores the pull request's head; then the
 * Cannot tell results are recorded, at a commit no branch holds, for `after_merge` checks, and
 * the App is installed on nothing before any read compares them, so no read can place that
 * commit. A `before_merge` pass stands on the head the server stored, so it reads Passed with
 * the App gone, as `seedWholeIssue` leaves its issue.
 */

import { expect } from "@playwright/test";

import type { IssueSummary } from "../web/src/api/types";
import { blockNodeId, checkStanding } from "../web/src/features/issue-page/statement-rules";
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifactBlocks,
  getIssue,
  getIssueCoverage,
  getIssueDecisions,
  getIssueResults,
  handAskOn,
  keepDecision,
  listComments,
  listIssueAsks,
  listIssues,
  patchIssue,
  recordCheckResult,
  retractCheckResult,
  userHeaders,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import {
  asPlanner,
  awaitBlockAsk,
  HEAD_SHA,
  pause,
  recorderActor,
  STRAY_SHA,
} from "./issue-layout-seed-support";
import {
  checkBlockId,
  planTaskBlockId,
  requirementBlockId,
  SUMMARY_BLOCK_ID,
  SUMMARY_SENTENCES,
  specBlockRef,
} from "./issue-layout-seed-text";
import { longWords } from "./issue-page-g";
import { resetDatabase } from "./seed";

/** The project the seed writes in, which holds nothing else. */
export const VIEWS_PROJECT = "VIEWS";

/** The reader every row signs in as: the person who began the 200 threads. */
export const VIEWS_READER = "alice";

/** A second reader, on whom none of the seed's questions waits: Conversation opens at its top
 *  for her (A23). */
export const SECOND_READER = "carol";

/** The other person, who answers 17 questions and holds every open one. */
export const OTHER_PERSON = "bob";

/** The parent's title, by which the seed is found again. */
const PARENT_TITLE = "The views hold the largest issue at its real counts";

/** The small issue's title. */
export const LANDING_TITLE = "The page lands on the reader's last question";

/** The landing issue's last question, as the agent first asks it, and the longer words it puts it
 *  in once the reader has scrolled away (rows A14 and A17): the row of a question it rewords grows
 *  by lines, which is what the base brings back on screen. */
export const LANDING_QUESTION = "Does the page stay where the reader scrolled?";
export const LANDING_QUESTION_REWORDED =
  "Does the page stay where the reader scrolled, now that the agent who asked has put this " +
  "question again in many more words, so that the row it stands on grows by several lines " +
  "while the reader is reading somewhere else on the page, as a live update from another " +
  "session redraws it?";

/** The design's part 2 sizes, which the seed asserts it wrote. */
export const VIEWS_SIZES = {
  answered: 47,
  answeredByReader: 30,
  asks: 135,
  childChecks: 83,
  children: 3,
  comments: 600,
  coveredChecks: 143,
  coveredOwnChecks: 60,
  deepThreads: 80,
  depth: 6,
  landingNotes: 40,
  longWords: 12_000,
  looseChecks: 85,
  mostResults: 79,
  ownChecks: 150,
  planSteps: 68,
  results: 1_200,
  statements: 44,
  threads: 200,
} as const;

/** The statement 60 of the parent's checks and all 83 of the children's serve. */
const COVERED_STATEMENT = 1;

/** The statement of 12,000 words. */
const LONG_STATEMENT = 3;

/** The four statements one check each serves, and the four one check serves together. */
const SINGLE_SERVED = [2, 4, 5, 6] as const;
const FOUR_SERVED = [7, 8, 9, 10] as const;

/** The check with 79 results, the check whose `pass_stands` a row's context takes out, and the
 *  check whose facts hold a long command (A22's V5). */
const MOST_RESULTS_CHECK = 2;
const UNREADABLE_CHECK = 5;
const COMMAND_CHECK = SINGLE_SERVED.length + VIEWS_SIZES.coveredOwnChecks + VIEWS_SIZES.looseChecks;

/** The check that serves the four statements of `FOUR_SERVED` together, the last check
 *  (`checkPlans`): drawn under the first, it names the second among its other parents (A22). */
const FOUR_SERVED_CHECK = COMMAND_CHECK + 1;

/** The step that serves eight statements, the one that serves none, and a step inside the chain
 *  of 13, which needs one step and is needed by the next, whose focus draws its own lines alone
 *  (A22's P4). */
const SEVEN_PARENTS_STEP = 30;
const SEVEN_PARENTS = [20, 21, 22, 23, 24, 25, 26, 27] as const;
const UNSERVING_STEP = VIEWS_SIZES.planSteps;
const NEEDING_STEP = 7;

/** The statement whose first line, R1's cut of a first sentence past 100 characters, takes three
 *  lines of a step's line of links in Steps at 390×844, where the link has about 255 px for its
 *  words at 12 px (the design's part 2, so that A1 and A22 read a link of Steps' line whose words
 *  take three lines; the architect's ruling,
 *  dispatch://INFRA-6968/comment/4b97977e-6529-4a50-8335-5d8a40758dee). Its first line is 566 px
 *  of Inter at 12 px, by the typeface's advance widths, so it takes three lines in up to 290 px.
 *  The step that serves it is the step of its number (`servedBySteps`), the only one, and it needs
 *  no step and no step needs it (`neededStep`), so its line of links holds its size and this link
 *  alone, and on a phone the row's kind tag "plan task" stands on the line under the link's last
 *  line, the other target of the row its words could run under. No count of part 2 moves: the
 *  statement's first sentence is longer, and nothing else of the seed changes. */
const WRAPPING_STATEMENT = 41;
const WRAPPING_STEP = WRAPPING_STATEMENT;
export const WRAPPING_WORDS =
  `Statement ${WRAPPING_STATEMENT} of the views holds a first sentence long enough that the link a ` +
  "step in Steps draws to it wraps past two lines at 390 px, as the statements of a real plan do.";

/** The block id of the spec's `ask` block, which the reader's first thread is anchored under. */
const SPEC_QUESTION_BLOCK = "q-views";
const SPEC_QUESTION = "Which statement does the reader's first note hang under?";

/** The repository the results are measured in, and its pull request. */
const REPOSITORY = "acme/issue-views";
const PULL_NUMBER = 11;

/** A long command with spaces, whose every word fits a 300 px line (A22's V5). */
export const LONG_COMMAND =
  "cd packages/dispatch && bun run e2e -- --project=chromium --workers=1 --repeat-each=3 " +
  "--retries=0 --reporter=line --max-failures=0 --trace=retain-on-failure " +
  "e2e/issue-page-views.e2e.ts e2e/issue-page-j.e2e.ts e2e/issue-page-v.e2e.ts " +
  "e2e/issue-page-k.e2e.ts e2e/issue-page-q.e2e.ts --grep @views";

/** The first words of the long statement, which Verification's group heading holds, and its last
 *  word, which only its whole text holds. */
export const LONG_OPENING = `Statement ${LONG_STATEMENT} of the views runs to twelve thousand words.`;
export const LONG_LAST_WORD = `far${VIEWS_SIZES.longWords - 10}.`;

/** The agent's comment at the first level of the outline, which the base draws at every width,
 *  longer than any screen and longer than six lines at 390 px: `main` cuts an agent's words and
 *  not a person's (A25). */
export const LONG_COMMENT_OPENING = "An agent's note on the views runs at length.";
/** The reader's reply under the agent's long comment. */
const LONG_COMMENT_REPLY = "The reader answers the agent's long note.";
const LONG_COMMENT_WORDS = 2_500;
export const LONG_COMMENT_LAST_WORD = `near${LONG_COMMENT_WORDS}.`;

/** The reader's fifth thread, at the first level, longer than any screen and drawn whole at the
 *  base, which cuts no person's words, so its focused row is taller than the screen there too
 *  (A24); it is hers, so she can edit it, and it cites the parent, so the `f` key has a link of
 *  its own to stop on. */
export const MINE_OPENING = "Thread 5 of the reader opens here, at length.";
const MINE_WORDS = 1_500;

/** The reader's third thread, whose first word has no word end inside an entry's 200 px of text
 *  (UAX #29 reads a run of letters and digits as one word): its Contents entry is cut at the
 *  room's end, with "…" (design part 3.2, row A3). */
export const HASH_OPENING =
  "3f1c9a7be2d84f6a0c5b1e9d7a2f4c8b6e0d3a91 is the commit thread 3 of the reader names.";

/** The reader's sixth thread, which opens as the entry the preview read on INFRA-3149 did: its
 *  first word holds word ends (UAX #29) inside an entry's room, so its Contents entry is cut at
 *  one of them, "theorem-labs/agent-…" (design part 3.2, row A3). */
export const WORD_ENDS_OPENING =
  "theorem-labs/agent-infra#4693 adds a cut at a word, as thread 6 of the reader says.";

/** The last word of the spec's longest decision: an agent's that the reader kept, so it does not
 *  wait for review (A25). */
const LONG_DECISION_WORDS = 600;
export const LONG_DECISION_LAST_WORD = `rule${LONG_DECISION_WORDS}.`;

/** The words of the checks and statements. */
export function statementWords(index: number): string {
  if (index === LONG_STATEMENT) {
    return `${LONG_OPENING}\n\n${longWords("far", VIEWS_SIZES.longWords - 10)}`;
  }
  if (index === WRAPPING_STATEMENT) return WRAPPING_WORDS;
  return `Statement ${index} of the views stands on a row of its own.`;
}

export function checkWords(index: number): string {
  return `Check ${index} of the views holds its own state.`;
}

/** How a check of the parent stands once the seed is written, in `NODE_STATE_WORDS.check`'s
 *  tokens; `unreadable` is drawn only where a row's context takes the check's answer out. */
export type SeededState = "failed" | "no-result" | "older" | "passed" | "retracted" | "unmarked";

/** One check of the parent's Verification document: what it serves, how it stands and how many
 *  results it holds. */
interface CheckPlan {
  readonly index: number;
  readonly results: number;
  readonly serves: readonly number[];
  readonly state: SeededState;
}

/** The states the checks with results stand in, in turn, so the 60 of the covered statement hold
 *  each of them. */
const STATE_TURNS: readonly SeededState[] = [
  "passed",
  "failed",
  "older",
  "passed",
  "retracted",
  "unmarked",
];

/** Every check of the parent, `c1` to `c150`: 1,200 results over 128 checks and the one of 79,
 *  every seventh check with none. */
function checkPlans(): CheckPlan[] {
  const serving = (index: number): readonly number[] => {
    if (index <= VIEWS_SIZES.coveredOwnChecks) return [COVERED_STATEMENT];
    const loose = VIEWS_SIZES.coveredOwnChecks + VIEWS_SIZES.looseChecks;
    if (index <= loose) return [];
    const single = SINGLE_SERVED[index - loose - 1];
    return single === undefined ? FOUR_SERVED : [single];
  };
  const withResults = VIEWS_SIZES.ownChecks - Math.floor(VIEWS_SIZES.ownChecks / 7) - 1;
  const spread = VIEWS_SIZES.results - VIEWS_SIZES.mostResults;
  const base = Math.floor(spread / withResults);
  const more = spread - base * withResults;
  let rank = 0;
  return Array.from({ length: VIEWS_SIZES.ownChecks }, (_unused, at) => {
    const index = at + 1;
    const serves = serving(index);
    if (index === MOST_RESULTS_CHECK) {
      return { index, results: VIEWS_SIZES.mostResults, serves, state: "passed" };
    }
    if (index % 7 === 0) return { index, results: 0, serves, state: "no-result" };
    const state = STATE_TURNS[rank % STATE_TURNS.length] ?? "passed";
    const results = rank < more ? base + 1 : base;
    rank += 1;
    return { index, results, serves, state };
  });
}

const CHECK_PLANS = checkPlans();

/** The words of the spec's answered asks and decision blocks, each tied to statements in one
 *  kind of the design's part 5.2. */
export const DECISIONS = {
  /** A person's, with a written answer: the reader's own. */
  answered: {
    answer:
      "All of them, the bookmarks included. A reader who saved an address still reaches the same place.",
    block: "q-views-answered",
    question: "Which addresses must the new page still answer?",
    statements: [11, 18],
  },
  /** A person's, with an option alone: bob's, who wrote no answer. */
  chose: {
    block: "q-views-chose",
    option: "One line",
    options: ["One line", "Two lines"],
    question: "How many lines does the view row take?",
    statements: [12],
  },
  /** An agent's that waits for review, on a statement whose words changed since, and the second
   *  decision on statement 18. */
  waiting: {
    firstSentence: "Chosen so the page makes no request for each node.",
    heading: "Draw the tree from one read",
    rest: "It reads the tree once and draws every row from it.",
    statements: [13, 18],
  },
  /** An agent's the reader kept, the longest decision of the spec. */
  kept: {
    heading: "Name every state with a word and a shape",
    /** The words after its first two sentences, which make it the longest decision. */
    reasons: longWords("rule", LONG_DECISION_WORDS),
    rest: "No reader depends on a colour.",
    statements: [14],
  },
  /** An agent's the reader asked to change. */
  changed: {
    change: "Name the panel's sections in the reader's words instead.",
    heading: "Put every remaining property in one panel",
    statements: [15],
    words: "One panel holds the properties and the conversation.",
  },
  /** An agent's that it holds itself unsure of. */
  unsure: {
    heading: "Fold to the reader's choice",
    statements: [17],
    unsure: "Unsure: a reader who never finds the newest question would change this.",
  },
  /** An agent's no statement rests on, for the Decisions view's last part. */
  untied: {
    heading: "Keep the page's words in one table",
    statements: [],
  },
  /** A replaced one, which draws no line. */
  replaced: {
    heading: "Keep the metadata rail behind a sideways scroll",
    statements: [16],
  },
} as const;

/** The statement whose words change after the decision that waits for review named it, so its
 *  line says "Changed since". */
const CHANGED_SINCE_STATEMENT = 13;

/** What a row reads of the seed, by the ids the page draws its nodes under. */
export interface ViewsSeed {
  readonly key: string;
  readonly children: readonly string[];
  readonly repository: string;
  readonly slugs: {
    readonly plan: string;
    readonly spec: string;
    readonly verification: string;
  };
  /** The node id of each statement, in the spec's order. */
  readonly statements: readonly string[];
  /** The statement of the 60 checks and the 83 of the children. */
  readonly covered: string;
  /** The statement of 12,000 words. */
  readonly long: string;
  /** The node id of each check of the parent, in the document's order, and the state each is
   *  seeded in. */
  readonly checks: readonly { readonly id: string; readonly state: SeededState }[];
  readonly mostResults: string;
  /** The check whose answer a row's context takes out, and its block id. */
  readonly unreadable: { readonly block: string; readonly id: string };
  readonly command: string;
  /** The node id of each plan step, in the document's order. */
  readonly steps: readonly string[];
  readonly sevenParents: string;
  readonly needing: string;
  readonly unserving: string;
  /** The step that serves the statement whose first line wraps past two lines of its line of
   *  links in Steps at 390×844 (`WRAPPING_STATEMENT`). */
  readonly wrapping: string;
  /** The statements the seven-parents step serves beyond its first. */
  readonly otherParents: readonly string[];
  readonly comments: {
    /** The reader's thread anchored under the spec's question. */
    readonly anchored: string;
    /** The reader's thread whose words ask a change of a decision. */
    readonly change: string;
    /** A thread near the start of the outline, and one near its end. */
    readonly early: string;
    /** The reader's thread whose first word has no word end inside an entry's room, and the
     *  one whose first word has word ends inside it (`HASH_OPENING`, `WORD_ENDS_OPENING`). */
    readonly hash: string;
    readonly late: string;
    /** The reader's plain thread thirty before her last: near the outline's end, with rows
     *  enough under it that a scroll brings it to the column's top at 1440×900 (A17), where the
     *  last thread never comes up so far. */
    readonly nearEnd: string;
    /** The agent's comment longer than any screen, and a thread of one short line. */
    readonly long: string;
    /** The reader's thread under an open question, a level down in the outline. */
    readonly nested: string;
    /** The reader's own thread longer than any screen, which she can edit (A24). */
    readonly mine: string;
    readonly short: string;
    readonly wordEnds: string;
    /** The rows of one six-level thread, from its root to its sixth level. */
    readonly deep: readonly string[];
  };
  readonly asks: {
    /** An ask the agent asked and nobody answered, and the spec's question. */
    readonly open: string;
    readonly specQuestion: string;
  };
  /** Each decision's drawn node: an answered ask's spec block, or a `decision` block. */
  readonly decisions: Readonly<Record<keyof typeof DECISIONS, string>>;
  /** The check that serves the four statements of `FOUR_SERVED` together, and those statements'
   *  node ids in order: A22 reads the second among the other parents of its drawing under the
   *  first. */
  readonly fourServed: { readonly check: string; readonly statements: readonly string[] };
  /** The statement whose words changed after its decision named it. */
  readonly changedSince: string;
  /** The day the seed was written, as the page's short form draws it. */
  readonly writtenAt: string;
  readonly landing: { readonly key: string; readonly question: string };
}

/** `count` requests, ten at a time, each answered at its index. A batch is sent once the one
 *  before it has answered, so each request is written after every request of the batches before
 *  its own: the order the page draws asks and comments in. */
async function inTens<T>(count: number, send: (index: number) => Promise<T>): Promise<T[]> {
  const answers: T[] = [];
  for (let start = 0; start < count; start += 10) {
    const batch = await Promise.all(
      Array.from({ length: Math.min(10, count - start) }, (_unused, at) => send(start + at))
    );
    answers.push(...batch);
  }
  return answers;
}

/** `count` requests of writes whose order nothing draws, ten in flight at a time: each of ten
 *  workers takes the next index once its last request has answered, so one long request - the
 *  check of 79 results, each written after the one before - holds up no other. Each answer stands
 *  at its index. */
async function tenInFlight<T>(count: number, send: (index: number) => Promise<T>): Promise<T[]> {
  const answers: T[] = new Array(count);
  let next = 0;
  const worker = async (): Promise<void> => {
    while (next < count) {
      const at = next;
      next += 1;
      answers[at] = await send(at);
    }
  };
  await Promise.all(Array.from({ length: Math.min(10, count) }, worker));
  return answers;
}

/** Fails with `message` unless `holds`: the reader's way of saying the seed is not whole, which
 *  `viewsSeedOnce` reads as "write it". */
function held(holds: boolean, message: string): void {
  if (!holds) throw new Error(`the views seed: ${message}`);
}

function specDocument(): string {
  const blocks = [
    `:::callout{#${SUMMARY_BLOCK_ID} title="What this issue is"}\n${SUMMARY_SENTENCES.join(" ")}\n:::`,
  ];
  for (let index = 1; index <= VIEWS_SIZES.statements; index += 1) {
    blocks.push(`:::requirement{#${requirementBlockId(index)}}\n${statementWords(index)}\n:::`);
  }
  blocks.push(`:::ask{#${SPEC_QUESTION_BLOCK} urgency="med"}\n${SPEC_QUESTION}\n:::`);
  return `${blocks.join("\n\n")}\n`;
}

function verificationDocument(key: string): string {
  const blocks = CHECK_PLANS.map((plan) => {
    const serves =
      plan.serves.length === 0
        ? ""
        : ` serves="${plan.serves.map((one) => specBlockRef(key, requirementBlockId(one))).join(" ")}"`;
    // A Cannot tell check runs after the merge, so its pass at a commit no branch holds is one
    // nothing can place once the App is gone; every other check runs before the merge and
    // records its negative control, which a before-merge pass needs.
    const after = plan.state === "unmarked";
    const control = after
      ? ""
      : ' negative_control="Draw the row with no state and the run fails."';
    const run =
      plan.index === COMMAND_CHECK ? LONG_COMMAND : "bun run e2e -- e2e/issue-page-views.e2e.ts";
    return (
      `:::check{#${checkBlockId(plan.index)}${serves} surface="browser" run="${run}"` +
      ` when="${after ? "after_merge" : "before_merge"}"${control}}\n${checkWords(plan.index)}\n:::`
    );
  });
  return `How the views are proved.\n\n${blocks.join("\n\n")}\n`;
}

function childVerification(parent: string, child: number, checks: number): string {
  const serves = specBlockRef(parent, requirementBlockId(COVERED_STATEMENT));
  const blocks = Array.from(
    { length: checks },
    (_unused, at) =>
      `:::check{#${checkBlockId(at + 1)} serves="${serves}" surface="browser" run="bun run e2e"` +
      ` when="before_merge" negative_control="Draw no row and the run fails."}\n` +
      `Check ${at + 1} of child ${child} proves the covered statement.\n:::`
  );
  return `How child ${child} proves the parent.\n\n${blocks.join("\n\n")}\n`;
}

function childPlan(key: string, child: number): string {
  const task = (index: number) => `dispatch://${key}/artifact/plan-md#b-${planTaskBlockId(index)}`;
  const blocks = [1, 2, 3, 4].map(
    (index) =>
      `:::plan_task{#${planTaskBlockId(index)}${index > 1 ? ` needs="${task(index - 1)}"` : ""}}\n` +
      `Step ${index} of child ${child} is one task of its part.\n:::`
  );
  return `How child ${child} gets built.\n\n${blocks.join("\n\n")}\n`;
}

/** Which step step `index` needs: the chain of 13, the chain of 7 beside it, and after them a
 *  step of each five that needs the one before it. */
function neededStep(index: number): number | undefined {
  if (index >= 2 && index <= 13) return index - 1;
  if (index >= 15 && index <= 20) return index - 1;
  if (index > 20 && index % 5 === 0) return index - 1;
  return undefined;
}

/** The statements step `index` serves. */
function servedBySteps(index: number): readonly number[] {
  if (index === SEVEN_PARENTS_STEP) return SEVEN_PARENTS;
  if (index === UNSERVING_STEP) return [];
  return [((index - 1) % VIEWS_SIZES.statements) + 1];
}

function planDocument(key: string): string {
  const task = (index: number) => `dispatch://${key}/artifact/plan-md#b-${planTaskBlockId(index)}`;
  const blocks = Array.from({ length: VIEWS_SIZES.planSteps }, (_unused, at) => {
    const index = at + 1;
    const served = servedBySteps(index);
    const serves =
      served.length === 0
        ? ""
        : ` serves="${served.map((one) => specBlockRef(key, requirementBlockId(one))).join(" ")}"`;
    const needed = neededStep(index);
    const needs = needed === undefined ? "" : ` needs="${task(needed)}"`;
    return `:::plan_task{#${planTaskBlockId(index)}${serves}${needs}}\nStep ${index} of the views is one task of the build.\n:::`;
  });
  return `How the views get built.\n\n${blocks.join("\n\n")}\n`;
}

function decisionsPart(key: string): string {
  const decision = (
    one: { readonly heading: string; readonly statements: readonly number[] },
    words: string,
    attributes = "",
    ending = ""
  ) => {
    const shaped = one.statements.map((index) => specBlockRef(key, requirementBlockId(index)));
    const ties = shaped.length === 0 ? "" : ` shaped="${shaped.join(" ")}"`;
    const named = shaped.length === 0 ? "" : ` Shapes ${shaped.join(" and ")}.`;
    return `:::decision{#${crypto.randomUUID()}${ties}${attributes}}\n### ${one.heading}\n\n${words}${named}${ending}\n:::`;
  };
  const d = DECISIONS;
  return `## Decisions\n\n${[
    decision(d.waiting, `${d.waiting.firstSentence} ${d.waiting.rest}`),
    decision(
      d.kept,
      `A word and a shape carry every state. ${d.kept.rest}`,
      "",
      `\n\n${d.kept.reasons}`
    ),
    decision(d.changed, d.changed.words),
    decision(
      d.unsure,
      `The reader folds what they choose to fold.\n\n${d.unsure.unsure}`,
      ' uncertainty="high"'
    ),
    decision(d.untied, "Every word the page draws stands in one table."),
    decision(d.replaced, "Replaced by the tree above.", ' replaced="true"'),
  ].join("\n\n")}\n`;
}

/** The fake GitHub's repository: the pull request merged at `HEAD_SHA`, which its title gives the
 *  issue, and `STRAY_SHA`, which the repository holds and no branch or pull request names. */
async function installRepository(key: string, repository: string): Promise<void> {
  await seedFakeGithub({
    [repository]: {
      branch_commits: { main: [HEAD_SHA] },
      commit_pulls: { [HEAD_SHA]: [PULL_NUMBER] },
      commits: [STRAY_SHA],
      contents: "read",
      installation_id: 412,
      pull_requests: "read",
      pulls: {
        [PULL_NUMBER]: {
          head_sha: HEAD_SHA,
          merge_commit_sha: HEAD_SHA,
          merged: true,
          merged_at: new Date().toISOString(),
          state: "closed",
          title: `${key} the views`,
        },
      },
    },
  });
}

/** One check's results, in turn, so the newest is the last: passes at the pull request's head, a
 *  check that failed failing there, and a Cannot tell check's passes at a commit no branch holds. */
async function recordResults(key: string, plan: CheckPlan): Promise<void> {
  const failing = plan.state === "failed";
  const stray = plan.state === "unmarked";
  for (let at = 0; at < plan.results; at += 1) {
    await recordCheckResult(
      key,
      {
        check: checkBlockId(plan.index),
        commit: stray ? STRAY_SHA : HEAD_SHA,
        failed: failing ? 2 : 0,
        negative_control: stray ? "" : "Removed the row's state and the run failed.",
        observed: failing ? `run ${at + 1}: 2 failed` : `run ${at + 1}: 1 passed`,
        role: "tester",
        run: "bun run e2e -- e2e/issue-page-views.e2e.ts",
        surface: "browser",
        verdict: failing ? "fail" : "pass",
      },
      { actor: recorderActor, as: "agent" }
    );
  }
}

/** Waits until each check of `wanted` reads the state it names, by the page's own rule
 *  (`checkStanding`), as `awaitSeededCheckStates` does for the issue-layout seed. */
async function awaitStates(key: string, wanted: ReadonlyMap<string, SeededState>): Promise<void> {
  const deadline = Date.now() + 60_000;
  for (;;) {
    const seen = new Map(
      ((await getIssueResults(key)).checks ?? []).map((check) => [
        check.block_id,
        checkStanding(check).state,
      ])
    );
    const differ = [...wanted].filter(([block, state]) => seen.get(block) !== state);
    if (differ.length === 0) return;
    if (Date.now() > deadline) {
      throw new Error(
        `${key}'s checks do not stand as seeded: ${differ
          .slice(0, 8)
          .map(([block, state]) => `${block} reads ${seen.get(block)}, want ${state}`)
          .join("; ")}`
      );
    }
    await pause(250);
  }
}

/** The 1,200 results in the order their states need (the file's head says why). */
async function seedResults(key: string, verificationId: string): Promise<void> {
  const first = CHECK_PLANS.filter((plan) => plan.results > 0 && plan.state !== "unmarked");
  await tenInFlight(first.length, (at) => {
    const plan = first[at];
    return plan === undefined ? Promise.resolve() : recordResults(key, plan);
  });
  const retracted = new Set(
    CHECK_PLANS.filter((plan) => plan.state === "retracted").map((plan) => checkBlockId(plan.index))
  );
  const recorded = (await getIssueResults(key)).checks ?? [];
  const withdrawn = recorded
    .filter((check) => retracted.has(check.block_id))
    .flatMap((check) => (check.results ?? []).map((result) => result.id));
  await tenInFlight(withdrawn.length, (at) =>
    retractCheckResult(
      withdrawn[at] ?? "",
      { reason: "The run was wrong." },
      { actor: recorderActor, as: "agent" }
    )
  );
  const older = CHECK_PLANS.filter((plan) => plan.state === "older");
  await editArtifact(verificationId, {
    ops: older.map((plan) => ({
      find: checkWords(plan.index),
      op: "replace",
      with: `Check ${plan.index} of the views holds its own state and its own shape.`,
    })),
  });
  await awaitStates(
    key,
    new Map(first.map((plan) => [checkBlockId(plan.index), plan.state] as const))
  );
  const stray = CHECK_PLANS.filter((plan) => plan.state === "unmarked");
  await tenInFlight(stray.length, (at) => {
    const plan = stray[at];
    return plan === undefined ? Promise.resolve() : recordResults(key, plan);
  });
  // With the App installed on nothing, the passes at a commit no branch holds are the ones the
  // page draws as Cannot tell; no read compared them while it was installed.
  await seedFakeGithub({});
  await awaitStates(
    key,
    new Map(CHECK_PLANS.map((plan) => [checkBlockId(plan.index), plan.state] as const))
  );
}

/** The 135 asks, 47 of them answered, and every open one handed to bob, so none waits on the
 *  reader. The two tied decisions are spec ask blocks: their `shaped` attributes belong to the
 *  ask nodes, and their answers are the person's decisions rather than agent restatements. */
async function seedAsks(key: string, specId: string): Promise<{ open: string }> {
  const d = DECISIONS;
  const answeredShapes = d.answered.statements
    .map((index) => specBlockRef(key, requirementBlockId(index)))
    .join(" ");
  const choseShapes = d.chose.statements
    .map((index) => specBlockRef(key, requirementBlockId(index)))
    .join(" ");
  await editArtifact(
    specId,
    {
      ops: [
        {
          after: "end",
          markdown:
            `:::ask{#${d.answered.block} urgency="high" shaped="${answeredShapes}"}\n${d.answered.question}\n:::\n\n` +
            `:::ask{#${d.chose.block} urgency="med" shaped="${choseShapes}"}\n${d.chose.question}\n\n` +
            `${d.chose.options.map((label) => `- ${label}`).join("\n")}\n:::\n`,
          op: "insert",
        },
      ],
    },
    asPlanner
  );
  const [answered, chose] = await Promise.all([
    awaitBlockAsk(key, d.answered.block),
    awaitBlockAsk(key, d.chose.block),
  ]);
  const otherAsks = await inTens(VIEWS_SIZES.asks - 3, async (at) => {
    const input = { question: `Which way does part ${at + 3} of the views go?`, urgency: "med" };
    return (await createAsk(key, input, asPlanner)).id;
  });
  const asks = [answered, chose, ...otherAsks];
  await answerAsk(answered, {
    expected_edited_at: null,
    selected: [],
    text: DECISIONS.answered.answer,
  });
  await answerAsk(
    chose,
    { expected_edited_at: null, selected: [DECISIONS.chose.option], text: "" },
    { login: OTHER_PERSON }
  );
  const byReader = asks.slice(2, VIEWS_SIZES.answeredByReader + 1);
  const byOther = asks.slice(VIEWS_SIZES.answeredByReader + 1, VIEWS_SIZES.answered);
  await inTens(byReader.length, (at) =>
    answerAsk(byReader[at] ?? "", { expected_edited_at: null, selected: [], text: "Yes." })
  );
  await inTens(byOther.length, (at) =>
    answerAsk(
      byOther[at] ?? "",
      { expected_edited_at: null, selected: [], text: "No." },
      { login: OTHER_PERSON }
    )
  );
  const open = asks.slice(VIEWS_SIZES.answered);
  await inTens(open.length, (at) => handAskOn(open[at] ?? "", OTHER_PERSON));
  const deadline = Date.now() + 20_000;
  for (;;) {
    const question = (await listIssueAsks(key)).find((ask) => ask.block_id === SPEC_QUESTION_BLOCK);
    if (question !== undefined) {
      await handAskOn(question.id, OTHER_PERSON);
      break;
    }
    held(
      Date.now() <= deadline,
      `the spec's question ${SPEC_QUESTION_BLOCK} was not indexed within 20 s`
    );
    await pause(100);
  }
  return { open: open[0] ?? "" };
}

/** The spec's decision blocks, their Keep, and the statement rewritten after its tie. The blocks
 *  are written as the planner's session (`asPlanner`), which the decisions read names as each
 *  agent decision's decider (`graphstore.AuthorOf` takes the session the write recorded), so A21
 *  reads those lines as the planner's. */
async function seedDecisions(key: string, specId: string): Promise<void> {
  await editArtifact(
    specId,
    { ops: [{ after: "end", markdown: decisionsPart(key), op: "insert" }] },
    asPlanner
  );
  const kept = ((await getIssueDecisions(key)).entries ?? []).find(
    (one) => one.kind === "agent" && one.text.includes(`### ${DECISIONS.kept.heading}\n`)
  );
  const keptBlock = kept?.document?.block_id ?? "";
  held(keptBlock !== "", "the spec holds no decision to Keep");
  await keepDecision(specId, keptBlock, kept?.text_sha256 ?? "");
  await editArtifact(specId, {
    ops: [
      {
        find: statementWords(CHANGED_SINCE_STATEMENT),
        op: "replace",
        with: `Statement ${CHANGED_SINCE_STATEMENT} of the views stands on a row of its own, as rewritten.`,
      },
    ],
  });
}

/** The 600 comments: 200 threads of the reader's - one quoting the spec's question, one under an
 *  open question, and one that asks a change of a decision - 78 of them five replies deep and
 *  two four, and the agent's long comment at the first level with the reader's reply to it. */
async function seedComments(key: string, question: string): Promise<void> {
  await createComment(key, {
    anchor: { artifact: "spec", quote: SPEC_QUESTION },
    body: "This note of the reader's hangs under the spec's question.",
  });
  await createComment(key, {
    anchor: { artifact: "spec", quote: DECISIONS.changed.words },
    body: DECISIONS.changed.change,
  });
  // Written before the reader's plain threads, so the last of those is still the outline's last
  // thread of hers (`ViewsSeed.comments.late`). The reader's reply makes it a thread a person
  // wrote in, which the outline draws (`historyIds`).
  const long = await createComment(
    key,
    {
      body: `${LONG_COMMENT_OPENING} It reads dispatch://${key} beside it.\n\n${longWords("near", LONG_COMMENT_WORDS)}`,
    },
    asPlanner
  );
  await createComment(key, { body: LONG_COMMENT_REPLY, reply_to: long.id });
  const plain = VIEWS_SIZES.threads - 2;
  const roots = await inTens(plain, async (at) => {
    const body =
      at === 4
        ? `${MINE_OPENING} It reads dispatch://${key} beside it.\n\n${longWords("mine", MINE_WORDS)}`
        : at === 2
          ? HASH_OPENING
          : at === 5
            ? WORD_ENDS_OPENING
            : `Thread ${at + 1} of the reader opens here.`;
    // Thread 4 is written under an open question, so the outline draws it under that question.
    const comment = await createComment(key, at === 3 ? { ask_id: question, body } : { body });
    return comment.id;
  });
  let parents = roots.slice(0, VIEWS_SIZES.deepThreads);
  for (let level = 2; level <= VIEWS_SIZES.depth; level += 1) {
    // The last two deep threads stop a level short, for the agent's comment and the reader's
    // reply to it: 600 in all.
    const under = level === VIEWS_SIZES.depth ? parents.slice(0, -2) : parents;
    parents = await inTens(under.length, async (at) => {
      const input = { body: `Reply ${level} in thread ${at + 1}.`, reply_to: under[at] ?? "" };
      const reply =
        level % 2 === 0
          ? await createComment(key, input, asPlanner)
          : await createComment(key, input);
      return reply.id;
    });
  }
}

/** The small issue: notes of the reader's, then an open question the agent asks, which waits on
 *  the reader and is the page's last thread. */
async function seedLanding(parent: string): Promise<void> {
  const issue = await createIssue({ force: true, project: VIEWS_PROJECT, title: LANDING_TITLE });
  for (let index = 1; index <= VIEWS_SIZES.landingNotes; index += 1) {
    // One note in five names the parent, so the page reads names after it has drawn its rows.
    const cites = index % 5 === 0 ? ` It reads dispatch://${parent} beside it.` : "";
    await createComment(issue.key, {
      body: `Note ${index} of the reader on the landing.${cites}\n\nIts second paragraph is a block of its own.`,
    });
  }
  const question = await createAsk(
    issue.key,
    { question: LANDING_QUESTION, urgency: "high" },
    asPlanner
  );
  // Handed to the reader by name, so it waits on her whoever the project's default assignee is.
  await handAskOn(question.id, VIEWS_READER);
}

/** Writes the seed's parent, titled `title`, with its children, its documents, asks, decisions,
 *  results and comments (the file's head), and answers its key. */
async function writeParent(title: string): Promise<string> {
  // The spec is the planner's, so its statements - the one of 12,000 words among them - are an
  // agent's words, which `main` cuts at six lines (A25).
  const parent = await createIssue(
    { force: true, project: VIEWS_PROJECT, spec: specDocument(), title },
    asPlanner
  );
  const key = parent.key;
  // A repository of this seed's own, read afresh while the App is installed: the server keeps
  // what it last read of a repository across rows (`seedIssueWithDocuments` says why).
  const repository = `${REPOSITORY}-${crypto.randomUUID().slice(0, 8)}`;
  await installRepository(key, repository);
  await patchIssue(key, {
    external_links: [
      { kind: "github_pr", url: `https://github.com/${repository}/pull/${PULL_NUMBER}` },
    ],
    repo: repository,
  });
  const split = [28, 28, 27];
  for (const [at, checks] of split.entries()) {
    const child = await createIssue({
      force: true,
      parent: key,
      project: VIEWS_PROJECT,
      title: `Child ${at + 1} of the views`,
    });
    await createIssueArtifact(child.key, {
      content: childVerification(key, at + 1, checks),
      name: "verification.md",
    });
    await createIssueArtifact(child.key, {
      content: childPlan(child.key, at + 1),
      name: "plan.md",
    });
  }
  const verification = await createIssueArtifact(key, {
    content: verificationDocument(key),
    name: "verification.md",
  });
  await createIssueArtifact(key, { content: planDocument(key), name: "plan.md" });
  const specId = parent.primary_artifact_id ?? "";
  const asks = await seedAsks(key, specId);
  await seedDecisions(key, specId);
  await seedResults(key, verification.artifact.id);
  await seedComments(key, asks.open);
  return key;
}

/** Writes the whole seed into an emptied database. */
async function writeViewsSeed(): Promise<void> {
  await createProject({ key: VIEWS_PROJECT, name: "Views" });
  const key = await writeParent(PARENT_TITLE);
  // The second reader signs in once, so a row can open the page as a person none of the seed's
  // questions waits on (A23).
  await userHeaders(SECOND_READER);
  await seedLanding(key);
}

/** Reads the seed back from the stack's database and fails, naming the count, unless it is whole:
 *  the design's part 2 sizes, asserted once for every row that reads them. */
export function readViewsSeed(): Promise<ViewsSeed> {
  return readParent((issues) => issues.find((issue) => issue.title === PARENT_TITLE));
}

/** Reads back the parent `pick` finds among the project's issues, with the seed's landing issue
 *  beside it, and fails, naming the count, unless the parent holds the design's part 2 sizes. */
async function readParent(
  pick: (issues: readonly IssueSummary[]) => IssueSummary | undefined
): Promise<ViewsSeed> {
  const issues = await listIssues(VIEWS_PROJECT);
  const parent = pick(issues);
  const landing = issues.find((issue) => issue.title === LANDING_TITLE);
  held(
    parent !== undefined && landing !== undefined,
    "the project holds no parent or no landing issue"
  );
  const key = parent?.key ?? "";
  const children = issues
    .filter((issue) => issue.parent === key)
    .map((issue) => issue.key)
    .sort();
  held(children.length === VIEWS_SIZES.children, `${key} has ${children.length} children`);
  const issue = await getIssue(key);
  // Each document's slug, from the issue's own artifacts, which hold every document of a role.
  const slugOf = new Map((issue.artifacts ?? []).map((artifact) => [artifact.id, artifact.slug]));
  const slug = (role: string, id: string | null | undefined): string => {
    const found = slugOf.get(id ?? "");
    held(found !== undefined, `${key} holds no ${role} document`);
    return found ?? "";
  };
  const slugs = {
    plan: slug("plan", issue.plan_artifact_id),
    spec: slug("spec", issue.primary_artifact_id),
    verification: slug("Verification", issue.verification_artifact_id),
  };
  const statement = (index: number) => blockNodeId(slugs.spec, requirementBlockId(index));
  // The reads are independent of each other, so they are sent at once; what each must hold is
  // checked in the order below.
  const [coverageRead, resultsRead, planBlocks, comments, asks, decisionsRead, landingAsks] =
    await Promise.all([
      getIssueCoverage(key),
      getIssueResults(key),
      getArtifactBlocks(issue.plan_artifact_id ?? ""),
      listComments(key),
      listIssueAsks(key),
      getIssueDecisions(key),
      listIssueAsks(landing?.key ?? ""),
    ]);

  const coverage = coverageRead.requirements ?? [];

  held(
    coverage.length === VIEWS_SIZES.statements,
    `${key}'s spec holds ${coverage.length} statements, not ${VIEWS_SIZES.statements}`
  );
  const covered = coverage.find((one) => one.block_id === requirementBlockId(COVERED_STATEMENT));
  held(
    covered?.checks === VIEWS_SIZES.coveredChecks,
    `the covered statement's coverage counts ${covered?.checks}, not ${VIEWS_SIZES.coveredChecks}`
  );
  // A seed written before the wrapping statement's first line was made long holds every count and
  // not this one: A1 and A22 read its step's link three lines tall in Steps at 390×844.
  const wrapping = coverage.find((one) => one.block_id === requirementBlockId(WRAPPING_STATEMENT));
  held(
    wrapping?.text.includes(WRAPPING_WORDS) === true,
    `statement ${WRAPPING_STATEMENT} does not hold the words whose first line wraps in Steps`
  );

  const results = resultsRead.checks ?? [];
  held(
    results.length === VIEWS_SIZES.ownChecks,
    `${key}'s Verification document holds ${results.length} checks, not ${VIEWS_SIZES.ownChecks}`
  );
  const resultCount = results.reduce((sum, check) => sum + (check.results ?? []).length, 0);
  held(resultCount === VIEWS_SIZES.results, `${key}'s checks hold ${resultCount} results`);
  const states = new Map(results.map((check) => [check.block_id, checkStanding(check).state]));
  const misread = CHECK_PLANS.filter((plan) => states.get(checkBlockId(plan.index)) !== plan.state);
  held(
    misread.length === 0,
    `${misread.length} checks do not stand as seeded, the first ${checkBlockId(misread[0]?.index ?? 0)}`
  );

  const steps = planBlocks.filter((block) => block.type === "plan_task");
  held(
    steps.length === VIEWS_SIZES.planSteps,
    `${key}'s plan holds ${steps.length} steps, not ${VIEWS_SIZES.planSteps}`
  );

  held(
    comments.length === VIEWS_SIZES.comments,
    `${key} holds ${comments.length} comments, not ${VIEWS_SIZES.comments}`
  );
  const byBody = (body: string) => comments.find((comment) => comment.body === body)?.id ?? "";
  const deep = [byBody("Thread 1 of the reader opens here.")];
  for (let level = 2; level <= VIEWS_SIZES.depth; level += 1) {
    deep.push(byBody(`Reply ${level} in thread 1.`));
  }
  held(
    deep.every((id) => id !== ""),
    "the six-level thread is not whole"
  );
  held(
    comments.some((comment) => comment.body.startsWith(LONG_COMMENT_OPENING)) &&
      comments.some((comment) => comment.body === LONG_COMMENT_REPLY) &&
      comments.some((comment) => comment.body.startsWith(MINE_OPENING)) &&
      byBody("Thread 10 of the reader opens here.") !== "" &&
      comments.some(
        (comment) =>
          comment.body === "Thread 4 of the reader opens here." && comment.ask_id !== null
      ),
    "the agent's long comment and its reply, the short thread or the thread under a question is missing"
  );

  held(
    asks.length === VIEWS_SIZES.asks,
    `${key} holds ${asks.length} asks, not ${VIEWS_SIZES.asks}`
  );
  const answered = asks.filter((ask) => ask.state === "answered").length;
  held(answered === VIEWS_SIZES.answered, `${key} holds ${answered} answered asks`);
  const waiting = asks.filter(
    (ask) => ask.state === "open" && ask.waiting_on_person === VIEWS_READER
  ).length;
  held(waiting === 0, `${waiting} of ${key}'s open asks wait on the reader`);
  const specQuestion = asks.find((ask) => ask.block_id === SPEC_QUESTION_BLOCK)?.id ?? "";
  const open = asks.find((ask) => ask.state === "open" && ask.block_id == null)?.id ?? "";

  const decided = decisionsRead.entries ?? [];
  const decisionOf = (heading: string) => {
    const block =
      decided.find((one) => one.kind === "agent" && one.text.includes(`### ${heading}\n`))?.document
        ?.block_id ?? "";
    held(block !== "", `the spec holds no decision headed "${heading}"`);
    return blockNodeId(slugs.spec, block);
  };
  const decisions = Object.fromEntries(
    Object.entries(DECISIONS).map(([kind, decision]) => {
      if ("block" in decision) {
        const ask = decided.find(
          (one) =>
            one.node.kind === "ask" &&
            one.document?.block_id === decision.block &&
            one.answer_state === "answered"
        );
        held(ask !== undefined, `the spec holds no answered ask ${decision.block}`);
        return [kind, blockNodeId(slugs.spec, decision.block)];
      }
      return [kind, decisionOf(decision.heading)];
    })
  ) as Record<keyof typeof DECISIONS, string>;

  const landingQuestion = landingAsks.find((ask) => ask.waiting_on_person === VIEWS_READER);
  held(landingQuestion !== undefined, "the landing issue's question waits on nobody");

  const step = (index: number) => blockNodeId(slugs.plan, planTaskBlockId(index));
  // The reader's plain threads, oldest first: a comment under no comment and no ask. A reply in
  // a thread under an ask carries no `reply_to` either, since the server stores the thread's head
  // there and the head of such a thread is the ask (`threadHeadOf` in the API's
  // comment_create.go), so `reply_to` alone would name thread 4's last reply as the last thread.
  const plainThreads = comments.filter(
    (comment) => comment.reply_to === null && comment.ask_id === null && comment.answers === null
  );
  return {
    asks: { open, specQuestion },
    changedSince: statement(CHANGED_SINCE_STATEMENT),
    checks: CHECK_PLANS.map((plan) => ({
      id: blockNodeId(slugs.verification, checkBlockId(plan.index)),
      state: plan.state,
    })),
    children,
    command: blockNodeId(slugs.verification, checkBlockId(COMMAND_CHECK)),
    comments: {
      anchored: byBody("This note of the reader's hangs under the spec's question."),
      change: byBody(DECISIONS.changed.change),
      deep,
      early: byBody("Thread 2 of the reader opens here."),
      hash: byBody(HASH_OPENING),
      late: plainThreads.at(-1)?.id ?? "",
      long: comments.find((comment) => comment.body.startsWith(LONG_COMMENT_OPENING))?.id ?? "",
      mine: comments.find((comment) => comment.body.startsWith(MINE_OPENING))?.id ?? "",
      nested: byBody("Thread 4 of the reader opens here."),
      nearEnd: plainThreads.at(-30)?.id ?? "",
      short: byBody("Thread 10 of the reader opens here."),
      wordEnds: byBody(WORD_ENDS_OPENING),
    },
    covered: statement(COVERED_STATEMENT),
    decisions,
    fourServed: {
      check: blockNodeId(slugs.verification, checkBlockId(FOUR_SERVED_CHECK)),
      statements: FOUR_SERVED.map(statement),
    },
    key,
    landing: { key: landing?.key ?? "", question: landingQuestion?.id ?? "" },
    long: statement(LONG_STATEMENT),
    mostResults: blockNodeId(slugs.verification, checkBlockId(MOST_RESULTS_CHECK)),
    needing: step(NEEDING_STEP),
    otherParents: SEVEN_PARENTS.slice(1).map(statement),
    repository: issue.repo ?? "",
    sevenParents: step(SEVEN_PARENTS_STEP),
    slugs,
    statements: Array.from({ length: VIEWS_SIZES.statements }, (_unused, at) => statement(at + 1)),
    steps: Array.from({ length: VIEWS_SIZES.planSteps }, (_unused, at) => step(at + 1)),
    unreadable: {
      block: checkBlockId(UNREADABLE_CHECK),
      id: blockNodeId(slugs.verification, checkBlockId(UNREADABLE_CHECK)),
    },
    unserving: step(UNSERVING_STEP),
    writtenAt: parent?.created_at ?? "",
    wrapping: step(WRAPPING_STEP),
  };
}

/**
 * The seed the file's rows read: the one the stack's database holds where it is whole, and
 * otherwise an emptied database with the seed written into it (the file's head says why). A
 * database the reader finds nothing whole in - none of it, or a seed a timed-out worker left
 * half written - is emptied and written again, and the reader then reads it, failing the file's
 * setup on the first count it does not hold.
 */
export async function viewsSeedOnce(): Promise<ViewsSeed> {
  try {
    return await readViewsSeed();
  } catch {
    // Nothing whole is there: the read's own message is no failure of this file's, and the read
    // after the write below says what is missing if the write left anything out.
  }
  await resetDatabase();
  await writeViewsSeed();
  return readViewsSeed();
}

/**
 * A copy of the seed's parent, titled `title`, for a row of B10 to B12 whose write of another
 * session cannot be taken back - an ask, which stays once asked, a reply, and a deleted comment,
 * which keeps its row as its deleted line - and so would change the seed every later row reads.
 * It is written by the writes that write the seed's parent, at the same counts, and read back as
 * `readViewsSeed` reads the seed, failing on the first count it does not hold, with the seed's
 * landing issue beside it.
 */
export async function writeViewsCopy(title: string): Promise<ViewsSeed> {
  const key = await writeParent(title);
  return readParent((issues) => issues.find((issue) => issue.key === key));
}

/** Fails the row unless the seed it reads is the one this file asserts. */
export function expectSeedRead(seed: ViewsSeed | undefined): ViewsSeed {
  expect(seed, "the file's setup read no views seed").toBeDefined();
  return seed as ViewsSeed;
}

/** What a focus row (F1 to F6, check `c-focus`) reads of the small issue it writes for itself. */
export interface FocusIssue {
  readonly key: string;
  readonly specArtifactId: string;
  /** The node id of each of its three agent decisions, in spec order, each waiting for the
   *  reader's review and tied to one statement. */
  readonly decisions: readonly string[];
  /** Each decision block's id, in the same order, which a delete takes away whole. */
  readonly decisionBlocks: readonly string[];
}

/** The words of decision `index` of a focus issue, tied to its statement `index`. */
function focusDecision(key: string, index: number): { block: string; markdown: string } {
  const block = crypto.randomUUID();
  const shaped = specBlockRef(key, requirementBlockId(index));
  return {
    block,
    markdown:
      `:::decision{#${block} shaped="${shaped}"}\n## Decision ${index} of the focus rows\n\n` +
      `Decision ${index} of the focus rows holds its own place. Shapes ${shaped}.\n:::`,
  };
}

/**
 * A small issue of the reader's own for one focus row, written in the views' project beside the
 * seed: a spec with three statements and three agent decisions, and a Verification document of
 * three checks. Each decision ties one statement, so each waits for her review. Each focus row
 * writes its own, since each changes what it reads - an approval answered, a decision deleted or
 * kept, a document edited - and the rows and the seed must read the same counts on a second run
 * over the same database. Waits until the decisions read holds each decision tied and waiting.
 */
export async function writeFocusIssue(title: string): Promise<FocusIssue> {
  const statements = [1, 2, 3].map(
    (index) =>
      `:::requirement{#${requirementBlockId(index)}}\nStatement ${index} of the focus rows holds.\n:::`
  );
  const issue = await createIssue({
    force: true,
    project: VIEWS_PROJECT,
    spec: `${statements.join("\n\n")}\n`,
    title,
  });
  const key = issue.key;
  await patchIssue(key, { assignee: VIEWS_READER });
  const checks = [1, 2, 3].map(
    (index) =>
      `:::check{#${checkBlockId(index)} serves="${specBlockRef(key, requirementBlockId(index))}" surface="browser"` +
      ` run="bun run e2e" when="before_merge" negative_control="Draw no row and the run fails."}\n` +
      `Check ${index} of the focus rows holds.\n:::`
  );
  await createIssueArtifact(key, {
    content: `How the focus rows are proved.\n\n${checks.join("\n\n")}\n`,
    name: "verification.md",
  });
  const words = [1, 2, 3].map((index) => focusDecision(key, index));
  const specArtifactId = issue.primary_artifact_id ?? "";
  await editArtifact(
    specArtifactId,
    {
      ops: [
        {
          after: "end",
          markdown: `${words.map((one) => one.markdown).join("\n\n")}\n`,
          op: "insert",
        },
      ],
    },
    asPlanner
  );
  const deadline = Date.now() + 20_000;
  for (;;) {
    const read = (await getIssueDecisions(key)).entries ?? [];
    const waiting = read.filter(
      (one) =>
        one.waiting_review &&
        (one.shaped ?? []).length > 0 &&
        words.some((word) => word.block === one.document?.block_id)
    );
    if (waiting.length === words.length) break;
    held(Date.now() <= deadline, `${key}'s decisions are not all tied and waiting within 20 s`);
    await pause(100);
  }
  const spec = (await getIssue(key)).artifacts?.find((artifact) => artifact.id === specArtifactId);
  held(spec !== undefined, `${key} holds no spec`);
  return {
    decisionBlocks: words.map((one) => one.block),
    decisions: words.map((one) => blockNodeId(spec?.slug ?? "", one.block)),
    key,
    specArtifactId,
  };
}
