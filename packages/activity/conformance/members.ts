/*
 * Every member of the version 2 item answer, and the number on the Experiment page that it must
 * equal. Check `c-api` of verification v38 reads "every number on the screen and the same number
 * from the API"; the page's numbers are the experiment reader's answer (`readExperiment`).
 *
 * The table is the driver's own reading of the API design ("The item's answer" and "Parity"), not
 * the server's mapper: a driver that computed the expected answer with the mapper under test could
 * not fail. Each rule names the page member it reads, so a number the page shows and nobody
 * compares is reported, and each rule that compares nothing carries the reason.
 */

import type { Experiment } from "../server/surfaces/experiment/contract";
import type { TimeParts } from "../shared/timeline";
import type { Json, Scalar } from "./pointer";
import { canonicalInstant, type Kind, type Reading, timeKey } from "./values";

type Page = Experiment;
type PageRole = Page["roles"][number];
type PageSession = PageRole["top"][number];
type PageMeasure = NonNullable<Page["graded"]["measures"]>[number];
type PageRun = NonNullable<PageMeasure["runs"]>[number];

/** The values of the member names and row keys on the path to a member. */
export type Keys = Readonly<Record<string, string | undefined>>;

export interface Rule {
  /** A pointer shape: `*` for a row of a list, `{name}` for a member name read as a key. */
  shape: string;
  kind?: Kind;
  /** Why the page's read gives no such number. A rule with this reason compares nothing. */
  notCompared?: string;
  /** The page members the rule reads, so a page number nobody reads is reported. */
  pageShape?: readonly string[];
  /** The API's value, for a rule on a list or an object rather than on one leaf. */
  api?: (node: Json) => Scalar;
  /** The rule reads the member only where it is null; otherwise the walk goes on inside it. */
  leafOnly?: true;
  page?: (page: Page, keys: Keys) => Reading;
}

/** The members a row of a list is identified by, so the two sides' rows are joined, not zipped. */
export const rowKeys: Readonly<Record<string, readonly string[]>> = {
  "/roles/*": ["role"],
  "/roles/*/top/*": ["host", "session_id"],
  "/sessions/*": ["host", "session_id"],
  "/total/tools/*": ["class"],
  "/roles/*/tools/*": ["class"],
  "/roles/*/top/*/tools/*": ["class"],
  "/sessions/*/tools/*": ["class"],
  "/others/tools/*": ["class"],
  "/delivered/days/*": ["day"],
  "/delivered/pulls/*": ["sha"],
  "/delivered/commits/*": ["sha"],
  "/delivered/pulls/*/changed_paths/*": ["path"],
  "/delivered/commits/*/changed_paths/*": ["path"],
  "/grades/measures/*": ["measure"],
  "/grades/measures/*/coverage/*": [],
  "/grades/measures/*/runs/*": ["commit", "run_id", "run_attempt"],
  "/record/readings/*": ["at", "step"],
};

const labelPrefix = "experiment:";

const noPartOnThePage =
  "the page's split has 7 parts; the 13 others are pipeline facts the page's read does not give";
const noSessionHours = "the page's read gives no published session-hour rows";
const noOpenTime = "the page's read gives no open session time";
const noOthers =
  "the page's read gives no other-session summary: its `others` is null until the calls read is costed";
const noCallCounts = "the page's read gives no model call count";
const noToolWork = "the page's read gives no share of tool work by class";
const noToolStarts = "the page's read gives no call count for a session's classes";
const noMayInclude = "the page's read runs no may-include rule";
const noSessionStates = "the page's session rows give no R6 state by its raw name";
const noSessionTimes = "the page's session rows give no recorded start or end in the window";
const noVersion = "the page's sessions and calls sources carry no publication version";
const pageTopOnly = "the page lists only the sessions of each role with the most work";
const noCallsRead = "the page's calls were not read, so it shows no model cost";

const sharedParts: Readonly<Record<string, keyof TimeParts>> = {
  work: "work",
  waiting: "waiting",
  stalled: "stalled",
  interrupted: "interrupted",
  outside_classifier: "outsideClassifier",
  residual_gap: "residualGap",
  unknown: "unknown",
};

/** The page's spelling of a merge kind, as the v2 answer writes it. */
const kindOnThePage: Readonly<Record<string, string>> = {
  proof: "proof",
  proofChange: "proof_change",
  other: "other",
  unknown: "unknown",
};

function partOf(parts: TimeParts | null | undefined, keys: Keys): Reading {
  const part = keys.part === undefined ? undefined : sharedParts[keys.part];
  if (part === undefined) return { none: noPartOnThePage };
  return { value: parts == null ? null : parts[part] };
}

const toolMs = (tools: readonly { class: string; ms: number }[], keys: Keys): Reading => {
  const found = tools.find((tool) => tool.class === keys.class);
  return found === undefined
    ? { missing: "the page's tool list has no such class" }
    : { value: found.ms };
};

/** The page's tool classes over the window, or why it shows none. */
function pageTools(page: Page): readonly { class: string; ms: number }[] | string {
  return page.tools.state === "costed" ? page.tools.classes : page.tools.reason;
}

const roleOf = (page: Page, keys: Keys) => page.roles.find((role) => role.role === keys.role);

const pageSessions = (page: Page) => page.roles.flatMap((role) => role.top);

const sessionOf = (page: Page, keys: Keys) =>
  pageSessions(page).find(
    (session) => session.host === keys.host && session.sessionId === keys.session_id
  );

const measureOf = (page: Page, keys: Keys) =>
  page.graded.measures?.find((measure) => measure.measure === keys.measure);

const runOf = (measure: PageMeasure | undefined, keys: Keys): PageRun | undefined =>
  measure?.runs?.find(
    (run) =>
      (run.commit ?? "") === (keys.commit ?? "") &&
      String(run.runId ?? "") === (keys.run_id ?? "") &&
      String(run.runAttempt ?? "") === (keys.run_attempt ?? "")
  );

/** A reason member: the page's own reason text, or null when the page's number is known. */
const reasonReading = (reason: string | null | undefined): Reading => ({ value: reason ?? null });

type PageRecordRun = Page["record"]["runs"][number];
type PageReading = PageRecordRun["readings"][number];

/** A reading of the page's one record run: a selection keeps one record, so the page has one run. */
function recordRun(read: (run: PageRecordRun) => Reading) {
  return (page: Page): Reading => {
    const [run, ...more] = page.record.runs;
    return run === undefined || more.length > 0
      ? { missing: `the page's record has ${page.record.runs.length} runs for one experiment` }
      : read(run);
  };
}

/**
 * A member of the page run's reading at the answer reading's time and step. The row's `at` key is
 * already its `timeKey` (`keysOfRow`), and the page's time is read the same way.
 */
function recordReading(read: (reading: PageReading) => Scalar) {
  return (page: Page, keys: Keys): Reading =>
    recordRun((run) => {
      const reading = run.readings.find(
        ({ at, step }) => timeKey(at) === keys.at && String(step) === keys.step
      );
      return reading === undefined
        ? { missing: "the page's record run has no reading at that time and step" }
        : { value: read(reading) };
    })(page);
}

function sessionRules(prefix: string, find: (page: Page, keys: Keys) => PageSession | undefined) {
  const row = (read: (session: PageSession, keys: Keys) => Reading) => (page: Page, keys: Keys) => {
    const session = find(page, keys);
    return session === undefined ? { none: pageTopOnly } : read(session, keys);
  };
  return [
    {
      shape: `${prefix}/role`,
      kind: "identifier" as const,
      pageShape: [
        "/roles/*/top/*/role",
        "/roles/*/top/*/host",
        "/roles/*/top/*/sessionId",
        "/roles/*/top/*/tools/*/class",
      ],
      page: row((session) => ({ value: session.role })),
    },
    {
      shape: `${prefix}/issue_key`,
      kind: "identifier" as const,
      pageShape: [`/roles/*/top/*/issueKey`],
      page: row((session) => ({ value: session.issueKey })),
    },
    {
      shape: `${prefix}/parts/{part}`,
      kind: "duration" as const,
      pageShape: [`/roles/*/top/*/parts/{part}`],
      page: row((session, keys) => partOf(session.parts, keys)),
    },
    {
      shape: `${prefix}/parts_unknown`,
      kind: "reason" as const,
      pageShape: [`/roles/*/top/*/workMsReason`],
      api: unknownPart,
      page: row((session) => reasonReading(session.workMsReason)),
    },
    {
      shape: `${prefix}/usd`,
      kind: "usd" as const,
      pageShape: [`/roles/*/top/*/usd`],
      page: row((session) => ({ value: session.usd })),
    },
    {
      shape: `${prefix}/usd_unknown`,
      kind: "reason" as const,
      pageShape: [`/roles/*/top/*/usdReason`],
      page: row((session) => reasonReading(session.usdReason)),
    },
    {
      shape: `${prefix}/tools/*/ms`,
      kind: "duration" as const,
      pageShape: [`/roles/*/top/*/tools/*/ms`],
      page: row((session, keys) => toolMs(session.tools, keys)),
    },
    { shape: `${prefix}/started_at`, notCompared: noSessionTimes },
    { shape: `${prefix}/ended_at`, notCompared: noSessionTimes },
    { shape: `${prefix}/hours`, notCompared: noSessionHours },
    { shape: `${prefix}/hours_unknown`, notCompared: noSessionHours },
    { shape: `${prefix}/open_ms`, notCompared: noOpenTime },
    { shape: `${prefix}/open_ms_unknown`, notCompared: noOpenTime },
    { shape: `${prefix}/parts_may_include`, notCompared: noMayInclude },
    { shape: `${prefix}/states`, notCompared: noSessionStates },
    { shape: `${prefix}/model_calls`, notCompared: noCallCounts },
    { shape: `${prefix}/unpriced`, notCompared: noCallCounts },
    { shape: `${prefix}/calls_unknown`, notCompared: noCallCounts },
    { shape: `${prefix}/tools/*/work_ms`, notCompared: noToolWork },
    { shape: `${prefix}/tools/*/starts`, notCompared: noToolStarts },
    { shape: `${prefix}/tools_unknown`, notCompared: noToolStarts },
    { shape: `${prefix}/tools_work_unknown`, notCompared: noToolWork },
  ];
}

/** Whether a split's unknown list names a part the page's own split holds. */
function unknownPart(node: Json): Scalar {
  if (!Array.isArray(node)) return null;
  const named = node.some(
    (entry) =>
      typeof entry === "object" &&
      entry !== null &&
      !Array.isArray(entry) &&
      typeof entry.part === "string" &&
      sharedParts[entry.part] !== undefined
  );
  return named ? "a reason" : null;
}

/** A list of texts, as one value, so the two sides' lists are compared whole. */
function textList(node: Json): Scalar {
  return Array.isArray(node)
    ? node
        .filter((item): item is string => typeof item === "string")
        .toSorted()
        .join(", ")
    : null;
}

function gradeRunRules(
  prefix: string,
  pagePrefix: string,
  find: (page: Page, keys: Keys) => PageRun | undefined
) {
  const row = (read: (run: PageRun) => Reading) => (page: Page, keys: Keys) => {
    const run = find(page, keys);
    return run === undefined ? { missing: "the page's measure has no such grade run" } : read(run);
  };
  const members: [string, Kind, keyof PageRun][] = [
    ["repository_id", "identifier", "repositoryId"],
    ["repo", "identifier", "repo"],
    ["branch", "identifier", "branch"],
    ["commit", "identifier", "commit"],
    ["release_slug", "identifier", "releaseSlug"],
    ["release_commit", "identifier", "releaseCommit"],
    ["run_id", "identifier", "runId"],
    ["run_attempt", "number", "runAttempt"],
    ["pushed_at", "timestamp", "pushedAt"],
    ["graded_at", "timestamp", "gradedAt"],
    ["loaded_at", "timestamp", "loadedAt"],
    ["state", "identifier", "state"],
    ["decision_url", "identifier", "decisionUrl"],
    ["reason", "reason", "reason"],
    ["build_functions", "number", "functions"],
    ["build_proofs", "number", "proofs"],
    ["build_links", "number", "links"],
    ["points", "number", "points"],
  ];
  return [
    ...members.map(([member, kind, onPage]) => ({
      shape: `${prefix}/${member}`,
      kind,
      pageShape: [`${pagePrefix}/${onPage}`],
      page: row((run) => ({ value: (run[onPage] ?? null) as Scalar })),
    })),
    ...(["points", "functions", "proofs", "links"] as const).map((member) => ({
      shape: `${prefix}/totals/${member}`,
      kind: "number" as const,
      pageShape: [`${pagePrefix}/totals/${member}`],
      page: row((run) => ({ value: run.totals[member] })),
    })),
  ];
}

const sourceNames = ["sessions", "calls", "merges", "grades"] as const;

/** Each member of the item answer, with the page member it is compared against. */
export const itemRules: readonly Rule[] = [
  {
    shape: "/experiment",
    kind: "identifier",
    pageShape: ["/receipt/scope/label", "/receipt/scope/ids/*"],
    page: (page) => {
      const { scope } = page.receipt;
      if (scope.kind === "label")
        return {
          value: scope.label.startsWith(labelPrefix) ? scope.label.slice(labelPrefix.length) : null,
        };
      return scope.kind === "experiments"
        ? { value: scope.ids[0] ?? null }
        : { missing: "the page's read selects no experiment" };
    },
  },
  {
    shape: "/label",
    kind: "identifier",
    pageShape: ["/receipt/scope/project", "/receipt/scope/kind"],
    page: (page) => {
      const { scope } = page.receipt;
      return { value: scope.kind === "label" ? scope.label : null };
    },
  },
  {
    shape: "/window/from",
    kind: "timestamp",
    pageShape: ["/receipt/window/from"],
    page: (page) => ({ value: page.receipt.window.from }),
  },
  {
    shape: "/window/to",
    kind: "timestamp",
    pageShape: ["/receipt/window/to"],
    page: (page) => ({ value: page.receipt.window.to }),
  },
  // The answer carries no receipt today; where one is added, its cutoff is the page's own.
  {
    shape: "/receipt/generation",
    kind: "identifier",
    pageShape: ["/receipt/generation"],
    page: (page) => ({ value: page.receipt.generation }),
  },
  {
    shape: "/receipt/published_at",
    kind: "timestamp",
    pageShape: ["/receipt/publishedAt"],
    page: (page) => ({ value: page.receipt.publishedAt }),
  },

  // The whole experiment over the window.
  {
    shape: "/total/sessions",
    kind: "number",
    pageShape: ["/total/sessions"],
    // Both servers count a window with no session of the experiment 0: the API once membership is
    // proved, and then with no reason beside it.
    page: (page) => ({ value: page.total.sessions }),
  },
  {
    shape: "/total/sessions_unknown",
    kind: "reason",
    pageShape: [],
    page: () => ({ value: null }),
  },
  {
    shape: "/total/parts/{part}",
    kind: "duration",
    pageShape: ["/total/parts/{part}"],
    page: (page, keys) => partOf(page.total.parts, keys),
  },
  {
    shape: "/total/parts_unknown",
    kind: "reason",
    pageShape: ["/total/workMsReason"],
    api: unknownPart,
    page: (page) => reasonReading(page.total.workMsReason),
  },
  {
    shape: "/total/unmeasured",
    kind: "number",
    pageShape: ["/total/unmeasured"],
    page: (page) => ({ value: page.total.unmeasured }),
  },
  {
    shape: "/total/tools/*/ms",
    kind: "duration",
    pageShape: ["/tools/classes/*/ms"],
    page: (page, keys) => {
      const tools = pageTools(page);
      return typeof tools === "string" ? { missing: tools } : toolMs(tools, keys);
    },
  },
  {
    shape: "/total/tools/*/starts",
    kind: "number",
    pageShape: ["/tools/classes/*/calls"],
    page: (page, keys) => {
      if (page.tools.state !== "costed") return { missing: page.tools.reason };
      const found = page.tools.classes.find((tool) => tool.class === keys.class);
      return found === undefined
        ? { missing: "the page's tool list has no such class" }
        : { value: found.calls };
    },
  },
  {
    shape: "/total/tools_unknown",
    kind: "reason",
    pageShape: ["/tools/state", "/tools/reason"],
    page: (page) => ({ value: page.tools.state === "costed" ? null : page.tools.reason }),
  },
  { shape: "/total/hours", notCompared: noSessionHours },
  { shape: "/total/hours_unknown", notCompared: noSessionHours },
  { shape: "/total/open_ms", notCompared: noOpenTime },
  { shape: "/total/open_ms_unknown", notCompared: noOpenTime },
  { shape: "/total/parts_may_include", notCompared: noMayInclude },
  { shape: "/total/tools/*/work_ms", notCompared: noToolWork },
  { shape: "/total/tools_work_unknown", notCompared: noToolWork },

  // The model cost of the window.
  {
    shape: "/cost/usd",
    kind: "usd",
    pageShape: ["/cost/usd"],
    page: (page) => ({ value: page.cost?.usd ?? null }),
  },
  {
    shape: "/cost/usd_unknown",
    kind: "reason",
    pageShape: ["/cost/usdReason"],
    page: (page) => ({
      value: page.cost === null ? noCallsRead : (page.cost.usdReason ?? null),
    }),
  },
  {
    shape: "/cost/unpriced",
    kind: "number",
    pageShape: ["/cost/unpriced"],
    page: (page) => ({ value: page.cost?.unpriced ?? null }),
  },
  {
    shape: "/cost/uncosted",
    kind: "number",
    pageShape: ["/cost/uncosted"],
    page: (page) => ({ value: page.cost?.uncosted ?? null }),
  },
  {
    shape: "/cost/calls_unknown",
    kind: "reason",
    pageShape: [],
    page: (page) => ({ value: page.cost === null ? "a reason" : null }),
  },
  { shape: "/cost/model_calls", notCompared: noCallCounts },

  // The other sessions of the experiment's hosts. The page sends `others: null` while the calls
  // read is not costed, so it then gives none of these members and the answer's reasons say why.
  {
    shape: "/others/hosts",
    kind: "identifier",
    pageShape: ["/others/hosts/*"],
    api: textList,
    page: (page) =>
      page.others === null
        ? { none: noOthers }
        : { value: page.others.hosts.toSorted().join(", ") },
  },
  {
    shape: "/others/sessions",
    kind: "number",
    pageShape: ["/others/sessions"],
    page: (page) => (page.others === null ? { none: noOthers } : { value: page.others.sessions }),
  },
  {
    shape: "/others/usd",
    kind: "usd",
    pageShape: ["/others/usd"],
    page: (page) => (page.others === null ? { none: noOthers } : { value: page.others.usd }),
  },
  {
    shape: "/others/usd_unknown",
    kind: "reason",
    pageShape: ["/others/usdReason"],
    page: (page) =>
      page.others === null ? { none: noOthers } : reasonReading(page.others.usdReason),
  },
  {
    shape: "/others/tools/*/ms",
    kind: "duration",
    pageShape: ["/others/tools/*/ms"],
    page: (page, keys) =>
      page.others === null ? { none: noOthers } : toolMs(page.others.tools, keys),
  },
  {
    shape: "/others/sessions_unknown",
    kind: "reason",
    pageShape: ["/others/sessionsReason"],
    page: (page) =>
      page.others === null ? { none: noOthers } : reasonReading(page.others.sessionsReason),
  },
  { shape: "/others/tools/*/work_ms", notCompared: noToolWork },
  {
    shape: "/others/tools/*/starts",
    kind: "number",
    pageShape: ["/others/tools/*/calls"],
    page: (page, keys) => {
      if (page.others === null) return { none: noOthers };
      const found = page.others.tools.find((tool) => tool.class === keys.class);
      return found === undefined
        ? { missing: "the page's tool list has no such class" }
        : { value: found.calls };
    },
  },
  {
    shape: "/others/tools_unknown",
    kind: "reason",
    pageShape: ["/others/toolsReason"],
    page: (page) =>
      page.others === null ? { none: noOthers } : reasonReading(page.others.toolsReason),
  },
  { shape: "/others/tools_work_unknown", notCompared: noToolWork },

  // The merges of the window, and what they delivered.
  {
    shape: "/delivered/repositories",
    kind: "identifier",
    pageShape: ["/delivered/repositories/*/repo"],
    api: textList,
    page: (page) => ({
      value: page.delivered.repositories
        .map(({ repo }) => repo)
        .toSorted()
        .join(", "),
    }),
  },
  {
    shape: "/delivered/merges",
    kind: "number",
    pageShape: ["/delivered/merges"],
    page: (page) => ({ value: page.delivered.merges }),
  },
  {
    shape: "/delivered/proofs",
    kind: "number",
    pageShape: ["/delivered/proofs"],
    page: (page) => ({ value: page.delivered.proofs }),
  },
  {
    shape: "/delivered/proof_changes",
    kind: "number",
    pageShape: ["/delivered/proofChanges"],
    page: (page) => ({ value: page.delivered.proofChanges }),
  },
  {
    shape: "/delivered/unknown",
    kind: "number",
    pageShape: ["/delivered/unknown"],
    page: (page) => ({ value: page.delivered.unknown }),
  },
  {
    shape: "/delivered/reason",
    kind: "reason",
    pageShape: ["/delivered/reason"],
    page: (page) => reasonReading(page.delivered.reason),
  },
  ...(["merges", "proofs", "proofChanges"] as const).map((member) => ({
    shape: `/delivered/days/*/${member === "proofChanges" ? "proof_changes" : member}`,
    kind: "number" as const,
    pageShape: [`/delivered/days/*/${member}`, "/delivered/days/*/day"],
    page: (page: Page, keys: Keys) => {
      const day = page.delivered.days.find(
        (row) => (canonicalInstant(row.day) ?? row.day) === keys.day
      );
      return day === undefined
        ? { missing: "the page's answer has no merge on this day" }
        : { value: day[member] };
    },
  })),
  ...changeRules("pulls", "merged_at"),
  ...changeRules("commits", "committed_at"),

  // Work and cost per delivered proof.
  {
    shape: "/per_proof/work_ms",
    kind: "duration",
    pageShape: ["/perProof/workMs"],
    page: (page) => ({ value: page.perProof.workMs }),
  },
  {
    shape: "/per_proof/work_ms_reason",
    kind: "reason",
    pageShape: ["/perProof/workMsReason"],
    page: (page) => reasonReading(page.perProof.workMsReason),
  },
  {
    shape: "/per_proof/usd",
    kind: "usd",
    pageShape: ["/perProof/usd"],
    page: (page) => ({ value: page.perProof.usd }),
  },
  {
    shape: "/per_proof/usd_reason",
    kind: "reason",
    pageShape: ["/perProof/usdReason"],
    page: (page) => reasonReading(page.perProof.usdReason),
  },
  {
    shape: "/per_proof/proofs",
    kind: "number",
    pageShape: ["/perProof/proofs"],
    page: (page) => ({ value: page.perProof.proofs }),
  },

  // The agents' work by role, and the sessions each role lists.
  {
    shape: "/roles/*/sessions",
    kind: "number",
    pageShape: ["/roles/*/sessions", "/roles/*/role"],
    page: (page, keys) => {
      const role = roleOf(page, keys);
      return role === undefined
        ? { missing: "the page has no such role" }
        : { value: role.sessions };
    },
  },
  {
    // The answer's reason is an object of its own; the page's role count has no reason member.
    shape: "/roles/*/sessions_unknown",
    kind: "reason",
    pageShape: [],
    api: (node) => (node === null ? null : "a reason"),
    page: (page, keys) => ({ value: roleOf(page, keys) === undefined ? "a reason" : null }),
  },
  {
    shape: "/roles/*/parts/{part}",
    kind: "duration",
    pageShape: ["/roles/*/parts/{part}"],
    page: (page, keys) => partOf(roleOf(page, keys)?.parts, keys),
  },
  {
    shape: "/roles/*/parts_unknown",
    kind: "reason",
    pageShape: ["/roles/*/workMsReason"],
    api: unknownPart,
    page: (page, keys) => reasonReading(roleOf(page, keys)?.workMsReason),
  },
  {
    shape: "/roles/*/states/{state}",
    kind: "duration",
    pageShape: ["/roles/*/states/{state}"],
    page: (page, keys) => {
      const states = roleOf(page, keys)?.states;
      if (states == null) return { value: null };
      const state = keys.state === undefined ? undefined : states[keys.state];
      return state === undefined
        ? { missing: "the page's role has no such state" }
        : { value: state };
    },
  },
  {
    shape: "/roles/*/usd",
    kind: "usd",
    pageShape: ["/roles/*/usd"],
    page: (page, keys) => ({ value: roleOf(page, keys)?.usd ?? null }),
  },
  {
    shape: "/roles/*/usd_unknown",
    kind: "reason",
    pageShape: ["/roles/*/usdReason"],
    page: (page, keys) => reasonReading(roleOf(page, keys)?.usdReason),
  },
  {
    shape: "/roles/*/unmeasured",
    kind: "number",
    pageShape: ["/roles/*/unmeasured"],
    page: (page, keys) => ({ value: roleOf(page, keys)?.unmeasured ?? null }),
  },
  { shape: "/roles/*/hours", notCompared: noSessionHours },
  { shape: "/roles/*/hours_unknown", notCompared: noSessionHours },
  { shape: "/roles/*/parts_may_include", notCompared: noMayInclude },
  { shape: "/roles/*/model_calls", notCompared: noCallCounts },
  { shape: "/roles/*/unpriced", notCompared: noCallCounts },
  { shape: "/roles/*/calls_unknown", notCompared: noCallCounts },
  { shape: "/roles/*/tools", notCompared: "the page's role rows give no tool time by class" },
  {
    shape: "/roles/*/tools_unknown",
    notCompared: "the page's role rows give no tool time by class",
  },
  {
    shape: "/roles/*/tools_work_unknown",
    notCompared: "the page's role rows give no tool time by class",
  },
  {
    shape: "/roles/*/top_unknown",
    notCompared: "the page's role rows rank their top sessions and give no reason when they cannot",
  },
  ...sessionRules("/roles/*/top/*", sessionOf),
  ...sessionRules("/sessions/*", sessionOf),

  // The grades of the experiment's runs.
  {
    shape: "/grades/reason",
    kind: "reason",
    pageShape: ["/graded/reason"],
    page: (page) => reasonReading(page.graded.reason),
  },
  ...(
    [
      ["covered_from", "coveredFrom"],
      ["covered_until", "coveredUntil"],
      ["listed_at", "listedAt"],
    ] as const
  ).map(([member, onPage]) => ({
    shape: `/grades/measures/*/coverage/*/${member}`,
    kind: "timestamp" as const,
    pageShape: [`/graded/measures/*/coverage/*/${onPage}`],
    page: (page: Page, keys: Keys) => coverageReading(page, keys, onPage),
  })),
  {
    shape: "/grades/measures/*/coverage/*/state",
    kind: "identifier",
    pageShape: ["/graded/measures/*/coverage/*/state"],
    page: (page, keys) => coverageReading(page, keys, "state"),
  },
  {
    shape: "/grades/measures/*/coverage/*/reason",
    kind: "reason",
    pageShape: ["/graded/measures/*/coverage/*/reason"],
    page: (page, keys) => coverageReading(page, keys, "reason"),
  },
  {
    shape: "/grades/measures/*/reason",
    kind: "reason",
    pageShape: ["/graded/measures/*/reason", "/graded/measures/*/measure"],
    page: (page, keys) => measureReading(page, keys, (measure) => measure.reason),
  },
  {
    shape: "/grades/measures/*/added/build_functions",
    kind: "number",
    pageShape: ["/graded/measures/*/added/functions"],
    page: (page, keys) => measureReading(page, keys, (m) => m.added?.functions ?? null),
  },
  {
    shape: "/grades/measures/*/added/points",
    kind: "number",
    pageShape: ["/graded/measures/*/added/points"],
    page: (page, keys) => measureReading(page, keys, (m) => m.added?.points ?? null),
  },
  {
    shape: "/grades/measures/*/added/from",
    kind: "timestamp",
    pageShape: ["/graded/measures/*/added/from"],
    page: (page, keys) => measureReading(page, keys, (m) => m.added?.from ?? null),
  },
  {
    shape: "/grades/measures/*/added/through",
    kind: "timestamp",
    pageShape: ["/graded/measures/*/added/through"],
    page: (page, keys) => measureReading(page, keys, (m) => m.added?.through ?? null),
  },
  {
    shape: "/grades/measures/*/added/covers_window",
    kind: "identifier",
    pageShape: ["/graded/measures/*/added/coversWindow"],
    page: (page, keys) =>
      measureReading(page, keys, (m) => (m.added === null ? null : String(m.added.coversWindow))),
  },
  // A measure's endpoints and its list of runs are objects, or null with a reason beside them.
  {
    shape: "/grades/measures/*/before",
    leafOnly: true,
    kind: "reason",
    pageShape: ["/graded/measures/*/before"],
    api: (node) => (node === null ? null : "a run"),
    page: (page, keys) => measureReading(page, keys, (m) => (m.before === null ? null : "a run")),
  },
  {
    shape: "/grades/measures/*/runs",
    leafOnly: true,
    kind: "reason",
    pageShape: ["/graded/measures/*/runs"],
    api: (node) => (node === null ? null : "a list"),
    page: (page, keys) => measureReading(page, keys, (m) => (m.runs === null ? null : "a list")),
  },
  {
    shape: "/grades/measures/*/added",
    leafOnly: true,
    kind: "reason",
    pageShape: ["/graded/measures/*/added"],
    api: (node) => (node === null ? null : "a change"),
    page: (page, keys) => measureReading(page, keys, (m) => (m.added === null ? null : "a change")),
  },
  ...gradeRunRules("/grades/measures/*/before", "/graded/measures/*/before", (page, keys) => {
    const before = measureOf(page, keys)?.before;
    return before ?? undefined;
  }),
  ...gradeRunRules("/grades/measures/*/runs/*", "/graded/measures/*/runs/*", (page, keys) =>
    runOf(measureOf(page, keys), keys)
  ),

  // The experiment's own record: the page's one run of the selected experiment (a selection keeps
  // one record), and where it was read.
  {
    shape: "/record",
    leafOnly: true,
    kind: "reason",
    api: (node) => (node === null ? null : "a record"),
    page: () => ({ value: "a record" }),
  },
  {
    shape: "/record/metrics",
    kind: "identifier",
    pageShape: ["/record/metrics/*"],
    api: (node) => (Array.isArray(node) ? node.join(" ") : null),
    page: (page) => ({ value: page.record.metrics.join(" ") }),
  },
  {
    shape: "/record/run_id",
    kind: "identifier",
    pageShape: ["/record/runs/*/runId"],
    page: recordRun((run) => ({ value: run.runId || null })),
  },
  {
    shape: "/record/run_name",
    kind: "identifier",
    pageShape: ["/record/runs/*/runName"],
    page: recordRun((run) => ({ value: run.runName || null })),
  },
  {
    shape: "/record/repository",
    kind: "identifier",
    pageShape: ["/record/runs/*/repository"],
    page: recordRun((run) => ({ value: run.repository || null })),
  },
  {
    shape: "/record/readings/*/at",
    kind: "timestamp",
    pageShape: ["/record/runs/*/readings/*/at"],
    page: recordReading((reading) => reading.at),
  },
  {
    shape: "/record/readings/*/step",
    kind: "number",
    pageShape: ["/record/runs/*/readings/*/step"],
    page: recordReading((reading) => reading.step),
  },
  {
    shape: "/record/readings/*/values/{metric}",
    kind: "number",
    pageShape: ["/record/runs/*/readings/*/values/*"],
    page: (page, keys) =>
      recordReading((reading) => {
        const value = reading.values[keys.metric as keyof typeof reading.values];
        return value === undefined ? null : value;
      })(page, keys),
  },
  // While the run has no reading, the page's whole record and its run give one reason; beside
  // readings, the run's reason says what they may miss.
  {
    shape: "/record/reason",
    kind: "reason",
    pageShape: ["/record/reason"],
    page: (page) => reasonReading(page.record.reason),
  },
  {
    shape: "/record/readings_unknown",
    kind: "reason",
    pageShape: ["/record/runs/*/reason"],
    page: recordRun((run) => reasonReading(run.readings.length === 0 ? null : run.reason)),
  },
  {
    shape: "/sources/record/observed_at",
    kind: "timestamp",
    pageShape: ["/sources/record/observedAt"],
    page: (page) => ({ value: page.sources.record.observedAt }),
  },
  // The record's version is its newest reading's time, which names its publication.
  {
    shape: "/sources/record/version",
    kind: "timestamp",
    pageShape: ["/sources/record/version", "/record/runs/*/version"],
    page: (page) => ({ value: page.sources.record.version }),
  },
  {
    shape: "/sources/record/published_at",
    kind: "timestamp",
    pageShape: ["/sources/record/version"],
    page: (page) => ({ value: page.sources.record.version }),
  },
  // A null publication needs the source's reason: the page's, or else its run's own.
  {
    shape: "/sources/record/reason",
    kind: "reason",
    pageShape: ["/sources/record/reason"],
    page: (page) =>
      reasonReading(
        page.sources.record.reason ??
          (page.sources.record.version === null ? (page.record.runs[0]?.reason ?? null) : null)
      ),
  },
  ...sourceNames.flatMap((source) => [
    {
      shape: `/sources/${source}/observed_at`,
      kind: "timestamp" as const,
      pageShape: [`/sources/${source}/observedAt`],
      page: (page: Page) => ({ value: page.sources[source].observedAt }),
    },
    {
      shape: `/sources/${source}/reason`,
      kind: "reason" as const,
      pageShape: [`/sources/${source}/reason`],
      page: (page: Page) => reasonReading(page.sources[source].reason),
    },
  ]),
  ...(["merges", "grades"] as const).flatMap((source) => [
    {
      shape: `/sources/${source}/version`,
      kind: "identifier" as const,
      pageShape: [`/sources/${source}/version`],
      page: (page: Page) => ({ value: page.sources[source].version ?? null }),
    },
    {
      shape: `/sources/${source}/published_at`,
      kind: "timestamp" as const,
      pageShape: [`/sources/${source}/publishedAt`],
      page: (page: Page) => ({ value: page.sources[source].publishedAt ?? null }),
    },
  ]),
  { shape: "/sources/sessions/version", notCompared: noVersion },
  { shape: "/sources/sessions/published_at", notCompared: noVersion },
  { shape: "/sources/calls/version", notCompared: noVersion },
  { shape: "/sources/calls/published_at", notCompared: noVersion },
  {
    shape: "/notes",
    kind: "number",
    pageShape: ["/notes/*"],
    api: (node) => (Array.isArray(node) ? node.length : null),
    page: (page) => ({ value: page.notes.length }),
  },
];

const noMeasuresOnThePage = "the page's read sends no list of measures";

function coverageReading(
  page: Page,
  keys: Keys,
  member: "coveredFrom" | "coveredUntil" | "listedAt" | "state" | "reason"
): Reading {
  const rows = measureOf(page, keys)?.coverage;
  if (rows === undefined) return { none: noMeasuresOnThePage };
  const row = rows[Number(keys.row ?? "-1")];
  return row === undefined
    ? { missing: "the page's measure has no such coverage row" }
    : { value: row[member] };
}

function measureReading(page: Page, keys: Keys, read: (measure: PageMeasure) => Scalar): Reading {
  if (page.graded.measures === undefined) return { none: noMeasuresOnThePage };
  const measure = measureOf(page, keys);
  return measure === undefined
    ? { missing: "the page's grades have no such measure" }
    : { value: read(measure) };
}

type PageChange = Page["delivered"]["pulls"][number] | Page["delivered"]["commits"][number];

/** The merges of the window, or the direct pushes beside them; both carry the same members. */
function changeRules(list: "pulls" | "commits", member: "merged_at" | "committed_at") {
  const row =
    (read: (change: PageChange, keys: Keys) => Reading) =>
    (page: Page, keys: Keys): Reading => {
      const found = page.delivered[list].find((change) => change.sha === keys.sha);
      return found === undefined
        ? { missing: `the page's ${list} list has no change with this merge commit` }
        : read(found, keys);
    };
  const onPage = member === "merged_at" ? "mergedAt" : "committedAt";
  return [
    {
      shape: `/delivered/${list}/*/repo`,
      kind: "identifier" as const,
      pageShape: [`/delivered/${list}/*/repo`],
      page: row((change) => ({ value: change.repo })),
    },
    {
      shape: `/delivered/${list}/*/${member}`,
      kind: "timestamp" as const,
      pageShape: [`/delivered/${list}/*/${onPage}`],
      page: row((change) => ({
        value: "mergedAt" in change ? change.mergedAt : change.committedAt,
      })),
    },
    {
      shape: `/delivered/${list}/*/kind`,
      kind: "identifier" as const,
      pageShape: [`/delivered/${list}/*/kind`],
      page: row((change) => ({ value: kindOnThePage[change.kind] ?? change.kind })),
    },
    {
      // The design's "Parity" paragraph compares each file's reason exactly, not by its null-ness.
      shape: `/delivered/${list}/*/changed_paths/*/reason`,
      kind: "identifier" as const,
      pageShape: [`/delivered/${list}/*/changedPaths/*/reason`],
      page: row((change, keys) => {
        if (change.changedPaths === null) return { missing: "the page's change lists no file" };
        const file = change.changedPaths.find((changed) => changed.path === keys.path);
        return file === undefined
          ? { missing: "the page's change does not list this file" }
          : { value: file.reason };
      }),
    },
    ...(list === "pulls"
      ? [
          {
            shape: "/delivered/pulls/*/number",
            kind: "number" as const,
            pageShape: ["/delivered/pulls/*/number"],
            page: row((change) => ({ value: "number" in change ? change.number : null })),
          },
        ]
      : []),
  ];
}
