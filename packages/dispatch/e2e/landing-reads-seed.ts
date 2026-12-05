import { INBOX_THREAD_KINDS } from "@legion/contracts";
import {
  type Browser,
  type BrowserContext,
  expect,
  type Locator,
  type Page,
} from "@playwright/test";

import type { GraphReferences, LandingResponse, Message } from "../web/src/api/types";
import { rowLastActivityAt } from "../web/src/features/inbox/list-row";
import { compareTimestamps } from "../web/src/lib/timestamps";
import { setLiveSessions } from "./agents";
import {
  answerAsk,
  baseUrl,
  createAgentMessage,
  createArtifactAsk,
  createArtifactComment,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  createProjectDocument,
  dashboardOrigin,
  getArtifactText,
  getAsk,
  getInbox,
  getIssue,
  getIssueDecisions,
  getIssueResults,
  listArtifactComments,
  listIssueAsks,
  listMyReplies,
  recordCheckResult,
  replyToMessageDelivery,
} from "./api";
import { documentEditor } from "./editor";
import { inboxList, inboxPane } from "./inbox-pane";
import {
  asSession,
  indexedRow,
  seedAskThread,
  seedCommentThread,
  seedMessageThread,
  sessionActor,
  THREAD_SESSION,
} from "./inbox-threads";
import { specDocument } from "./issue-layout-seed-text";
import { nodeRow, rowWords } from "./issue-page-g";
import { referencesTo } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { LANDING_PATH } from "./landing";
import { issueReferenceName } from "./reference-surfaces";
import { asUser } from "./users";

/**
 * What `e2e/landing-reads.e2e.ts` and `e2e/landing-reads-held-chunks.e2e.ts` land on: the world
 * they seed, the checks that read each part of that world back before anything is measured, the
 * landings that open it and the one way a landing's context is opened (`openLanding`). Each row
 * file holds its measurement and its test; this file holds what they measure, so a landing and
 * the seed it opens are read side by side.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */

/** The bound on each issue landing, the outline reader's included: at most this many reads. */
const ISSUE_READ_BOUND = 12;

/** The landings, in the order the row drives them. The assertion names the same list, so a
 *  landing dropped from here fails the row rather than quietly shrinking what "every page"
 *  covers. */
export const PAGES = [
  "issue page",
  "board",
  "inbox",
  "document page",
  "issue page of an outline reader",
  "issue page of an outline reader with Dashboard's chunk held",
  "inbox opened on a comment thread",
  "inbox opened on an issue message thread",
  "inbox opened on an agent's direct reply",
  "document page holding an open ask",
  "document page holding a comment that cites an issue",
  "issue page opened on its Plan tab",
  "issue page opened on its Conversation tab",
  "issue page of an outline reader opened on its children",
  "inbox below the reading column's width",
] as const;

/**
 * One read of one landing: a GET under `/api/` or `/auth/`, with the time it started, the time
 * its response arrived, both in milliseconds from the navigation that began the landing, and the
 * status it was answered with.
 *
 * The two times are `performance.now()` readings taken as Playwright hands over the request and
 * the response, and they are fractions rather than whole milliseconds on purpose. Two events of
 * one landing can fall in the same millisecond - a cached answer, or a read the browser sends the
 * instant one lands - and read at whole-millisecond resolution a response and a request that did
 * not wait for it compare equal, which the grouping below would read as the start of a new wave.
 * The clock is monotonic and the events arrive in the order the browser raised them, so the
 * fractions keep that order and a wave is cut only where the browser really did wait.
 *
 * `respondedAt` and `status` are the fields written after the fact, by the response listener.
 * `respondedAt` stands at `Number.POSITIVE_INFINITY` while no response has come back, which is
 * the honest reading for the grouping - a read that was never answered inside the window started
 * nothing inside it - and `status` stays undefined.
 */
export interface Read {
  readonly pathname: string;
  readonly search: string;
  readonly startedAt: number;
  respondedAt: number;
  status?: number;
}

/** One page this row lands on cold. */
export interface Landing {
  /** What the report calls it; one of `PAGES`. */
  readonly name: (typeof PAGES)[number];
  /** The address the cold navigation opens. */
  readonly address: string;
  /** This page's own content, which is what the measurement window ends at. */
  readonly content: (page: Page) => Locator;
  /** Whether `read` is this page's own data, as against the shell's. The reads before the first
   *  such read are the ones the shell makes before the page can even ask for what it shows. */
  readonly ownData: (read: Read) => boolean;
  /** The page's own route chunk, which the entry starts beside the landing read
   *  (`web/src/app.tsx`, `preloadRouteChunk`). The Inbox has none: the entry itself draws it, so
   *  there is no chunk of its own to start. */
  readonly routeChunk?: RegExp;
  /** Sets up the reader's state in the landing's own context before its navigation: the landing
   *  of a reader who turned the new issue page on stores that choice here (`withIssuePage`),
   *  since each landing is a context of its own. It holds no chunk; `hold` does. */
  readonly prepare?: (context: BrowserContext) => Promise<void>;
  /** Holds a chunk in the landing's own context before its navigation, where the landing is one
   *  that holds a chunk. It stands apart from `prepare` so that a row which holds chunks of its
   *  own (`e2e/landing-reads-held-chunks.e2e.ts`) can set up the reader's state without it. */
  readonly hold?: (context: BrowserContext) => Promise<void>;
  /** Who the landing is signed in as, alice where it names nobody. Each Inbox opened on a thread
   *  has a reader of its own, since the Inbox opens on its reader's top row and each reader has
   *  one. */
  readonly reader?: string;
  /** The bound on the landing's reads, at most `ISSUE_READ_BOUND`, where there is one: each
   *  issue page has one, the default page's on any tab and the outline reader's. Every landing,
   *  whatever it reads, is held to at most `WAVE_BOUND` waves. */
  readonly readBound?: number;
  /** What the page opens to draw its own content, where that is one item of several the page
   *  could open - an Inbox's question or thread, a document's ask or comment, a tab's plan or
   *  ask, an outline's task - which its failure names where it never draws it. */
  readonly opens?: string;
  /** The viewport the tab opens at before its navigation, where the landing measures a width
   *  other than the project's default - an Inbox below `READING_PANE_QUERY` (1280 px), which
   *  draws no reading column and sends no `column=1`. */
  readonly viewport?: { readonly height: number; readonly width: number };
}

/** What the seed left behind for the landings to open. */
interface World {
  readonly inboxAsk: InboxAsk;
  /** The Inbox of each reader of their own, opened on a thread of theirs. */
  readonly inboxComment: InboxThread;
  readonly inboxMessage: InboxThread;
  readonly inboxAgent: InboxThread;
  readonly issue: string;
  /** The first issue's status as the seed created it, which a reference to it is named by. */
  readonly issueStatus: string;
  /** The slug of the project document the document landing opens. It is a document of the
   *  project and not of the issue, because `/issues/:key/*` is the issue page's own route: an
   *  issue artifact drawn there is the issue page again with another document in it, while
   *  `/projects/:key/documents/:slug` is `DocumentPage`'s own chunk and its own read chain. The
   *  page's Referenced by panel lists the outline reader's plan task that cites it, whose words
   *  cite two other project documents beside it, budget.md and timing.md, and the page names each
   *  of the three it draws in that row (`documentSeed`). */
  readonly document: string;
  readonly documentAsk: DocumentAsk;
  readonly documentComment: DocumentComment;
  readonly outline: OutlineIssue;
  readonly planTab: PlanTab;
  readonly conversationTab: ConversationTab;
  readonly outlineTab: OutlineTab;
}

/** The title of `World.issue`. Every text of the seed that cites an issue cites this one, and
 *  each page draws the citation as a link reading this title once the read that names it has
 *  answered. */
const ISSUE_TITLE = "Measure the landing waterfall";

/**
 * The Inbox's first row: an open question written as a decision block in an issue's spec, which
 * waits on the reader, so the Inbox opens its pane on it and draws it in that issue's document
 * (`DecisionBody` in `web/src/features/inbox/ReadingPane.tsx`). Its issue has a priority and no
 * other row of the reader's Inbox has one, so it stands first in the Inbox's default order, the
 * priority bands and then the newest row in each (`web/src/features/inbox/grouping.ts`).
 */
interface InboxAsk {
  readonly id: string;
  /** The decision block's id, which the pane draws the question in. */
  readonly block: string;
  readonly issue: string;
  readonly question: string;
}

/** The decision block of `InboxAsk`, and the words it asks. */
const INBOX_ASK_BLOCK = "count-waves";
const INBOX_ASK_QUESTION = "Which waves does the Inbox count?";

/**
 * A thread one reader's Inbox opens on: one the reader wrote in, whose newest reply is somebody
 * else's and cites `World.issue` by its key, so the pane draws that key with the issue's title
 * only once the read that names it has answered. The reader writes nowhere else and nothing
 * waits on them, so the thread is the one row of their Inbox: the top row of the default order,
 * which the Inbox's column opens as it lands. The `seed*Thread` helpers of `e2e/inbox-threads.ts`
 * write each root as alice, whose Inbox opens on `InboxAsk`, so each root here is written as its
 * own reader instead.
 */
interface InboxThread {
  /** The person whose Inbox it is, who wrote the thread's root. */
  readonly reader: string;
  /** The thread's kind as the reader's Inbox route answers it (`MyReplyRow.kind`). */
  readonly kind: "agent" | "comment" | "message";
  /** The thread's id: its root comment's, its root message's, or the one-off message's. */
  readonly thread: string;
  /** The newest reply's id, which the pane draws as the thread's turn of that id. */
  readonly reply: string;
}

/** The reader of each Inbox opened on a thread, by the thread's kind. */
const INBOX_READERS = { agent: "gus", comment: "erin", message: "fiona" } as const;

/** A project document holding one open ask, asked on the document, whose words cite nothing: the
 *  page waits on the ask and not on a name. */
interface DocumentAsk {
  readonly artifact: string;
  readonly ask: string;
  readonly question: string;
  readonly slug: string;
}

/** A project document holding one comment, which cites `World.issue` by its key. */
interface DocumentComment {
  readonly artifact: string;
  readonly comment: string;
  readonly slug: string;
}

/** An issue whose plan's two tasks each cite a project document of their own as a `dispatch://`
 *  reference, which the Plan tab's editor names before it draws the plan. */
interface PlanTab {
  readonly key: string;
  readonly plan: string;
  /** Each project document a task cites: its reference, and the name the editor draws it by. */
  readonly cited: readonly { readonly name: string; readonly reference: string }[];
}

/** An issue with one answered ask, whose answer cites `World.issue` by its key. */
interface ConversationTab {
  readonly ask: string;
  readonly key: string;
}

/** An issue of the outline reader's opened on its children, an address other than its own and
 *  Dashboard's: it has one child, which that address names, and its plan's one task cites
 *  `World.issue` by its address on this dashboard. */
interface OutlineTab {
  readonly child: string;
  /** The dashboard URL of `World.issue` the task writes. */
  readonly issueUrl: string;
  readonly key: string;
  readonly plan: string;
  /** The task's node id, which its row of the outline carries (`blockNodeId`,
   *  `web/src/features/issue-page/statement-rules.ts`). */
  readonly task: string;
}

/**
 * The outline reader's issue: one whose outline draws a plan, a Verification document and a
 * decisions document, and whose Dashboard cites references, so the waits of the new page on what
 * an issue holds are all on this page. Each address one of its texts cites is named by that text
 * alone, so a names read that went out without it would have to be asked again:
 *
 * - its plan's first task cites three project documents, rollout.md, timing.md and budget.md, the
 *   last as a dashboard URL of this server (`OutlineIssue.budgetUrl`), which the page asks for in
 *   its `dispatch://` form; its second task's words run past the runes of a block's stored
 *   excerpt (`EXCERPT_RUNES`) and cite a fourth, waves.md, only there. No node of the tree holds
 *   any of the four, and the outline reads each one's name from the answer that gives the task
 *   its words;
 * - its Verification document's one check has one recorded result, whose observed words cite a
 *   comment of `World.issue` that only the result names;
 * - its decisions document holds one decision;
 * - its Dashboard lists an open question waiting on the reader and three unread threads, a
 *   comment's, a message's and an ask's, and each of those four cites `World.issue` by its key.
 */
interface OutlineIssue {
  readonly key: string;
  readonly plan: string;
  readonly verification: string;
  readonly decisions: string;
  /** The dashboard URL of budget.md the plan's first task writes. */
  readonly budgetUrl: string;
  /** The `dispatch://` reference of waves.md, which the plan's second task cites past its
   *  excerpt. */
  readonly wavesRef: string;
  /** The test id of each Dashboard item that cites `World.issue`: the open question, then the
   *  comment, the message and the ask thread. */
  readonly items: readonly string[];
}

/** The runes of a block's stored excerpt (`BlockExcerptRunes` in
 *  `packages/envoy/internal/dispatch/refs/heads.go`), which is the name a names read answers for a
 *  plan task: the plan's second task cites waves.md past them, so only its whole words cite it. */
const EXCERPT_RUNES = 480;

/** What one seed check found: a line naming each part it read back, and a fault for each part
 *  the seed lacks. */
interface SeedCheck {
  readonly faults: string[];
  readonly lines: string[];
}

/** The world the landings open: one project with a document of its own, one issue with a spec
 *  and no plan, one comment thread, the outline reader's issue (`OutlineIssue`), the Inbox
 *  threads of three readers of their own (`InboxThread`), two documents holding an open ask and a
 *  comment (`DocumentAsk`, `DocumentComment`), the issues of the Plan and Conversation tabs
 *  (`PlanTab`, `ConversationTab`), the outline reader's issue opened on its children
 *  (`OutlineTab`) and the issue whose spec asks the question the Inbox opens on (`InboxAsk`). */
export async function seedWorld(): Promise<World> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "The landing this row measures.\n",
    title: ISSUE_TITLE,
  });
  const rollout = await createProjectDocument("CORE", {
    content: "# Rollout\n\nHow the landing is cut to two waves.\n",
    name: "rollout.md",
  });
  const budget = await createProjectDocument("CORE", {
    content: "# Budget\n\nHow many reads a landing may send.\n",
    name: "budget.md",
  });
  const waves = await createProjectDocument("CORE", {
    content: "# Waves\n\nHow the waves of a landing are counted.\n",
    name: "waves.md",
  });
  const timing = await createProjectDocument("CORE", {
    content: "# Timing\n\nHow each read of a landing is timed.\n",
    name: "timing.md",
  });
  const head = await seedCommentThread(
    issue.key,
    "How many waves does a cold landing take?",
    "Whatever the run prints: this row measures it rather than guessing."
  );

  // The outline reader's issue, assigned to the reader, so a question asked on it waits on her.
  const outline = await createIssue({
    assignee: "alice",
    project: "CORE",
    spec: specDocument({ openQuestion: false, requirements: 2, summary: false }),
    title: "Draw the outline reader's page",
  });
  const question = await createAsk(
    outline.key,
    { question: `Is ${issue.key} where the waves are counted?` },
    asSession()
  );
  // The plan's first task cites rollout.md and timing.md as `dispatch://` references and
  // budget.md as a dashboard URL of this server, so the document page's Referenced by row of that
  // task cites two documents besides the page's own; its second task cites waves.md only past its
  // stored excerpt.
  const budgetUrl = new URL(`/projects/CORE/documents/${budget.artifact.slug}`, baseUrl).href;
  const wavesRef = `dispatch://CORE/artifact/${waves.artifact.slug}`;
  const longWords = `Count ${"each wave as it lands on the outline reader's page, ".repeat(10)}`;
  const plan = await createIssueArtifact(outline.key, {
    content:
      `:::plan_task{#t1}\nDraw the outline as dispatch://CORE/artifact/${rollout.artifact.slug} ` +
      `cuts it, as ${budgetUrl} budgets it and as ` +
      `dispatch://CORE/artifact/${timing.artifact.slug} times it.\n:::\n\n` +
      `:::plan_task{#t2}\n${longWords}as ${wavesRef} counts them.\n:::\n`,
    name: "plan.md",
  });
  const verification = await createIssueArtifact(outline.key, {
    content:
      ':::check{#c1 surface="browser" run="bun run e2e -- e2e/landing-reads.e2e.ts"' +
      ' negative_control="Put a wait back and the row fails."}\n' +
      "The outline reader's page draws in two waves.\n:::\n",
    name: "verification.md",
  });
  await recordCheckResult(outline.key, {
    check: "c1",
    commit: "c".repeat(40),
    failed: 0,
    negative_control: "Put a wait back and the row failed.",
    observed: `Counted as dispatch://${issue.key}/comment/${head} asked.`,
    role: "tester",
    run: "bun run e2e -- e2e/landing-reads.e2e.ts",
    surface: "browser",
    verdict: "pass",
  });
  // One decision, which shapes the spec's first requirement and so waits for the reader's review,
  // and whose words cite the first issue's spec, which no other Dashboard text cites: Dashboard
  // draws it once the decisions document's comments have answered.
  const decisions = await createIssueArtifact(outline.key, {
    content:
      "## Count the waves on the outline reader's page\n\n" +
      `Chosen as dispatch://${issue.key}/spec measures it. ` +
      `Shapes dispatch://${outline.key}/spec#b-r1.\n`,
    name: "decisions.md",
  });
  const comment = await seedCommentThread(
    outline.key,
    "Where are the waves counted?",
    `Counted in ${issue.key}.`
  );
  const message = await seedMessageThread(
    outline.key,
    "Which issue measures the waves?",
    `It is ${issue.key}.`
  );
  const asked = await seedAskThread(
    outline.key,
    "Ship the outline reader's page?",
    `Shipped beside ${issue.key}.`
  );
  const threads = await seedInboxThreads(issue.key);
  const documents = await seedDocuments(issue.key);
  const tabs = await seedTabs(issue.key);
  // Written last, so its block is indexed after every other row of the reader's Inbox is made;
  // its priority is what puts it first all the same.
  const decided = await createIssue({
    assignee: "alice",
    priority: 1,
    project: "CORE",
    spec:
      "# Counting\n\nThe Inbox is counted until its pane shows what it opened.\n\n" +
      `:::ask{#${INBOX_ASK_BLOCK} urgency="med" multiple="false" state="open"}\n` +
      `${INBOX_ASK_QUESTION}\n\n- Until the list shows\n- Until the pane shows\n:::\n`,
    title: "Count the Inbox's waves",
  });
  // A question written as a block is indexed a moment after the spec is written, and only then
  // is it a row.
  const inboxAsk = await indexedRow(
    (row) => row.issue_key === decided.key && row.block_id === INBOX_ASK_BLOCK,
    `the question of ${decided.key}'s block #${INBOX_ASK_BLOCK} never reached the Inbox`
  );
  return {
    ...threads,
    ...documents,
    ...tabs,
    inboxAsk: {
      block: INBOX_ASK_BLOCK,
      id: inboxAsk.id,
      issue: decided.key,
      question: INBOX_ASK_QUESTION,
    },
    document: rollout.artifact.slug,
    issue: issue.key,
    issueStatus: issue.status,
    outline: {
      decisions: decisions.artifact.id,
      items: [
        `dashboard-item-question-${question.id}`,
        `dashboard-item-thread-${comment}`,
        `dashboard-item-thread-${message}`,
        `dashboard-item-thread-${asked}`,
      ],
      key: outline.key,
      budgetUrl,
      plan: plan.artifact.id,
      verification: verification.artifact.id,
      wavesRef,
    },
  };
}

/** The three Inbox threads (`InboxThread`), each its own reader's, each answered by the session
 *  with a reply that cites `cited` by its key. The comment and the message thread sit on an
 *  issue of their own, so the pane reads the title of the issue they cite from the names it asks
 *  for and from no read of the issue it draws them on. */
async function seedInboxThreads(
  cited: string
): Promise<Pick<World, "inboxAgent" | "inboxComment" | "inboxMessage">> {
  const host = await createIssue({ project: "CORE", title: "Answer the Inbox's readers" });
  const commentRoot = await createComment(
    host.key,
    { body: "Which issue counts the Inbox's waves?" },
    { login: INBOX_READERS.comment }
  );
  const commentReply = await createComment(
    host.key,
    { body: `It is ${cited}.`, reply_to: commentRoot.id },
    asSession()
  );
  const messageRoot = await createMessage(
    host.key,
    { body: "Where is the Inbox's landing measured?" },
    { login: INBOX_READERS.message }
  );
  const messageReply = await createMessage(
    host.key,
    { body: `In ${cited}.`, in_reply_to: messageRoot.id },
    asSession()
  );
  const sent = await createAgentMessage(
    THREAD_SESSION.session_id,
    { body: "Which issue holds the landing row?", delivery: "btw" },
    { login: INBOX_READERS.agent }
  );
  const agentReply = (await replyToMessageDelivery(
    sent.id,
    { attempt: 1, body: `${cited} holds it.` },
    sessionActor()
  )) as Message;
  return {
    inboxAgent: {
      kind: "agent",
      reader: INBOX_READERS.agent,
      reply: agentReply.id,
      thread: sent.id,
    },
    inboxComment: {
      kind: "comment",
      reader: INBOX_READERS.comment,
      reply: commentReply.id,
      thread: commentRoot.id,
    },
    inboxMessage: {
      kind: "message",
      reader: INBOX_READERS.message,
      reply: messageReply.id,
      thread: messageRoot.id,
    },
  };
}

/** The words of `DocumentAsk`'s open ask, which cite nothing. */
const DOCUMENT_ASK_QUESTION = "Should the landing count the shell's own reads?";

/** The two project documents of the document page's other shapes: one holding an open ask the
 *  session asked on it (`DocumentAsk`), one holding the session's comment that cites `cited`
 *  (`DocumentComment`). The session writes both, so neither is a thread of the reader's and
 *  neither moves the row the reader's Inbox opens on. */
async function seedDocuments(
  cited: string
): Promise<Pick<World, "documentAsk" | "documentComment">> {
  const pending = await createProjectDocument("CORE", {
    content: "# Pending\n\nWhat the landing still asks of its reader.\n",
    name: "pending.md",
  });
  const ask = await createArtifactAsk(
    pending.artifact.id,
    { question: DOCUMENT_ASK_QUESTION },
    asSession()
  );
  const remarks = await createProjectDocument("CORE", {
    content: "# Remarks\n\nWhat the landing's readers remarked on.\n",
    name: "remarks.md",
  });
  const comment = await createArtifactComment(
    remarks.artifact.id,
    { body: `Measured where ${cited} counts it.` },
    asSession()
  );
  return {
    documentAsk: {
      artifact: pending.artifact.id,
      ask: ask.id,
      question: DOCUMENT_ASK_QUESTION,
      slug: pending.artifact.slug,
    },
    documentComment: {
      artifact: remarks.artifact.id,
      comment: comment.id,
      slug: remarks.artifact.slug,
    },
  };
}

/** The issues of the three tab landings: the Plan tab's (`PlanTab`), the Conversation tab's
 *  (`ConversationTab`) and the outline reader's opened on its children (`OutlineTab`), each
 *  citing what its shape names and nothing the other landings draw. */
async function seedTabs(
  cited: string
): Promise<Pick<World, "conversationTab" | "outlineTab" | "planTab">> {
  const lanes = await createProjectDocument("CORE", {
    content: "# Lanes\n\nWhich lane each read of a landing takes.\n",
    name: "lanes.md",
  });
  const ledger = await createProjectDocument("CORE", {
    content: "# Ledger\n\nWhere each read of a landing is written down.\n",
    name: "ledger.md",
  });
  const lanesRef = `dispatch://CORE/artifact/${lanes.artifact.slug}`;
  const ledgerRef = `dispatch://CORE/artifact/${ledger.artifact.slug}`;
  const planned = await createIssue({
    project: "CORE",
    spec: "The plan the Plan tab draws.\n",
    title: "Plan the landing's tabs",
  });
  const plan = await createIssueArtifact(planned.key, {
    content:
      `:::plan_task{#t1}\nLay the tab out as ${lanesRef} lays it out.\n:::\n\n` +
      `:::plan_task{#t2}\nWrite its reads down as ${ledgerRef} writes them.\n:::\n`,
    name: "plan.md",
  });

  const answered = await createIssue({
    project: "CORE",
    spec: "The conversation the Conversation tab draws.\n",
    title: "Answer on the landing's tab",
  });
  const ask = await createAsk(
    answered.key,
    { question: "Which issue counts the tab's waves?" },
    asSession()
  );
  await answerAsk(ask.id, {
    expected_edited_at: null,
    selected: [],
    text: `${cited} counts them.`,
  });

  const branched = await createIssue({
    project: "CORE",
    spec: "The outline its reader opens on its children.\n",
    title: "Open the outline on its children",
  });
  const child = await createIssue({
    parent: branched.key,
    project: "CORE",
    title: "Count the child's waves",
  });
  const issueUrl = new URL(`/issues/${cited}`, baseUrl).href;
  const branchedPlan = await createIssueArtifact(branched.key, {
    content: `:::plan_task{#t1}\nCount the waves as ${issueUrl} measures them.\n:::\n`,
    name: "plan.md",
  });
  return {
    conversationTab: { ask: ask.id, key: answered.key },
    outlineTab: {
      child: child.key,
      issueUrl,
      key: branched.key,
      plan: branchedPlan.artifact.id,
      task: `${branchedPlan.artifact.slug}#b-t1`,
    },
    planTab: {
      cited: [
        { name: "lanes.md", reference: lanesRef },
        { name: "ledger.md", reference: ledgerRef },
      ],
      key: planned.key,
      plan: plan.artifact.id,
    },
  };
}

/** What the Inbox opens on, read back from the Inbox's own route: one line naming the question,
 *  and a fault where it is not an open decision block waiting on the reader, or where another of
 *  the reader's questions has a priority too, since the priority is what makes it the row the
 *  Inbox opens. No thread of the seed is on an issue with a priority. */
export async function inboxSeed(ask: InboxAsk): Promise<SeedCheck> {
  const rows = await getInbox();
  const row = rows.find((candidate) => candidate.id === ask.id);
  const faults: string[] = [];
  if (row === undefined || row.waiting_on_person !== "alice") {
    faults.push(`the Inbox's question ${ask.id} is no open question waiting on the reader`);
  } else if (row.block_id !== ask.block || row.block_artifact === undefined) {
    faults.push(`the Inbox's question ${ask.id} is no decision block of its issue's document`);
  }
  const prioritised = rows.filter(
    (candidate) =>
      candidate.waiting_on_person === "alice" &&
      candidate.id !== ask.id &&
      (candidate.priority ?? candidate.resolved_priority) !== null
  );
  if (prioritised.length > 0) {
    faults.push(
      `the reader's Inbox holds ${prioritised.length} other question(s) with a priority, so ` +
        `${ask.id} may not be the row it opens`
    );
  }
  return {
    faults,
    lines: [
      `the Inbox opens on question ${ask.id}, the decision block #${ask.block} of ` +
        `${ask.issue}'s spec (${row?.block_artifact?.id ?? "no document"}), waiting on ` +
        `${row?.waiting_on_person ?? "nobody"}`,
    ],
  };
}

/** Whether `text` cites the issue `key` by its key, written bare. */
function citesKey(text: string, key: string): boolean {
  return new RegExp(`\\b${key}\\b`, "u").test(text);
}

/** Whether `text` writes anything a page names before it draws it: a `dispatch://` reference,
 *  an address on this dashboard, or a word written as an issue key. */
function citesAnything(text: string): boolean {
  return (
    /dispatch:\/\/|\b[A-Z][A-Z0-9]*-[1-9][0-9]*\b/u.test(text) || text.includes(dashboardOrigin)
  );
}

/**
 * What one reader's Inbox opens on, read back from the Inbox's own two routes as the reader: one
 * line naming the thread and its newest reply, and a fault where the reader's Inbox holds no row
 * of the thread, where its newest reply is the reader's own or cites no `cited`, or where the
 * thread may not be the top row - another row of the reader's Inbox as new as it or newer, or
 * one with a priority, since the Inbox's default order is the priority bands and then the newest
 * row in each. A row is as new as its newest write: a thread's reply, an ask's newest reply or
 * else its asking (`rowLastActivityAt`, `web/src/features/inbox/list-row.ts`); and the Inbox
 * lists, by default, the asks that wait on its reader and the reader's own threads.
 */
export async function inboxThreadSeed(shape: InboxThread, cited: string): Promise<SeedCheck> {
  const asks = (await getInbox({ login: shape.reader })).filter(
    (ask) => ask.waiting_on_person === shape.reader
  );
  const threads =
    (await listMyReplies({ kind: INBOX_THREAD_KINDS, state: "inbox" }, { login: shape.reader }))
      .rows ?? [];
  const row = threads.find((thread) => thread.thread_id === shape.thread);
  const named = `${shape.reader}'s ${shape.kind} thread ${shape.thread}`;
  const faults: string[] = [];
  if (row === undefined || row.kind !== shape.kind) {
    faults.push(`${shape.reader}'s Inbox holds no ${shape.kind} row of the thread ${shape.thread}`);
  } else if (
    row.reply.id !== shape.reply ||
    row.reply.author.id === shape.reader ||
    !citesKey(row.reply.first_line, cited)
  ) {
    faults.push(`the newest reply of ${named} is no reply of somebody else's citing ${cited}`);
  }
  const others = [
    ...asks.map((ask) => ({
      at: rowLastActivityAt({ ask, kind: "ask" }),
      id: ask.id,
      priority: ask.priority ?? ask.resolved_priority,
    })),
    ...threads.map((thread) => ({
      at: rowLastActivityAt({ kind: "thread", thread }),
      id: thread.thread_id,
      priority: thread.priority ?? thread.resolved_priority,
    })),
  ];
  const newer =
    row === undefined
      ? []
      : others.filter(
          (other) =>
            other.id !== shape.thread && compareTimestamps(other.at, row.reply.created_at) >= 0
        );
  if (newer.length > 0) {
    faults.push(
      `${shape.reader}'s Inbox holds ${newer.length} other row(s) as new as ${named} or newer, ` +
        "so it may not be the row the Inbox opens"
    );
  }
  const prioritised = others.filter((other) => other.priority !== null);
  if (prioritised.length > 0) {
    faults.push(
      `${shape.reader}'s Inbox holds ${prioritised.length} row(s) with a priority, so ${named} ` +
        "may not be the row it opens"
    );
  }
  return {
    faults,
    lines: [
      `${shape.reader}'s Inbox opens on ${named} of ${asks.length + threads.length} row(s), ` +
        `whose newest reply ${row?.reply.id ?? "none"} by ` +
        `${row === undefined ? "nobody" : `${row.reply.author.kind}:${row.reply.author.id}`} ` +
        `reads "${row?.reply.first_line ?? ""}"`,
    ],
  };
}

/** What the document page holding an open ask holds, read back from the ask's own route: one line
 *  naming the ask, and a fault where it is no open ask of that document, or where its words cite
 *  something, which would make the page wait on a name as well as on the ask. */
export async function documentAskSeed(shape: DocumentAsk): Promise<SeedCheck> {
  const { ask } = await getAsk(shape.ask);
  const faults: string[] = [];
  if (ask.artifact_id !== shape.artifact || ask.state !== "open") {
    faults.push(
      `the document page's document ${shape.slug} holds no open ask: ${shape.ask} is ` +
        `${ask.state} on ${ask.artifact_id ?? "no document"}`
    );
  }
  if (citesAnything(ask.question)) {
    faults.push(`the open ask ${shape.ask} of ${shape.slug} cites something in its words`);
  }
  return {
    faults,
    lines: [
      `the document page's document ${shape.slug} holds the ${ask.state} ask ${shape.ask}, ` +
        `waiting on ${ask.waiting_on_person ?? "nobody"}, whose words cite nothing: "${ask.question}"`,
    ],
  };
}

/** What the document page holding a comment holds, read back from the document's comments: one
 *  line naming the comment, and a fault where the document holds no comment citing `cited`. */
export async function documentCommentSeed(
  shape: DocumentComment,
  cited: string
): Promise<SeedCheck> {
  const comment = (await listArtifactComments(shape.artifact)).find(
    (candidate) => candidate.id === shape.comment
  );
  const faults =
    comment === undefined || !citesKey(comment.body, cited)
      ? [`the document page's document ${shape.slug} holds no comment citing ${cited}`]
      : [];
  return {
    faults,
    lines: [
      `the document page's document ${shape.slug} holds the comment ${shape.comment}: ` +
        `"${comment?.body ?? ""}"`,
    ],
  };
}

/** A project document of CORE as a text cites it - a `dispatch://` reference or the address of
 *  its page on the dashboard - with the slug it names. */
const CORE_DOCUMENT_CITATION =
  /(?:dispatch:\/\/CORE\/artifact\/|\/projects\/CORE\/documents\/)([a-z0-9]+(?:-[a-z0-9]+)*)/gu;

/** What the Plan tab's issue holds, read back from its own routes: one line naming its plan and
 *  the project documents its tasks cite, and a fault where it holds no plan, or where its tasks
 *  cite fewer than two project documents, since the tab would then name less than this row says
 *  it measures. */
export async function planTabSeed(shape: PlanTab): Promise<SeedCheck> {
  const issue = await getIssue(shape.key);
  const cited = new Set<string>();
  // Each task's words run from its block's opening to the next block's.
  const tasks = (await getArtifactText(shape.plan)).markdown.split(":::plan_task").slice(1);
  for (const task of tasks) {
    for (const [, slug] of task.matchAll(CORE_DOCUMENT_CITATION)) {
      if (slug !== undefined) cited.add(slug);
    }
  }
  const faults: string[] = [];
  if (issue.plan_artifact_id !== shape.plan) {
    faults.push(`the Plan tab's issue ${shape.key} holds no plan`);
  }
  if (cited.size < 2) {
    faults.push(
      `the Plan tab's plan has tasks citing ${cited.size} project document(s), fewer than the ` +
        "two its tab must name"
    );
  }
  return {
    faults,
    lines: [
      `the Plan tab's issue ${shape.key} holds plan ${issue.plan_artifact_id}, whose tasks cite ` +
        `these project documents: ${[...cited].join(", ") || "none"}`,
    ],
  };
}

/** What the Conversation tab's issue holds, read back from its ask's own route: one line naming
 *  the ask and its answer, and a fault where the ask is no answered ask of the issue whose answer
 *  cites `cited`. */
export async function conversationTabSeed(
  shape: ConversationTab,
  cited: string
): Promise<SeedCheck> {
  const { ask } = await getAsk(shape.ask);
  const answer = ask.answer?.text ?? "";
  const faults =
    ask.issue_key !== shape.key || ask.answer === null || !citesKey(answer, cited)
      ? [
          `the Conversation tab's issue ${shape.key} holds no answered ask whose answer cites ${cited}`,
        ]
      : [];
  return {
    faults,
    lines: [
      `the Conversation tab's issue ${shape.key} holds the ${ask.state} ask ${shape.ask}, ` +
        `answered "${answer}"`,
    ],
  };
}

/** What the outline reader's issue opened on its children holds, read back from its own routes:
 *  one line naming its child and its plan's task, and a fault where it holds no child for its
 *  children's address to name, or no plan task citing `cited` by its dashboard URL. */
export async function outlineTabSeed(shape: OutlineTab, cited: string): Promise<SeedCheck> {
  const issue = await getIssue(shape.key);
  // Each task's words run from its block's opening to the next block's.
  const task = (await getArtifactText(shape.plan)).markdown
    .split(":::plan_task")
    .slice(1)
    .find((words) => words.includes(shape.issueUrl));
  const children = (issue.children ?? []).map((child) => child.key);
  const faults: string[] = [];
  if (!children.includes(shape.child)) {
    faults.push(`the outline reader's issue ${shape.key} holds no child for /children to name`);
  }
  if (issue.plan_artifact_id !== shape.plan || task === undefined) {
    faults.push(
      `the outline reader's issue ${shape.key} holds no plan task citing ${cited} by its ` +
        "dashboard URL"
    );
  }
  return {
    faults,
    lines: [
      `the outline reader's issue ${shape.key} holds the child(ren) ${children.join(", ") || "none"}`,
      `  and plan ${issue.plan_artifact_id}, whose task ${shape.task} cites ${shape.issueUrl}`,
    ],
  };
}

/** What the outline reader's issue holds, read back from its own routes: each of the four the
 *  row must drive - its plan, its Verification document with a result, its decisions document
 *  and the references its Dashboard cites - one line naming it, and a fault for each it lacks. */
export async function outlineSeed(outline: OutlineIssue): Promise<SeedCheck> {
  const issue = await getIssue(outline.key);
  const results = await getIssueResults(outline.key);
  const planText = (await getArtifactText(outline.plan)).markdown;
  // The plan's task that cites waves.md, and how many runes of its words stand before that
  // citation: more than a block's stored excerpt holds.
  const pastExcerpt = planText
    .split(":::plan_task")
    .filter((task) => task.includes(outline.wavesRef))
    .map((task) => [...task.slice(0, task.indexOf(outline.wavesRef))].length)
    .find((runes) => runes > EXCERPT_RUNES);
  const waiting = (await listIssueAsks(outline.key)).filter(
    (ask) => ask.state === "open" && ask.waiting_on_person === "alice"
  );
  // The decision's tie to the requirement it shapes is indexed a moment after the document is
  // written, and only then does it wait for review.
  await expect
    .poll(
      async () =>
        ((await getIssueDecisions(outline.key)).decisions ?? []).filter(
          (decision) => (decision.links ?? []).length > 0
        ).length,
      { message: "the outline reader's decision never shaped its requirement" }
    )
    .toBe(1);
  const recorded = (results.checks ?? []).flatMap((check) => check.results ?? []);
  const faults: string[] = [];
  if (issue.plan_artifact_id !== outline.plan)
    faults.push("the outline reader's issue holds no plan");
  if (issue.verification_artifact_id !== outline.verification || recorded.length === 0) {
    faults.push("the outline reader's issue holds no Verification document with a result");
  }
  if (issue.decisions_artifact_id !== outline.decisions) {
    faults.push("the outline reader's issue holds no decisions document");
  }
  if (waiting.length === 0 || outline.items.length < 4) {
    faults.push("the outline reader's Dashboard cites no references");
  }
  if (pastExcerpt === undefined) {
    faults.push(
      `the outline reader's plan holds no task citing an address past its ${EXCERPT_RUNES}-rune excerpt`
    );
  }
  if (!planText.includes(outline.budgetUrl)) {
    faults.push("the outline reader's plan holds no citation written as a dashboard URL");
  }
  return {
    faults,
    lines: [
      `the outline reader's issue ${outline.key} holds`,
      `  plan ${issue.plan_artifact_id}, whose tasks cite project documents no node holds`,
      `  a citation past the excerpt: ${outline.wavesRef}, ${pastExcerpt ?? "no"} runes into its task's words`,
      `  a citation written as a dashboard URL: ${outline.budgetUrl}`,
      `  Verification document ${issue.verification_artifact_id}, with ${recorded.length} result(s), whose words cite a comment only they name`,
      `  decisions document ${issue.decisions_artifact_id}`,
      `  Dashboard references: ${waiting.length} open question(s) waiting on the reader and the items ${outline.items.join(", ")}, each citing the first issue`,
    ],
  };
}

/** The slugs of the project documents of CORE other than `slug` that the words of `listed`'s rows
 *  cite, each once, in the order the rows first cite them. */
function citedDocuments(listed: GraphReferences, slug: string): string[] {
  const cited = new Set<string>();
  for (const edge of listed.edges ?? []) {
    for (const [, written] of (edge.excerpt?.text ?? "").matchAll(CORE_DOCUMENT_CITATION)) {
      if (written !== undefined && written !== slug) cited.add(written);
    }
  }
  return [...cited];
}

/**
 * What the document page's Referenced by panel lists, read back from the references route as the
 * panel reads it (`referencesTo`): each row, and the project documents besides the page's own
 * that the rows' words cite, which the page names as it draws those rows. Fewer than two is a
 * fault, since the page would then name less than this row says it measures.
 *
 * A document's mention is listed with its block's words only once the document's index has
 * placed it in that block, and with the document's name until then (`documentMentionExcerpts` in
 * `packages/envoy/internal/dispatch/api/references.go`), so the read is asked again until a row's
 * words cite the page's own document.
 */
export async function documentSeed(slug: string): Promise<SeedCheck> {
  const reference = `dispatch://CORE/artifact/${slug}`;
  // The answer that met the poll's condition, which the rows below are read from.
  const last: { listed?: GraphReferences } = {};
  await expect
    .poll(
      async () => {
        const read = await referencesTo(reference);
        last.listed = read;
        return (read.edges ?? []).some((edge) => edge.excerpt?.text.includes(reference) === true);
      },
      { message: `what references ${reference} lists no block whose words cite it` }
    )
    .toBe(true);
  const listed = last.listed;
  if (listed === undefined) throw new Error(`the references of ${reference} were never read`);
  const cited = citedDocuments(listed, slug);
  const faults =
    cited.length < 2
      ? [
          `the document page's Referenced by rows cite ${cited.length} project document(s) ` +
            `besides ${reference}, fewer than the two the page must name`,
        ]
      : [];
  return {
    faults,
    lines: [
      `the document page's document ${reference} is cited by`,
      ...(listed.edges ?? []).map((edge) => `  ${edge.kind} ${edge.node.ref ?? edge.node.id}`),
      `  whose words cite these project documents besides it: ${cited.join(", ") || "none"}`,
    ],
  };
}

/** The issue page's route chunk, which `/issues/<key>` renders for every reader, whatever issue
 *  page they chose (`web/src/features/issue-page/IssuePage.tsx`). */
const ISSUE_PAGE_CHUNK = /\/assets\/IssuePage-[^/]+\.js$/u;

/** The document page's route chunk (`web/src/app.tsx`). */
const DOCUMENT_PAGE_CHUNK = /\/assets\/DocumentPage-[^/]+\.js$/u;

/** Dashboard's chunk, the one chunk today's page and the new page both load Dashboard from,
 *  named after the module they import (`web/src/features/dashboard/DashboardTab.tsx`). */
const DASHBOARD_CHUNK = "**/assets/DashboardTab-*.js";

/** How long Dashboard's chunk is held after the page asks for it, as
 *  `e2e/landing-reads-held-engine.e2e.ts` holds the Markdown engine's. */
const DASHBOARD_HOLD_MS = 400;

/** Whether `read` is the landing read that carries `page`'s own data: the landing of `page`
 *  (`?page=`, `e2e/landing.ts`), answered 200.
 *
 *  A page's own data is whatever answers what that page shows, whichever route answers it: the
 *  landing route or the per-resource read it stands in for. Each `ownData` below accepts either,
 *  so this row measures the waves before a page can draw whether its rows come from the one
 *  route or from the many. A landing answered anything else - the 404 of a Dispatch without the
 *  route, a failure - carries nothing the page draws, so it is no read of the page's own data,
 *  and the page's own reads that follow it are (`shellWavesBeforeOwnData`).
 */
function landingFor(read: Read, page: keyof LandingResponse["page"]): boolean {
  return (
    read.pathname === LANDING_PATH &&
    new URLSearchParams(read.search).get("page") === page &&
    read.status === 200
  );
}

export function landingsOf(world: World): Landing[] {
  // A reader who turned the new issue page on: the landing is a context of its own, so it stores
  // that choice, and its route chunk is the issue page's, which the entry starts for every issue
  // address.
  const outlineReader: Pick<Landing, "prepare" | "routeChunk"> = {
    prepare: (context) => withIssuePage(context, "alice"),
    routeChunk: ISSUE_PAGE_CHUNK,
  };
  // An issue page's own data: its issue, read from its own route or carried by the landing of its
  // page. The default issue page lands on `World.issue`; every other issue landing lands on an
  // issue of its own, and its own data is that issue's.
  const issueDataOf =
    (key: string) =>
    (read: Read): boolean =>
      read.pathname === `/api/v1/issues/${key}` || landingFor(read, "issue");
  // The Inbox's own data, whichever row it opens on: its rows' route, or the landing of its page.
  const inboxData = (read: Read): boolean =>
    read.pathname === "/api/v1/inbox" || landingFor(read, "inbox");
  // The read a document page gates on: `DocumentPage` holds everything else until
  // `["artifact-ref", "CORE/<slug>"]` answers with the document's id
  // (`web/src/features/document/DocumentPage.tsx`,
  // `web/src/features/document/useProjectArtifact.ts`), and the subscribers, text, blocks and
  // asks reads all name that id.
  const documentDataOf =
    (slug: string) =>
    (read: Read): boolean =>
      read.pathname === `/api/v1/projects/CORE/artifacts/${slug}` || landingFor(read, "document");
  // A document page's first block, the document page's own content below, and beside it `item`,
  // what the page draws in its margin: a body that has the block, and the item in its margin, so
  // the window closes only once both are on the screen.
  const documentWith = (page: Page, item: Locator): Locator =>
    page
      .locator("body")
      .filter({ has: documentEditor(page).locator("[data-block-id]") })
      .getByTestId("margin-sheet")
      .locator(item);
  // The accessible name of a reference to `World.issue` once the page has read the issue: its
  // key, its status's words and its title (`issueReferenceName`, `e2e/reference-surfaces.ts`).
  // The reference draws the status mark and the key, and its title only in that name, so the
  // name is what the window waits for: until the read that names the issue answers, the
  // reference stands as the words written, with no name of its own.
  const issueName = issueReferenceName({
    key: world.issue,
    status: world.issueStatus,
    title: ISSUE_TITLE,
  });
  // A link a rendered body draws for `World.issue`, named as above: the link is
  // `e2e/reference-titles.e2e.ts`'s, which reads a rendered comment's reference to an issue, and
  // its reply where the Inbox draws it, by that name (`expectIssueReference`).
  const namedIssue = (scope: Locator): Locator =>
    scope.getByRole("link", { exact: true, name: issueName });
  // An Inbox opened on a thread (`InboxThread`), the one row of its reader's Inbox, which the
  // Inbox's column opens as it lands at the reading column's width, as the question's Inbox does.
  // Its own content is the thread's newest reply drawn in the pane with the issue it cites named:
  // the turn is `e2e/reading-inbox-threads.e2e.ts`'s inbox-thread-turn row's, which reads
  // `inboxPane(page).locator('[data-inbox-thread-turn="…"]')` once the Inbox opens the thread,
  // and the name in it is `namedIssue`'s. It has no route chunk: the entry draws the Inbox itself.
  const inboxThread = (name: Landing["name"], shape: InboxThread): Landing => ({
    address: "/",
    content: (page) =>
      namedIssue(inboxPane(page).locator(`[data-inbox-thread-turn="${shape.reply}"]`)),
    opens:
      `${shape.reader}'s ${shape.kind} thread ${shape.thread} in its pane, its reply ` +
      `${shape.reply} naming ${world.issue}`,
    name,
    ownData: inboxData,
    reader: shape.reader,
  });
  // The outline reader's issue, for a reader whose stored choice is the new issue page: the new
  // page draws there, and opens on Dashboard. Its own content is Dashboard's items, each drawn
  // with the name of what it cites: the open question and the three threads that `OutlineIssue`
  // lists, each linking the first issue by its name (`issueName`). Every reference any of them
  // cites comes from the one names read Dashboard makes, so the window closes only once that read
  // has answered and the threads' own reads have drawn their entries; a window that closed at the
  // page's column (`issueRead`'s locator, `e2e/issue-page.ts`) closed before Dashboard's reads
  // were sent at all. The item ids are `e2e/dashboard-support.ts`'s (`testIdOf`). It is held to
  // the default issue page's bound of reads.
  const outlineIssue: Landing = {
    address: `/issues/${world.outline.key}`,
    content: (page) =>
      world.outline.items.reduce(
        (dashboard, item) =>
          dashboard.filter({
            has: page
              .getByTestId(item)
              .locator(
                `a[data-row-reference="dispatch://${world.issue}"][aria-label=${JSON.stringify(issueName)}]`
              ),
          }),
        page.locator("[data-dashboard]")
      ),
    readBound: ISSUE_READ_BOUND,
    name: "issue page of an outline reader",
    ...outlineReader,
    ownData: issueDataOf(world.outline.key),
  };
  const issueData = issueDataOf(world.issue);
  return [
    {
      address: `/issues/${world.issue}`,
      // The issue page's own content is the first block of its primary document: the Spec tab is
      // what `/issues/<key>` opens on. The locator is `e2e/prefix-links.e2e.ts`'s, which waits for
      // `documentEditor(page).locator('[data-block-id="…"]')` when it lands on an issue's spec.
      content: (page) => documentEditor(page).locator("[data-block-id]").first(),
      readBound: ISSUE_READ_BOUND,
      name: "issue page",
      routeChunk: ISSUE_PAGE_CHUNK,
      ownData: issueData,
    },
    {
      address: "/projects/CORE/issues",
      // The board's own content is the first row of the issues table, read inside the table's
      // scroller. The row is the one `e2e/issues-table.e2e.ts` reads once it lands on
      // `/projects/CORE/issues` (`page.locator("[data-issue-row]").first()`), and the scroller is
      // the one it measures (`page.getByTestId("issues-table-scroll")`).
      content: (page) =>
        page.getByTestId("issues-table-scroll").locator("[data-issue-row]").first(),
      name: "board",
      routeChunk: /\/assets\/ProjectPage-[^/]+\.js$/u,
      ownData: (read) =>
        (read.pathname === "/api/v1/issues" &&
          new URLSearchParams(read.search).get("project") === "CORE") ||
        landingFor(read, "board"),
    },
    {
      address: "/",
      // The inbox's own content is the first item of its reading pane, here the seed's open
      // question (`InboxAsk`), drawn as a decision block in its issue's spec. The locator is
      // `e2e/inbox-reading-pane.e2e.ts`'s, which reads
      // `inboxPane(page).locator('[data-dispatch-ask-block="…"]')` with the question's words in
      // it at the reading column's width - the width every project that runs this row has, and
      // where the Inbox selects its first row as it opens, so the question is drawn by the
      // landing itself and by no click of this row's. Only the question's own document holds
      // the block, so the pane draws it only where the Inbox opened on that question. It has no
      // route chunk: the entry draws the Inbox itself.
      content: (page) =>
        inboxPane(page).locator(`[data-dispatch-ask-block="${world.inboxAsk.block}"]`, {
          hasText: world.inboxAsk.question,
        }),
      opens: `the question ${world.inboxAsk.id} of ${world.inboxAsk.issue} in its pane`,
      name: "inbox",
      ownData: inboxData,
    },
    {
      address: `/projects/CORE/documents/${world.document}`,
      // The project's own document page, which is `DocumentPage`'s route and chunk
      // (`web/src/app.tsx`); an issue artifact at `/issues/<key>/artifacts/<slug>` is the issue
      // page's route again and would measure that page twice. The address is
      // `e2e/document.e2e.ts`'s, which lands on `/projects/CORE/documents/<slug>` and waits for
      // `documentEditor(page)`; the block locator inside it is `e2e/prefix-links.e2e.ts`'s, as
      // on the issue page above.
      content: (page) => documentEditor(page).locator("[data-block-id]").first(),
      name: "document page",
      routeChunk: DOCUMENT_PAGE_CHUNK,
      ownData: documentDataOf(world.document),
    },
    outlineIssue,
    {
      // The outline reader's issue again, with Dashboard's chunk held `DASHBOARD_HOLD_MS` after
      // the page asks for it, so that it arrives after the landing has answered, as it does on a
      // slow link. R9 of dispatch://INFRA-6276/spec holds the bound of two waves there too: where
      // a chunk the page draws with arrives after the landing's answer, a read that needs no other
      // read's answer still goes out in the same draw as the reads beside it, so the late chunk
      // delays a wave and adds none. The new page's slots draw around Dashboard, and a page that
      // drew them while Dashboard's chunk was still coming sent their names read without
      // Dashboard's reads, which went out only once the chunk arrived, after that read had
      // answered: the handoffs, each thread's own read and Dashboard's own names read, a third
      // wave. The landing above draws that way only where its timing falls so; held, the chunk
      // comes after the landing's answer on every run, and the landing measures whether
      // Dashboard's reads still add no wave though nothing holds the page for that chunk:
      // Dashboard's view asks for it only as it mounts
      // (`web/src/features/issue-page/slots/view-dashboard.tsx`). Of those reads, the landing now
      // carries each thread's own read and what Dashboard's own names read asks for
      // (`page.issue.thread_reads` and `page.issue.reference_targets`, which `seedIssuePage` in
      // `web/src/api/queries.ts` seeds for Dashboard to take in place of asking), and the shell
      // starts the handoffs read ahead of the page's code
      // (`web/src/features/issue-page/OutlinePageReads.tsx`), beside the slots' own. Its content,
      // its own data, its bound of reads and its reader's state (`prepare`) are the outline
      // reader's landing's; the hold is its own.
      ...outlineIssue,
      name: "issue page of an outline reader with Dashboard's chunk held",
      hold: async (context) => {
        await context.route(DASHBOARD_CHUNK, async (route) => {
          const held = Promise.withResolvers<void>();
          setTimeout(held.resolve, DASHBOARD_HOLD_MS);
          await held.promise;
          await route.continue();
        });
      },
    },
    inboxThread("inbox opened on a comment thread", world.inboxComment),
    inboxThread("inbox opened on an issue message thread", world.inboxMessage),
    inboxThread("inbox opened on an agent's direct reply", world.inboxAgent),
    {
      address: `/projects/CORE/documents/${world.documentAsk.slug}`,
      // A document page whose document holds an open ask that cites nothing (`DocumentAsk`), so
      // what the page waits on beyond its text is the ask. Its own content is the document's
      // first block, as on the document page above, and the ask's card in the margin with its
      // question: the card is `e2e/prefix-links.e2e.ts`'s, which finds an ask of a project
      // document at `page.getByTestId("margin-sheet").locator('[data-margin-item="…"]')`, and
      // the margin stands beside the document at the width every project that runs this row has.
      content: (page) =>
        documentWith(
          page,
          page.locator(`[data-margin-item="${world.documentAsk.ask}"]`, {
            hasText: world.documentAsk.question,
          })
        ),
      opens: `the open ask ${world.documentAsk.ask} in its margin`,
      name: "document page holding an open ask",
      routeChunk: DOCUMENT_PAGE_CHUNK,
      ownData: documentDataOf(world.documentAsk.slug),
    },
    {
      address: `/projects/CORE/documents/${world.documentComment.slug}`,
      // A document page whose document holds a comment that cites the first issue
      // (`DocumentComment`). Its own content is the document's first block, as on the document
      // page above, and the comment's card in the margin with the issue it cites named: the card
      // is `e2e/deep-links.e2e.ts`'s, which reads a project document's unanchored comment at
      // `page.getByTestId("margin-sheet").locator('[data-margin-item="…"]')`, and the name in it
      // is `namedIssue`'s, which `e2e/reference-titles.e2e.ts` reads in a margin thread's card.
      content: (page) =>
        documentWith(
          page,
          namedIssue(page.locator(`[data-margin-item="${world.documentComment.comment}"]`))
        ),
      opens: `the comment ${world.documentComment.comment} in its margin, naming ${world.issue}`,
      name: "document page holding a comment that cites an issue",
      routeChunk: DOCUMENT_PAGE_CHUNK,
      ownData: documentDataOf(world.documentComment.slug),
    },
    {
      address: `/issues/${world.planTab.key}/plan`,
      // The Plan tab, for a reader with no stored issue-page choice (`PlanTab`): the tab draws
      // the plan whole in its editor, which names each project document a task cites before it
      // draws the text. Its own content is that editor with both names drawn: a name in the
      // editor is `e2e/reference-titles.e2e.ts`'s `expectDrawnNames`, which reads
      // `a.dispatch-reference` carrying the reference in `data-dispatch-href` inside
      // `documentEditor(page)` as its target's name. Until a name is read the editor draws the
      // reference as written, whose slug is no document's name. It is held to the default issue
      // page's bound of reads.
      content: (page) =>
        world.planTab.cited.reduce(
          (editor, { name, reference }) =>
            editor.filter({
              has: page.locator(`a.dispatch-reference[data-dispatch-href="${reference}"]`, {
                hasText: name,
              }),
            }),
          documentEditor(page)
        ),
      opens:
        `the plan ${world.planTab.plan}, naming ` +
        world.planTab.cited.map(({ name }) => name).join(" and "),
      readBound: ISSUE_READ_BOUND,
      name: "issue page opened on its Plan tab",
      routeChunk: ISSUE_PAGE_CHUNK,
      ownData: issueDataOf(world.planTab.key),
    },
    {
      address: `/issues/${world.conversationTab.key}/conversation`,
      // The Conversation tab, for a reader with no stored issue-page choice (`ConversationTab`).
      // Its own content is the answered ask's card with the issue its answer cites named: the
      // card is `e2e/ask-answer-area.e2e.ts`'s, which reads an answered ask at
      // `page.locator("#issue-conversation-panel").getByTestId("ask-…")` once it lands on
      // `/conversation`, and the name in its answer is `namedIssue`'s. It is held to the default
      // issue page's bound of reads.
      content: (page) =>
        namedIssue(
          page.locator("#issue-conversation-panel").getByTestId(`ask-${world.conversationTab.ask}`)
        ),
      opens: `the answered ask ${world.conversationTab.ask}, its answer naming ${world.issue}`,
      readBound: ISSUE_READ_BOUND,
      name: "issue page opened on its Conversation tab",
      routeChunk: ISSUE_PAGE_CHUNK,
      ownData: issueDataOf(world.conversationTab.key),
    },
    {
      address: `/issues/${world.outlineTab.key}/children`,
      // The outline reader's page opened on its children, an address other than its own and
      // Dashboard's (`OutlineTab`): the outline draws its rows and puts the focus on the child.
      // Its own content is the plan task's row with the issue its words cite by a dashboard URL
      // named as `issueName` says: the row's words and the link are
      // `e2e/reading-conversation.e2e.ts`'s node-row-words row's, which reads
      // `rowWords(nodeRow(page, …))` and, in it, the link a dashboard URL draws by its exact
      // name. The name comes from the outline's one names read, so the window closes only once
      // that read has answered. It is held to the default issue page's bound of reads.
      content: (page) =>
        rowWords(nodeRow(page, world.outlineTab.task)).getByRole("link", {
          exact: true,
          name: issueName,
        }),
      opens: `the plan task ${world.outlineTab.task}, naming ${world.issue} by its dashboard URL`,
      readBound: ISSUE_READ_BOUND,
      name: "issue page of an outline reader opened on its children",
      ...outlineReader,
      ownData: issueDataOf(world.outlineTab.key),
    },
    {
      address: "/",
      // The Inbox below `READING_PANE_QUERY` (1280 px, `web/src/features/shell/useDialog.ts`)
      // with no `?item=`: it draws its list of short rows and no reading column, and its landing
      // read carries no `column` parameter (`web/src/api/queries.ts`, `inboxLandingRead`). Its
      // own content is the seed's question row in the list with the question's words drawn: the
      // list and row locators are `e2e/inbox-pane.ts`'s (`inboxList`) and
      // `e2e/inbox-reading-pane.e2e.ts`'s (`inboxList(page).locator('[data-inbox-row="…"]')`),
      // and at 1024 px `AskShortRow` (`web/src/features/inbox/Inbox.tsx`) draws `ask.question`
      // on the row's title line. It has no route chunk: the entry draws the Inbox itself.
      content: (page) =>
        inboxList(page).locator(`[data-inbox-row="${world.inboxAsk.id}"]`, {
          hasText: world.inboxAsk.question,
        }),
      opens: `the question row ${world.inboxAsk.id} of ${world.inboxAsk.issue} in the list without the reading column`,
      name: "inbox below the reading column's width",
      ownData: inboxData,
      viewport: { height: 800, width: 1024 },
    },
  ];
}

/**
 * Opens `landing`'s own context and its tab, as each row that lands on it does. The context is
 * signed in afresh as the landing's reader, so it holds no query cache, no HTTP cache and no
 * parsed chunk of a page an earlier landing opened, which is what makes the landing cold. It
 * holds the reader's state `prepare` sets up, and the chunk `hold` holds where `withHold` asks for
 * it; the tab opens at the landing's viewport. The caller closes the context, which is closed
 * here only where opening it failed.
 */
export async function openLanding(
  browser: Browser,
  landing: Landing,
  { withHold }: { readonly withHold: boolean }
): Promise<{ readonly context: BrowserContext; readonly tab: Page }> {
  const context = await asUser(browser, landing.reader ?? "alice");
  try {
    if (withHold) await landing.hold?.(context);
    await landing.prepare?.(context);
    const tab = await context.newPage();
    if (landing.viewport !== undefined) {
      await tab.setViewportSize(landing.viewport);
    }
    return { context, tab };
  } catch (error) {
    await context.close();
    throw error;
  }
}
