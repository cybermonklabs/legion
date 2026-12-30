import { randomUUID } from "node:crypto";
import {
  LEGION_CLAIM_STATES,
  type LegionClaimState,
  type LegionPhase,
} from "@legion/contracts/legion-api";
import type { Actor, HandoffSummary } from "../web/src/api/types";
import { checkStanding } from "../web/src/features/issue-page/statement-rules";
import {
  answerAsk,
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  declineAsk,
  editArtifact,
  getIssue,
  getIssueDecisions,
  getIssueResults,
  handAskOn,
  keepDecision,
  listMyReplies,
  mintAgentToken,
  patchIssue,
  putProjectDefaultRepository,
  recordCheckResult,
  requestApproval,
  reviewArtifact,
  uploadIssueFile,
  userHeaders,
  withOpenedAsk,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { awaitBlockAsk, pause } from "./issue-layout-seed-support";
import { LEGION_PROJECT } from "./legion-seed";
import { seedLegionState as writeLegionState } from "./legion-state-seed";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, type Page } from "./test";

export const READER = "alice";

export const DASHBOARD_PROJECT = LEGION_PROJECT;

export const QUIET_PROJECT = "QUIET";

export const DAEMON_SESSION = `legion-daemon:${DASHBOARD_PROJECT}`;

const PLANNER: Actor = {
  id: "dashboard-planner",
  kind: "session",
  origin: { session_title: "Planner (dashboard)" },
};
const asPlanner = { actor: PLANNER, as: "agent" as const };

const TESTER: Actor = {
  id: "dashboard-tester",
  kind: "session",
  origin: { session_title: "Tester (dashboard)" },
};
const asTester = { actor: TESTER, as: "agent" as const };

const DAEMON: Actor = { id: DAEMON_SESSION, kind: "session" };

const HEAD_SHA = "d".repeat(40);
const PULL_NUMBER = 7;

const EARLIER_SHA = "e".repeat(40);
const EARLIER_PULL_NUMBER = 8;

export interface MainHolds {
  readonly decisionsAreNodes: boolean;
  readonly treeRead: boolean;
}

export async function mainHolds(): Promise<MainHolds> {
  const project = `P${randomUUID().replaceAll("-", "").slice(0, 8).toUpperCase()}`;
  await createProject({ key: project, name: "Which main this is" });
  const probe = await createIssue({ project, title: "A probe of the tree route" });
  const tree = await fetch(new URL(`/api/v1/issues/${probe.key}/tree`, baseUrl), {
    headers: await userHeaders(READER),
  });
  if (tree.status !== 200 && tree.status !== 404) {
    throw new Error(`GET /api/v1/issues/${probe.key}/tree answered ${tree.status}`);
  }
  return { decisionsAreNodes: true, treeRead: tree.status === 200 };
}

export const UNLISTED = "unknown_state";

export type SeededPhase = LegionPhase | "awaiting_merge" | typeof UNLISTED;

export type SeededClaimState = LegionClaimState | typeof UNLISTED;

export interface SeededRole {
  readonly role: string;
  readonly state: SeededClaimState;
  readonly inTurn?: boolean;
}

export interface LegionStateSeed {
  readonly configured: boolean;
  readonly phase: SeededPhase | null;
  readonly roles: readonly SeededRole[];
}

export const EVERY_CLAIM_STATE: readonly SeededRole[] = [
  ...LEGION_CLAIM_STATES.map((state) => ({
    role: `role-${state.replaceAll(/[_ ]/g, "-")}`,
    state,
  })),
  { role: "role-running-in-turn", state: "running", inTurn: true },
  { role: "role-unlisted", state: UNLISTED },
];

export async function seedLegionState(key: string, legion: LegionStateSeed): Promise<void> {
  const project = key.slice(0, key.indexOf("-"));
  if (legion.configured && project !== LEGION_PROJECT) {
    throw new Error(`${key} is not of ${LEGION_PROJECT}, the project e2e/legion-seed.ts names`);
  }
  await writeLegionState(key, {
    claims: Object.fromEntries(legion.roles.map(({ role, state }) => [role, state])),
    inTurn: Object.fromEntries(
      legion.roles.flatMap(({ role, inTurn }) => (inTurn === undefined ? [] : [[role, inTurn]]))
    ),
    configured: legion.configured,
    phase: legion.phase,
  });
}

export type HandoffPhase = "plan" | "implement" | "test" | "review";

export const ROUNDS: Readonly<Record<HandoffPhase, number>> = {
  implement: 3,
  plan: 2,
  review: 0,
  test: 1,
};

export type RoundIds = Readonly<Record<HandoffPhase, readonly string[]>>;

export function roundSummary(key: string, phase: HandoffPhase): string {
  return `A ${phase} round of ${key}.`;
}

export async function writeHandoff(
  key: string,
  phase: HandoffPhase,
  token: string
): Promise<string> {
  const answer = await fetch(new URL(`/api/v1/issues/${key}/handoffs/${phase}`, baseUrl), {
    body: JSON.stringify({
      actor: PLANNER,
      body: JSON.stringify({ phase, schemaVersion: 1, summary: roundSummary(key, phase) }),
    }),
    headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json" },
    method: "POST",
  });
  if (answer.status !== 201) {
    throw new Error(
      `the ${phase} handoff of ${key} answered ${answer.status}: ${await answer.text()}`
    );
  }
  return ((await answer.json()) as Pick<HandoffSummary, "id">).id;
}

export async function writeRounds(key: string): Promise<RoundIds> {
  const token = await mintAgentToken(`dashboard-rounds-${randomUUID().slice(0, 8)}`, READER);
  const ids: Record<HandoffPhase, string[]> = { implement: [], plan: [], review: [], test: [] };
  for (const phase of ["plan", "implement", "test", "review"] as const) {
    for (let round = 0; round < ROUNDS[phase]; round += 1) {
      ids[phase].push(await writeHandoff(key, phase, token));
    }
  }
  return ids;
}

export async function seedPhaseIssue(legion: LegionStateSeed): Promise<string> {
  await createProject({ key: DASHBOARD_PROJECT, name: "Acme" });
  const issue = await createIssue({ project: DASHBOARD_PROJECT, title: "Draw the phase track" });
  await seedLegionState(issue.key, legion);
  return issue.key;
}

export async function seedQuietIssue(): Promise<string> {
  await createProject({ key: QUIET_PROJECT, name: "Quiet" });
  const issue = await createIssue({
    project: QUIET_PROJECT,
    spec: ":::requirement{#r1}\nNothing on this issue waits on anyone.\n:::\n",
    title: "An issue Legion does not run",
  });
  return issue.key;
}

export type ItemKind = "approval" | "decision" | "question" | "stale" | "thread";

export interface WaitingItem {
  readonly id: string;
  readonly kind: ItemKind;
}

export interface TileCount {
  readonly ids: readonly string[];
  readonly whole: number;
}

export interface DashboardSeed {
  readonly holds: MainHolds;
  readonly key: string;
  readonly decisionsDocumentId: string;
  readonly specArtifactId: string;
  readonly verificationArtifactId: string;
  readonly items: readonly WaitingItem[];
  readonly asks: {
    readonly byOption: { readonly id: string; readonly option: string };
    readonly inWords: string;
    readonly replied: string;
    readonly agentsTurn: string;
    readonly handedOn: string;
    readonly approval: { readonly id: string; readonly version: number };
    readonly answered: string;
    readonly urgent: string;
  };
  readonly decisions: {
    readonly first: { readonly id: string; readonly heading: string; readonly words: string };
    readonly second: { readonly id: string; readonly heading: string; readonly words: string };
    readonly kept: string;
    readonly person: string;
    readonly replaced: string;
    readonly author: string;
  };
  readonly threads: {
    readonly comment: string;
    readonly message: string;
    readonly daemon: string;
  };
  readonly tiles: {
    readonly met: TileCount;
    readonly passed: TileCount;
    readonly children: TileCount;
    readonly questions: TileCount;
  };
  readonly twoCommits: {
    readonly statement: string;
    readonly older: string;
    readonly newer: string;
  };
  readonly names: readonly string[];
}

export const SEEDED_LEGION: LegionStateSeed = {
  configured: true,
  phase: "planning",
  roles: [
    { role: "architect", state: "working" },
    { role: "planner", state: "idle" },
  ],
};

export const REQUIREMENTS = {
  r1: "Dashboard lists what waits on the person, newest first.",
  r2: "Each item is answered where it is drawn.",
  r3: "The list draws five items at a time.",
  r4: "The count above the list is the number of its items.",
  r5: "The tiles count every check at one commit.",
} as const;
const R4_AGAIN = "The count above the list is the number of its items, and no total.";

function statement(key: string, id: keyof typeof REQUIREMENTS): string {
  return `dispatch://${key}/spec#b-${id}`;
}

function specText(): string {
  return `${Object.entries(REQUIREMENTS)
    .map(([id, words]) => `:::requirement{#${id}}\n${words}\n:::`)
    .join("\n\n")}\n`;
}

interface SeededCheck {
  readonly id: string;
  readonly serves: readonly (keyof typeof REQUIREMENTS)[];
  readonly verdict: "fail" | "pass" | null;
  readonly commit?: string;
  readonly words: string;
}

const CHECKS: readonly SeededCheck[] = [
  { id: "c1", serves: ["r1"], verdict: "pass", words: "The list holds each seeded item once." },
  { id: "c2", serves: ["r2"], verdict: "fail", words: "Each item takes its act in place." },
  { id: "c3", serves: ["r4"], verdict: "pass", words: "The count reads the number of items." },
  { id: "c4", serves: ["r3"], verdict: null, words: "The list draws five and then the next." },
  {
    id: "c5",
    serves: ["r1", "r4"],
    verdict: "pass",
    words: "The newest item stands first and is counted.",
  },
  {
    commit: EARLIER_SHA,
    id: "c6",
    serves: ["r5"],
    verdict: "pass",
    words: "The passed tile counts the checks that passed at the named commit.",
  },
  {
    id: "c7",
    serves: ["r5"],
    verdict: "pass",
    words: "The met tile counts the statements met at the named commit.",
  },
];

function commitOf(check: SeededCheck): string {
  return check.commit ?? HEAD_SHA;
}

const MET = ["r1", "r4"] as const;
const TWO_COMMITS = { newer: "c7", older: "c6", statement: "r5" } as const;
const VERIFICATION_LEAD = "How the Dashboard is proved.";
const VERIFICATION_LEAD_AGAIN = "How the Dashboard is proved, check by check.";
const RUN = "bun run e2e -- e2e/issue-dashboard-today.e2e.ts";

function verificationText(key: string): string {
  const blocks = CHECKS.map(
    (check) =>
      `:::check{#${check.id} serves="${check.serves.map((id) => statement(key, id)).join(" ")}"` +
      ` surface="browser" run="${RUN}" negative_control="Draw no Dashboard and the row fails."}\n` +
      `${check.words}\n:::`
  );
  return `${VERIFICATION_LEAD}\n\n${blocks.join("\n\n")}\n`;
}

const CHILD_STATUSES = [
  "done",
  "in_progress",
  "done",
  "todo",
  "needs_review",
  "done",
  "backlog",
] as const;

interface SeededDecision {
  readonly heading: string;
  readonly words: string;
}

interface SeededDecisions {
  readonly first: SeededDecision;
  readonly kept: SeededDecision;
  readonly person: SeededDecision;
  readonly replaced: SeededDecision;
  readonly second: SeededDecision;
}

function seededDecisions(key: string, answered: string): SeededDecisions {
  return {
    first: {
      heading: "Draw five items at a time",
      words: `Chosen so the first screen holds the newest five. Shapes ${statement(key, "r1")} and ${statement(key, "r3")}.`,
    },
    kept: {
      heading: "Keep the list to what waits on the person",
      words: `Chosen so nothing that waits is missed. Shapes ${statement(key, "r1")}.`,
    },
    person: {
      heading: "Answer each question where it is drawn",
      words: `Decided in dispatch://${key}/ask/${answered}. Shapes ${statement(key, "r2")}.`,
    },
    replaced: {
      heading: "Draw every item at once",
      words: `Replaced by the five at a time above. Shapes ${statement(key, "r3")}.`,
    },
    second: {
      heading: "Count what waits by its items",
      words: `Chosen so the count and the list agree. Shapes ${statement(key, "r4")}.`,
    },
  };
}

function quotedWords(words: string): string {
  return words.slice(0, words.indexOf(" Shapes ")).trim();
}

interface DecisionRead {
  readonly id: string;
  readonly heading: string;
  readonly kept: boolean;
  readonly textSha256: string;
  readonly waiting: boolean;
}

async function readDecisions(key: string): Promise<readonly DecisionRead[]> {
  const read = await getIssueDecisions(key);
  return (read.entries ?? []).flatMap((entry) => {
    const blockId = entry.document?.block_id;
    if (blockId === undefined) return [];
    return [
      {
        heading: "",
        id: blockId,
        kept: entry.kept !== null,
        textSha256: entry.text_sha256,
        waiting: entry.waiting_review,
      },
    ];
  });
}

export async function awaitDecisions(
  key: string,
  _holds: MainHolds,
  what: string,
  ready: (decisions: readonly DecisionRead[]) => boolean
): Promise<readonly DecisionRead[]> {
  const deadline = Date.now() + 20_000;
  for (;;) {
    const decisions = await readDecisions(key);
    if (ready(decisions)) return decisions;
    if (Date.now() > deadline) {
      throw new Error(`${key}'s decisions never read ${what}: ${JSON.stringify(decisions)}`);
    }
    await pause(100);
  }
}

async function awaitCheckStates(key: string): Promise<void> {
  const wanted = new Map(
    CHECKS.map((check) => [
      check.id,
      check.verdict === "pass" ? "passed" : check.verdict === "fail" ? "failed" : undefined,
    ])
  );
  const deadline = Date.now() + 20_000;
  for (;;) {
    const checks = (await getIssueResults(key)).checks ?? [];
    const seen = new Map(checks.map((check) => [check.block_id, checkStanding(check).state]));
    if (
      [...wanted].every(([id, state]) => state === undefined || seen.get(id) === state) &&
      seen.size === CHECKS.length
    ) {
      return;
    }
    if (Date.now() > deadline) {
      throw new Error(`${key}'s checks read ${JSON.stringify([...seen])}`);
    }
    await pause(100);
  }
}

export async function awaitDashboardCheckEvents(page: Page, key: string): Promise<void> {
  const issue = sqlLiteral(key);
  await expect
    .poll(
      async () => {
        const latest = await sql(`select max(id)::text from events where issue_key = ${issue}
          and exists (select 1 from check_state_sets where issue_key = ${issue} and event_seq > 0)
          and not exists (select 1 from check_states_owed where issue_key = ${issue})
          and not exists (select 1 from check_states where issue_key = ${issue} and event_seq = 0)
          and not exists (select 1 from check_state_sets where issue_key = ${issue} and event_seq = 0)`);
        if (latest === "") return "check states are still settling";
        const response = await page.context().request.get("/auth/whoami");
        if (!response.ok()) return `sign-in answered HTTP ${response.status()}`;
        const { event_head: head } = (await response.json()) as { event_head: string };
        return BigInt(head) >= BigInt(latest) ? "ready" : `event head ${head} is before ${latest}`;
      },
      {
        message: `${key}'s seeded events should be covered by the browser's event head`,
        timeout: 20_000,
      }
    )
    .toBe("ready");
}

async function awaitApproval(
  key: string,
  artifactId: string,
  state: string,
  by?: string
): Promise<void> {
  const deadline = Date.now() + 20_000;
  for (;;) {
    const approval = ((await getIssue(key)).artifacts ?? []).find(
      (artifact) => artifact.id === artifactId
    )?.approval;
    if (approval?.state === state && (by === undefined || approval.by?.id === by)) return;
    if (Date.now() > deadline) {
      throw new Error(`${key}'s document ${artifactId} reads ${JSON.stringify(approval)}`);
    }
    await pause(100);
  }
}

async function writeDashboardThreads(key: string) {
  const comment = await createComment(key, { body: "Does the count drop as soon as I act?" });
  await createComment(
    key,
    { body: "It drops when the write lands, with no reload.", reply_to: comment.id },
    asPlanner
  );
  const message = await createMessage(
    key,
    { body: "The tiles read the results and the coverage." },
    asPlanner
  );
  await createMessage(key, { body: "And the children?", in_reply_to: message.id });
  await createMessage(
    key,
    { body: "The children from the issue read.", in_reply_to: message.id },
    asPlanner
  );
  return { comment: comment.id, message: message.id };
}

export async function seedDashboardThreadIssue() {
  await createProject({ key: DASHBOARD_PROJECT, name: "Acme" });
  const { key } = await createIssue({
    project: DASHBOARD_PROJECT,
    title: "Dashboard links to unread threads",
  });
  const threads = await writeDashboardThreads(key);
  await awaitUnread(key, [threads.comment, threads.message]);
  return { key, threads };
}

export async function seedDashboard(
  holds: MainHolds,
  legion: LegionStateSeed = SEEDED_LEGION
): Promise<DashboardSeed> {
  await createProject({ key: DASHBOARD_PROJECT, name: "Acme" });
  const repository = `acme/dashboard-${randomUUID().slice(0, 8)}`;
  await putProjectDefaultRepository(DASHBOARD_PROJECT, repository);
  const issue = await createIssue({
    project: DASHBOARD_PROJECT,
    spec: specText(),
    title: "Dashboard on today's issue page",
  });
  const key = issue.key;
  const specArtifactId = issue.primary_artifact_id ?? "";
  await seedFakeGithub({
    [repository]: {
      commit_pulls: { [EARLIER_SHA]: [EARLIER_PULL_NUMBER], [HEAD_SHA]: [PULL_NUMBER] },
      contents: "read",
      installation_id: 512,
      pull_requests: "read",
      pulls: {
        [EARLIER_PULL_NUMBER]: {
          head_sha: EARLIER_SHA,
          state: "open",
          title: `${key} the first tiles`,
        },
        [PULL_NUMBER]: { head_sha: HEAD_SHA, state: "open", title: `${key} the Dashboard` },
      },
    },
  });
  if (holds.treeRead) {
    const tree = await fetch(new URL(`/api/v1/issues/${key}/tree`, baseUrl), {
      headers: await userHeaders(READER),
    });
    const body: unknown = await tree.json();
    if (typeof body !== "object" || body === null || !("converted" in body)) {
      throw new Error(`${key}'s tree read answers no conversion`);
    }
    if (body.converted !== true) throw new Error(`${key} is not born converted`);
  }

  const children: string[] = [];
  for (const index of CHILD_STATUSES.keys()) {
    const child = await createIssue({
      parent: key,
      project: DASHBOARD_PROJECT,
      title: `Dashboard part ${index + 1}`,
    });
    children.push(child.key);
  }
  await Promise.all(
    children.map((child, index) => patchIssue(child, { status: CHILD_STATUSES[index] }))
  );
  const done = children.filter((_, index) => CHILD_STATUSES[index] === "done");

  await writeRounds(key);
  await seedLegionState(key, legion);

  const answered = await createAsk(
    key,
    { question: "Where does a person answer a question on this issue?" },
    asPlanner
  );
  const agentsTurn = await createAsk(
    key,
    { question: "Which reads does the first load send?" },
    asPlanner
  );
  await createComment(key, { ask_id: agentsTurn.id, body: "The issue, its asks and handoffs." });
  const handedOn = await createAsk(key, { question: "Who reviews the tile words?" }, asPlanner);
  await handAskOn(handedOn.id, "bob");

  const byOption = await createAsk(
    key,
    {
      options: [
        { description: "Newest at the top.", label: "Newest first" },
        { description: "Oldest at the top.", label: "Oldest first" },
      ],
      question: "Which order does the list take?",
      urgency: "high",
    },
    asPlanner
  );
  const inWords = await createAsk(
    key,
    { question: "What does the line say when nothing waits?" },
    asPlanner
  );
  const replied = await createAsk(
    key,
    { question: "Does a reply from here mark the thread read?" },
    asPlanner
  );
  await createComment(key, { ask_id: replied.id, body: "Which thread do you mean?" });
  await createComment(
    key,
    { ask_id: replied.id, body: "The comment thread the item draws." },
    asPlanner
  );

  const words = seededDecisions(key, answered.id);
  await answerAsk(answered.id, {
    expected_edited_at: null,
    selected: [],
    text: "Where the question is drawn.",
  });
  const written = await writeDecisions(key, specArtifactId, holds, words);
  const keptId = written.ids.kept;
  const kept = written.read.find((decision) => decision.id === keptId);
  await keepDecision(written.documentId, keptId, kept?.textSha256 ?? "");
  await awaitDecisions(key, holds, "the first waiting and one kept", (decisions) =>
    decisions.some((one) => one.id === keptId && one.kept && !one.waiting)
  );
  const second = await writeSecondDecision(key, specArtifactId, written.documentId, holds, words);

  await reviewArtifact(specArtifactId, { state: "approved" }, { login: READER });
  await editArtifact(
    specArtifactId,
    { ops: [{ find: REQUIREMENTS.r4, op: "replace", with: R4_AGAIN }] },
    asPlanner
  );
  const requested = withOpenedAsk(await requestApproval(specArtifactId, {}, asPlanner));
  const approval = { id: requested.ask.id, version: requested.version };
  await awaitApproval(key, specArtifactId, "awaiting");

  const verification = await createIssueArtifact(
    key,
    { content: verificationText(key), name: "verification.md" },
    asPlanner
  );
  const verificationArtifactId = verification.artifact.id;
  await reviewArtifact(verificationArtifactId, { state: "approved" }, { login: READER });
  const earlierFirst = [
    ...CHECKS.filter((check) => commitOf(check) !== HEAD_SHA),
    ...CHECKS.filter((check) => commitOf(check) === HEAD_SHA),
  ];
  for (const check of earlierFirst) {
    if (check.verdict === null) continue;
    await recordCheckResult(
      key,
      {
        check: check.id,
        commit: commitOf(check),
        failed: check.verdict === "fail" ? 1 : 0,
        negative_control: "Drew no Dashboard and the row failed.",
        observed: check.verdict === "fail" ? "1 failed" : "1 passed",
        role: "tester",
        run: RUN,
        surface: "browser",
        verdict: check.verdict,
      },
      asTester
    );
  }
  await awaitCheckStates(key);
  await editArtifact(
    verificationArtifactId,
    { ops: [{ find: VERIFICATION_LEAD, op: "replace", with: VERIFICATION_LEAD_AGAIN }] },
    asPlanner
  );
  await awaitApproval(key, verificationArtifactId, "stale", READER);

  const threads = await writeDashboardThreads(key);
  const daemon = await createMessage(
    key,
    { body: "Planning started." },
    { actor: DAEMON, as: "agent" }
  );
  await createMessage(key, { body: "Thank you.", in_reply_to: daemon.id });
  await createMessage(key, { body: "The plan is on its way.", in_reply_to: daemon.id }, asPlanner);
  await awaitUnread(key, [threads.comment, threads.message, daemon.id]);

  return {
    asks: {
      agentsTurn: agentsTurn.id,
      answered: answered.id,
      approval,
      byOption: { id: byOption.id, option: "Newest first" },
      handedOn: handedOn.id,
      inWords: inWords.id,
      replied: replied.id,
      urgent: byOption.id,
    },
    decisionsDocumentId: written.documentId,
    decisions: {
      author: holds.decisionsAreNodes ? (PLANNER.origin?.session_title ?? "") : "Author unknown",
      first: {
        heading: words.first.heading,
        id: written.ids.first,
        words: quotedWords(words.first.words),
      },
      kept: keptId,
      person: written.ids.person,
      replaced: written.ids.replaced,
      second: {
        heading: words.second.heading,
        id: second,
        words: quotedWords(words.second.words),
      },
    },
    holds,
    items: [
      { id: threads.message, kind: "thread" },
      { id: threads.comment, kind: "thread" },
      { id: verificationArtifactId, kind: "stale" },
      { id: approval.id, kind: "approval" },
      { id: second, kind: "decision" },
      { id: written.ids.first, kind: "decision" },
      { id: replied.id, kind: "question" },
      { id: inWords.id, kind: "question" },
      { id: byOption.id, kind: "question" },
    ],
    key,
    names: [
      READER,
      "bob",
      PLANNER.id,
      PLANNER.origin?.session_title ?? "",
      TESTER.id,
      TESTER.origin?.session_title ?? "",
      DAEMON_SESSION,
      key,
      DASHBOARD_PROJECT,
      ...children,
      ...legion.roles.map(({ role }) => role),
    ],
    specArtifactId,
    threads: { ...threads, daemon: daemon.id },
    tiles: {
      children: { ids: done, whole: children.length },
      met: { ids: MET, whole: Object.keys(REQUIREMENTS).length },
      passed: {
        ids: CHECKS.filter((check) => check.verdict === "pass" && commitOf(check) === HEAD_SHA).map(
          (check) => check.id
        ),
        whole: CHECKS.length,
      },
      questions: { ids: [agentsTurn.id, handedOn.id], whole: 6 },
    },
    twoCommits: TWO_COMMITS,
    verificationArtifactId,
  };
}

function decisionBlock(
  id: string,
  shaped: string,
  decision: SeededDecision,
  { replaced = false }: { readonly replaced?: boolean } = {}
): string {
  return `:::decision{#${id} shaped="${shaped}"${replaced ? ' replaced="true"' : ""}}\n### ${decision.heading}\n\n${decision.words}\n:::`;
}

async function writeDecisions(
  key: string,
  specArtifactId: string,
  holds: MainHolds,
  words: SeededDecisions
): Promise<{
  readonly documentId: string;
  readonly ids: {
    readonly first: string;
    readonly kept: string;
    readonly person: string;
    readonly replaced: string;
  };
  readonly read: readonly DecisionRead[];
}> {
  const part = [
    "## Decisions",
    decisionBlock("d-kept", statement(key, "r1"), words.kept),
    decisionBlock("d-first", `${statement(key, "r1")} ${statement(key, "r3")}`, words.first),
    decisionBlock("d-replaced", statement(key, "r3"), words.replaced, { replaced: true }),
    `:::ask{#a-person urgency="med" shaped="${statement(key, "r2")}"}\n${words.person.heading}?\n:::`,
  ].join("\n\n");
  await editArtifact(
    specArtifactId,
    { ops: [{ after: "end", markdown: part, op: "insert" }] },
    asPlanner
  );
  const person = await awaitBlockAsk(key, "a-person");
  await answerAsk(person, { expected_edited_at: null, selected: [], text: words.person.words });
  const read = await awaitDecisions(key, holds, "each decision block", (decisions) =>
    ["d-kept", "d-first", "d-replaced"].every((id) => decisions.some((one) => one.id === id))
  );
  return {
    documentId: specArtifactId,
    ids: { first: "d-first", kept: "d-kept", person, replaced: "d-replaced" },
    read,
  };
}

interface DecisionWrite extends SeededDecision {
  readonly id: string;
  readonly shaped: string;
}

interface DecisionDocuments {
  readonly spec: string;
}

export async function writeDecision(
  _key: string,
  documents: DecisionDocuments,
  _holds: MainHolds,
  decision: DecisionWrite,
  writer: { readonly actor: Actor; readonly as: "agent" }
): Promise<void> {
  const block = decisionBlock(decision.id, decision.shaped, decision);
  await editArtifact(
    documents.spec,
    { ops: [{ after: "end", markdown: block, op: "insert" }] },
    writer
  );
}

async function writeSecondDecision(
  key: string,
  specArtifactId: string,
  _documentId: string,
  holds: MainHolds,
  words: SeededDecisions
): Promise<string> {
  await writeDecision(
    key,
    { spec: specArtifactId },
    holds,
    { ...words.second, id: "d-second", shaped: statement(key, "r4") },
    asPlanner
  );
  await awaitDecisions(key, holds, "the second decision block", (decisions) =>
    decisions.some((one) => one.id === "d-second")
  );
  return "d-second";
}

async function awaitUnread(key: string, threads: readonly string[]): Promise<void> {
  const deadline = Date.now() + 20_000;
  for (;;) {
    const rows = (await listMyReplies({ issue: key, state: "unread" })).rows ?? [];
    if (threads.every((thread) => rows.some((row) => row.thread_id === thread))) return;
    if (Date.now() > deadline) {
      throw new Error(
        `${key}'s unread threads read ${JSON.stringify(rows.map((row) => row.thread_id))}`
      );
    }
    await pause(100);
  }
}

export const ASK_TODAY = {
  anchor: "Each item is answered where it is drawn.",
  blockId: "rollout-choice",
  blockQuestion: "Where should we start the rollout?",
  changeAnswer: "Start with the second batch.",
  declined: "Should we change the release date?",
  optionQuestion: "Which order does the list take?",
  options: [
    { description: "Newest at the top.", label: "Newest first" },
    { description: "Oldest at the top.", label: "Oldest first" },
  ],
  picture: "Rollout map",
  questionShaped: "What should the next batch contain?",
  reply: "Both orders work for the next batch.",
  unsure: "We have not measured how frequently the list changes.",
  unsureChange: "The count is read again on each load.",
} as const;

export interface AskTodayDecision {
  readonly case: "first" | "second" | "kept" | "person" | "replaced";
  readonly heading: string;
  readonly section: "Waiting for your review" | "Your decisions" | "Replaced";
  readonly ties: readonly string[];
  readonly text: string;
}

export interface AskTodaySeed extends DashboardSeed {
  readonly blockPath: string;
  readonly notesId: string;
  readonly pictureSlug: string;
  readonly plannerName: string;
  readonly records: Readonly<
    Record<
      "anchored" | "block" | "changed" | "declined" | "orphaned" | "questionShaped" | "thread",
      string
    >
  >;
  readonly decisionCases: readonly AskTodayDecision[];
}

export async function seedAskToday(holds: MainHolds): Promise<AskTodaySeed> {
  const seed = await seedDashboard(holds);
  const { key } = seed;
  const picture = await uploadIssueFile(key, {
    bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
    contentType: "image/png",
    name: "rollout.png",
  });
  const oldWords = "The first batch starts at dawn.";
  const notes = await createIssueArtifact(
    key,
    { content: `${oldWords}\n`, name: "rollout.md" },
    asPlanner
  );
  await editArtifact(
    seed.specArtifactId,
    {
      ops: [
        {
          after: "end",
          markdown: [
            `:::ask{#${ASK_TODAY.blockId} urgency="high" multiple="false" state="open"}`,
            ASK_TODAY.blockQuestion,
            "",
            `![${ASK_TODAY.picture}](dispatch://${key}/artifact/${picture.artifact.slug}@v1)`,
            "",
            ...ASK_TODAY.options.map(({ label, description }) => `- ${label}: ${description}`),
            ":::",
          ].join("\n"),
          op: "insert",
        },
      ],
    },
    asPlanner
  );
  const notesId = notes.artifact.id;
  const block = await awaitBlockAsk(key, ASK_TODAY.blockId);
  const anchored = await createAsk(
    key,
    {
      anchor: { artifact: "spec", quote: ASK_TODAY.anchor },
      options: [...ASK_TODAY.options],
      question: "How should the reader order these items?",
    },
    asPlanner
  );
  const orphaned = await createAsk(
    key,
    { anchor: { artifact: notesId, quote: oldWords }, question: "Is this the start time?" },
    asPlanner
  );
  await editArtifact(
    notesId,
    { ops: [{ find: oldWords, op: "replace", with: "No time is set for the next batch." }] },
    asPlanner
  );

  const thread = await createAsk(
    key,
    {
      multiple: true,
      options: [...ASK_TODAY.options],
      question: "Which orders work for the next batch?",
    },
    asPlanner
  );
  await createComment(key, { ask_id: thread.id, body: "Does the next batch use the same order?" });
  await handAskOn(thread.id, "bob");
  await createComment(key, { ask_id: thread.id, body: ASK_TODAY.reply }, asPlanner);
  await awaitUnread(key, [thread.id]);

  const changed = await createAsk(
    key,
    { options: [...ASK_TODAY.options], question: "Which batch should run first?" },
    asPlanner
  );
  const first = await answerAsk(changed.id, {
    expected_edited_at: null,
    selected: [ASK_TODAY.options[0].label],
    text: "Start with the first batch.",
  });
  if (first.answer === null) throw new Error("The first answer is missing from the write response");
  await answerAsk(changed.id, {
    expected_answer_at: first.answer.at,
    expected_edited_at: null,
    selected: [ASK_TODAY.options[1].label],
    text: ASK_TODAY.changeAnswer,
  });
  const declined = await createAsk(key, { question: ASK_TODAY.declined }, asPlanner);
  await declineAsk(declined.id, { note: "The release owner decides this one." });
  const questionShaped = await createAsk(key, { question: ASK_TODAY.questionShaped }, asPlanner);

  const words = seededDecisions(key, seed.asks.answered);
  await editArtifact(
    seed.decisionsDocumentId,
    {
      ops: [
        {
          find: words.second.words,
          op: "replace",
          with: `${words.second.words}\n\n${ASK_TODAY.unsureChange}`,
        },
        {
          attributes: {
            shaped: [statement(key, "r4")],
            uncertainty: "high",
            uncertainty_reason: ASK_TODAY.unsure,
          },
          block: seed.decisions.second.id,
          op: "retype",
          type: "decision",
        },
      ],
    },
    asPlanner
  );
  const deadline = Date.now() + 20_000;
  for (;;) {
    const changed = (await getIssueDecisions(key)).entries?.find(
      (entry) => entry.document?.block_id === seed.decisions.second.id
    );
    const tie = changed?.shaped?.find(({ to }) => to.block_id === "r4");
    if (
      changed?.waiting_review &&
      changed.uncertainty === "high" &&
      changed.uncertainty_reason === ASK_TODAY.unsure &&
      changed.text.includes(ASK_TODAY.unsureChange) &&
      tie?.stale &&
      tie.changed_since_tie
    ) {
      break;
    }
    if (Date.now() > deadline) {
      throw new Error(
        `The second decision does not show both link changes: ${JSON.stringify(changed)}`
      );
    }
    await pause(100);
  }
  const approval = withOpenedAsk(await requestApproval(seed.specArtifactId, {}, asPlanner));
  await awaitApproval(key, seed.specArtifactId, "awaiting");
  return {
    ...seed,
    asks: { ...seed.asks, approval: { id: approval.ask.id, version: approval.version } },
    blockPath: `/issues/${key}/spec`,
    notesId,
    pictureSlug: picture.artifact.slug,
    plannerName: PLANNER.origin?.session_title ?? PLANNER.id,
    records: {
      anchored: anchored.id,
      block,
      changed: changed.id,
      declined: declined.id,
      orphaned: orphaned.id,
      questionShaped: questionShaped.id,
      thread: thread.id,
    },
    decisionCases: [
      {
        case: "first",
        heading: words.first.heading,
        section: "Waiting for your review",
        ties: [REQUIREMENTS.r1, REQUIREMENTS.r3],
        text: seed.decisions.first.words,
      },
      {
        case: "second",
        heading: words.second.heading,
        section: "Waiting for your review",
        ties: [R4_AGAIN],
        text: seed.decisions.second.words,
      },
      {
        case: "kept",
        heading: words.kept.heading,
        section: "Your decisions",
        ties: [REQUIREMENTS.r1],
        text: quotedWords(words.kept.words),
      },
      {
        case: "person",
        heading: `${words.person.heading}?`,
        section: "Your decisions",
        ties: [REQUIREMENTS.r2],
        text: "Decided in",
      },
      {
        case: "replaced",
        heading: words.replaced.heading,
        section: "Replaced",
        ties: [REQUIREMENTS.r3],
        text: quotedWords(words.replaced.words),
      },
    ] as const,
  };
}
