import type { Actor, MyAgreementsResponse } from "@legion/contracts";
import type { CreatedAgentToken } from "@legion/contracts/dispatch-api-v2";
import { expect } from "@playwright/test";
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
  patchIssue,
  requestApproval,
  userHeaders,
  withOpenedAsk,
} from "./api";
import { seedDismissedThreads } from "./dismissed-seed";
import { changeItems } from "./hand-written-rows";
import { replyRowId, seedAskThread, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { sqlLiteral } from "./seed";
import { sessionIds } from "./session-ids";

const ASKER = THREAD_SESSION;

export const PROXY_SESSION: FakeSession = {
  capabilities: [],
  roles: [],
  session_id: sessionIds.observer,
  title: "Owner proxy",
};

export const HELPER_SESSION: FakeSession = {
  capabilities: [],
  roles: [],
  session_id: sessionIds.archivist,
  title: "Helper bot",
};

export const SHIP = "Ship";
export const HOLD = "Hold";
const OPTIONS = [{ label: SHIP }, { label: HOLD }];

const asAsker = {
  actor: { id: ASKER.session_id, kind: "session" } satisfies Actor,
  as: "agent" as const,
};

async function mintToken(name: string, scopes: readonly string[]): Promise<string> {
  const response = await fetch(new URL("/api/v2/me/agent-tokens", baseUrl), {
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

async function question(issueKey: string, words: string): Promise<string> {
  return (await createAsk(issueKey, { options: OPTIONS, question: words }, asAsker)).id;
}

function answerInBrowser(askId: string, label: string, replacing?: string) {
  return answerAsk(askId, {
    expected_edited_at: null,
    selected: [label],
    ...(replacing === undefined ? {} : { expected_answer_at: replacing }),
  });
}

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
  await changeItems(
    `select by_hand.settle(${sqlLiteral(askId)}, ${sqlLiteral(state)}, null, ${resolution})`
  );
}

export async function answerEvents(askId: string): Promise<number[]> {
  const { items } = await listMyAnswers({ limit: 200 });
  return (items ?? []).flatMap((row) => {
    if (row.kind !== "answer" || row.ask_id !== askId) return [];
    const eventId = row.answer_event_id;
    if (eventId === undefined)
      throw new Error(`the answers read names no answer_event_id on ${askId}'s answer`);
    return [eventId];
  });
}

export interface Mark {
  readonly change: number | null;
  readonly current: boolean;
  readonly event: number;
}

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

export interface DoneItems {
  readonly browser: string;
  readonly proxy: string;
  readonly helper: string;
  readonly approval: string;
  readonly closed: string;
  readonly reopened: string;
  readonly changed: string;
  readonly thread: string;
  readonly names: ReadonlyMap<string, string>;
}

const FILLERS = 10;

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

export interface DoneMembers {
  readonly kept: string;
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

export interface Census {
  readonly threads: readonly string[];
  readonly threadIds: readonly string[];
  readonly elsewhere: string;
  readonly askIssue: string;
  readonly target: string;
  readonly opened: string;
  readonly oldest: string;
  readonly rich: string;
  readonly threadAsk: string;
  readonly decisionAsk: string;
  readonly decisionBlock: string;
  readonly words: {
    readonly answerLink: string;
    readonly replyLink: string;
    readonly ownReply: string;
    readonly firstSessionReply: string;
  };
  readonly total: number;
}

const CENSUS_ANSWERS = 51;
const CENSUS_BULK = 201;
const CENSUS_THREADS = 6;
const CENSUS_OPTIONS = 8;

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

async function dismissIssue(issueKey: string, count: number): Promise<void> {
  const { dismissed } = await dismissInbox({
    dismiss_through: new Date().toISOString(),
    issue: issueKey,
  });
  if (dismissed !== count) {
    throw new Error(`dismissing ${issueKey}'s ${count} threads changed ${dismissed}`);
  }
}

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
    total: CENSUS_ANSWERS + 3 + CENSUS_THREADS + CENSUS_BULK,
    words,
  };
}

export interface LabeledAnswers {
  readonly beyond: string;
  readonly newest: string;
}

const UNLABELED_ANSWERS = 50;

export async function seedLabeledAnswers(): Promise<LabeledAnswers> {
  await setLiveSessions([ASKER]);
  await createProject({ key: "LBL", name: "Labeled answers" });
  const far = await createIssue({ project: "LBL", title: "The answer past Done's first page" });
  await patchIssue(far.key, { labels: ["Frontend", "ops"] });
  const plain = await createIssue({ project: "LBL", title: "Answers under no label" });
  const near = await createIssue({ project: "LBL", title: "The newest answer" });
  await patchIssue(near.key, { labels: ["ops"] });
  const beyond = await question(far.key, "Ship the labeled build?");
  await answerInBrowser(beyond, SHIP);
  for (let index = 0; index < UNLABELED_ANSWERS; index += 1) {
    await answerInBrowser(await question(plain.key, `Ship unlabeled build ${index + 1}?`), SHIP);
  }
  const newest = await question(near.key, "Ship the newest build?");
  await answerInBrowser(newest, SHIP);
  return { beyond, newest };
}
