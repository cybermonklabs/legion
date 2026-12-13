import { KNOWN_SESSIONS_MAX } from "@legion/contracts/dispatch-api-constants";
import { expect } from "@playwright/test";
import type { Message } from "../web/src/api/types";
import { writer } from "./agent-name";
import { boxSession, type FakeSession, setLiveSessions, setSessionLive } from "./agents";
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
  editArtifact,
  putAgentState,
  recordCheckResult,
  replyToMessageDelivery,
} from "./api";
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
import { historyAddressSeed } from "./landing-reads-seed-checks";

/**
 * The world `e2e/landing-reads.e2e.ts` and `e2e/landing-reads-held-chunks.e2e.ts` land on: the
 * shapes it is built from and the one seed that makes it (`seedWorld`). The landings that open
 * it are `e2e/landing-reads-seed.ts`'s, and the checks that read each part of it back before
 * anything is measured are `e2e/landing-reads-seed-checks.ts`'s.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */

/** What the seed left behind for the landings to open. */
export interface World {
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
  readonly scope: ScopeIssue;
  readonly historyAddress: HistoryAddress;
}

/** The title of `World.issue`. Every text of the seed that cites an issue cites this one, and
 *  each page draws the citation as a link reading this title once the read that names it has
 *  answered. */
export const ISSUE_TITLE = "Measure the landing waterfall";

/** Named only by the later credential response, never by a landing page's data. */
export const CREDENTIAL_ONLY_SESSION = {
  ...THREAD_SESSION,
  session_id: "019d0000-0000-7000-8000-000000000627",
  title: "Credential-only session",
};

export const SCOPE_SESSIONS = Array.from({ length: KNOWN_SESSIONS_MAX + 1 }, (_, index) =>
  boxSession(`landing-scope-${index}`, `Landing scope ${index}`)
);
export const SCOPE_PINNED = boxSession("landing-pinned", "Landing pinned agent");
export const SCOPE_UNRELATED = boxSession("landing-unrelated", "Landing unrelated agent");
export const SCOPE_ENDED = boxSession("landing-ended", "Landing ended agent");
/** Named only by message text, never by an author, delivery target, pin or credential. */
export const SCOPE_TEXT_ONLY = boxSession("landing-text-only", "Landing text-only agent");
export const SCOPE_ROLE = "landing-unheld-reviewer";

/** Named only in the outline task's words, never by a row's author or a chip. */
const OUTLINE_TEXT_SESSION = boxSession("landing-outline-text", "Landing outline text agent");
/** Named only in the margin comment's preview, never by the comment's author. */
const MARGIN_TEXT_SESSION = boxSession("landing-margin-text", "Landing margin text agent");
/** Named only in the human root beside a history-only comment address. */
const HISTORY_TEXT_SESSION = boxSession("landing-history-text", "Landing history text agent");

/** More than one states chunk, with caller-only pins and a recorded, ended author. */
interface ScopeIssue {
  readonly key: string;
  readonly messages: readonly { readonly id: string; readonly session: FakeSession }[];
}

/** An agents-only history turn addressed beside a human root with a separate session citation. */
export interface HistoryAddress {
  readonly key: string;
  readonly humanComment: string;
  readonly agentComment: string;
  readonly agentBody: string;
  readonly textSession: FakeSession;
}

/**
 * The Inbox's first row: an open question written as a decision block in an issue's spec, which
 * waits on the reader, so the Inbox opens its pane on it and draws it in that issue's document
 * (`DecisionBody` in `web/src/features/inbox/ReadingPane.tsx`). Its issue has a priority and no
 * other row of the reader's Inbox has one, so it stands first in the Inbox's default order, the
 * priority bands and then the newest row in each (`web/src/features/inbox/grouping.ts`).
 */
export interface InboxAsk {
  readonly id: string;
  /** The decision block's id, which the pane draws the question in. */
  readonly block: string;
  readonly issue: string;
  readonly question: string;
}

/** The decision block of `InboxAsk`, and the words it asks. */
const INBOX_ASK_BLOCK = "count-waves";
const INBOX_ASK_QUESTION = "Which waves does the Inbox count?";

/** The block id of the outline reader's one decision (`OutlineIssue.decision`). */
const OUTLINE_DECISION_BLOCK = "d-waves";

/**
 * A thread one reader's Inbox opens on: one the reader wrote in, whose newest reply is somebody
 * else's and cites `World.issue` by its key, so the pane draws that key with the issue's title
 * only once the read that names it has answered. The reader writes nowhere else and nothing
 * waits on them, so the thread is the one row of their Inbox: the top row of the default order,
 * which the Inbox's column opens as it lands. The `seed*Thread` helpers of `e2e/inbox-threads.ts`
 * write each root as alice, whose Inbox opens on `InboxAsk`, so each root here is written as its
 * own reader instead.
 */
export interface InboxThread {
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
export interface DocumentAsk {
  readonly artifact: string;
  readonly ask: string;
  readonly question: string;
  readonly slug: string;
}

/** A project document holding one comment, which cites `World.issue` and a live session that
 *  only its collapsed preview names. */
export interface DocumentComment {
  readonly artifact: string;
  readonly comment: string;
  readonly slug: string;
  readonly textSession: FakeSession;
}

/** An issue whose plan's two tasks each cite a project document of their own as a `dispatch://`
 *  reference, which the Plan tab's editor names before it draws the plan. */
export interface PlanTab {
  readonly key: string;
  readonly plan: string;
  /** Each project document a task cites: its reference, and the name the editor draws it by. */
  readonly cited: readonly { readonly name: string; readonly reference: string }[];
}

/** An issue with one answered ask, whose answer cites `World.issue` by its key. */
export interface ConversationTab {
  readonly ask: string;
  readonly key: string;
}

/** An issue of the outline reader's opened on its children, an address other than its own and
 *  Dashboard's: it has one child, which that address names, and its plan's one task cites
 *  `World.issue` by its address on this dashboard and a session only its words name. */
export interface OutlineTab {
  readonly child: string;
  /** The dashboard URL of `World.issue` the task writes. */
  readonly issueUrl: string;
  readonly key: string;
  readonly plan: string;
  /** The task's node id, which its row of the outline carries (`blockNodeId`,
   *  `web/src/features/issue-page/statement-rules.ts`). */
  readonly task: string;
  readonly textSession: FakeSession;
}

/**
 * The outline reader's issue: one whose outline draws a plan, a Verification document and a
 * decision, and whose Dashboard cites references, so the waits of the new page on what an issue
 * holds are all on this page. Each address one of its texts cites is named by that text alone, so
 * a names read that went out without it would have to be asked again:
 *
 * - its plan's first task cites three project documents, rollout.md, timing.md and budget.md, the
 *   last as a dashboard URL of this server (`OutlineIssue.budgetUrl`), which the page asks for in
 *   its `dispatch://` form; its second task's words run past the runes of a block's stored
 *   excerpt (`EXCERPT_RUNES`) and cite a fourth, waves.md, only there. No node of the tree holds
 *   any of the four, and the outline reads each one's name from the answer that gives the task
 *   its words;
 * - its Verification document's one check has one recorded result, whose observed words cite a
 *   comment of `World.issue` that only the result names;
 * - its spec's `## Decisions` part holds one decision, an agent's `decision` block;
 * - its Dashboard lists an open question waiting on the reader and three unread threads, a
 *   comment's, a message's and an ask's, and each of those four cites `World.issue` by its key.
 */
export interface OutlineIssue {
  readonly key: string;
  readonly plan: string;
  readonly verification: string;
  /** The block id of the decision the spec's `## Decisions` part holds, which shapes the spec's
   *  first requirement. */
  readonly decision: string;
  /** The dashboard URL of budget.md the plan's first task writes. */
  readonly budgetUrl: string;
  /** The `dispatch://` reference of waves.md, which the plan's second task cites past its
   *  excerpt. */
  readonly wavesRef: string;
  /** The test id of each Dashboard item that cites `World.issue`: the open question, then the
   *  comment, the message and the ask thread. */
  readonly items: readonly string[];
}

/** The world the landings open: one project with a document of its own, one issue with a spec
 *  and no plan, one comment thread, the outline reader's issue (`OutlineIssue`), the Inbox
 *  threads of three readers of their own (`InboxThread`), two documents holding an open ask and a
 *  comment (`DocumentAsk`, `DocumentComment`), the issues of the Plan and Conversation tabs
 *  (`PlanTab`, `ConversationTab`), the outline reader's issue opened on its children
 *  (`OutlineTab`) and the issue whose spec asks the question the Inbox opens on (`InboxAsk`). */
export async function seedWorld(): Promise<World> {
  await setLiveSessions([
    THREAD_SESSION,
    CREDENTIAL_ONLY_SESSION,
    ...SCOPE_SESSIONS,
    SCOPE_PINNED,
    SCOPE_UNRELATED,
    SCOPE_ENDED,
    SCOPE_TEXT_ONLY,
    OUTLINE_TEXT_SESSION,
    MARGIN_TEXT_SESSION,
    HISTORY_TEXT_SESSION,
  ]);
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
  // One decision, the agent's, a `decision` block of the spec's `## Decisions` part, which shapes
  // the spec's first requirement and so waits for the reader's review, and whose words cite the
  // first issue's spec, which no other Dashboard text cites: Dashboard draws it once the comments
  // of the spec, the document it stands in, have answered.
  const shaped = `dispatch://${outline.key}/spec#b-r1`;
  await editArtifact(
    outline.primary_artifact_id ?? "",
    {
      ops: [
        {
          after: "end",
          markdown:
            `## Decisions\n\n:::decision{#${OUTLINE_DECISION_BLOCK} shaped="${shaped}"}\n` +
            "### Count the waves on the outline reader's page\n\n" +
            `Chosen as dispatch://${issue.key}/spec measures it. Shapes ${shaped}.\n:::`,
          op: "insert",
        },
      ],
    },
    asSession()
  );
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
  const scope = await seedScopeIssue();
  // Append this issue so none of the earlier landings' issue keys change.
  const historyAddress = await seedHistoryAddress();
  const checked = await historyAddressSeed(historyAddress);
  const seedLines = checked.lines.join("\n");
  console.log(`LANDING-READS-SEED\n${seedLines}`);
  expect(checked.faults, seedLines).toEqual([]);
  return {
    ...threads,
    ...documents,
    ...tabs,
    scope,
    historyAddress,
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
      decision: OUTLINE_DECISION_BLOCK,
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
    {
      body:
        `Measured where ${cited} counts it, with ` +
        `[@Margin](dispatch://agent/${MARGIN_TEXT_SESSION.session_id}).`,
    },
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
      textSession: MARGIN_TEXT_SESSION,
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
    content:
      `:::plan_task{#t1}\nCount the waves as ${issueUrl} measures them, with ` +
      `[@Outline](dispatch://agent/${OUTLINE_TEXT_SESSION.session_id}).\n:::\n`,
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
      textSession: OUTLINE_TEXT_SESSION,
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

async function seedScopeIssue(): Promise<ScopeIssue> {
  await createProject({ key: "SCOPE", name: "Scope" });
  const issue = await createIssue({
    project: "SCOPE",
    spec: "# Agent scope\n",
    title: "Read exactly the displayed agent scope",
  });
  const messages: { id: string; session: FakeSession }[] = [];
  for (const [index, session] of SCOPE_SESSIONS.entries()) {
    const message = await createMessage(
      issue.key,
      {
        body: `Scope message ${index}.${index === 0 ? ` Ask dispatch://role/${SCOPE_ROLE} to review. The later text names [@Old text name](dispatch://agent/${SCOPE_TEXT_ONLY.session_id}).` : ""}`,
      },
      writer(session.session_id, session.title)
    );
    messages.push({ id: message.id, session });
  }
  await createMessage(
    issue.key,
    { body: "A recorded author whose session ended." },
    writer(SCOPE_ENDED.session_id, SCOPE_ENDED.title)
  );
  await setSessionLive(SCOPE_ENDED.session_id, false);
  await putAgentState(SCOPE_PINNED.session_id, { pinned: true }, { login: "ivy" });
  await putAgentState(
    SCOPE_UNRELATED.session_id,
    { read_through: new Date().toISOString() },
    { login: "ivy" }
  );
  return { key: issue.key, messages };
}

async function seedHistoryAddress(): Promise<HistoryAddress> {
  const issue = await createIssue({
    project: "CORE",
    title: "Open a history-only comment address",
  });
  const human = await createComment(issue.key, {
    body:
      "A person's root names " +
      `[@Old history name](dispatch://agent/${HISTORY_TEXT_SESSION.session_id}).`,
  });
  const agentBody = "An agent's unanchored history-only turn.";
  const agent = await createComment(issue.key, { body: agentBody }, asSession());
  return {
    key: issue.key,
    humanComment: human.id,
    agentComment: agent.id,
    agentBody,
    textSession: HISTORY_TEXT_SESSION,
  };
}
