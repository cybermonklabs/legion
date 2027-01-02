import { afterAll, beforeAll, expect, test } from "bun:test";
import assert from "node:assert/strict";
import { renameSync } from "node:fs";
import { deadlineFor } from "@legion/test-fixtures/deadline";
import { errorSchema, type Receipt } from "../../../shared/contract";
import { apiRoutes } from "../../../shared/routes";
import {
  sessionSkillsSchema,
  skillSubagentsSchema,
  workflowSkillSessionsSchema,
} from "../../../shared/skills";
import {
  type BoundParameters,
  type Recording,
  recordSql,
  replaySql,
} from "../../sources/sql-workload";
import {
  aprilEnd,
  aprilStart,
  type Census,
  cleanHost,
  emptyVisitIssue,
  experiment,
  from,
  host,
  issue,
  markerlessHost,
  type NativeServer,
  nativeFixture,
  openHost,
  openVisitIssue,
  otherHost,
  pagedChildren,
  type Route,
  type RouteFixture,
  resetHost,
  resetVisitIssue,
  routeFixture,
  type Selector,
  singleVisitIssue,
  startNativeServer,
  to,
  witnessHost,
  witnessVisitIssue,
  workflowIssue,
} from "./skills-replacement-fixture";

const recordingFile = new URL("./skills-replacement.recording.json", import.meta.url);
const clickhouse = process.env.ACTIVITY_SKILLS_CLICKHOUSE;
const nativeBudget = clickhouse ? deadlineFor(performance.now(), "native skill checks").left : 0;
const binary = Number.isFinite(nativeBudget) && nativeBudget >= 55_000 ? clickhouse : undefined;
const record = process.env.ACTIVITY_RECORD_SKILLS_REPLACEMENT === "1";
const phases = ["retained", "compacted"] as const;
const groups = ["calls", "offers", "experiment", "issue", "workflow", "host"] as const;
type Group = (typeof groups)[number];
type Phase = (typeof phases)[number];
type Request = { route: Route; selector?: Selector };
type HttpResult = { path: string; status: number; text: string; body: unknown };
type Client = {
  generation: string;
  get(route: Route, selector?: Selector): Promise<HttpResult>;
};
type Responses<Requests extends readonly Request[]> = { [Index in keyof Requests]: HttpResult };
type Scenario = {
  group: Group;
  name: string;
  run(client: Client, phase: Phase, options?: { sendAll?: boolean }): Promise<void>;
};
type Query = { sql: string; params: BoundParameters };
type PhysicalEvidence = {
  merge: Array<{ sql: string; exitCode: number }>;
  retained: Census;
  compacted: Census;
};
type Snapshots = Record<Phase, Recording[]>;
type Evidence = {
  physical: PhysicalEvidence;
  groups: Record<Group, Snapshots>;
};

const inIssue = { project: "DEMO", issue, host };
const inExperiment = { experiment, experimentId: experiment, host };
const date = (epoch: number) => new Date(epoch).toISOString();
const window = { period: "window" };
const prior = { period: "before" };
const replaced = "skill transcript replaced";
const inventoryUnknown = "skill offer inventory unknown";
const childrenReplaced = "skill subagents replaced";
const childConflict = "skill_subagents_replaced";
const workflowReplaced = "workflow skill sessions replaced";
const missingChild = "absent-fixture-child";
const detailRoutes = [apiRoutes.timelineSkills, apiRoutes.timelineSkillSubagents] as const;

function skills(session: string, selector: Selector = {}): Request {
  const scope = selector.experiment ? inExperiment : inIssue;
  return { route: apiRoutes.timelineSkills, selector: { ...scope, session, ...selector } };
}

function children(session: string, selector: Selector = {}): Request {
  return {
    route: apiRoutes.timelineSkillSubagents,
    selector: { ...inExperiment, session, ...selector },
  };
}

function issueChildren(session: string, selector: Selector = {}): Request {
  return {
    route: apiRoutes.timelineSkillSubagents,
    selector: { ...inIssue, session, ...selector },
  };
}

function open(
  route: (typeof detailRoutes)[number],
  session: string,
  parent: string,
  selector: Selector
): Request {
  return { route, selector: { ...selector, session, parent } };
}

function workflow(issue: string, selector: Selector = {}): Request {
  return {
    route: apiRoutes.timelineWorkflowSkillSessions,
    selector: { project: "DEMO", issue, ...selector },
  };
}

function success<T>(
  result: HttpResult,
  generation: string,
  parse: (body: unknown) => T & { receipt: Receipt }
) {
  assert.equal(result.status, 200, `${result.path}: ${result.text}`);
  const body = parse(result.body);
  expect(body.receipt.generation).toBe(generation);
  return body;
}

function requireValue<T>(value: T | undefined, name: string): T {
  assert(value !== undefined, `Missing ${name}`);
  return value;
}

function selectedCoverage(receipt: Receipt, source: string, onHost = host) {
  const rows = receipt.coverage.filter((item) => item.source === source && item.host === onHost);
  expect(rows).toHaveLength(1);
  const row = requireValue(rows[0], `${source} coverage for ${onHost}`);
  expect(row.detail).toMatch(/\S/);
  return row;
}

function count(
  result: HttpResult,
  generation: string,
  expected: number | null,
  reason?: string,
  onHost = host
) {
  const body = success(result, generation, sessionSkillsSchema.parse);
  const [session] = body.sessions;
  assert.equal(session.callsObserved, expected, `call count at ${result.path}`);
  const row = body.receipt.coverage.find(
    (item) => item.source === "transcripts" && item.host === onHost
  );
  expect(row).toMatchObject({ state: "complete", through: date(to) });
  if (reason) expect(selectedCoverage(body.receipt, reason, onHost).state).toBe("unknown");
  return { ...body, session };
}

function refusal(result: HttpResult, status: number, code: string) {
  assert.equal(result.status, status, `${result.path}: ${result.text}`);
  const { error } = errorSchema.parse(result.body);
  expect(error.code).toBe(code);
  expect(error.message).toMatch(/\S/);
  return error.message;
}

function page(
  result: HttpResult,
  generation: string,
  children: readonly string[],
  total: number,
  next: number | null = null
) {
  const body = success(result, generation, skillSubagentsSchema.parse);
  expect(body.subagents.map(({ sessionId }) => sessionId)).toEqual([...children]);
  expect(body.total).toBe(total);
  expect(body.next).toBe(next);
  return body;
}

function sameConflict(displaced: HttpResult, absent: HttpResult, child: string, parent: string) {
  refusal(displaced, 409, childConflict);
  refusal(absent, 409, childConflict);
  expect(displaced.text).toBe(absent.text);
  for (const privateValue of [
    child,
    missingChild,
    parent,
    "pending-role",
    "issue-other",
    "new-root",
  ])
    expect(displaced.text).not.toContain(privateValue);
}

// Where an error was thrown: the first frame of its stack that gives a file position (line and
// column), or else its first frame. A send-all failure line carries it, so the test report still
// shows the code location of an unexpected exception (the report prints the cause's inner errors
// without their frames). In Bun 1.4.4 most built-ins print no position: JSON.parse prints
// "at <parse> (:0)" and "at parse (unknown)", and fetch, URL, URLSearchParams, Response.text,
// decodeURIComponent and Date.toISOString print "(unknown)" or no frame. So the line takes the
// frame of the code that called the built-in. Built-ins written in JavaScript do print a position,
// which the find below takes: [1].map(null) prints "at map (native:1:11)", as Array.from and
// filter do, and createHash("nope") prints "at new Hash (node:crypto:168:25)". No client's get call
// can make one of these throw itself: each gets a callback or the fixed hash name "sha256", and a
// callback that throws has its own frame first.
function whereThrown(error: unknown): string {
  const stack = error instanceof Error ? error.stack : undefined;
  const frames = stack?.split("\n").filter((line) => /^\s+at /.test(line)) ?? [];
  const frame = frames.find((line) => /:\d+:\d+\)?$/.test(line)) ?? frames[0];
  return frame === undefined ? "" : ` (${frame.trim()})`;
}

function scenario<const Requests extends readonly Request[]>({
  group,
  name,
  requests,
  check,
}: {
  group: Group;
  name: string;
  requests: Requests;
  check(phase: Phase, generation: string, results: NoInfer<Responses<Requests>>): void;
}): Scenario {
  return {
    group,
    name,
    async run(client, phase, { sendAll = false } = {}) {
      // A scenario stops at its first failed request unless `sendAll` is set. The replay rows set
      // it, so a scenario still reads each recorded answer it needs and a fault in one answer fails
      // only the rows that read it. The failure's message lists every failed request with where its
      // error was thrown, so the test report shows each one, and its cause holds every error.
      const results: HttpResult[] = [];
      const failed: { request: string; error: unknown }[] = [];
      for (const req of requests)
        try {
          results.push(await client.get(req.route, req.selector));
        } catch (error) {
          if (!sendAll) throw error;
          failed.push({ request: `${req.route}?${new URLSearchParams(req.selector)}`, error });
        }
      if (failed.length)
        throw new Error(
          [
            `${failed.length} of ${requests.length} requests failed:`,
            ...failed.map(
              ({ request, error }) => `${request}: ${String(error)}${whereThrown(error)}`
            ),
          ].join("\n"),
          { cause: new AggregateError(failed.map(({ error }) => error)) }
        );
      assert.equal(results.length, requests.length, `Incomplete HTTP responses for ${name}`);
      check(phase, client.generation, results as Responses<Requests>);
    },
  };
}

const scenarios: Scenario[] = [
  scenario({
    group: "calls",
    name: "a retimed call loses its count but keeps an independent comparison in both scopes",
    requests: [
      skills("retimed", window),
      skills("retimed"),
      skills("retimed", { ...window, ...inExperiment }),
    ],
    check(phase, generation, results) {
      for (const result of results) {
        const { session } =
          phase === "retained"
            ? count(result, generation, 2)
            : count(result, generation, null, replaced);
        expect(session.reads.map(({ name, state }) => [name, state])).toEqual([
          ["comparison-guide", "loaded"],
        ]);
      }
    },
  }),
  scenario({
    group: "calls",
    name: "default and before expose lost earlier evidence while bounds and partitions protect controls",
    requests: [
      skills("earlier"),
      skills("earlier", prior),
      skills("earlier", window),
      skills("earlier-month"),
      skills("earlier-month", window),
      skills("cross-month", { ...window, from: date(aprilStart), to: date(aprilEnd) }),
      skills("cross-month", window),
      skills("latest-committed", window),
      skills("latest-committed", prior),
      skills("right-edge", window),
      skills("outside-month"),
      skills("quiet", window),
      skills("ambiguous-first", window),
      skills("undated-late", prior),
    ],
    check(
      phase,
      generation,
      [
        all,
        before,
        onlyWindow,
        aprilDefault,
        aprilWindow,
        crossing,
        may,
        latest,
        latestBefore,
        edge,
        later,
        quiet,
        ambiguous,
        undated,
      ]
    ) {
      const retained = phase === "retained";
      const earlier = count(
        all,
        generation,
        retained ? 0 : null,
        retained ? undefined : replaced
      ).session;
      const earlierOnly = count(
        before,
        generation,
        retained ? 1 : null,
        retained ? undefined : replaced
      ).session;
      expect(earlier.earlierReads?.map(({ name }) => name) ?? []).toEqual(
        retained ? ["earlier-guide"] : []
      );
      expect(earlierOnly.reads.map(({ name }) => name)).toEqual(retained ? ["earlier-guide"] : []);
      expect(earlierOnly.offered).toBeNull();
      count(onlyWindow, generation, retained ? 0 : null, retained ? undefined : replaced);
      const april = count(aprilDefault, generation, null, "skill transcript loading");
      if (!retained)
        expect(selectedCoverage(april.receipt, "skill transcript loading").detail).toMatch(
          /replac/i
        );
      count(aprilWindow, generation, 0);
      count(crossing, generation, 1);
      count(may, generation, 0);
      count(latest, generation, 1);
      count(latestBefore, generation, 0);
      count(edge, generation, 0);
      count(later, generation, 0);
      expect(count(quiet, generation, 0).session.offered).toEqual([]);
      count(ambiguous, generation, null, replaced);
      count(undated, generation, null, replaced);
    },
  }),
  scenario({
    group: "offers",
    name: "a partial merge cannot substitute an older call or capture for the latest committed version",
    requests: [skills("partial-call"), skills("partial-offer"), skills("partial-offer", prior)],
    check(phase, generation, [call, offer, before]) {
      const retained = phase === "retained";
      const callData = count(
        call,
        generation,
        retained ? 2 : null,
        retained ? undefined : replaced
      ).session;
      expect(callData.reads.map(({ name, state }) => [name, state])).toEqual(
        retained
          ? [
              ["latest-guide", "loaded"],
              ["comparison-guide", "loaded"],
            ]
          : [["comparison-guide", "loaded"]]
      );
      expect(callData.earlierReads?.map(({ name }) => name) ?? []).toEqual([]);
      const { receipt, session } = count(offer, generation, 1);
      expect(session.reads.map(({ name, state }) => [name, state])).toEqual([
        ["comparison-guide", "loaded"],
      ]);
      expect(session.offered).toEqual(retained ? ["latest-offer", "other-guide"] : null);
      if (!retained) expect(selectedCoverage(receipt, inventoryUnknown).detail).toMatch(/replac/i);
      const prior = count(before, generation, 0);
      expect(prior.session.offered).toBeNull();
      expect(prior.receipt.coverage.some(({ source }) => source === inventoryUnknown)).toBe(false);
    },
  }),
  scenario({
    group: "offers",
    name: "offer retiming, an untagged survivor, and unknown inventory preserve numeric counts",
    requests: [
      skills("offers"),
      skills("offers", window),
      skills("offers", prior),
      skills("undated-offer"),
      skills("no-offer"),
      skills("ambiguous-offer"),
    ],
    check(phase, generation, [all, window, before, undated, missing, late]) {
      for (const response of [all, window]) {
        const { receipt, session } = count(response, generation, 1);
        expect(session.offered).toEqual(
          phase === "retained" ? ["other-guide", "retimed-guide", "same-time-guide"] : null
        );
        expect(session.reads.map(({ name, state }) => [name, state])).toEqual([
          ["comparison-guide", "loaded"],
        ]);
        if (phase === "compacted")
          expect(selectedCoverage(receipt, inventoryUnknown).detail).toMatch(/replac/i);
      }
      expect(count(before, generation, 0).session.offered).toBeNull();
      for (const [result, expected, detail] of [
        [undated, 1, /undated|time|dated/i],
        [missing, 0, /captur|inventor/i],
        [late, 0, /replac/i],
      ] as const) {
        const { receipt, session } = count(result, generation, expected);
        expect(session.offered).toBeNull();
        expect(selectedCoverage(receipt, inventoryUnknown).detail).toMatch(detail);
      }
    },
  }),
  scenario({
    group: "calls",
    name: "reset and dated loading keep their precedence over replacement and unknown time",
    requests: [
      skills("reset-count", window),
      skills("undated-call", window),
      skills("pending-call", window),
      skills("loading-count", window),
    ],
    check(_phase, generation, [reset, undated, pending, loading]) {
      count(reset, generation, null, "skill transcript changed");
      count(undated, generation, null, "skill call time unknown");
      count(pending, generation, null, "skill transcript loading");
      const { receipt } = count(loading, generation, null, "skill transcript loading");
      expect(selectedCoverage(receipt, "skill transcript loading").detail).toMatch(/replac/i);
    },
  }),
  scenario({
    group: "experiment",
    name: "experiment movement without a later touch changes both parents and keeps populated paging",
    requests: [
      children("old-root"),
      children("new-root"),
      children("absent-root"),
      children("paged-root"),
      children("paged-root", { offset: "20" }),
      children("paged-root", { offset: "40" }),
      children("clean-root", { host: cleanHost }),
      children("clean-pending", { host: cleanHost }),
      children("reset-root", { host: resetHost }),
    ],
    check(phase, generation, [old, next, absent, first, last, pastEnd, clean, pending, reset]) {
      if (phase === "retained") {
        const retained = page(old, generation, ["moved-child"], 1);
        expect(retained.subagents.map(({ role }) => role)).toEqual(["tester"]);
      } else {
        expect(refusal(old, 409, childConflict)).toMatch(/load|commit/i);
      }
      const newParent = page(next, generation, ["committed-conflict"], 1);
      expect(newParent.subagents.map(({ role }) => role)).toEqual(["runner"]);
      const pages = [
        page(first, generation, pagedChildren.slice(0, 20), 21, 20),
        page(last, generation, pagedChildren.slice(20), 21),
        page(pastEnd, generation, [], 21),
        newParent,
      ];
      for (const { receipt } of pages) {
        if (phase === "compacted")
          expect(selectedCoverage(receipt, childrenReplaced).state).toBe("partial");
        else expect(receipt.coverage.some(({ source }) => source === childrenReplaced)).toBe(false);
      }
      refusal(absent, 409, "skill_transcript_absent");
      expect(
        page(clean, generation, [], 0).receipt.coverage.some(
          ({ source }) => source === childrenReplaced
        )
      ).toBe(false);
      refusal(pending, 409, "skill_subagents_loading");
      refusal(reset, 409, childConflict);
    },
  }),
  ...detailRoutes.flatMap((route) => [
    scenario({
      group: "experiment",
      name: `${route} verifies experiment ancestry before a generic child conflict`,
      requests: [
        open(route, "moved-child", "old-root", inExperiment),
        open(route, missingChild, "old-root", inExperiment),
        open(route, "committed-conflict", "old-root", inExperiment),
        open(route, "out-of-window", "old-root", inExperiment),
        open(route, "moved-child", "unverified-parent", inExperiment),
        open(route, "moved-child", "old-root", { ...inExperiment, host: otherHost }),
        open(route, missingChild, "clean-root", { ...inExperiment, host: cleanHost }),
        open(route, "fresh-clean-child", "clean-pending", { ...inExperiment, host: cleanHost }),
        open(route, "rowless-reset", "reset-root", { ...inExperiment, host: resetHost }),
        open(route, missingChild, "reset-root", { ...inExperiment, host: resetHost }),
      ],
      check(
        phase,
        generation,
        [moved, absent, conflict, end, chain, foreign, clean, pending, reset, resetAbsent]
      ) {
        if (phase === "retained") {
          const parse =
            route === apiRoutes.timelineSkills
              ? sessionSkillsSchema.parse
              : skillSubagentsSchema.parse;
          assert.equal(moved.status, 200, `${moved.path}: ${moved.text}`);
          expect(parse(moved.body).receipt.generation).toBe(generation);
          refusal(absent, 404, "session_not_in_scope");
        } else sameConflict(moved, absent, "moved-child", "old-root");
        for (const response of [conflict, end, chain, foreign, clean])
          refusal(response, 404, "session_not_in_scope");
        refusal(pending, 409, "skill_subagents_loading");
        sameConflict(reset, resetAbsent, "rowless-reset", "reset-root");
      },
    }),
    scenario({
      group: "issue",
      name: `${route} withholds future issue keys without leaking identity or reviving a tombstone`,
      requests: [
        open(route, "issue-moved", "issue-empty", inIssue),
        open(route, missingChild, "issue-empty", inIssue),
        open(route, "partial-tombstone", "issue-empty", inIssue),
        open(route, "issue-conflict", "issue-empty", inIssue),
        open(route, "issue-at-to", "issue-empty", inIssue),
        open(route, "committed-tombstone", "issue-empty", inIssue),
        open(route, "issue-moved", "issue-empty", { ...inIssue, project: "OTHER" }),
        open(route, "issue-moved", "issue-empty", { ...inIssue, host: otherHost }),
        open(route, "issue-moved", "unverified-parent", inIssue),
        open(route, "stable-issue-child", "issue-root", inIssue),
      ],
      check(
        _phase,
        generation,
        [moved, absent, erased, conflict, edge, tombstone, scope, foreign, chain, stable]
      ) {
        sameConflict(moved, absent, "issue-moved", "issue-empty");
        sameConflict(erased, absent, "partial-tombstone", "issue-empty");
        for (const response of [conflict, edge, tombstone, foreign, chain])
          refusal(response, 404, "session_not_in_scope");
        refusal(scope, 404, "issue_not_in_scope");
        if (route === apiRoutes.timelineSkills) {
          success(stable, generation, sessionSkillsSchema.parse);
        } else {
          const { receipt } = page(stable, generation, ["stable-issue-grandchild"], 1);
          expect(selectedCoverage(receipt, childrenReplaced).state).toBe("partial");
        }
      },
    }),
    scenario({
      group: "workflow",
      name: `${route} requires a retained workflow-only ancestry anchor`,
      requests: [
        open(route, "workflow-child", "workflow-moved", { ...inIssue, issue: workflowIssue }),
        open(route, "workflow-kept-child", "workflow-kept", { ...inIssue, issue: workflowIssue }),
        open(route, "workflow-child", "workflow-moved", {
          ...inIssue,
          issue: workflowIssue,
          host: otherHost,
        }),
        open(route, "workflow-child", "workflow-moved", { ...inIssue, issue: emptyVisitIssue }),
        { route, selector: { ...inIssue, issue: workflowIssue, session: "workflow-moved" } },
        { route, selector: { ...inIssue, issue: emptyVisitIssue, session: "workflow-at-to" } },
      ],
      check(phase, generation, [moved, kept, foreign, otherIssue, direct, edge]) {
        const parse =
          route === apiRoutes.timelineSkills
            ? sessionSkillsSchema.parse
            : skillSubagentsSchema.parse;
        assert.equal(kept.status, 200, `${kept.path}: ${kept.text}`);
        expect(parse(kept.body).receipt.generation).toBe(generation);
        for (const response of [foreign, otherIssue, edge])
          refusal(response, 404, "session_not_in_scope");
        for (const response of [moved, direct]) {
          if (phase === "compacted") refusal(response, 404, "session_not_in_scope");
          else {
            assert.equal(response.status, 200, `${response.path}: ${response.text}`);
            expect(parse(response.body).receipt.generation).toBe(generation);
          }
        }
      },
    }),
  ]),
  scenario({
    group: "issue",
    name: "issue lists keep confirmed links while withholding every future key in scope",
    requests: [
      issueChildren("issue-empty"),
      issueChildren("issue-root"),
      issueChildren("issue-root", { offset: "20" }),
    ],
    check(_phase, generation, [empty, confirmed, pastEnd]) {
      refusal(empty, 409, childConflict);
      for (const { receipt } of [
        page(confirmed, generation, ["stable-issue-child"], 1),
        page(pastEnd, generation, [], 1),
      ]) {
        expect(selectedCoverage(receipt, childrenReplaced).state).toBe("partial");
      }
    },
  }),
  scenario({
    group: "workflow",
    name: "workflow lists distinguish measured emptiness from a lost visit transcript",
    requests: [
      workflow(workflowIssue),
      workflow(singleVisitIssue),
      workflow(emptyVisitIssue),
      workflow(resetVisitIssue),
    ],
    check(phase, generation, [multiple, single, noVisits, reset]) {
      for (const [result, ids, reason] of [
        [
          multiple,
          phase === "retained" ? ["workflow-kept", "workflow-moved"] : ["workflow-kept"],
          phase === "compacted",
        ],
        [single, phase === "retained" ? ["workflow-moved"] : [], phase === "compacted"],
        [noVisits, [], false],
        [reset, [], true],
      ] as const) {
        const { receipt, sessions, truncated } = success(
          result,
          generation,
          workflowSkillSessionsSchema.parse
        );
        expect(sessions).toEqual(ids.map((sessionId) => ({ host, sessionId, role: "reviewer" })));
        expect(truncated).toBe(false);
        const reasons = receipt.coverage.filter(({ source }) => source === workflowReplaced);
        expect(reasons).toHaveLength(reason ? 1 : 0);
        if (reason) expect(requireValue(reasons[0], workflowReplaced).detail).toMatch(/\S/);
      }
    },
  }),
  scenario({
    group: "workflow",
    name: "an unproved issue-map key cannot open through a workflow visit",
    requests: [workflow(issue), skills("partial-tombstone"), issueChildren("partial-tombstone")],
    check(_phase, generation, [list, evidence, children]) {
      const { receipt, sessions, truncated } = success(
        list,
        generation,
        workflowSkillSessionsSchema.parse
      );
      expect(sessions).toEqual([{ host, sessionId: "workflow-kept", role: "reviewer" }]);
      expect(truncated).toBe(false);
      expect(receipt.coverage.filter(({ source }) => source === workflowReplaced)).toMatchObject([
        { state: "partial", detail: expect.stringMatching(/\S/) },
      ]);
      refusal(evidence, 404, "session_not_in_scope");
      refusal(children, 404, "session_not_in_scope");
    },
  }),
  scenario({
    group: "workflow",
    name: "an older session row needs a matching committed touch only when a newer row survives",
    requests: [workflow(witnessVisitIssue)],
    check(_phase, generation, [result]) {
      const { receipt, sessions } = success(result, generation, workflowSkillSessionsSchema.parse);
      expect(sessions).toEqual([{ host: witnessHost, sessionId: "visit-older", role: "reviewer" }]);
      const reasons = receipt.coverage.filter(({ source }) => source === workflowReplaced);
      expect(reasons).toHaveLength(1);
      expect(requireValue(reasons[0], workflowReplaced).detail).toMatch(/\S/);
    },
  }),
  scenario({
    group: "host",
    name: "an open host load with unrelated or no session markers limits evidence on that host",
    requests: [
      skills("open-quiet", { host: openHost, issue: openVisitIssue }),
      skills("markerless-quiet", { host: markerlessHost, issue: openVisitIssue }),
      issueChildren("open-quiet", { host: openHost, issue: openVisitIssue }),
      issueChildren("open-populated", { host: openHost, issue: openVisitIssue }),
      workflow(openVisitIssue),
      skills("quiet"),
      children("clean-root", { host: cleanHost }),
    ],
    check(
      _phase,
      generation,
      [open, markerless, childList, populated, workflowList, closed, unaffected]
    ) {
      for (const [result, onHost] of [
        [open, openHost],
        [markerless, markerlessHost],
      ] as const) {
        const { receipt, session } = count(
          result,
          generation,
          null,
          "skill transcript loading",
          onHost
        );
        expect(session.offered).toBeNull();
        expect(selectedCoverage(receipt, "skill transcript loading", onHost).detail).toMatch(
          /host load in progress/i
        );
      }
      expect(refusal(childList, 409, "skill_subagents_loading")).toMatch(/host load in progress/i);
      const { receipt, sessions } = success(
        workflowList,
        generation,
        workflowSkillSessionsSchema.parse
      );
      expect(sessions).toEqual([
        { host: cleanHost, sessionId: "open-kept-visit", role: "reviewer" },
      ]);
      expect(
        receipt.coverage.some(({ detail }) => /host load in progress/i.test(detail ?? ""))
      ).toBe(true);
      count(closed, generation, 0);
      page(unaffected, generation, [], 0);
      const list = page(populated, generation, ["open-confirmed-child"], 1);
      expect(selectedCoverage(list.receipt, "skill subagents loading", openHost).detail).toMatch(
        /host load in progress/i
      );
    },
  }),
  ...detailRoutes.map((route) => {
    const selected = { ...inIssue, issue: openVisitIssue, host: openHost };
    return scenario({
      group: "host",
      name: `${route} limits host hold conflicts to verified parents and host-qualified visits`,
      requests: [
        open(route, "erased-open-child", "open-quiet", selected),
        open(route, missingChild, "open-quiet", selected),
        open(route, "open-conflicting-child", "open-quiet", selected),
        open(route, "erased-open-child", "unverified-parent", selected),
        open(route, "erased-open-child", "open-quiet", { ...selected, host: otherHost }),
        open(route, "erased-open-child", "open-quiet", { ...selected, project: "OTHER" }),
        { route, selector: { ...selected, session: "erased-open-visit" } },
        { route, selector: { ...selected, host: markerlessHost, session: "erased-open-visit" } },
      ],
      check(
        _phase,
        _generation,
        [erased, absent, conflict, chain, foreign, scope, visit, wrongVisitHost]
      ) {
        for (const result of [erased, absent, visit]) {
          expect(refusal(result, 409, "skill_subagents_loading")).toMatch(/host load in progress/i);
        }
        expect(erased.text).toBe(absent.text);
        expect(erased.text).not.toMatch(/erased-open-child|absent-fixture-child/);
        for (const result of [conflict, chain, foreign, wrongVisitHost]) {
          refusal(result, 404, "session_not_in_scope");
        }
        refusal(scope, 404, "issue_not_in_scope");
      },
    });
  }),
  scenario({
    group: "issue",
    name: "Skills handlers refuse stale generations, wrong scopes, and unsupported selectors",
    requests: [
      skills("quiet", { period: "after" }),
      issueChildren("issue-root", window),
      workflow(workflowIssue, { host }),
      workflow(workflowIssue, { session: "workflow-kept" }),
      skills("quiet", { generation: "older-fixture-generation" }),
      issueChildren("issue-root", { generation: "older-fixture-generation" }),
      workflow(workflowIssue, { generation: "older-fixture-generation" }),
      workflow(workflowIssue, { project: "OTHER" }),
    ],
    check(
      _phase,
      _generation,
      [
        invalidPeriod,
        childPeriod,
        listHost,
        listSession,
        staleEvidence,
        staleChildren,
        staleWorkflow,
        otherScope,
      ]
    ) {
      refusal(invalidPeriod, 400, "invalid_parameter");
      for (const result of [childPeriod, listHost, listSession]) expect(result.status).toBe(400);
      for (const result of [staleEvidence, staleChildren, staleWorkflow])
        refusal(result, 409, "stale_generation");
      refusal(otherScope, 404, "issue_not_in_scope");
    },
  }),
];

function assertPhysical(retained: Census, compacted: Census, merge: PhysicalEvidence["merge"]) {
  expect(retained.clickhouseVersion).toMatch(/^\d+\.\d+/);
  expect(compacted.clickhouseVersion).toBe(retained.clickhouseVersion);
  expect(retained.callTimeType).toBe("Nullable(DateTime64(3, 'UTC'))");
  expect(compacted.callTimeType).toBe(retained.callTimeType);
  const expectedKeys = [
    ["transcripts", "tool_calls", "session_id,host,call_id", "ReplacingMergeTree(rev)"],
    ["transcripts", "sessions", "session_id,host", "ReplacingMergeTree(batch)"],
    [
      "transcripts",
      "system_prompts",
      "host,session_id,entry_id,block_index",
      "ReplacingMergeTree(batch)",
    ],
    [
      "events",
      "issue_sessions",
      "issue_key,host,session_id",
      "ReplacingMergeTree(version,is_deleted)",
    ],
    ["events", "session_batches", "host,batch,session_id", "ReplacingMergeTree"],
  ] as const;
  for (const [database, table, key, engine] of expectedKeys) {
    const row = retained.engines.find(([db, name]) => db === database && name === table);
    assert(row, `missing engine ${database}.${table}`);
    expect(row[2]).toBe("ReplacingMergeTree");
    expect(String(row[3]).replaceAll(" ", "")).toBe(key);
    expect(String(row[5]).replaceAll(" ", "")).toContain(engine);
  }
  const callEngine = requireValue(
    retained.engines.find(([db, table]) => db === "transcripts" && table === "tool_calls"),
    "transcripts.tool_calls engine"
  );
  expect(String(callEngine[4]).replaceAll(" ", "")).toBe(
    "toYYYYMM(ifNull(started_at,toDateTime64(0,3,'UTC')))"
  );
  expect(merge).toHaveLength(11);
  expect(merge.every(({ exitCode }) => exitCode === 0)).toBe(true);
  expect(retained.parts.length).toBeGreaterThan(compacted.parts.length);

  const callRows = (snapshot: Census, id: string) =>
    snapshot.calls.filter(([h, session, key]) => h === host && session === id && key === "revised");
  const retimed = callRows(retained, "retimed");
  expect(retimed.map((row) => [row[3], row[4], Number(row[5]), row[8]])).toEqual([
    [2, 2, to - 1, "202505"],
    [3, 3, to, "202505"],
  ]);
  expect(new Set(retimed.map((row) => row[9])).size).toBe(2);
  const retimedFuture = requireValue(
    retimed.find(([, , , batch, rev]) => batch === 3 && rev === 3),
    "retimed call at batch and revision 3"
  );
  expect(callRows(compacted, "retimed").map((row) => row.slice(0, -1))).toEqual([
    retimedFuture.slice(0, -1),
  ]);
  const cross = callRows(retained, "cross-month");
  expect(cross.map((row) => row[8])).toEqual(["202504", "202505"]);
  expect(callRows(compacted, "cross-month").map((row) => row.slice(0, -1))).toEqual(
    cross.map((row) => row.slice(0, -1))
  );
  for (const [id, before, after] of [
    ["earlier", [2, 3], [3]],
    ["earlier-month", [2, 3], [3]],
    ["partial-call", [1, 2, 3], [1, 3]],
  ] as const) {
    const original = callRows(retained, id);
    const actual = callRows(compacted, id);
    expect(original.map((row) => row[3])).toEqual([...before]);
    expect(new Set(original.map((row) => row[9])).size).toBe(before.length);
    expect(actual.map((row) => row[3])).toEqual([...after]);
    expect(actual.map((row) => row.slice(0, -1))).toEqual(
      original
        .filter((row) => [...after].some((batch) => row[3] === batch))
        .map((row) => row.slice(0, -1))
    );
  }
  const comparison = (s: Census) =>
    s.calls
      .filter(([h, id, key]) => h === host && id === "retimed" && key === "comparison")
      .map((row) => row.slice(0, -1));
  expect(comparison(retained)).toHaveLength(1);
  expect(comparison(compacted)).toEqual(comparison(retained));

  const promptRows = (snapshot: Census, id: string, entry: string) =>
    snapshot.prompts.filter(([h, s, key]) => h === host && s === id && key === entry);
  for (const [id, entry, before, after] of [
    ["offers", "retimed", [2, 3], [3]],
    ["offers", "same-time", [2, 3], [3]],
    ["offers", "stable", [2], [2]],
    ["partial-offer", "entry", [1, 2, 3], [1, 3]],
  ] as const) {
    const original = promptRows(retained, id, entry);
    expect(original.map((row) => row[4])).toEqual([...before]);
    expect(new Set(original.map((row) => row[7])).size).toBe(before.length);
    expect(promptRows(compacted, id, entry).map((row) => row.slice(0, -1))).toEqual(
      original
        .filter((row) => [...after].some((batch) => row[4] === batch))
        .map((row) => row.slice(0, -1))
    );
  }
  const retimedPrompt = promptRows(retained, "offers", "retimed");
  expect(retimedPrompt.map((row) => Number(row[5]))).toEqual([from - 1, to]);
  const committedPrompt = requireValue(
    retimedPrompt.find((row) => row[4] === 2),
    "retimed offer at batch 2"
  );
  const futurePrompt = requireValue(
    retimedPrompt.find((row) => row[4] === 3),
    "retimed offer at batch 3"
  );
  expect(committedPrompt[6]).toContain("retimed-guide");
  expect(futurePrompt[6]).not.toContain("<skills>");

  const sessionRows = (snapshot: Census, id: string, onHost = host) =>
    snapshot.sessions.filter(([h, s]) => h === onHost && s === id);
  for (const [id, onHost, previousParent, nextParent] of [
    ["moved-child", host, "old-root", "new-root"],
    ["workflow-moved", host, null, null],
    ["foreign-child", otherHost, "clean-root", "outside-root"],
  ] as const) {
    const original = sessionRows(retained, id, onHost);
    expect(original.map((row) => [row[2], row[3]])).toEqual([
      [2, previousParent],
      [3, nextParent],
    ]);
    expect(new Set(original.map((row) => row[6])).size).toBe(2);
    const future = requireValue(
      original.find(([, , batch]) => batch === 3),
      `${onHost}/${id} session at batch 3`
    );
    expect(Number(future[5])).toBe(to);
    expect(sessionRows(compacted, id, onHost).map((row) => row.slice(0, -1))).toEqual([
      future.slice(0, -1),
    ]);
  }
  const olderVisit = sessionRows(retained, "visit-older", witnessHost);
  const replacedVisit = sessionRows(retained, "visit-replaced", witnessHost);
  expect(olderVisit.map((row) => row[2])).toEqual([1]);
  expect(replacedVisit.map((row) => row[2])).toEqual([1, 3]);
  expect(new Set(replacedVisit.map((row) => row[6])).size).toBe(2);
  const olderSession = requireValue(olderVisit[0], "visit-older session at batch 1");
  const futureSession = requireValue(
    replacedVisit.find(([, , batch]) => batch === 3),
    "visit-replaced session at batch 3"
  );
  expect(sessionRows(compacted, "visit-older", witnessHost).map((row) => row.slice(0, -1))).toEqual(
    [olderSession.slice(0, -1)]
  );
  expect(
    sessionRows(compacted, "visit-replaced", witnessHost).map((row) => row.slice(0, -1))
  ).toEqual([futureSession.slice(0, -1)]);

  const links = (snapshot: Census, id: string) =>
    snapshot.links.filter(([key, h, s]) => key === issue && h === host && s === id);
  const issueCutVersion = (to + 30 * 60_000) * 1000;
  const tombstone = links(retained, "partial-tombstone");
  expect(tombstone.map((row) => [Number(row[3]) - issueCutVersion, row[4], row[5]])).toEqual([
    [-2, 0, "issue-empty"],
    [-1, 1, "issue-empty"],
    [1, 0, "issue-other"],
  ]);
  expect(new Set(tombstone.map((row) => row[8])).size).toBe(3);
  const [olderLink, , futureLink] = tombstone;
  assert(olderLink && futureLink, "Missing the older or future partial-tombstone link");
  expect(links(compacted, "partial-tombstone").map((row) => row.slice(0, -1))).toEqual([
    olderLink.slice(0, -1),
    futureLink.slice(0, -1),
  ]);
  const pending = links(retained, "pending-tombstone");
  expect(pending.map((row) => row[4])).toEqual([0, 1]);
  const pendingDelete = requireValue(
    pending.find((row) => row[4] === 1),
    "pending-tombstone deletion"
  );
  expect(links(compacted, "pending-tombstone").map((row) => row.slice(0, -1))).toEqual([
    pendingDelete.slice(0, -1),
  ]);
  const terminal = links(retained, "committed-tombstone");
  expect(terminal.map((row) => row[4])).toEqual([0, 1]);
  const committedDelete = requireValue(
    terminal.find((row) => row[4] === 1),
    "committed-tombstone deletion"
  );
  expect(links(compacted, "committed-tombstone").map((row) => row.slice(0, -1))).toEqual([
    committedDelete.slice(0, -1),
  ]);
  for (const [id, parentId] of [
    ["stable-issue-child", "issue-root"],
    ["stable-issue-grandchild", "stable-issue-child"],
  ] as const) {
    const stable = links(retained, id);
    expect(
      stable.map(([, , , version, deleted, parent]) => [Number(version), deleted, parent])
    ).toEqual([[issueCutVersion - 1, 0, parentId]]);
    expect(links(compacted, id).map((row) => row.slice(0, -1))).toEqual(
      stable.map((row) => row.slice(0, -1))
    );
  }
  expect(links(retained, missingChild)).toEqual([]);
  expect(sessionRows(retained, missingChild)).toEqual([]);
  expect(sessionRows(compacted, missingChild)).toEqual([]);
  expect(compacted.touches).toEqual(retained.touches);
  expect(compacted.touches.filter(([h, id]) => h === host && id === "moved-child")).toEqual([
    [host, "moved-child", 2],
  ]);
  expect(compacted.touches.filter(([h, id]) => h === host && id === "partial-tombstone")).toEqual([
    [host, "partial-tombstone", 2],
  ]);
  expect(compacted.touches.filter(([h, id]) => h === host && id === "partial-call")).toEqual([
    [host, "partial-call", 1],
    [host, "partial-call", 2],
    [host, "partial-call", 3],
  ]);
  expect(compacted.touches.filter(([h, id]) => h === host && id === "partial-offer")).toEqual([
    [host, "partial-offer", 1],
  ]);
  expect(compacted.touches.filter(([h]) => h === witnessHost)).toEqual([
    [witnessHost, "visit-older", 1],
    [witnessHost, "visit-older", 2],
    [witnessHost, "visit-replaced", 1],
    [witnessHost, "visit-replaced", 2],
    [witnessHost, "visit-replaced", 3],
  ]);
  expect(compacted.loads).toEqual(retained.loads);
  const mainLoads = retained.loads
    .filter(([h]) => h === host)
    .map(([, batch, loadedAt]) => [batch, Number(loadedAt) - (to + 30 * 60_000)]);
  expect(mainLoads).toEqual([
    [1, -2],
    [2, -1],
    [3, 0],
    [4, 1],
  ]);
  expect(compacted.starts).toEqual(retained.starts);
  const open = retained.starts.filter(
    ([h, b]) => !retained.loads.some(([loadedHost, batch]) => h === loadedHost && b === batch)
  );
  expect(open.map(([h, batch]) => [h, batch])).toEqual([
    [markerlessHost, 5],
    [openHost, 5],
  ]);
  const closedStart = requireValue(
    retained.starts.find(([h, batch]) => h === host && batch === 4),
    `${host} load start at batch 4`
  );
  expect(Number(closedStart[2])).toBe(to + 30 * 60_000 + 1);
  expect(retained.touches.filter(([h, , batch]) => h === markerlessHost && batch === 5)).toEqual(
    []
  );
  expect(retained.touches.filter(([h, , batch]) => h === openHost && batch === 5)).toEqual([
    [openHost, "unrelated-open", 5],
  ]);
  expect(compacted.resets).toEqual(retained.resets);
  expect(compacted.resets).toContainEqual([resetHost, "rowless-reset", 3, null]);
  expect(compacted.resets).toContainEqual([cleanHost, "rowless-usage", 3, "usage"]);
  expect(compacted.touches).toContainEqual([resetHost, "rowless-reset", 2]);
  expect(compacted.touches).toContainEqual([cleanHost, "rowless-usage", 2]);
  for (const snap of [retained, compacted]) {
    expect(links(snap, "workflow-kept")).toEqual([]);
    expect(sessionRows(snap, "partial-tombstone").map(([, , batch]) => batch)).toEqual([2]);
    expect(sessionRows(snap, "rowless-reset", resetHost)).toEqual([]);
    expect(sessionRows(snap, "rowless-usage", cleanHost)).toEqual([]);
  }
  expect(compacted.visits).toEqual(retained.visits);
  expect(
    retained.visits
      .filter(([key, vid]) => key === issue && vid === "step/unproved-map")
      .map(([, , ids]) => ids)
  ).toEqual([["partial-tombstone", "workflow-kept"]]);
  expect(
    retained.visits.some(
      ([key, , ids]) =>
        key === workflowIssue && Array.isArray(ids) && ids.includes("workflow-moved")
    )
  ).toBe(true);
}

// The native rows run each scenario with this call. It stops the scenario at its first failed
// request, so a failed row reports the first fault of its scenario and sends nothing after it.
function runNative(entry: Scenario, client: Client, phase: Phase) {
  return entry.run(client, phase);
}

function diagnostic(failures: Error[]) {
  if (failures.length)
    throw new Error(failures.map((failure) => `${failure.message}\n${failure.cause}`).join("\n\n"));
}

async function savedEvidence(): Promise<Evidence> {
  const saved = Bun.file(recordingFile);
  assert(
    await saved.exists(),
    "Missing real retained and compacted recordings. Run live recording against the fixed runtime."
  );
  return saved.json();
}

if (binary) {
  const recorded = new Map<Group, Snapshots>();
  let physical: PhysicalEvidence | undefined;
  let overlapPassed = false;
  // The native rows share one ClickHouse server. Each row takes its databases over in `prepare`.
  let server: NativeServer | undefined;
  beforeAll(async () => {
    server = startNativeServer(binary);
    await server.ready;
  });
  afterAll(async () => {
    await server?.stop();
  });
  const openNative = () => {
    assert(server, "The ClickHouse server starts before the native rows");
    return nativeFixture(server);
  };
  // Each native scenario row runs one scenario in one phase on databases of its own: built from
  // the setup, and compacted first for the compacted phase. The row then runs the scenario on the
  // saved answers of its group and phase and checks that the native run asks exactly the requests
  // the saved answers lead it to ask. The last row of each group checks that the group's scenarios,
  // run on the saved answers, ask for every saved answer, so together the rows ask every recorded
  // request. A recording run has no saved answers to compare: its last row collects the native
  // answers instead.
  type NativeRun = { recordings: Recording[]; failure?: { error: unknown } };
  const nativeRuns = new Map<Scenario, Map<Phase, Promise<NativeRun>>>();
  function nativeRun(entry: Scenario, phase: Phase) {
    const byPhase = nativeRuns.get(entry) ?? new Map<Phase, Promise<NativeRun>>();
    nativeRuns.set(entry, byPhase);
    let run = byPhase.get(phase);
    if (run === undefined) {
      run = (async () => {
        const native = openNative();
        try {
          await native.prepare();
          if (phase === "compacted") await native.compact(await native.census());
          const reads = recordSql(native.read);
          const client = await routeFixture(reads.read);
          try {
            await runNative(entry, client, phase);
            return { recordings: reads.recordings() };
          } catch (error) {
            return { recordings: reads.recordings(), failure: { error } };
          } finally {
            await client.close();
          }
        } finally {
          native.close();
        }
      })();
      byPhase.set(phase, run);
    }
    return run;
  }
  let evidence: Promise<Evidence> | undefined;
  const saved = () => {
    evidence ??= savedEvidence();
    return evidence;
  };
  const key = (row: Recording) => JSON.stringify([row.fingerprint, row.params]);
  async function savedRun(entries: Scenario[], group: Group, phase: Phase) {
    const reads = recordSql(replaySql((await saved()).groups[group][phase]).read);
    const client = await routeFixture(reads.read);
    try {
      for (const entry of entries) await runNative(entry, client, phase);
    } finally {
      await client.close();
    }
    return reads.recordings();
  }

  test("Skills replacement native records the physical transition", async () => {
    const native = openNative();
    try {
      await native.prepare();
      const retained = await native.census();
      const merge = await native.compact(retained);
      const compacted = await native.census();
      assertPhysical(retained, compacted, merge);
      physical = { merge, retained, compacted };
    } finally {
      native.close();
    }
  });

  for (const group of groups) {
    const members = scenarios.filter((entry) => entry.group === group);
    for (const phase of phases)
      for (const entry of members)
        test(`Skills replacement native, ${group} ${phase}: ${entry.name}`, async () => {
          const { recordings, failure } = await nativeRun(entry, phase);
          if (failure) throw failure.error;
          if (record) return;
          const expected = await savedRun([entry], group, phase);
          expect(recordings.map(key)).toEqual(expected.map(key));
        });

    test(`Skills replacement native, ${group}: the rows ask every recorded request`, async () => {
      const snapshots: Snapshots = { retained: [], compacted: [] };
      if (record) {
        const failures: Error[] = [];
        for (const phase of phases) {
          const answers = new Map<string, Recording>();
          for (const entry of members) {
            try {
              const { recordings, failure } = await nativeRun(entry, phase);
              if (failure) throw failure.error;
              for (const row of recordings) if (!answers.has(key(row))) answers.set(key(row), row);
            } catch (error) {
              failures.push(new Error(`${phase}: ${entry.name}`, { cause: error }));
            }
          }
          snapshots[phase] = Array.from(answers.entries())
            .sort(([a], [b]) => (a < b ? -1 : 1))
            .map(([, row]) => row);
        }
        diagnostic(failures);
      } else {
        const recording = (await saved()).groups[group];
        for (const phase of phases) {
          snapshots[phase] = await savedRun(members, group, phase);
          expect(snapshots[phase].map(key)).toEqual(recording[phase].map(key));
        }
      }
      const afterByKey = new Map(snapshots.compacted.map((row) => [key(row), row.ndjson]));
      const matching = snapshots.retained.filter((row) => afterByKey.has(key(row)));
      expect(matching.length).toBeGreaterThan(0);
      if (group === "calls") {
        const retimed = matching.filter(({ params }) =>
          params.some(([name, value]) => name === "session" && value === "retimed")
        );
        expect(retimed.some((row) => afterByKey.get(key(row)) !== row.ndjson)).toBe(true);
      }
      if (record) recorded.set(group, snapshots);
    });
  }

  test("Skills replacement native: host overlap closes before the second check", async () => {
    const native = openNative();
    try {
      await native.prepare();
      await native.startLoad(host, 10);
      await native.finishLoad(host, 10);
      const client = await routeFixture(native.read);
      try {
        const quiet = skills("quiet", window);
        const before = await native.census();
        expect(
          count(await client.get(quiet.route, quiet.selector), client.generation, 0).session.offered
        ).toEqual([]);
        let during: Census | undefined;
        const guards: { sql: string; params: BoundParameters; rows: string }[] = [];
        client.use(async (sql, params) => {
          if (
            !during &&
            sql.includes("transcripts.tool_calls") &&
            params.some(([name, value]) => name === "session" && value === "quiet")
          ) {
            await native.startLoad(host, 5);
            during = await native.census();
            const rows = await native.read(sql, params);
            await native.finishLoad(host, 5);
            return rows;
          }
          const rows = await native.read(sql, params);
          if (sql.includes("transcripts.load_starts")) guards.push({ sql, params, rows });
          return rows;
        });
        const response = await client.get(quiet.route, quiet.selector);
        assert(during, "The selected call SQL must read between start and load markers");
        expect(during.starts.some(([h, batch]) => h === host && batch === 5)).toBe(true);
        expect(during.loads.some(([h, batch]) => h === host && batch === 5)).toBe(false);
        const final = await native.census();
        expect(final.loads.some(([h, batch]) => h === host && batch === 5)).toBe(true);
        const hostStarts = (snapshot: Census) =>
          snapshot.starts.filter(([h]) => h === host).map(([, b]) => b);
        expect(hostStarts(before)).toEqual([3, 4, 10]);
        expect(hostStarts(final)).toEqual([3, 4, 5, 10]);
        const { receipt, session } = count(
          response,
          client.generation,
          null,
          "skill transcript loading"
        );
        expect(session.offered).toBeNull();
        expect(selectedCoverage(receipt, "skill transcript loading").detail).toMatch(
          /host load in progress/i
        );
        expect(guards).toHaveLength(2);
        const [beforeGuard, afterGuard] = guards;
        assert(beforeGuard && afterGuard, "Missing host load guard reads");
        expect([beforeGuard.sql, beforeGuard.params]).toEqual([afterGuard.sql, afterGuard.params]);
        expect(beforeGuard.rows).not.toBe(afterGuard.rows);
        client.use(native.read);
        expect(
          count(await client.get(quiet.route, quiet.selector), client.generation, 0).session.offered
        ).toEqual([]);
        let readCalls = false;
        client.use(async (sql, params) => {
          assert(
            !sql.includes("transcripts.system_prompts"),
            "Earlier evidence must not query offer captures"
          );
          readCalls ||= sql.includes("transcripts.tool_calls");
          return await native.read(sql, params);
        });
        const earlier = skills("quiet", prior);
        expect(
          count(await client.get(earlier.route, earlier.selector), client.generation, 0).session
            .offered
        ).toBeNull();
        expect(readCalls).toBe(true);
        client.use(native.read);
        for (const [onHost, id] of [
          [openHost, "open-quiet"],
          [markerlessHost, "markerless-quiet"],
        ] as const) {
          await native.finishLoad(onHost, 5);
          const probe = skills(id, { host: onHost, issue: openVisitIssue });
          count(
            await client.get(probe.route, probe.selector),
            client.generation,
            0,
            undefined,
            onHost
          );
        }
        overlapPassed = true;
      } finally {
        await client.close();
      }
    } finally {
      native.close();
    }
  });

  test("Skills pinned coverage: a closed live load does not erase a pinned hold", async () => {
    const native = openNative();
    try {
      await native.prepare();
      await native.finishLoad(openHost, 5);
      const probe = skills("open-quiet", { host: openHost, issue: openVisitIssue });
      const through = to - 60_000;
      const holdDetail = "The fixture import is held.";
      const results = [];
      for (const coverage of [
        { through: to, completeThrough: to, state: "complete", detail: null },
        { through, completeThrough: through, state: "partial", detail: null },
        { through, state: "partial", detail: holdDetail },
      ] as const) {
        const guards: string[] = [];
        const client = await routeFixture(
          async (sql, params) => {
            const rows = await native.read(sql, params);
            if (sql.includes("transcripts.load_starts")) guards.push(rows);
            return rows;
          },
          async () => [{ ...coverage, source: "transcripts", host: openHost }]
        );
        try {
          const body = success(
            await client.get(probe.route, probe.selector),
            client.generation,
            sessionSkillsSchema.parse
          );
          expect(guards).toHaveLength(2);
          const [before, after] = guards;
          assert(before && after, "Expected both live guards to enumerate the selected host");
          expect(JSON.parse(before)).toMatchObject({ host: openHost, open: 0 });
          expect(after).toBe(before);
          const pinned = body.receipt.coverage.find(
            ({ source, host }) => source === "transcripts" && host === openHost
          );
          expect(pinned).toMatchObject({ state: coverage.state, through: date(coverage.through) });
          results.push(body);
        } finally {
          await client.close();
        }
      }
      const [complete, lag, held] = results;
      assert(complete && lag && held);
      for (const control of [complete, lag])
        expect(control.sessions[0]).toMatchObject({ callsObserved: 0, offered: ["open-guide"] });
      expect(held.sessions[0]).toMatchObject({ callsObserved: null, offered: null });
      expect(selectedCoverage(held.receipt, "skill transcript loading", openHost)).toMatchObject({
        state: "unknown",
        detail: expect.stringContaining(holdDetail),
      });
    } finally {
      native.close();
    }
  });

  test("Skills reports an unknown count for a quiet transcript without selected-host coverage", async () => {
    const native = openNative();
    try {
      await native.prepare();
      const probe = skills("quiet", window);
      const coveredHost = {
        source: "transcripts",
        host,
        through: to,
        state: "complete" as const,
        detail: null,
      };
      const snapshot = await native.census();
      expect(snapshot.sessions).toContainEqual(expect.arrayContaining([host, "quiet", 2]));
      expect(snapshot.loads).toContainEqual([host, 2, to + 30 * 60_000 - 1]);
      expect(snapshot.calls.some(([onHost, id]) => onHost === host && id === "quiet")).toBe(false);
      const complete = await routeFixture(native.read, async () => [coveredHost]);
      try {
        count(await complete.get(probe.route, probe.selector), complete.generation, 0);
      } finally {
        await complete.close();
      }
      const uncovered = await routeFixture(native.read, async () => [
        { ...coveredHost, host: cleanHost },
      ]);
      try {
        const body = success(
          await uncovered.get(probe.route, probe.selector),
          uncovered.generation,
          sessionSkillsSchema.parse
        );
        expect(body.receipt.coverage).toContainEqual(
          expect.objectContaining({ source: "transcripts", host, state: "unknown", through: null })
        );
        expect(body.sessions[0].callsObserved).toBeNull();
        expect(selectedCoverage(body.receipt, "skill transcript coverage unknown").state).toBe(
          "unknown"
        );
      } finally {
        await uncovered.close();
      }
    } finally {
      native.close();
    }
  });

  test("Workflow Skills cutoff: unproved visits report incomplete transcript coverage", async () => {
    const native = openNative();
    try {
      await native.prepare();
      const client = await routeFixture(native.read);
      try {
        const request = workflow(emptyVisitIssue);
        const list = async () =>
          success(
            await client.get(request.route, request.selector),
            client.generation,
            workflowSkillSessionsSchema.parse
          );
        const reasons = (receipt: Receipt) =>
          receipt.coverage.filter(({ source }) => source.startsWith("workflow skill sessions "));
        const empty = await list();
        expect(empty.sessions).toEqual([]);
        expect(reasons(empty.receipt)).toEqual([]);

        const mappedId = "workflow-mapped";
        await native.addIssueLink(emptyVisitIssue, mappedId);
        await native.addVisit(emptyVisitIssue, mappedId);
        const mapped = await list();
        expect(mapped.sessions).toEqual([]);
        expect(reasons(mapped.receipt)).toEqual([]);

        const sessionId = "visit-at-observation";
        await native.addTranscript(sessionId, 3);
        await native.addVisit(emptyVisitIssue, sessionId);
        const snapshot = await native.census();
        expect(
          snapshot.sessions
            .filter(([h, id]) => h === host && id === sessionId)
            .map(([, , batch]) => batch)
        ).toEqual([3]);
        expect(snapshot.loads).toContainEqual([host, 3, to + 30 * 60_000]);
        expect(
          snapshot.visits.some(
            ([key, , ids, at]) =>
              key === emptyVisitIssue &&
              Array.isArray(ids) &&
              ids.includes(sessionId) &&
              Number(at) > from &&
              Number(at) < to
          )
        ).toBe(true);
        const unproved = await list();
        for (const direct of [
          skills(sessionId, { issue: emptyVisitIssue, period: "window" }),
          issueChildren(sessionId, { issue: emptyVisitIssue }),
        ]) {
          refusal(await client.get(direct.route, direct.selector), 404, "session_not_in_scope");
        }

        await native.addTranscript(sessionId, 2);
        const proved = await list();
        expect(snapshot.loads).toContainEqual([host, 2, to + 30 * 60_000 - 1]);
        expect(proved.sessions).toEqual([{ host, sessionId, role: "reviewer" }]);
        expect(reasons(proved.receipt)).toEqual([]);

        const missingId = "visit-without-import";
        await native.addVisit(emptyVisitIssue, missingId);
        const physical = await native.census();
        expect(physical.sessions.some(([, id]) => id === missingId)).toBe(false);
        expect(
          physical.visits.some(
            ([key, , ids]) =>
              key === emptyVisitIssue && Array.isArray(ids) && ids.includes(missingId)
          )
        ).toBe(true);
        const rowless = await list();
        expect(rowless.sessions).toEqual(proved.sessions);
        expect(unproved.sessions).toEqual([]);
        expect(unproved.truncated).toBe(false);
        const cutoffNotice = expect.objectContaining({
          source: "workflow skill sessions loading",
          host: null,
          state: "partial",
          detail: expect.stringMatching(/cutoff|before the selected generation/i),
        });
        expect([reasons(unproved.receipt), reasons(rowless.receipt)]).toEqual([
          [cutoffNotice],
          [cutoffNotice],
        ]);
      } finally {
        await client.close();
      }
    } finally {
      native.close();
    }
  });

  test("Workflow Skills reports a committed visit whose transcript start is unknown", async () => {
    const native = openNative();
    try {
      await native.prepare();
      const client = await routeFixture(native.read);
      try {
        const request = workflow(emptyVisitIssue);
        const list = async () =>
          success(
            await client.get(request.route, request.selector),
            client.generation,
            workflowSkillSessionsSchema.parse
          );
        const outside = "visit-ended-before-window";
        await native.addTranscript(outside, 2, { start: null, end: from - 1 });
        await native.addVisit(emptyVisitIssue, outside);
        const outsideList = await list();
        expect(outsideList.sessions).toEqual([]);
        expect(
          outsideList.receipt.coverage.some(({ source }) => source.startsWith("workflow skill "))
        ).toBe(false);

        const unplaced = "visit-start-unknown";
        await native.addTranscript(unplaced, 2, { start: null, end: from + 1 });
        await native.addVisit(emptyVisitIssue, unplaced);
        const snapshot = await native.census();
        expect(snapshot.loads).toContainEqual([host, 2, to + 30 * 60_000 - 1]);
        expect(
          snapshot.sessions
            .filter(([onHost, id]) => onHost === host && id === unplaced)
            .map(([, , batch, , , startedAt]) => [batch, startedAt])
        ).toEqual([[2, null]]);
        const uncertain = await list();
        expect(uncertain.sessions).toEqual([]);
        expect(uncertain.truncated).toBe(false);
        expect(uncertain.receipt.coverage).toContainEqual(
          expect.objectContaining({
            source: "workflow skill sessions loading",
            host: null,
            state: "partial",
            detail: expect.stringMatching(/start|timing/i),
          })
        );
        for (const direct of [
          skills(unplaced, { issue: emptyVisitIssue }),
          issueChildren(unplaced, { issue: emptyVisitIssue }),
        ]) {
          refusal(await client.get(direct.route, direct.selector), 404, "session_not_in_scope");
        }
      } finally {
        await client.close();
      }
    } finally {
      native.close();
    }
  });

  test.each(["open", "closed before recheck", "empty preflight"] as const)(
    "Workflow Skills host discovery: a late visit is covered when its load is %s",
    async (mode) => {
      const native = openNative();
      try {
        await native.prepare();
        const hasPreflight = mode !== "empty preflight";
        if (hasPreflight) await native.addVisit(emptyVisitIssue, "workflow-kept");
        const guards: { hosts: string; rows: { host: string; open: number }[] }[] = [];
        let discovered: string | undefined;
        let during: Census | undefined;
        const newBatch = 8;
        const admitVisit = async () => {
          await native.addVisit(emptyVisitIssue, "clean-root");
          await native.startLoad(cleanHost, newBatch);
        };
        const client = await routeFixture(async (sql, params) => {
          const bindings = Object.fromEntries(params);
          if (sql.includes("events.stage_visits_public") && bindings.limit === undefined) {
            discovered = await native.read(sql, params);
            if (!hasPreflight) await admitVisit();
            return discovered;
          }
          if (sql.includes("transcripts.load_starts")) {
            assert(bindings.hosts, "The guard needs explicit host bindings");
            const rows = await native.read(sql, params);
            guards.push({
              hosts: bindings.hosts,
              rows: rows
                .trim()
                .split("\n")
                .filter(Boolean)
                .map((row) => JSON.parse(row)),
            });
            if (hasPreflight && guards.length === 1) await admitVisit();
            return rows;
          }
          assert(sql.includes("events.stage_visits_public"), "Expected the workflow evidence read");
          assert(discovered !== undefined, "The evidence read must follow discovery");
          during = await native.census();
          const rows = await native.read(sql, params);
          if (mode === "closed before recheck") await native.finishLoad(cleanHost, newBatch);
          return rows;
        });
        try {
          const request = workflow(emptyVisitIssue);
          const result = success(
            await client.get(request.route, request.selector),
            client.generation,
            workflowSkillSessionsSchema.parse
          );
          assert(
            discovered !== undefined && during,
            "The test must observe discovery and evidence"
          );
          expect(discovered).not.toContain(cleanHost);
          if (hasPreflight) expect(discovered).toContain(host);
          expect(during.visits).toContainEqual([
            emptyVisitIssue,
            "step/clean-root",
            ["clean-root"],
            from + 5_000,
          ]);
          expect(during.starts.some(([h, batch]) => h === cleanHost && batch === newBatch)).toBe(
            true
          );
          expect(during.loads.some(([h, batch]) => h === cleanHost && batch === newBatch)).toBe(
            false
          );
          const sessions = [{ host: cleanHost, sessionId: "clean-root", role: "reviewer" }];
          if (hasPreflight) sessions.push({ host, sessionId: "workflow-kept", role: "reviewer" });
          expect(result.sessions).toEqual(sessions);

          if (mode !== "closed before recheck") await native.finishLoad(cleanHost, newBatch);
          client.use(native.read);
          const closed = success(
            await client.get(request.route, request.selector),
            client.generation,
            workflowSkillSessionsSchema.parse
          );
          expect(closed.sessions).toEqual(sessions);
          expect(
            closed.receipt.coverage.some(
              ({ source }) => source === "workflow skill sessions loading"
            )
          ).toBe(false);

          expect(guards).toHaveLength(hasPreflight ? 2 : 1);
          if (hasPreflight) {
            expect(guards[0]?.hosts).toContain(host);
            expect(guards[0]?.hosts).not.toContain(cleanHost);
          }
          const after = requireValue(guards.at(-1), "guard after the workflow evidence read");
          expect(after.hosts).toContain(cleanHost);
          if (hasPreflight) expect(after.hosts).toContain(host);
          expect(after.rows).toContainEqual(
            expect.objectContaining({
              host: cleanHost,
              open: mode === "closed before recheck" ? 0 : 1,
            })
          );
          const reason = selectedCoverage(
            result.receipt,
            "workflow skill sessions loading",
            cleanHost
          );
          expect(reason.state).toBe("partial");
          expect(reason.detail).toMatch(
            mode === "closed before recheck" ? /before/i : /load in progress/i
          );
        } finally {
          await client.close();
        }
      } finally {
        native.close();
      }
    }
  );

  if (record)
    afterAll(async () => {
      if (recorded.size !== groups.length || !physical || !overlapPassed) {
        throw new Error(
          "Recording requires every native replacement group and the host overlap test to pass."
        );
      }
      const temporary = new URL(`${recordingFile.href}.${process.pid}.tmp`);
      await Bun.write(
        temporary,
        `${JSON.stringify({ physical, groups: Object.fromEntries(recorded) }, null, 2)}\n`
      );
      renameSync(temporary, recordingFile);
    });
} else {
  // The replay rows share one parse of the recording and one Timeline fixture. Each scenario row
  // runs one scenario in one phase against its group's snapshot of that phase, and the last row of
  // each group and phase checks that together its rows use every recorded answer. A row first runs
  // any scenario it needs that no row has run yet, so each row also passes or fails alone.
  type Snapshot = {
    replay: { assertUsed(): void };
    queries: Query[];
    read(sql: string, params: BoundParameters): string;
  };
  let evidence: Promise<Evidence> | undefined;
  const saved = () => {
    evidence ??= savedEvidence();
    return evidence;
  };
  const snapshots = new Map<string, Promise<Snapshot>>();
  function snapshot(group: Group, phase: Phase) {
    const key = `${group} ${phase}`;
    let found = snapshots.get(key);
    if (found === undefined) {
      found = saved().then(({ groups: recorded }) => {
        const rows = recorded[group]?.[phase];
        assert(rows, `Missing native recording for ${group}`);
        const replay = replaySql(rows);
        const queries: Query[] = [];
        return {
          replay,
          queries,
          read(sql, params) {
            queries.push({ sql, params });
            return replay.read(sql, params);
          },
        };
      });
      snapshots.set(key, found);
    }
    return found;
  }
  let fixture: Promise<RouteFixture> | undefined;
  const sharedFixture = () => {
    fixture ??= routeFixture(() => {
      throw new Error("No recorded snapshot is selected");
    });
    return fixture;
  };
  // One row at a time reads through the shared fixture, even after a row times out.
  let queue: Promise<unknown> = Promise.resolve();
  function exclusive<T>(work: () => Promise<T>) {
    const run = queue.then(work);
    queue = run.catch(() => undefined);
    return run;
  }
  const runs = new Map<Scenario, Map<Phase, Promise<void>>>();
  function ran(entry: Scenario, phase: Phase) {
    const byPhase = runs.get(entry) ?? new Map<Phase, Promise<void>>();
    runs.set(entry, byPhase);
    let run = byPhase.get(phase);
    if (run === undefined) {
      run = exclusive(async () => {
        assert(
          !record,
          "Recording requires ACTIVITY_SKILLS_CLICKHOUSE and bun test --timeout=60000"
        );
        const [client, { read }] = await Promise.all([
          sharedFixture(),
          snapshot(entry.group, phase),
        ]);
        client.use(read);
        await entry.run(client, phase, { sendAll: true });
      });
      byPhase.set(phase, run);
    }
    return run;
  }
  // A scenario that fails fails its own row; a later row counts only the answers it read.
  async function ranAll(group: Group, phase: Phase) {
    for (const entry of scenarios.filter((member) => member.group === group))
      await ran(entry, phase).catch(() => undefined);
    return snapshot(group, phase);
  }
  afterAll(async () => {
    await queue;
    await fixture?.then(
      (client) => client.close(),
      () => undefined
    );
  });

  test("Skills replacement replay records the physical transition", async () => {
    const { physical } = await saved();
    assertPhysical(physical.retained, physical.compacted, physical.merge);
  });
  for (const group of groups) {
    for (const phase of phases) {
      for (const entry of scenarios.filter((member) => member.group === group))
        test(`Skills replacement replay, ${group} ${phase}: ${entry.name}`, () =>
          ran(entry, phase));
      test(`Skills replacement replay, ${group} ${phase}: the rows use every recorded answer`, async () => {
        (await ranAll(group, phase)).replay.assertUsed();
      });
    }
  }

  test("Skills replacement replay rejects missing, unused, duplicate and changed bindings", async () => {
    const { queries } = await ranAll("calls", "retained");
    const { retained } = (await saved()).groups.calls;
    const replay = replaySql(retained);
    for (const { sql, params } of queries) replay.read(sql, params);
    const first = queries.find(({ params }) => params.length >= 2);
    const [recording] = retained;
    assert(
      first && recording && retained.length > 1,
      "The replay needs multiple actual queries and bound values"
    );
    expect(replay.read(first.sql, [...first.params].reverse())).toBeDefined();
    expect(() => replay.read(`${first.sql} `, first.params)).toThrow("Unrecorded SQL request");
    expect(() =>
      replay.read(
        first.sql,
        first.params.map(([name, value], i) => [name, i ? value : `${value}-changed`])
      )
    ).toThrow("Unrecorded SQL request");
    expect(() => replaySql([...retained, recording])).toThrow("Duplicate recorded SQL request");
    replay.assertUsed();
    const extra = replaySql([...retained, { ...recording, fingerprint: "0".repeat(64) }]);
    for (const { sql, params } of queries) extra.read(sql, params);
    expect(() => extra.assertUsed()).toThrow("Some SQL recordings were not used");
    const missing = replaySql(retained.filter((row) => row !== recording));
    const matched = queries.find(({ sql, params }) => {
      try {
        missing.read(sql, params);
        return false;
      } catch {
        return true;
      }
    });
    assert(matched, "The removed fingerprint must correspond to a real recorded request");
    expect(() => missing.read(matched.sql, matched.params)).toThrow("Unrecorded SQL request");
  });

  test("Skills replacement replay rejects swapped snapshots at the retimed call assertion", async () => {
    const { retained, compacted } = (await saved()).groups.calls;
    const probe = skills("retimed", window);
    const client = await sharedFixture();
    for (const [rows, expected] of [
      [compacted, 2],
      [retained, null],
    ] as const) {
      const result = await exclusive(() => {
        client.use(replaySql(rows).read);
        return client.get(probe.route, probe.selector);
      });
      expect(result.status).toBe(200);
      expect(() =>
        count(result, client.generation, expected, expected === null ? replaced : undefined)
      ).toThrow(/call count at/);
    }
  });
}

// A client that refuses every request shows how far a scenario goes after a failed request.
function refusing(refused: Error[]): Client {
  return {
    generation: "refusing",
    async get(route) {
      const error = new Error(`request ${refused.length + 1} to ${route} refused`);
      refused.push(error);
      throw error;
    },
  };
}

test("Skills replacement native path stops each scenario at its first failed request", async () => {
  const refused: Error[] = [];
  const entries = scenarios.filter(({ group }) => group === "calls");
  const errors: unknown[] = [];
  for (const entry of entries)
    errors.push(await runNative(entry, refusing(refused), "retained").catch((error) => error));
  expect(refused).toHaveLength(entries.length);
  for (const [index, error] of errors.entries()) expect(error).toBe(refused[index]);
});

test("Skills replacement scenario with send-all sends every request and names each failure", async () => {
  const refused: Error[] = [];
  const entry = requireValue(scenarios[0], "first scenario");
  const error = await entry.run(refusing(refused), "retained", { sendAll: true }).catch((e) => e);
  expect(refused.length).toBeGreaterThan(1);
  expect(error.message.split("\n")).toEqual([
    `${refused.length} of ${refused.length} requests failed:`,
    ...refused.map(({ message }) => expect.stringContaining(message)),
  ]);
  expect(error.cause).toBeInstanceOf(AggregateError);
  expect(error.cause.errors).toHaveLength(refused.length);
  for (const [index, inner] of error.cause.errors.entries()) expect(inner).toBe(refused[index]);
});

// A client whose every request meets an unexpected exception (a TypeError in the client's code).
function broken(thrown: unknown[]): Client {
  return {
    generation: "broken",
    async get() {
      try {
        // A real TypeError: reading a field of the null that JSON.parse returns.
        return JSON.parse("null").response;
      } catch (error) {
        thrown.push(error);
        throw error;
      }
    },
  };
}

test("Skills replacement scenario with send-all shows where each unexpected exception was thrown", async () => {
  const thrown: unknown[] = [];
  const entry = requireValue(scenarios[0], "first scenario");
  const error = await entry.run(broken(thrown), "retained", { sendAll: true }).catch((e) => e);
  expect(thrown.length).toBeGreaterThan(1);
  const lines = error.message.split("\n").slice(1);
  expect(lines).toHaveLength(thrown.length);
  for (const [index, inner] of thrown.entries()) {
    expect(inner).toBeInstanceOf(TypeError);
    const stack = (inner as Error).stack ?? "";
    const frame = requireValue(
      stack.split("\n").find((line) => /^\s+at /.test(line)),
      "first frame"
    ).trim();
    expect(frame).toContain("skills-replacement.test.ts:");
    expect(lines[index]).toContain("TypeError: ");
    expect(lines[index]).toContain(frame);
  }
});

// A client whose every answer body is not JSON: JSON.parse throws a SyntaxError whose first stack
// frame is the built-in's, with no file position.
function notJson(thrown: unknown[]): Client {
  return {
    generation: "not-json",
    async get() {
      try {
        return JSON.parse("<html>busy</html>");
      } catch (error) {
        thrown.push(error);
        throw error;
      }
    },
  };
}

test("Skills replacement scenario with send-all shows where its code called a built-in that threw", async () => {
  const thrown: unknown[] = [];
  const entry = requireValue(scenarios[0], "first scenario");
  const error = await entry.run(notJson(thrown), "retained", { sendAll: true }).catch((e) => e);
  expect(thrown.length).toBeGreaterThan(1);
  const lines = error.message.split("\n").slice(1);
  expect(lines).toHaveLength(thrown.length);
  for (const [index, inner] of thrown.entries()) {
    expect(inner).toBeInstanceOf(SyntaxError);
    const frames = ((inner as Error).stack ?? "")
      .split("\n")
      .filter((line) => /^\s+at /.test(line));
    expect(frames[0]).not.toMatch(/:\d+:\d+\)?$/);
    const frame = requireValue(
      frames.find((line) => /:\d+:\d+\)?$/.test(line)),
      "file frame"
    ).trim();
    expect(frame).toContain("skills-replacement.test.ts:");
    expect(lines[index]).toContain("SyntaxError: ");
    expect(lines[index]).toContain(`(${frame})`);
  }
});
