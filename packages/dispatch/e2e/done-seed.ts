/**
 * The seeds of `e2e/done.e2e.ts`, the Inbox's Done view (dispatch://INFRA-8121/spec, R1 to R4,
 * and the checks c-nothing-lost, c-done-items and c-done-members of its verification document).
 *
 * Every write goes through the server's own routes, as a person in a browser (alice's cookie,
 * which records no personal token on the act), as an agent session (the shared bearer naming the
 * session), or as an agent session through one of alice's personal tokens (the token's bearer,
 * the session named in the body's actor, which is how a personal token names the agent it acts
 * for), with two exceptions this file says where it makes them: the bulk dismissed threads
 * (`seedDismissedThreads`, one statement into `comments`), and a question closed or open again
 * after its answer (`restate`), which no route makes.
 *
 * This file names nothing that the merge base of INFRA-8121 lacks: the main control of
 * c-done-items runs `done.e2e.ts` with it on that commit, and must fail at its first assertion,
 * the Done control, not at a seed.
 */
import { expect } from "@playwright/test";

import type { Actor, CreatedAgentToken, MyAgreementsResponse } from "../web/src/api/types";
import { type FakeSession, setLiveSessions } from "./agents";
import {
  answerAsk,
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createProject,
  deleteComment,
  dismissInbox,
  editComment,
  getInbox,
  handAskOn,
  listMyAnswers,
  requestApproval,
  userHeaders,
  withOpenedAsk,
} from "./api";
import { seedDismissedThreads } from "./dismissed-seed";
import { replyRowId, seedAskThread, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { sessionIds } from "./session-ids";

/** The session that asks every question here and replies in every thread: live, titled. */
const ASKER = THREAD_SESSION;

/** The agent that answers for alice through her personal token holding `approve`: the owner
 *  proxy of dispatch://INFRA-2897, live under its title so the row can name it. */
export const PROXY_SESSION: FakeSession = {
  capabilities: [],
  roles: [],
  session_id: sessionIds.observer,
  title: "Owner proxy",
};

/** An agent that answers for alice through a personal token of hers without `approve`. */
export const HELPER_SESSION: FakeSession = {
  capabilities: [],
  roles: [],
  session_id: sessionIds.archivist,
  title: "Helper bot",
};

/** The two options every seeded question offers. */
export const SHIP = "Ship";
export const HOLD = "Hold";
const OPTIONS = [{ label: SHIP }, { label: HOLD }];

/** A write made as the asking session through the shared bearer. */
const asAsker = {
  actor: { id: ASKER.session_id, kind: "session" } satisfies Actor,
  as: "agent" as const,
};

/** One of alice's personal agent tokens, minted as Settings → Agent tokens mints one, holding
 *  exactly `scopes`. The route names its token's plaintext once, in this answer. */
async function mintToken(name: string, scopes: readonly string[]): Promise<string> {
  const response = await fetch(new URL("/api/v1/me/agent-tokens", baseUrl), {
    body: JSON.stringify({ name, scopes }),
    headers: { "Content-Type": "application/json", ...(await userHeaders("alice")) },
    method: "POST",
  });
  if (response.status !== 201) {
    throw new Error(`mint alice's ${name} token: ${response.status} ${await response.text()}`);
  }
  const minted: CreatedAgentToken = await response.json();
  return minted.token;
}

/** A question the asking session puts on `issueKey`, with Ship and Hold. */
async function question(issueKey: string, words: string): Promise<string> {
  return (await createAsk(issueKey, { options: OPTIONS, question: words }, asAsker)).id;
}

/** alice's answer to `askId` in the browser: her cookie, so the act records no token. */
function answerInBrowser(askId: string, label: string, replacing?: string) {
  return answerAsk(askId, {
    expected_edited_at: null,
    selected: [label],
    ...(replacing === undefined ? {} : { expected_answer_at: replacing }),
  });
}

/** An answer to `askId` that `session` makes for alice through her personal token `token`. */
async function answerThroughToken(
  askId: string,
  token: string,
  session: FakeSession,
  label: string
): Promise<void> {
  await answerAsk(
    askId,
    { expected_edited_at: null, selected: [label] },
    { actor: { id: session.session_id, kind: "session" }, as: "agent", token }
  );
}

/**
 * Restates an answered question's row as `state` - open with no answer, or resolved - as no route
 * of this build does: an issue's reopen restores only the asks its close withdrew
 * (docs/ask_row.go, WriteRestoredAsks), a block's restoration gives an ask back the state it held,
 * the resolve route refuses an answered ask (`transitionAskTx` answers `ASK_ANSWERED`), and
 * settlement leaves an answered block ask answered when its block leaves the document (measured:
 * builds Job infra-8121-done-e2e-shake1-jsph5). The row is made its answer's only record
 * (`asks.node_kind` null), which every read of an ask honours (asks.NodeAnswer.ApplyTo: a row that
 * names no node is left as it reads), so the Inbox, the ask's card and the answers read all read
 * the state written, as the Go tests restate a row (api/ask_node_reads_test.go). The owner of the
 * view agreed to this seed for the question open again; the closed one has no route either.
 */
async function restate(askId: string, state: "open" | "resolved"): Promise<void> {
  const resolution =
    state === "open"
      ? "null"
      : `${sqlLiteral(
          JSON.stringify({
            actor: { id: ASKER.session_id, kind: "session" },
            at: new Date().toISOString(),
            kind: "resolved",
            reason: "Settled in the thread.",
          })
        )}::jsonb`;
  const written = await sql(
    `update asks set node_kind = null, node_address = null, state = ${sqlLiteral(state)},
       answer = null, resolution = ${resolution}
     where id = ${sqlLiteral(askId)} and state = 'answered'`
  );
  if (!written.includes("UPDATE 1")) {
    throw new Error(`restating answered ask ${askId} as ${state} changed no row: ${written}`);
  }
}

/** Every answer row of `askId` in alice's answers read, newest first, with its event id. */
export async function answerEvents(askId: string): Promise<number[]> {
  const { rows } = await listMyAnswers({ limit: 200 });
  return (rows ?? []).flatMap((row) => {
    if (row.kind !== "answer" || row.ask_id !== askId) return [];
    const eventId = row.event_id;
    if (eventId === undefined)
      throw new Error(`the answers read names no event_id on ${askId}'s answer`);
    return [eventId];
  });
}

/** One of alice's agree marks as `GET /api/v1/me/agreements` answers it, in the fields a row
 *  of done.e2e.ts compares: the answer it endorses, whether that answer is current, and the
 *  answer that replaced it, by their event ids. */
export interface Mark {
  readonly change: number | null;
  readonly current: boolean;
  readonly event: number;
}

/** alice's agree marks on `askId`, newest first, from the route the owner proxy reads. */
export async function marksOn(askId: string): Promise<Mark[]> {
  const url = new URL("/api/v1/me/agreements", baseUrl);
  url.searchParams.set("ask", askId);
  const response = await fetch(url, { headers: await userHeaders("alice") });
  if (!response.ok) {
    throw new Error(
      `GET /api/v1/me/agreements?ask=${askId}: ${response.status} ${await response.text()}`
    );
  }
  const { rows }: MyAgreementsResponse = await response.json();
  return (rows ?? []).map((row) => ({
    change: row.change?.answer_event_id ?? null,
    current: row.current,
    event: row.answer_event_id,
  }));
}

/** The seed of a c-done-items row: each kind of item the check lists, and the ids its rows are
 *  drawn under (`data-inbox-row`), with the name a failure gives each. */
export interface DoneItems {
  /** An ask alice answered in the browser. */
  readonly browser: string;
  /** An ask the owner proxy answered through alice's personal token holding `approve`. */
  readonly proxy: string;
  /** An ask another agent answered through a personal token of hers without `approve`. */
  readonly helper: string;
  /** An approval request alice answered. */
  readonly approval: string;
  /** A question closed after alice's answer. */
  readonly closed: string;
  /** A question open again after alice's answer. */
  readonly reopened: string;
  /** A question whose answer alice changed once. */
  readonly changed: string;
  /** A thread alice dismissed, by its row id. */
  readonly thread: string;
  /** Every row a failure can name, by its row id. */
  readonly names: ReadonlyMap<string, string>;
}

/** How many dismissed threads stand on top of the seeded items, so the list scrolls at every
 *  width, a phone's 844 px and the 900 px of the two widths with a reading column included. */
const FILLERS = 10;

/**
 * Everything c-done-items reads, oldest first, so Done (newest handled first) lists the filler
 * threads on top, then the dismissed thread, the browser answer, the two token answers, the
 * changed question, the question open again, the closed question and the approval.
 */
export async function seedDoneItems(): Promise<DoneItems> {
  await setLiveSessions([ASKER, PROXY_SESSION, HELPER_SESSION]);
  await createProject({ key: "DONE", name: "Done" });
  const asks = await createIssue({ project: "DONE", title: "Release train" });
  const reviewed = await createIssue({
    project: "DONE",
    spec: "The release plan, for review.\n",
    title: "Release plan",
  });
  const threads = await createIssue({ project: "DONE", title: "Mirror retries" });
  const fill = await createIssue({ project: "DONE", title: "Old threads" });
  const proxyToken = await mintToken("owner-proxy", ["person", "approve"]);
  const helperToken = await mintToken("helper", ["person"]);

  const approval = withOpenedAsk(await requestApproval(reviewed.primary_artifact_id, {}, asAsker))
    .ask.id;
  await answerAsk(approval, { expected_edited_at: null, selected: ["Approve"] });
  // Each answered, its answer replaced, then closed or opened again: the replaced answer of each
  // still reads "Changed since", as on main's Answered by you page.
  const closed = await question(asks.key, "Ship the closing build?");
  await answerInBrowser(closed, HOLD, (await answerInBrowser(closed, SHIP)).answer?.at);
  await restate(closed, "resolved");
  const reopened = await question(asks.key, "Ship the reopened build?");
  await answerInBrowser(reopened, HOLD, (await answerInBrowser(reopened, SHIP)).answer?.at);
  await restate(reopened, "open");
  const changed = await question(asks.key, "Ship the changed build?");
  const first = await answerInBrowser(changed, SHIP);
  const firstAt = first.answer?.at;
  if (firstAt === undefined)
    throw new Error("the first answer to the changed question has no time");
  await answerInBrowser(changed, HOLD, firstAt);
  const helper = await question(asks.key, "Ship the helper's build?");
  await answerThroughToken(helper, helperToken, HELPER_SESSION, SHIP);
  const proxy = await question(asks.key, "Ship the proxy's build?");
  await answerThroughToken(proxy, proxyToken, PROXY_SESSION, SHIP);
  const browser = await question(asks.key, "Ship the browser's build?");
  await answerInBrowser(browser, SHIP);

  const root = await seedCommentThread(
    threads.key,
    "Should the mirror keep retrying?",
    "It stops after three attempts."
  );
  const { dismissed } = await dismissInbox({
    dismiss_through: new Date().toISOString(),
    issue: threads.key,
  });
  if (dismissed !== 1)
    throw new Error(`dismissing ${threads.key}'s one thread changed ${dismissed}`);
  await seedDismissedThreads({ count: FILLERS, issueKey: fill.key, prefix: "Filler" });

  const thread = replyRowId(root);
  return {
    approval,
    browser,
    changed,
    closed,
    helper,
    names: new Map([
      [approval, "the approval"],
      [browser, "the browser answer"],
      [changed, "the question whose answer was changed"],
      [closed, "the question closed after the answer"],
      [helper, "the token-without-approve answer"],
      [proxy, "the approve-token answer"],
      [reopened, "the question open again"],
      [thread, "the dismissed thread"],
    ]),
    proxy,
    reopened,
    thread,
  };
}

/** The seed of a c-done-members row. */
export interface DoneMembers {
  /** An ask alice answered whose thread she has not dismissed: the session replied after her
   *  answer, so the thread stands in her Inbox, undismissed. */
  readonly kept: string;
  /** An ask alice answered that waits on bob now. */
  readonly bobs: string;
  readonly names: ReadonlyMap<string, string>;
}

export async function seedDoneMembers(): Promise<DoneMembers> {
  await setLiveSessions([ASKER]);
  await createProject({ key: "MEM", name: "Members" });
  const issue = await createIssue({ project: "MEM", title: "Mirror rollout" });
  const kept = await seedAskThread(issue.key, "Ship the mirror tonight?", "Shipping it now.");
  const bobs = await question(issue.key, "Ship the ledger tonight?");
  await handAskOn(bobs, "bob");
  await answerInBrowser(bobs, SHIP);
  // carol signs in once, so the Assignee filter offers her as it offers every person Dispatch
  // has seen; she holds nothing.
  await userHeaders("carol");
  return {
    bobs,
    kept,
    names: new Map([
      [kept, "the answered ask whose thread is not dismissed"],
      [bobs, "the answered ask that waits on bob"],
    ]),
  };
}

/** The seed of the c-nothing-lost census. */
export interface Census {
  /** Six comment threads alice dismissed in one press, by their row ids, in the order they were
   *  written: one for each action that takes a thread out of Done, and one that stays. */
  readonly threads: readonly string[];
  /** The thread ids under those rows, in the same order, for the references they copy. */
  readonly threadIds: readonly string[];
  /** A page that is not the Inbox, the bulk threads' issue, which the drawer opens over. */
  readonly elsewhere: string;
  /** The issue every plain answered question is on, which a row's owner link opens. */
  readonly askIssue: string;
  /** The newest plain answer, which the census changes. */
  readonly target: string;
  /** The answer before it, which the census opens on its own page. */
  readonly opened: string;
  /** The oldest answer, on the answers read's second page; its question alone says "oldest". */
  readonly oldest: string;
  /** An answer of eight chosen options, the server's cap (`CAP_EXCEEDED` past 8), and a written
   *  text with a link, under a reply of alice's with a link: main drew the options in its capped
   *  group, whose cap of ten the server's cap never reaches, and both texts' links. */
  readonly rich: string;
  /** An answered ask whose thread alice dismissed: two replies of hers, one edited and one
   *  deleted, and four of the session's under her answer, so the thread folds its earlier
   *  replies; its row is the thread's. */
  readonly threadAsk: string;
  /** An ask block of a spec, answered, its thread dismissed: main drew it inside its document. */
  readonly decisionAsk: string;
  /** The decision block's id. */
  readonly decisionBlock: string;
  /** What each of those texts says, for the rows that look for them. */
  readonly words: {
    readonly answerLink: string;
    readonly replyLink: string;
    readonly ownReply: string;
    readonly firstSessionReply: string;
  };
  /** Every row Done holds once both reads are read whole. */
  readonly total: number;
}

/** The answers read's page and the Dismissed read's page (`DoneRead`), plus one each. */
const CENSUS_ANSWERS = 51;
const CENSUS_BULK = 201;
const CENSUS_THREADS = 6;
const CENSUS_OPTIONS = 8;

/** An ask block's ask, once settlement has made it one: the Inbox row that carries the block. */
async function blockAsk(block: string): Promise<string> {
  let id: string | undefined;
  await expect
    .poll(
      async () => {
        id = (await getInbox()).find((row) => row.block_id === block)?.id;
        return id !== undefined;
      },
      { message: `settlement never made the ask block ${block} an ask in alice's Inbox` }
    )
    .toBe(true);
  if (id === undefined) throw new Error(`the ask block ${block} left the Inbox before it was read`);
  return id;
}

/** Dismisses every thread of alice's on `issueKey`, which must hold exactly `count`. */
async function dismissIssue(issueKey: string, count: number): Promise<void> {
  const { dismissed } = await dismissInbox({
    dismiss_through: new Date().toISOString(),
    issue: issueKey,
  });
  if (dismissed !== count) {
    throw new Error(`dismissing ${issueKey}'s ${count} threads changed ${dismissed}`);
  }
}

/**
 * What every action of main's Dismissed view and Answered by you page needs to be reached: 201
 * dismissed threads, past the Dismissed read's page of 200; then 51 answered questions, past the
 * answers read's page of 50, the oldest saying "oldest"; then an answer of twelve options with a
 * linked text and a linked reply, a dismissed answered ask with its thread's replies, a dismissed
 * answered decision block, and six dismissed comment threads, newest of all. Done then reads 50
 * answers' rows newer than every bulk thread, so its first **Show more** reads the answers'
 * second page and its second the dismissals' second.
 */
export async function seedCensus(): Promise<Census> {
  await setLiveSessions([ASKER]);
  await createProject({ key: "CEN", name: "Census" });
  const bulk = await createIssue({ project: "CEN", title: "Old dismissals" });
  await seedDismissedThreads({ count: CENSUS_BULK, issueKey: bulk.key, prefix: "Census bulk" });
  const asks = await createIssue({ project: "CEN", title: "Answered questions" });
  const answered: string[] = [];
  for (let index = 0; index < CENSUS_ANSWERS; index += 1) {
    const words = index === 0 ? "Ship the oldest census build?" : `Ship census build ${index + 1}?`;
    const id = await question(asks.key, words);
    await answerInBrowser(id, SHIP);
    answered.push(id);
  }
  const words = {
    answerLink: "the runbook",
    firstSessionReply: "Census thread reply 1 from the session.",
    ownReply: "Census thread reply of alice's own, rewritten.",
    replyLink: "the rota",
  };
  const options = Array.from({ length: CENSUS_OPTIONS }, (_, index) => ({
    label: `Option ${index + 1}`,
  }));
  const rich = (
    await createAsk(
      asks.key,
      { multiple: true, options, question: "Which census options ship?" },
      asAsker
    )
  ).id;
  await answerAsk(rich, {
    expected_edited_at: null,
    selected: options.map((option) => option.label),
    text: `All of them, as [${words.answerLink}](https://example.com/runbook) says.`,
  });
  await createComment(asks.key, {
    ask_id: rich,
    body: `Checked against [${words.replyLink}](https://example.com/rota).`,
  });

  const threadIssue = await createIssue({ project: "CEN", title: "A question with a thread" });
  const threadAsk = await question(threadIssue.key, "Ship the census thread build?");
  await answerInBrowser(threadAsk, SHIP);
  const own = await createComment(threadIssue.key, {
    ask_id: threadAsk,
    body: "Census thread reply of alice's own.",
  });
  await editComment(own.id, { body: words.ownReply });
  const withdrawn = await createComment(threadIssue.key, {
    ask_id: threadAsk,
    body: "Census thread reply alice withdraws.",
  });
  await deleteComment(withdrawn.id);
  for (let index = 1; index <= 4; index += 1) {
    await createComment(
      threadIssue.key,
      { ask_id: threadAsk, body: `Census thread reply ${index} from the session.` },
      asAsker
    );
  }
  await dismissIssue(threadIssue.key, 1);

  const decisionBlock = "census-decision";
  const decisionIssue = await createIssue({
    project: "CEN",
    spec: [
      "A spec with one decision in it.",
      "",
      `:::ask{#${decisionBlock} urgency="med" multiple="false" state="open"}`,
      "Ship the census decision?",
      "",
      `- ${SHIP}`,
      `- ${HOLD}`,
      ":::",
      "",
    ].join("\n"),
    title: "A spec with a decision",
  });
  const decisionAsk = await blockAsk(decisionBlock);
  await answerInBrowser(decisionAsk, SHIP);
  await createComment(
    decisionIssue.key,
    { ask_id: decisionAsk, body: "Census decision noted." },
    asAsker
  );
  await dismissIssue(decisionIssue.key, 1);

  const threads = await createIssue({ project: "CEN", title: "Recent threads" });
  const roots: string[] = [];
  for (let index = 0; index < CENSUS_THREADS; index += 1) {
    roots.push(
      await seedCommentThread(
        threads.key,
        `Census thread ${index + 1}: should the mirror retry?`,
        `Census reply ${index + 1}: it stops after three attempts.`
      )
    );
  }
  await dismissIssue(threads.key, CENSUS_THREADS);
  const [oldest] = answered;
  const opened = answered.at(-2);
  const target = answered.at(-1);
  if (oldest === undefined || opened === undefined || target === undefined) {
    throw new Error("the census seeded no answers");
  }
  return {
    askIssue: asks.key,
    decisionAsk,
    decisionBlock,
    elsewhere: `/issues/${bulk.key}`,
    oldest,
    opened,
    rich,
    target,
    threadAsk,
    threadIds: roots,
    threads: roots.map(replyRowId),
    // One row per answered ask (the plain ones, the rich one, the thread's and the decision's,
    // the last two drawn as their dismissed threads), and one per comment and bulk thread.
    total: CENSUS_ANSWERS + 3 + CENSUS_THREADS + CENSUS_BULK,
    words,
  };
}
