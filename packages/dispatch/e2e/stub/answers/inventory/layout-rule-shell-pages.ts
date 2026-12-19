/** The layout sweep's pages that read the shell and a few short lists: Done, a person's page,
 *  Settings and the machine sign-in page. Each answer is what the state writes: the review
 *  corpus's and the stress layer's asks and comments (`e2e/workspace-texts.ts`,
 *  `e2e/layout-seed-texts.ts`), the delivery fixture's settings (`e2e/delivery-fixture.ts`), and the
 *  server's own empty lists where the state writes nothing. A time is `minted`: the fixed run's,
 *  or for a read the fixed run never sent, one taken from it as the comment beside it says. */
import { DELIVERY_SETTINGS, PIPELINE_JOB_NAMES, SEED_ACTOR } from "../../../delivery-fixture";
import { ANSWERS_TITLE, STRESS_TITLE } from "../../../layout-seed-texts";
import { WORKSPACE_TITLES } from "../../../workspace-texts";
import { artifactText } from "../builders/artifacts";
import { askThread, myAgreements, myAnswers } from "../builders/asks";
import {
  agentTokens,
  credentialCapabilities,
  credentialGrants,
  machineLogins,
} from "../builders/credentials";
import { meReplies } from "../builders/inbox";
import {
  deliverySettings,
  legionDaemon,
  projectDefaultAssignees,
  settingsArchitectureSources,
} from "../builders/projects";
import { personNodes, signins } from "../builders/users";
import { apiWhoami } from "../builders/whoami";
import { defineGetEntry, READS_ASKS } from "../get-entry";
import { deriveReferenceReads } from "../reference-reads";
import { layoutStressState } from "../states/layout-stress";
import { type StubTreeName, textWithTree } from "../trees";
import type { IdMap, InventoryEntry } from "../types";
import { DELIVERY_FRESHNESS } from "./layout-rule-delivery";
import {
  agentStatesEntry,
  at,
  each,
  FIXED,
  places,
  projectsAnswer,
  sessionAuthor,
  stress,
  trees,
} from "./layout-stress";
import { architectureAnswer } from "./layout-stress-issue";

/** The project keys the shell lists, in its order: Settings reads each one's Legion daemon. */
const PROJECT_KEYS = projectsAnswer().body.map((project) => project.key);

// --- Done -----------------------------------------------------------------------------------

/** One answered ask of the reader's, as `me/answers` lists it. */
const answerRow = (input: {
  readonly askId: string;
  readonly issue: string;
  readonly title: string;
  readonly question: Parameters<typeof textWithTree>[1];
  readonly option: Parameters<typeof textWithTree>[1];
  readonly at: string;
}) => {
  const { option: selected, option_tree: selectedTree } = textWithTree("option", input.option);
  return {
    kind: "answer" as const,
    at: input.at,
    ask_id: input.askId,
    ref: `/issues/${input.issue}/asks/${input.askId}`,
    ...textWithTree("question", input.question),
    ask_kind: "question" as const,
    ask_state: "answered" as const,
    edited_at: null,
    owner: { issue: { key: input.issue, title: input.title } },
    answer: {
      user: "alice",
      selected: [selected],
      text: null,
      at: input.at,
      selected_trees: [selectedTree],
    },
    current: true,
  };
};

/** When the stress layer's second session asked the question of 160-character options, and when
 *  the reader answered it. The answer's time is the fixed run's. The fixed run never read the
 *  ask's thread, so the asked time is the answer's less the 25.199 ms between the two in a run of
 *  the same seed on 2026-12-13. */
const DONE_ASKED = at("17:56:30.431616");
const DONE_ANSWERED = at("17:56:30.456815");

/** The reader's three answers, newest first: the stress layer's 160-character option, its table
 *  question, and the review corpus's ship question. */
const answersAnswer = (ids: IdMap) =>
  myAnswers({
    rows: [
      answerRow({
        askId: ids.askCore6221,
        issue: "CORE-6221",
        title: ANSWERS_TITLE,
        question: "layout-rule-answers-question",
        option: "layout-rule-answers-option-2",
        at: DONE_ANSWERED,
      }),
      answerRow({
        askId: ids.tableAskCore1,
        issue: "CORE-1",
        title: STRESS_TITLE,
        question: "issue-header-layout-table-question",
        option: "issue-header-layout-table-option-1",
        at: at("17:56:30.417305"),
      }),
      answerRow({
        askId: ids.shipAsk,
        issue: "CORE-3",
        title: WORKSPACE_TITLES.broadcastOrder,
        question: "layout-rule-ship-question",
        option: "layout-rule-ship-option",
        at: at("17:56:29.271307"),
      }),
    ],
    total: 3,
  });

const answered = defineGetEntry(layoutStressState, {
  id: "layout-rule-answered",
  answer: answersAnswer,
  compare: [
    { kind: "length", pointer: "/rows" },
    ...each(answersAnswer(FIXED).body, "/rows/*/ask_id", "value"),
    ...each(answersAnswer(FIXED).body, "/rows/*/ref", "value"),
    ...each(answersAnswer(FIXED).body, "/rows/*/ask_state", "value"),
    ...each(answersAnswer(FIXED).body, "/rows/*/owner", "value"),
    ...each(answersAnswer(FIXED).body, "/rows/*/answer/selected", "value"),
    ...trees(answersAnswer(FIXED).body),
    { kind: "value", pointer: "/total" },
  ],
  minted: [
    ...places(answersAnswer(FIXED).body, "/rows/*/at"),
    ...places(answersAnswer(FIXED).body, "/rows/*/answer/at"),
  ],
  path: "/api/v1/me/answers",
  query: { limit: "50", offset: "0" },
});

/** The question's three options, which `e2e/layout-seed.ts` writes from `ANSWERS_OPTIONS`. */
const DONE_OPTIONS = [
  "layout-rule-answers-option-1",
  "layout-rule-answers-option-2",
  "layout-rule-answers-option-3",
] as const satisfies readonly StubTreeName[];

/** The reader's answer: the second option. */
const doneAnswer = () => {
  const { option: selected, option_tree: tree } = textWithTree("option", DONE_OPTIONS[1]);
  return {
    user: "alice",
    selected: [selected],
    text: null,
    at: DONE_ANSWERED,
    selected_trees: [tree],
  };
};

/** The answered ask Done opens (`doneAnswered`) with its thread: the second stress session asked
 *  it, which follows it, and the reader's one answer is its only act. */
const doneThreadAnswer = (ids: IdMap) =>
  askThread({
    ask: {
      id: ids.askCore6221,
      issue_key: "CORE-6221",
      artifact_id: null,
      block_id: null,
      author: sessionAuthor(stress(1)),
      kind: "question",
      ...textWithTree("question", "layout-rule-answers-question"),
      multiple: false,
      urgency: "med",
      anchor: null,
      state: "answered",
      opened_event_id: 166,
      created_at: DONE_ASKED,
      referenced_by_count: 0,
      revision: 2,
      edited_at: null,
      asked_of: null,
      asked_of_by: null,
      asked_of_at: null,
      waiting_on_person: "alice",
      options: DONE_OPTIONS.map((name, index) => ({
        id: `b${index + 2}`,
        ...textWithTree("label", name),
      })),
      answer: { id: "b5", ...doneAnswer() },
    },
    answers: [doneAnswer()],
    followers: [{ session_id: stress(1).session_id, since: DONE_ASKED }],
  });

const doneAsk = defineGetEntry(layoutStressState, {
  id: "layout-rule-done-ask",
  answer: doneThreadAnswer,
  compare: [
    { kind: "value", pointer: "/ask/state" },
    { kind: "value", pointer: "/ask/author" },
    { kind: "length", pointer: "/ask/options" },
    { kind: "value", pointer: "/ask/answer/selected" },
    { kind: "length", pointer: "/answers" },
    { kind: "value", pointer: "/followers/0/session_id" },
    { kind: "value", pointer: "/claimant" },
    { kind: "value", pointer: "/route" },
    ...trees(doneThreadAnswer(FIXED).body),
  ],
  minted: [
    "/ask/created_at",
    "/ask/opened_event_id",
    "/ask/answer/at",
    "/answers/0/at",
    "/followers/0/since",
  ],
  path: (ids) => `/api/v1/asks/${ids.askCore6221}`,
});

/** Done reads the thread of the ask it opens through the page's read of several records
 *  (`useAskThreadRead`), alone in its batch. */
const doneReads = deriveReferenceReads(layoutStressState, "layout-rule-done-reads", [doneAsk]);

/** The ask's issue holds one document, an empty spec, which the opened record reads. */
const doneSpecText = defineGetEntry(layoutStressState, {
  id: "layout-rule-done-spec-text",
  answer: () => artifactText({ delete_count: 0 }),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/version" },
    { kind: "value", pointer: "/token" },
    { kind: "value", pointer: "/delete_count" },
  ],
  path: (ids) => `/api/v1/artifacts/${ids.specCore6221}/text`,
  headers: READS_ASKS,
});

/** The agent states read of Done, which names the session that asked the opened question. */
const doneAgentStates = agentStatesEntry("layout-stress-agent-states-12", [stress(1).session_id]);

/** The reader's Agree marks on the asks the answers read lists, which Done names by their ids in
 *  sorted order (`useInboxThreadRows`): she set none. */
const doneAgreements = defineGetEntry(layoutStressState, {
  id: "layout-rule-done-agreements",
  answer: () => myAgreements(),
  compare: [
    { kind: "length", pointer: "/rows" },
    { kind: "value", pointer: "/total" },
    { kind: "value", pointer: "/limit" },
    { kind: "value", pointer: "/offset" },
  ],
  path: "/api/v1/me/agreements",
  query: (ids) => ({
    ask: [ids.askCore6221, ids.tableAskCore1, ids.shipAsk].sort().join(","),
    limit: "200",
    offset: "0",
  }),
});

/** The replies the reader dismissed, which Done lists beside her answers: none. `as_of` is the
 *  moment of the read; the fixed run never sent it, so it is that run's `as_of` of the Inbox's
 *  replies read (`layoutStressRepliesInbox`). */
const doneDismissedReplies = defineGetEntry(layoutStressState, {
  id: "layout-rule-done-dismissed-replies",
  answer: () => meReplies({ limit: 200, as_of: at("17:56:31.141602") }),
  compare: [
    { kind: "length", pointer: "/rows" },
    { kind: "value", pointer: "/total" },
    { kind: "value", pointer: "/limit" },
  ],
  minted: ["/as_of"],
  path: "/api/v1/me/replies",
  query: { kind: "reply,agent", state: "dismissed" },
});

// --- A person's page ------------------------------------------------------------------------

/** What alice wrote, newest first: her mention of the stress layer's replying session, then her
 *  mention of the Tester and her thanks on the broadcast-order issue. Each title is its comment's
 *  one line, with the tree the server reads it in for a comment (`texttrees.ModeOfKind`). */
const nodesAnswer = (ids: IdMap) => {
  const comment = (issue: string, id: string, title: StubTreeName, createdAt: string) => ({
    kind: "comment" as const,
    id,
    relations: ["authored_by" as const],
    ...textWithTree("title", title),
    created_at: createdAt,
    href: `/issues/${issue}/comments/${id}`,
  });
  return personNodes({
    rows: [
      comment(
        "CORE-6221",
        ids.mentionCommentCore6221,
        "layout-stress-mention-subject",
        at("17:56:30.807254")
      ),
      comment(
        "CORE-3",
        ids.mentionCommentCore3,
        "layout-stress-tester-mention-subject",
        at("17:56:29.579607")
      ),
      comment(
        "CORE-3",
        ids.thanksCommentCore3,
        "layout-rule-thanks-comment",
        at("17:56:29.573721")
      ),
    ],
    total: 3,
  });
};

const personNodesEntry = defineGetEntry(layoutStressState, {
  id: "layout-rule-person-nodes",
  answer: nodesAnswer,
  compare: [
    { kind: "length", pointer: "/rows" },
    ...each(nodesAnswer(FIXED).body, "/rows/*/kind", "value"),
    ...each(nodesAnswer(FIXED).body, "/rows/*/id", "value"),
    ...each(nodesAnswer(FIXED).body, "/rows/*/relations", "value"),
    ...each(nodesAnswer(FIXED).body, "/rows/*/title", "value"),
    ...trees(nodesAnswer(FIXED).body),
    ...each(nodesAnswer(FIXED).body, "/rows/*/href", "value"),
    { kind: "value", pointer: "/total" },
  ],
  minted: places(nodesAnswer(FIXED).body, "/rows/*/created_at"),
  path: `/api/v1/people/${FIXED.person}/nodes`,
  query: { limit: "50", offset: "0" },
});

// --- Settings and the machine sign-in page --------------------------------------------------

/** What the credential pages may offer: the fake broker's device grant, no Dispatch sign-in. */
const capabilities = defineGetEntry(layoutStressState, {
  id: "layout-rule-capabilities",
  answer: () => credentialCapabilities(),
  compare: [{ kind: "value", pointer: "" }],
  path: "/api/v1/credentials/capabilities",
});

const machineLoginsEntry = defineGetEntry(layoutStressState, {
  id: "layout-rule-machine-logins",
  answer: () => machineLogins(),
  compare: [{ kind: "value", pointer: "" }],
  path: "/api/v1/machine-logins",
});

const grants = defineGetEntry(layoutStressState, {
  id: "layout-rule-credential-grants",
  answer: () => credentialGrants(),
  compare: [{ kind: "value", pointer: "" }],
  path: "/api/v1/credential-grants",
  query: { approver: "me" },
});

const tokens = defineGetEntry(layoutStressState, {
  id: "layout-rule-agent-tokens",
  answer: () => agentTokens(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/me/agent-tokens",
});

const signinsEntry = defineGetEntry(layoutStressState, {
  id: "layout-rule-signins",
  answer: () => signins(),
  compare: [{ kind: "value", pointer: "" }],
  path: "/api/v1/signins",
});

/** The harness's reader as Settings reads her: a person who may approve, write P0s and create
 *  issues, the four scopes the server's sign-in grants (`model.Scopes`). */
const whoamiEntry = defineGetEntry(layoutStressState, {
  id: "layout-rule-api-whoami",
  answer: () => apiWhoami({ scopes: ["person", "approve", "p0", "issue-create"] }),
  compare: [{ kind: "value", pointer: "" }],
  path: "/api/v1/whoami",
});

/** No project names a Legion daemon: one read per project the shell lists. */
const daemons = PROJECT_KEYS.map((key) =>
  defineGetEntry(layoutStressState, {
    id: `layout-rule-daemon-${key.toLowerCase()}`,
    answer: () => legionDaemon(),
    compare: [{ kind: "value", pointer: "" }],
    path: `/api/v1/projects/${key}/legion/daemon`,
  })
);

/** Every project's default assignee is the reader, in key order. */
const assigneesAnswer = () =>
  projectDefaultAssignees(
    [...PROJECT_KEYS].sort().map((project) => ({ project, assignee: "alice" }))
  );

const assignees = defineGetEntry(layoutStressState, {
  id: "layout-rule-default-assignees",
  answer: assigneesAnswer,
  compare: [{ kind: "value", pointer: "" }],
  path: "/api/v1/settings/project-default-assignees",
});

/** CORE's architecture source, as Settings lists every project's. */
const sourcesAnswer = () => settingsArchitectureSources(architectureAnswer().body);

const sources = defineGetEntry(layoutStressState, {
  id: "layout-rule-settings-architecture-sources",
  answer: sourcesAnswer,
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/project" },
    { kind: "value", pointer: "/0/repo" },
    { kind: "value", pointer: "/0/enabled" },
    { kind: "value", pointer: "/0/last_error" },
    { kind: "value", pointer: "/0/components" },
  ],
  minted: ["/0/created_at", "/0/last_sync_at", "/0/last_commit"],
  path: "/api/v1/settings/architecture-sources",
});

/** The delivery fixture's settings as its SQL writes them. The reconciler's own fields (when it
 *  last ran, and the error it met on a repository the fake GitHub App is not installed on) are
 *  written after the seed, whenever its pass runs, so they are drawn as the fixed run read them
 *  and not compared. */
const deliveryAnswer = () =>
  deliverySettings({
    ...DELIVERY_SETTINGS,
    production_job_names: [...DELIVERY_SETTINGS.production_job_names],
    population_authors: [...DELIVERY_SETTINGS.population_authors],
    excluded_repos: [],
    production_apply_step_name: null,
    ...PIPELINE_JOB_NAMES,
    ...DELIVERY_FRESHNESS,
    updated_by: SEED_ACTOR,
    updated_at: at("17:56:29.631987"),
  });

const delivery = defineGetEntry(layoutStressState, {
  id: "layout-rule-settings-delivery",
  answer: deliveryAnswer,
  compare: [
    { kind: "value", pointer: "/deploy_repo" },
    { kind: "value", pointer: "/deploy_workflow_path" },
    { kind: "value", pointer: "/production_job_names" },
    { kind: "value", pointer: "/production_apply_step_name" },
    { kind: "value", pointer: "/pr_checks_workflow_path" },
    { kind: "value", pointer: "/population_authors" },
    { kind: "value", pointer: "/excluded_repos" },
    { kind: "value", pointer: "/staging_e2e_job_name" },
    { kind: "value", pointer: "/staging_apply_job_name" },
    { kind: "value", pointer: "/pr_checks_rollup_job_name" },
    { kind: "value", pointer: "/updated_by" },
  ],
  minted: ["/updated_at"],
  path: "/api/v1/settings/delivery",
});

export const layoutRuleShellPagesInventory: readonly InventoryEntry[] = [
  answered,
  doneAsk,
  doneReads,
  doneSpecText,
  doneAgentStates,
  doneAgreements,
  doneDismissedReplies,
  personNodesEntry,
  capabilities,
  machineLoginsEntry,
  grants,
  tokens,
  signinsEntry,
  whoamiEntry,
  ...daemons,
  assignees,
  sources,
  delivery,
];
