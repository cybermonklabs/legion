/** The layout sweep's pages that read the shell and a few short lists: Answers, a person's page,
 *  Settings and the machine sign-in page. Each answer is what the state writes: the review
 *  corpus's and the stress layer's asks and comments (`e2e/workspace-texts.ts`,
 *  `e2e/layout-seed-texts.ts`), the delivery fixture's settings (`e2e/delivery-fixture.ts`), and the
 *  server's own empty lists where the state writes nothing. A time is the fixed run's, `minted`. */
import { DELIVERY_SETTINGS, PIPELINE_JOB_NAMES, SEED_ACTOR } from "../../../delivery-fixture";
import { ANSWERS_TITLE, STRESS_TITLE } from "../../../layout-seed-texts";
import { WORKSPACE_TITLES } from "../../../workspace-texts";
import { myAnswers } from "../builders/asks";
import {
  agentTokens,
  credentialCapabilities,
  credentialGrants,
  machineLogins,
} from "../builders/credentials";
import {
  deliverySettings,
  legionDaemon,
  projectDefaultAssignees,
  settingsArchitectureSources,
} from "../builders/projects";
import { personNodes, signins } from "../builders/users";
import { apiWhoami } from "../builders/whoami";
import { defineGetEntry } from "../get-entry";
import { layoutStressState } from "../states/layout-stress";
import { type StubTreeName, textWithTree } from "../trees";
import type { IdMap, InventoryEntry } from "../types";
import { DELIVERY_FRESHNESS } from "./layout-rule-delivery";
import { at, each, FIXED, places, projectsAnswer, trees } from "./layout-stress";
import { architectureAnswer } from "./layout-stress-issue";

/** The project keys the shell lists, in its order: Settings reads each one's Legion daemon. */
const PROJECT_KEYS = projectsAnswer().body.map((project) => project.key);

// --- Answers --------------------------------------------------------------------------------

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
        at: at("17:56:30.456815"),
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
