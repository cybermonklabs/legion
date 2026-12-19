/** The layout sweep's issue lists: the Priorities tabs, a priority's page and CORE's issues as a
 *  table and as a board. Every row is one issue of the state: the workspace's
 *  (`e2e/workspace.ts`), the review corpus's work (`WORK`, `e2e/review-seed-texts.ts`) and the
 *  stress layer's (`e2e/layout-seed.ts`), with its title, status, priority and claim as those
 *  seeds write them. What the server derives - a rank in the project's order, the revision of the
 *  write that set what an issue advances, its event count and the order of a list - is the fixed
 *  run's value, and a time is `minted`. */
import {
  AGED_ISSUE_TITLE,
  AGED_PRIORITY_TITLE,
  ANSWERS_TITLE,
  APPROVAL_TITLE,
  childTitle,
  inboxStressTitle,
  PARENT_TITLE,
} from "../../../layout-seed-texts";
import {
  priorities as corpusPriorities,
  WORK,
  type Work,
  type WorkName,
} from "../../../review-seed-texts";
import { sessionIds } from "../../../session-ids";
import { reviewSessions, WORKSPACE_TITLES } from "../../../workspace-texts";
import {
  type IssueSummaryRow,
  issueDetail,
  issueReferenceSummary,
  issueSummary,
  issuesList,
} from "../builders/issues";
import { priorityHistory } from "../builders/projects";
import { defineGetEntry, deriveIssueSummaryPage } from "../get-entry";
import { keyName, layoutStressState } from "../states/layout-stress";
import type { IdMap, InventoryEntry } from "../types";
import {
  agentStatesEntry,
  alice,
  at,
  each,
  FIXED,
  issueDocument,
  places,
  sessionAuthor,
  stressIssueAnswer,
} from "./layout-stress";
import { priorityId } from "./layout-stress-issue";

/** The key the server gives each issue of `WORK`: each project's issues are numbered in the order
 *  they are made, after the workspace's CORE-1 to CORE-7 and OPS-1. */
const WORK_KEYS = (() => {
  const next = { CORE: 8, OPS: 2 };
  return Object.fromEntries(
    (Object.keys(WORK) as WorkName[]).map((name) => {
      const { project } = WORK[name];
      const key = `${project}-${next[project]}`;
      next[project] += 1;
      return [name, key];
    })
  ) as Readonly<Record<WorkName, string>>;
})();

/** The corpus's priorities, in the order they are written; `advances` names one by its place. */
const PRIORITY_IDS = corpusPriorities(WORK_KEYS).map((priority) => priorityId(priority.title));
const FIRST_PRIORITY = PRIORITY_IDS[0] ?? "";

/** What the server derives of each issue: its rank in its project's order, the revision of the
 *  write that last set what it advances (0 where none did), how many events it holds, and when
 *  the fixed run made it and last moved it. */
type Derived = readonly [
  rank: string,
  revision: number,
  lastSeq: number,
  made: string,
  moved: string,
];

const DERIVED: Readonly<Record<string, Derived>> = {
  "CORE-2": ["V", 0, 2, "17:56:29.159966", "17:56:29.442411"],
  "CORE-3": ["W", 0, 9, "17:56:29.204806", "17:56:29.594698"],
  "CORE-4": ["X", 82, 3, "17:56:29.11984", "17:56:30.088855"],
  "CORE-5": ["Y", 80, 4, "17:56:29.128399", "17:56:30.070326"],
  "CORE-6": ["Z", 0, 2, "17:56:29.141128", "17:56:29.392596"],
  "CORE-7": ["a", 83, 4, "17:56:29.151577", "17:56:30.092783"],
  "CORE-8": ["b", 0, 3, "17:56:29.702847", "17:56:30.345784"],
  "CORE-9": ["c", 0, 3, "17:56:29.72756", "17:56:30.353138"],
  "CORE-10": ["d", 84, 3, "17:56:29.706557", "17:56:30.275216"],
  "CORE-11": ["e", 85, 3, "17:56:29.718719", "17:56:30.278407"],
  "CORE-12": ["f", 86, 2, "17:56:29.731373", "17:56:30.149321"],
  "CORE-13": ["g", 88, 2, "17:56:29.755315", "17:56:30.158876"],
  "CORE-14": ["h", 90, 2, "17:56:29.778978", "17:56:30.167769"],
  "CORE-15": ["i", 91, 2, "17:56:29.791309", "17:56:30.172038"],
  "CORE-16": ["j", 93, 2, "17:56:29.772788", "17:56:30.146295"],
  "CORE-17": ["k", 97, 2, "17:56:29.830006", "17:56:30.172467"],
  "CORE-18": ["l", 100, 2, "17:56:29.868908", "17:56:30.185198"],
  "CORE-19": ["m", 101, 3, "17:56:29.881362", "17:56:30.247579"],
  "CORE-20": ["n", 102, 2, "17:56:29.896707", "17:56:30.195027"],
  "CORE-21": ["o", 103, 2, "17:56:29.910534", "17:56:30.199678"],
  "CORE-22": ["p", 104, 2, "17:56:29.924649", "17:56:30.204327"],
  "CORE-23": ["q", 106, 2, "17:56:29.952836", "17:56:30.214538"],
  "CORE-24": ["r", 108, 2, "17:56:29.980469", "17:56:30.223294"],
  "CORE-6216": ["s", 0, 2, "17:56:30.399095", "17:56:30.414024"],
  "CORE-6217": ["VU", 0, 2, "17:56:30.451673", "17:56:30.467082"],
  "CORE-6218": ["VV", 0, 2, "17:56:30.472817", "17:56:30.488996"],
  "CORE-6219": ["VW", 0, 2, "17:56:30.494551", "17:56:30.509611"],
  "CORE-6220": ["VX", 0, 2, "17:56:30.514993", "17:56:30.53092"],
  "CORE-6221": ["t", 0, 6, "17:56:30.565871", "17:56:30.810791"],
  "CORE-6222": ["u", 0, 3, "17:56:30.600915", "17:56:30.628937"],
  "CORE-6223": ["v", 0, 3, "17:56:30.636715", "17:56:30.664018"],
  "CORE-6224": ["w", 0, 2, "17:56:30.671171", "17:56:30.684845"],
  "CORE-6225": ["x", 0, 2, "17:56:30.70527", "17:56:30.71942"],
  "CORE-6226": ["y", 0, 2, "17:56:30.737033", "17:56:30.751525"],
  "CORE-6227": ["z", 0, 2, "17:56:30.768858", "17:56:30.78245"],
  "CORE-6228": ["zU", 125, 2, "17:44:30.831828", "17:44:30.847877"],
  "CORE-6229": ["zV", 0, 3, "17:56:30.854355", "17:56:30.885296"],
  "OPS-2": ["V", 0, 3, "17:56:29.715819", "17:56:30.34938"],
  "OPS-3": ["W", 0, 3, "17:56:29.741655", "17:56:30.356028"],
  "OPS-4": ["X", 87, 3, "17:56:29.743709", "17:56:30.281157"],
  "OPS-5": ["Y", 89, 2, "17:56:29.767532", "17:56:30.163014"],
  "OPS-6": ["Z", 92, 2, "17:56:29.80324", "17:56:30.176299"],
  "OPS-15": ["i", 0, 3, "17:56:30.09038", "17:56:30.37119"],
  "OPS-16": ["j", 110, 2, "17:56:30.061555", "17:56:30.25951"],
};

/** Each issue's own facts as the seeds write them: its title and status, the priority it
 *  advances, by its id, and the session that claimed it. */
interface Written {
  readonly title: string;
  readonly status: IssueSummaryRow["status"];
  readonly advances?: string;
  readonly holder?: string;
}

/** The workspace's issues the lists hold beside the stress issue and its first child: their
 *  statuses as `seedWorkspace` leaves them, and the priorities the review corpus sets them under. */
const WORKSPACE_ISSUES: Readonly<Record<string, Written>> = {
  "CORE-3": { title: WORKSPACE_TITLES.broadcastOrder, status: "needs_review" },
  "CORE-4": { title: WORKSPACE_TITLES.snooze, status: "triage", advances: PRIORITY_IDS[2] },
  "CORE-5": { title: WORKSPACE_TITLES.folds, status: "backlog", advances: FIRST_PRIORITY },
  "CORE-6": { title: WORKSPACE_TITLES.phone, status: "done" },
  "CORE-7": { title: WORKSPACE_TITLES.retracted, status: "triage", advances: PRIORITY_IDS[3] },
};

/** The stress layer's own issues that stand outside the stress issue's subtree. */
const STRESS_ISSUES: Readonly<Record<string, Written>> = {
  "CORE-6216": { title: PARENT_TITLE, status: "triage" },
  "CORE-6221": { title: ANSWERS_TITLE, status: "triage" },
  ...Object.fromEntries(
    [1, 2, 3, 4, 5, 6].map((ask) => [
      `CORE-${6221 + ask}`,
      { title: inboxStressTitle(ask), status: "triage" as const },
    ])
  ),
  "CORE-6228": {
    title: AGED_ISSUE_TITLE,
    status: "in_progress",
    advances: priorityId(AGED_PRIORITY_TITLE),
  },
  "CORE-6229": { title: APPROVAL_TITLE, status: "triage" },
};

const WRITTEN: Readonly<Record<string, Written>> = {
  ...WORKSPACE_ISSUES,
  ...Object.fromEntries(
    (Object.keys(WORK) as WorkName[]).map((name) => {
      const { holder, status, title, under }: Work = WORK[name];
      return [
        WORK_KEYS[name],
        {
          title,
          status,
          ...(under === null ? {} : { advances: PRIORITY_IDS[under] }),
          ...(holder === undefined ? {} : { holder: sessionIds[holder] }),
        },
      ];
    })
  ),
  ...STRESS_ISSUES,
};

/** The asks still open on an issue: the workspace's snooze and blocking asks, the stress layer's
 *  six Inbox asks and its approval request. */
const OPEN_ASKS: Readonly<Record<string, number>> = {
  "CORE-4": 1,
  "CORE-5": 1,
  ...Object.fromEntries([6222, 6223, 6224, 6225, 6226, 6227, 6229].map((n) => [`CORE-${n}`, 1])),
};

/** When an issue moved to the status a `moved=true` read names: the two the review corpus sets
 *  into the icebox or the backlog, and the workspace's freshness-folds issue. */
const MOVED: Readonly<Record<string, string>> = {
  "CORE-5": "17:56:29.376559",
  "CORE-16": "17:56:30.145384",
  "CORE-19": "17:56:30.179084",
};

/** An issue's spec id by the name the state reads it under: `CORE-6229`'s is `specCore6229`. */
const specId = (ids: IdMap, key: string): string => {
  const id = ids[`spec${keyName(key)}`];
  if (id === undefined) throw new Error(`layout-rule: the state reads no spec of ${key}`);
  return id;
};

const holderOf = (id: string) => {
  const session = reviewSessions.find((candidate) => candidate.session_id === id);
  if (session === undefined) throw new Error(`layout-rule: no review session ${id}`);
  return session;
};

const derivedOf = (key: string): Derived => {
  const derived = DERIVED[key];
  if (derived === undefined) throw new Error(`layout-rule: no derived fields for ${key}`);
  return derived;
};

/** The stress issue as a list row: its detail's fields. */
const stressRow = (ids: IdMap): IssueSummaryRow => {
  const detail = stressIssueAnswer(ids).body;
  return issueSummary({
    key: detail.key,
    title: detail.title,
    status: detail.status,
    priority: detail.priority,
    resolved_priority: detail.resolved_priority,
    rank: detail.rank,
    labels: detail.labels,
    parent: detail.parent,
    advances: detail.advances,
    advances_revision: detail.advances_revision,
    claim: detail.claim,
    components: detail.components,
    route: detail.route,
    repo: detail.repo,
    resolved_repo: detail.resolved_repo,
    route_status: detail.route_status,
    created_at: detail.created_at,
    updated_at: detail.updated_at,
    last_seq: detail.last_seq,
    primary_artifact_id: detail.primary_artifact_id,
    open_asks: detail.open_asks?.length ?? 0,
    progress: detail.progress,
  });
};

/** A child of the stress issue, which takes its priority, what it advances, its components and
 *  its repository from it. */
const childRow = (ids: IdMap, key: string, title: string, status: IssueSummaryRow["status"]) => {
  const parent = stressRow(ids);
  const [rank, revision, lastSeq, made, moved] = derivedOf(key);
  return issueSummary({
    key,
    title,
    status,
    resolved_priority: parent.resolved_priority,
    priority_from: parent.key,
    rank,
    parent: parent.key,
    advances: (parent.advances ?? []).map(({ id }) => ({ id, inherited: true })),
    advances_revision: revision,
    components: { ...parent.components, inherited_from: parent.key },
    resolved_repo: parent.resolved_repo,
    created_at: at(made),
    updated_at: at(moved),
    last_seq: lastSeq,
    primary_artifact_id: specId(ids, key),
  });
};

/** One issue of the state as `GET /api/v1/issues` lists it; `moved` adds when it moved to its
 *  status, as a read with `moved=true` does. */
export function issueRow(ids: IdMap, key: string, moved = false): IssueSummaryRow {
  if (key === "CORE-1") return stressRow(ids);
  if (key === "CORE-2") return childRow(ids, key, WORKSPACE_TITLES.child, "triage");
  const child = Number(key.replace("CORE-", "")) - 6216;
  if (key.startsWith("CORE-") && child >= 1 && child <= 4) {
    return childRow(ids, key, childTitle(child), child % 2 === 0 ? "in_progress" : "todo");
  }
  const written = WRITTEN[key];
  if (written === undefined) throw new Error(`layout-rule: no written facts for ${key}`);
  const [rank, revision, lastSeq, made, movedAt] = derivedOf(key);
  const movedTo = MOVED[key];
  return issueSummary({
    key,
    title: written.title,
    status: written.status,
    rank,
    advances: written.advances === undefined ? [] : [{ id: written.advances, inherited: false }],
    advances_revision: revision,
    ...(moved && movedTo !== undefined ? { moved_at: at(movedTo), moved_by: alice } : {}),
    claim:
      written.holder === undefined
        ? null
        : { actor: sessionAuthor(holderOf(written.holder)), at: at(movedAt) },
    created_at: at(made),
    updated_at: at(movedAt),
    closed_at: written.status === "done" ? at("17:56:29.393484") : null,
    last_seq: lastSeq,
    primary_artifact_id: specId(ids, key),
    open_asks: OPEN_ASKS[key] ?? 0,
    progress: { tasks: null, children: key === "CORE-6216" ? { done: 0, total: 1 } : null },
  });
}

/** One list read: its rows in the server's order, compared on what the lists draw. */
function listEntry(
  id: string,
  query: Readonly<Record<string, string | readonly string[]>>,
  keys: readonly string[]
) {
  const moved = query.moved === "true";
  const answer = (ids: IdMap) => issuesList(keys.map((key) => issueRow(ids, key, moved)));
  const body = answer(FIXED).body;
  return defineGetEntry(layoutStressState, {
    id,
    answer,
    compare: [
      { kind: "length", pointer: "" },
      ...each(body, "/*/key", "value"),
      ...each(body, "/*/title", "value"),
      ...each(body, "/*/status", "value"),
      ...each(body, "/*/priority", "value"),
      ...each(body, "/*/resolved_priority", "value"),
      ...each(body, "/*/labels", "value"),
      ...each(body, "/*/parent", "value"),
      ...each(body, "/*/needs", "value"),
      ...each(body, "/*/advances", "value"),
      ...each(body, "/*/claim/actor", "value"),
      ...each(body, "/*/components/ids", "value"),
      ...each(body, "/*/last_seq", "value"),
      ...each(body, "/*/open_asks", "value"),
      ...each(body, "/*/progress", "value"),
    ],
    minted: [
      ...places(body, "/*/created_at"),
      ...places(body, "/*/updated_at"),
      ...places(body, "/*/moved_at"),
      ...places(body, "/*/claim/at"),
      ...places(body, "/*/closed_at"),
    ],
    path: "/api/v1/issues",
    query,
  });
}

/** Entry `id`: the agent states read of a list of the issues `keys`, which names the session that
 *  claimed each of them. */
function claimantStates(id: string, keys: readonly string[]) {
  const named = keys.flatMap((key) => {
    const claim = issueRow(FIXED, key).claim;
    return claim?.actor.kind === "session" ? [claim.actor.id] : [];
  });
  return agentStatesEntry(id, [...new Set(named)]);
}

// --- The Priorities tabs --------------------------------------------------------------------

/** The four issues the corpus's priorities name in their descriptions, as a reference chip reads
 *  each. */
const summaries = (["flakyList", "typedKept", "buildProgress", "releaseCompare"] as const).map(
  (name) => {
    const key = WORK_KEYS[name];
    const [project = ""] = key.split("-");
    const answer = (ids: IdMap) =>
      issueReferenceSummary({
        key,
        project,
        title: WORK[name].title,
        status: WORK[name].status,
        documents: [
          {
            id: specId(ids, key),
            slug: "spec",
            name: "spec.md",
            kind: "doc",
            latest_version: 1,
            primary: true,
          },
        ],
      });
    return defineGetEntry(layoutStressState, {
      id: `layout-rule-summary-${key.toLowerCase()}`,
      answer,
      compare: [{ kind: "value", pointer: "" }],
      path: `/api/v1/issues/${key}/summary`,
    });
  }
);

const BACKLOG = ["CORE-16", "CORE-5", "CORE-19"];

/** Priority work in the backlog or the icebox that the reader moved there. */
const backlog = listEntry(
  "layout-rule-backlog-issues",
  {
    advances: "any",
    own: "true",
    status: ["backlog", "icebox"],
    moved: "true",
    open: "true",
  },
  BACKLOG
);

/** The backlog's agent states read: its one claimant is the cache session, which the stress
 *  layer's registry does not list, so the read answers none. */
const backlogAgentStates = claimantStates("layout-stress-agent-states-7", BACKLOG);

const IN_FLIGHT = ["CORE-8", "OPS-15", "OPS-2", "CORE-3", "CORE-9", "OPS-3"];

/** Work in flight under no priority. */
const inFlight = listEntry(
  "layout-rule-in-flight-issues",
  {
    advances: "none",
    status: ["in_progress", "testing", "needs_review", "retro"],
    open: "true",
  },
  IN_FLIGHT
);

/** The in-flight work's agent states read: of its five claimants, the two claim holders the
 *  review corpus adds are not in the stress layer's registry, so the read answers three. */
const inFlightAgentStates = claimantStates("layout-stress-agent-states-8", IN_FLIGHT);

// --- A priority's page ----------------------------------------------------------------------

const PRIORITY_WORK = [
  "CORE-2",
  "CORE-14",
  "CORE-16",
  "CORE-5",
  "CORE-6217",
  "CORE-6219",
  "OPS-5",
  "CORE-13",
  "CORE-1",
  "CORE-6218",
  "CORE-6220",
  "OPS-6",
  "CORE-10",
  "CORE-11",
  "CORE-12",
  "OPS-16",
  "OPS-4",
  "CORE-15",
];

/** The first priority's open work, its direct and inherited issues alike. */
const priorityIssues = listEntry(
  "layout-rule-priority-issues",
  { advances: FIXED.priority ?? "", open: "true" },
  PRIORITY_WORK
);

/** The priority's agent states read, which names the claimants of its work. */
const priorityAgentStates = claimantStates("layout-stress-agent-states-9", PRIORITY_WORK);

/** The first pages the two tables read in pages ask for beside their whole reads: the work in
 *  flight under no priority, and the priority's work. */
const inFlightPage = deriveIssueSummaryPage(
  layoutStressState,
  inFlight,
  "layout-rule-in-flight-issues-page"
);
const priorityIssuesPage = deriveIssueSummaryPage(
  layoutStressState,
  priorityIssues,
  "layout-rule-priority-issues-page"
);

/** The stress issue's parent, which its row's chip opens: a triage issue whose one child is the
 *  stress issue. */
const parentAnswer = (ids: IdMap) => {
  const stress = stressIssueAnswer(ids).body;
  const [rank, revision, lastSeq, made, moved] = derivedOf("CORE-6216");
  return issueDetail({
    key: "CORE-6216",
    number: 6216,
    title: PARENT_TITLE,
    rank,
    advances_revision: revision,
    created_at: at(made),
    updated_at: at(moved),
    primary_artifact_id: ids.specCore6216,
    last_seq: lastSeq,
    progress: { tasks: null, children: { done: 0, total: 1 } },
    artifacts: [
      issueDocument(specId(ids, "CORE-6216"), "CORE-6216", "spec", "spec.md", at(made), [
        [at(made), 0],
      ]),
    ],
    children: [
      {
        key: stress.key,
        title: stress.title,
        status: stress.status,
        subtree_done: 0,
        subtree_total: (stress.progress.children?.total ?? 0) + 1,
        active_at: stress.updated_at,
        external_links: stress.external_links,
        ...(stress.claim === null ? {} : { claim: stress.claim }),
      },
    ],
    referenced_by_count: 2,
  });
};

const parentIssue = defineGetEntry(layoutStressState, {
  id: "layout-rule-parent-issue",
  answer: parentAnswer,
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/status" },
    { kind: "value", pointer: "/needs" },
    { kind: "length", pointer: "/artifacts" },
    { kind: "value", pointer: "/children/0/key" },
    { kind: "value", pointer: "/children/0/title" },
    { kind: "value", pointer: "/children/0/status" },
    { kind: "value", pointer: "/children/0/subtree_total" },
    { kind: "value", pointer: "/children/0/external_links" },
    { kind: "value", pointer: "/children/0/claim/actor" },
    { kind: "value", pointer: "/referenced_by_count" },
  ],
  minted: [
    "/created_at",
    "/updated_at",
    "/artifacts/0/created_at",
    "/artifacts/0/versions/0/created_at",
    "/children/0/active_at",
    "/children/0/claim/at",
  ],
  path: "/api/v1/issues/CORE-6216",
});

/** The first priority's history, newest first: each issue set to advance it directly, in the
 *  order the seeds wrote them, then the fields of its own creation. */
const historyAnswer = () => {
  const first = corpusPriorities(WORK_KEYS)[0];
  const direct = [
    "CORE-1",
    "CORE-5",
    ...(Object.keys(WORK) as WorkName[])
      .filter((name) => WORK[name].under === 0)
      .map((name) => WORK_KEYS[name]),
  ].reverse();
  const ADVANCED = [
    "17:56:30.260037",
    "17:56:30.18233",
    "17:56:30.176568",
    "17:56:30.172204",
    "17:56:30.167868",
    "17:56:30.163135",
    "17:56:30.159026",
    "17:56:30.154614",
    "17:56:30.149484",
    "17:56:30.144548",
    "17:56:30.138703",
    "17:56:30.108861",
    "17:56:30.104921",
  ];
  const made = at("17:56:30.076266");
  const assertion = (field: string, value: string, issue: string, when: string) => ({
    field,
    value,
    issue,
    asserted: true,
    actor: alice,
    at: when,
  });
  return priorityHistory([
    ...direct.map((issue, index) => assertion("advances", "", issue, at(ADVANCED[index] ?? ""))),
    assertion("title", first?.title ?? "", "", made),
    assertion("rank", "U", "", made),
    assertion("owner", first?.owner ?? "", "", made),
    assertion("description", first?.description ?? "", "", made),
    assertion("state", "live", "", made),
    assertion("visibility", "project", "", made),
  ]);
};

const history = defineGetEntry(layoutStressState, {
  id: "layout-rule-priority-history",
  answer: historyAnswer,
  compare: [
    { kind: "length", pointer: "" },
    ...each(historyAnswer().body, "/*/field", "value"),
    ...each(historyAnswer().body, "/*/value", "value"),
    ...each(historyAnswer().body, "/*/issue", "value"),
  ],
  minted: places(historyAnswer().body, "/*/at"),
  path: `/api/v1/priorities/${FIXED.priority}/history`,
});

// --- CORE's issues --------------------------------------------------------------------------

/** CORE's open issues, by status and then by rank, as the table and the board read them. */
export const CORE_OPEN = [
  "CORE-2",
  "CORE-4",
  "CORE-7",
  "CORE-14",
  "CORE-6216",
  "CORE-6221",
  "CORE-6222",
  "CORE-6223",
  "CORE-6224",
  "CORE-6225",
  "CORE-6226",
  "CORE-6227",
  "CORE-6229",
  "CORE-16",
  "CORE-5",
  "CORE-19",
  "CORE-6217",
  "CORE-6219",
  "CORE-13",
  "CORE-20",
  "CORE-23",
  "CORE-1",
  "CORE-6218",
  "CORE-6220",
  "CORE-8",
  "CORE-10",
  "CORE-11",
  "CORE-18",
  "CORE-21",
  "CORE-6228",
  "CORE-12",
  "CORE-3",
  "CORE-9",
  "CORE-17",
  "CORE-24",
  "CORE-15",
  "CORE-22",
];

/** The project's issues table: its open issues. */
const projectOpenIssues = listEntry(
  "layout-rule-project-open-issues",
  { project: "CORE", open: "true" },
  CORE_OPEN
);

const CORE_BOARD = [...CORE_OPEN, "CORE-6"];

/** The project's board: every issue, the done one in its last lane. */
const projectIssues = listEntry("layout-rule-project-issues", { project: "CORE" }, CORE_BOARD);

/** The board's agent states read, which names the claimants of CORE's issues; the table's open
 *  issues name the same sessions. */
const projectAgentStates = claimantStates("layout-stress-agent-states-5", CORE_BOARD);

export const layoutRuleIssueListsInventory: readonly InventoryEntry[] = [
  ...summaries,
  backlog,
  backlogAgentStates,
  inFlightPage,
  inFlight,
  inFlightAgentStates,
  priorityIssuesPage,
  priorityIssues,
  priorityAgentStates,
  parentIssue,
  history,
  projectOpenIssues,
  projectIssues,
  projectAgentStates,
];
