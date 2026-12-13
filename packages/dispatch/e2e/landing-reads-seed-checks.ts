import { INBOX_THREAD_KINDS } from "@legion/contracts";
import { expect } from "@playwright/test";

import type { GraphReferences } from "../web/src/api/types";
import { rowLastActivityAt } from "../web/src/features/inbox/list-row";
import { compareTimestamps } from "../web/src/lib/timestamps";
import {
  dashboardOrigin,
  getArtifactText,
  getAsk,
  getInbox,
  getIssue,
  getIssueDecisions,
  getIssueResults,
  listArtifactComments,
  listComments,
  listIssueAsks,
  listMyReplies,
} from "./api";
import { sessionActor } from "./inbox-threads";
import { referencesTo } from "./issue-page-m";
import type {
  ConversationTab,
  DocumentAsk,
  DocumentComment,
  HistoryAddress,
  InboxAsk,
  InboxThread,
  OutlineIssue,
  OutlineTab,
  PlanTab,
} from "./landing-reads-world";

/**
 * The checks `e2e/landing-reads.e2e.ts` runs before it measures anything: each reads one part of
 * the world `e2e/landing-reads-world.ts` seeds back from the server's own routes, names that part
 * in a line, and names a fault for each part the seed lacks.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */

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
  if (!comment?.body.includes(`dispatch://agent/${shape.textSession.session_id}`)) {
    faults.push(`the comment ${shape.comment} names no text-only session in its preview`);
  }
  return {
    faults,
    lines: [
      `the document page's document ${shape.slug} holds the comment ${shape.comment}: ` +
        `"${comment?.body ?? ""}"`,
    ],
  };
}

/** Read back the two independent roots that make a comment address history-only. Both drivers
 *  run this check from `seedWorld`, before opening any measured context. */
export async function historyAddressSeed(shape: HistoryAddress): Promise<SeedCheck> {
  const [issue, comments] = await Promise.all([getIssue(shape.key), listComments(shape.key)]);
  const human = comments.find((comment) => comment.id === shape.humanComment);
  const agent = comments.find((comment) => comment.id === shape.agentComment);
  const author = sessionActor();
  const citation = `[@Old history name](dispatch://agent/${shape.textSession.session_id})`;
  const faults: string[] = [];
  if (issue.plan_artifact_id !== "" || (issue.children ?? []).length !== 0) {
    faults.push(`the history-address issue ${shape.key} holds a plan or child`);
  }
  if (comments.length !== 2) {
    faults.push(
      `the history-address issue ${shape.key} holds ${comments.length} comments, not two`
    );
  }
  if (
    human?.author.kind !== "user" ||
    human.author.id !== "alice" ||
    !human.body.includes(citation)
  ) {
    faults.push(`the human root ${shape.humanComment} is not alice's comment citing ${citation}`);
  }
  if (agent?.author.kind !== author.kind || agent.author.id !== author.id) {
    faults.push(
      `the addressed turn ${shape.agentComment} is not authored by ${author.kind}:${author.id}`
    );
  }
  for (const [name, comment] of [
    ["human root", human],
    ["addressed history turn", agent],
  ] as const) {
    if (
      comment === undefined ||
      comment.anchor !== null ||
      comment.artifact_id !== null ||
      comment.ask_id !== null ||
      comment.reply_to !== null ||
      comment.answers !== null
    ) {
      faults.push(`${name} is not an independent, unanchored issue comment with no ask or parent`);
    }
  }
  if (agent?.body !== shape.agentBody) {
    faults.push(`the addressed history turn ${shape.agentComment} lost its body`);
  }
  if (shape.textSession.session_id === author.id) {
    faults.push("the history author and the human root's text-only reference use the same session");
  }
  return {
    faults,
    lines: [
      `the history-address issue ${shape.key} holds no plan or child and ${comments.length} comments`,
      `  human root ${shape.humanComment} by ${human?.author.kind}:${human?.author.id}: "${human?.body ?? ""}"`,
      `  addressed turn ${shape.agentComment} by ${agent?.author.kind}:${agent?.author.id}: "${agent?.body ?? ""}"`,
      ...comments.map(
        (comment) =>
          `  ${comment.id}: anchor=${JSON.stringify(comment.anchor)}, artifact=${comment.artifact_id}, ` +
          `ask=${comment.ask_id}, parent=${comment.reply_to}, answers=${comment.answers}`
      ),
      `  distinct text-reference session ${shape.textSession.session_id} and history-author session ${author.id}`,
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
  if (!task?.includes(`dispatch://agent/${shape.textSession.session_id}`)) {
    faults.push(`the plan task ${shape.task} names no text-only session in its words`);
  }
  return {
    faults,
    lines: [
      `the outline reader's issue ${shape.key} holds the child(ren) ${children.join(", ") || "none"}`,
      `  and plan ${issue.plan_artifact_id}, whose task ${shape.task} cites ${shape.issueUrl}`,
      `  and names session ${shape.textSession.session_id} only in that task's words`,
    ],
  };
}

/** What the outline reader's issue holds, read back from its own routes: each of the four the
 *  row must drive - its plan, its Verification document with a result, the decision of its spec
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
  // The decision is the entry of the decisions read for the spec's block `outline.decision`, tied
  // to the spec's first requirement by its `shaped`. The tie is indexed a moment after the spec is
  // written, and only then does the decision wait for review.
  await expect
    .poll(
      async () =>
        ((await getIssueDecisions(outline.key)).entries ?? []).filter(
          (entry) =>
            entry.document?.artifact_id === issue.primary_artifact_id &&
            entry.document?.block_id === outline.decision &&
            (entry.shaped ?? []).some((link) => link.to.block_id === "r1")
        ).length,
      { message: "the outline reader's decision never shaped its requirement" }
    )
    .toBe(1);
  const decision = ((await getIssueDecisions(outline.key)).entries ?? []).find(
    (entry) => entry.document?.block_id === outline.decision
  );
  const tie = decision?.shaped?.find((link) => link.to.block_id === "r1");
  const recorded = (results.checks ?? []).flatMap((check) => check.results ?? []);
  const faults: string[] = [];
  if (issue.plan_artifact_id !== outline.plan)
    faults.push("the outline reader's issue holds no plan");
  if (issue.verification_artifact_id !== outline.verification || recorded.length === 0) {
    faults.push("the outline reader's issue holds no Verification document with a result");
  }
  if (tie === undefined) {
    faults.push("the outline reader's spec holds no decision tied to its first requirement");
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
      `  decision ${decision?.ref ?? "none"}, the spec's block #${outline.decision}, which shapes ${tie?.to.ref ?? "nothing"}`,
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
