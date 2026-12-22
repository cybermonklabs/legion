import { afterEach, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import {
  type CauseFacts,
  checkCauseRecord,
  type Offence,
} from "../../scripts/inbox-open-cause-check";
import { type Run, readRun } from "../../scripts/inbox-open-causes";

const made: string[] = [];

afterEach(() => {
  for (const directory of made.splice(0)) rmSync(directory, { recursive: true, force: true });
});

const BASE = "67cc136db84bf77fe1e1577adc0273cac818b0f9";
const CANDIDATE = "d2cef9db9d36f35273eef81a775f5257b10f3131";
const BASE_GATE = "20261217T080612Z-67cc136db84b-a7c2";
const CANDIDATE_GATE = "20261217T080535Z-d2cef9db9d36-5993";
const BASE_PROFILE = "20261217T092047Z-67cc136db84b-ba7a";
const CANDIDATE_PROFILE = "20261217T092008Z-d2cef9db9d36-9d94";

/** What the copied record answers to of its issue, which the check takes as inputs. */
const FACTS: CauseFacts = {
  configuredLoginMarks: 5,
  deferredIssue: "LINUX-2465",
  historicalMarks: 10,
  partSumToleranceMs: 150,
};
const FACT_ARGUMENTS = [
  "--historical-marks",
  "10",
  "--configured-login-marks",
  "5",
  "--part-sum-tolerance-ms",
  "150",
  "--deferred-issue",
  "LINUX-2465",
];

/** A judged cell's percentiles as the judge writes them: `p90Range` holds the 90th percentile with
 *  each open of unknown time taken as 0 and as over the bound. */
interface CellFigures {
  readonly p50: number;
  readonly p90: number | string;
  readonly p90Range?: readonly (number | string)[];
}

interface Press {
  readonly index: number;
  readonly report: Record<string, unknown>;
  readonly record: Record<string, unknown>;
  readonly access?: string;
}

function directory(
  placement: { side: string; builtCommit: string; runId: string },
  mode: "gate" | "profile",
  report: Record<string, unknown>,
  presses: readonly Press[]
): string {
  const root = mkdtempSync(join(tmpdir(), "inbox-open-cause-check-"));
  made.push(root);
  writeFileSync(join(root, "run.json"), JSON.stringify({ mode, placement }));
  writeFileSync(join(root, "report.json"), JSON.stringify(report));
  writeFileSync(
    join(root, "server.log"),
    `${presses.flatMap((press) => (press.access === undefined ? [] : [press.access])).join("\n")}\n`
  );
  mkdirSync(join(root, "desktop", "spec-comment"), { recursive: true });
  for (const press of presses) {
    writeFileSync(
      join(root, "desktop", "spec-comment", `first-${press.index}.json`),
      JSON.stringify(press.record)
    );
  }
  return root;
}

const cellOf = { kind: "spec-comment", layout: "desktop", sequence: "first" } as const;

/** Copies of desktop spec-comment first presses 1 to 3 of the base gate run of record. */
function baseGate(outcomes: readonly string[] = ["completed", "completed", "completed"]): string {
  const presses = [
    { at: 4025, end: 4698, ms: 799, bytes: 50713380, start: 4557.699999999255 },
    {
      at: 5106.5999999996275,
      bytes: 50714007,
      end: 5652.300000000745,
      ms: 677.4000000003725,
      start: 5556.300000000745,
    },
    { at: 4033, bytes: 50714635, end: 4620.5, ms: 719, start: 4473.5 },
  ].map(
    (press, at): Press => ({
      index: at + 1,
      record: {
        inputAt: press.at,
        mark: {
          context: {
            render_source: "frame_bound",
            request_route: "/api/v1/issues/{key}/comments",
          },
        },
        resources: [
          {
            decodedBodySize: press.bytes,
            name: "http://127.0.0.1:42811/api/v1/issues/PRESS-1/comments",
            responseEnd: press.end,
            startTime: press.start,
          },
        ],
      },
      report: {
        ...cellOf,
        index: at + 1,
        ms: outcomes[at] === "bound" ? "over the bound" : press.ms,
        noFigure: null,
        outcome: outcomes[at],
      },
    })
  );
  return gateDirectory({ builtCommit: BASE, runId: BASE_GATE, side: "base" }, presses, {
    p50: 915.3999999985099,
    p90: 1078.5,
    p90Range: [1078.5, 1078.5],
  });
}

/** Copies of desktop spec-comment first presses 1 to 3 of the candidate gate run of record. */
function candidateGate(
  outcomes: readonly string[] = ["completed", "completed", "completed"],
  figures: Omit<CellFigures, "p50"> = { p90: 76.5, p90Range: [76.5, 76.5] }
): string {
  const presses = [
    {
      at: 3999.300000000745,
      bytes: 7447,
      end: 4028.9000000003725,
      ms: 72.59999999962747,
      start: 4010,
      startMs: 9.5,
    },
    {
      at: 4020,
      bytes: 7502,
      end: 4034,
      ms: 68,
      start: 4028.699999999255,
      startMs: 7.699999999254942,
    },
    {
      at: 4044.4000000003725,
      bytes: 7447,
      end: 4057.300000000745,
      ms: 67.5,
      start: 4053.4000000003725,
      startMs: 7.900000000372529,
    },
  ].map(
    (press, at): Press => ({
      index: at + 1,
      record: {
        inputAt: press.at,
        mark: {
          context: {
            render_source: "element",
            request_route: "/api/v1/comments/{id}",
            request_start_ms: press.startMs,
          },
        },
        resources: [
          {
            decodedBodySize: press.bytes,
            name: `http://127.0.0.1:36907/api/v1/comments/c${at}`,
            responseEnd: press.end,
            startTime: press.start,
          },
        ],
      },
      report: {
        ...cellOf,
        index: at + 1,
        ms: outcomes[at] === "bound" ? "over the bound" : press.ms,
        noFigure: null,
        outcome: outcomes[at],
      },
    })
  );
  return gateDirectory(
    { builtCommit: CANDIDATE, runId: CANDIDATE_GATE, side: "candidate" },
    presses,
    { p50: 69.90000000037253, ...figures }
  );
}

function gateDirectory(
  placement: { side: string; builtCommit: string; runId: string },
  presses: readonly Press[],
  figures: CellFigures
): string {
  return directory(
    placement,
    "gate",
    {
      presses: presses.map((press) => press.report),
      sequences: [{ ...cellOf, ...figures, counts: {}, gates: {} }],
    },
    presses
  );
}

function accessLine(
  time: string,
  route: string,
  path: string,
  index: number,
  line: { elapsed: number; wait: number; requestId: string }
): string {
  return `time=${time} level=INFO msg="dispatch: request" method=GET route=${route} path=${path} caller_kind=user user_agent=inbox-open-press/desktop/spec-comment/first/${index} status=200 elapsed_ms=${line.elapsed} db_wait_ms=${line.wait} request_id=${line.requestId}`;
}

interface ProfiledPress {
  readonly parts: Record<string, number>;
  readonly at: number;
  readonly clicked: number;
  readonly path: string;
  readonly start: number;
  readonly end: number;
  readonly decoded: number;
  readonly wire: number;
  readonly requestId: string;
  readonly time: string;
  readonly elapsed: number;
  readonly wait: number;
}

function profileDirectory(
  placement: { side: string; builtCommit: string; runId: string },
  route: string,
  presses: readonly ProfiledPress[]
): string {
  const stored = presses.map((press, at): Press => {
    const url = `http://127.0.0.1:42811${press.path}`;
    return {
      access: accessLine(press.time, route, press.path, at + 1, press),
      index: at + 1,
      record: {
        clickedAt: press.clicked,
        inputAt: press.at,
        prePress: [],
        resources: [
          {
            decodedBodySize: press.decoded,
            encodedBodySize: press.wire,
            name: url,
            responseEnd: press.end,
            startTime: press.start,
          },
        ],
        responses: [{ timingId: press.requestId, url }],
        userAgent: `inbox-open-press/desktop/spec-comment/first/${at + 1}`,
      },
      report: {
        ...cellOf,
        ...press.parts,
        answeredBytes: press.decoded,
        index: at + 1,
        ownRead: press.path,
        reads: [],
      },
    };
  });
  return directory(
    placement,
    "profile",
    { attribution: stored.map((press) => press.report), presses: [] },
    stored
  );
}

/** Copies of desktop spec-comment first presses 1 to 3 of the base profile run of record. */
function baseProfile(): string {
  const path = "/api/v1/issues/PRESS-1/comments";
  return profileDirectory(
    { builtCommit: BASE, runId: BASE_PROFILE, side: "base" },
    "/api/v1/issues/{key}/comments",
    [
      {
        at: 4053.599999997765,
        clicked: 1797499561892,
        decoded: 50703969,
        elapsed: 13,
        end: 4675.199999999255,
        parts: {
          beforeRequestMs: 490.30000000074506,
          bodyReadMs: 131.30000000074506,
          dbCalls: 7,
          dbMs: 4,
          drawMs: 38.5,
          nativeMs: 750.4000000022352,
          networkMs: -1.1000000014901161,
          parseMs: 53,
          pressMs: 742.3000000007451,
          requestMs: 11.899999998509884,
          serverMs: 13,
          transferMs: 119.40000000223517,
        },
        path,
        requestId: "24b722a4-0d21-4136-9000-fc6be043ba90",
        start: 4543.89999999851,
        time: "2026-12-17T09:26:02.425Z",
        wait: 0,
        wire: 9817848,
      },
      {
        at: 4104.89999999851,
        clicked: 1797499577364,
        decoded: 50704597,
        elapsed: 10,
        end: 4694.89999999851,
        parts: {
          beforeRequestMs: 476.30000000074506,
          bodyReadMs: 117.29999999701977,
          dbCalls: 8,
          dbMs: 2,
          drawMs: 43.80000000074506,
          nativeMs: 715.1000000014901,
          networkMs: 0.09999999776482582,
          parseMs: 57.30000000074506,
          pressMs: 716,
          requestMs: 10.099999997764826,
          serverMs: 10,
          transferMs: 103.60000000149012,
        },
        path,
        requestId: "95148229-347c-4703-8204-94ba34be0e0f",
        start: 4581.199999999255,
        time: "2026-12-17T09:26:17.891Z",
        wait: 0,
        wire: 9817899,
      },
      {
        at: 4082.39999999851,
        clicked: 1797499586744,
        decoded: 50705225,
        elapsed: 10,
        end: 4590.29999999702,
        parts: {
          beforeRequestMs: 405.8999999985099,
          bodyReadMs: 116.90000000223517,
          dbCalls: 7,
          dbMs: 1,
          drawMs: 32.099999997764826,
          nativeMs: 621.6000000014901,
          networkMs: -0.3999999985098839,
          parseMs: 45.5,
          pressMs: 625.3999999985099,
          requestMs: 9.600000001490116,
          serverMs: 10,
          transferMs: 92.39999999850988,
        },
        path,
        requestId: "95f6e1b9-12be-4125-9790-6a27fa58e015",
        start: 4488.29999999702,
        time: "2026-12-17T09:26:27.185Z",
        wait: 0,
        wire: 9817950,
      },
    ]
  );
}

/** Copies of desktop spec-comment first presses 1 to 3 of the candidate profile run of record;
 *  `drawCut` takes that much from the first press's draw, as a stored profile mutation. */
function candidateProfile(drawCut = 0): string {
  return profileDirectory(
    { builtCommit: CANDIDATE, runId: CANDIDATE_PROFILE, side: "candidate" },
    "/api/v1/comments/{id}",
    [
      {
        at: 4202.5,
        clicked: 1797499568939,
        decoded: 7448,
        elapsed: 22,
        end: 4238.5,
        parts: {
          beforeRequestMs: 10.800000000745058,
          bodyReadMs: 14.599999997764826,
          dbCalls: 11,
          dbMs: 8,
          drawMs: 33.900000002235174 - drawCut,
          nativeMs: 97.5,
          networkMs: 2.699999999254942,
          parseMs: 0,
          pressMs: 98.5,
          requestMs: 24.699999999254942,
          serverMs: 22,
          transferMs: 0.5,
        },
        path: "/api/v1/comments/ce551826-b823-464b-a880-7ea31361dd55",
        requestId: "229a8965-271f-429e-8207-3a9185775088",
        start: 4213.300000000745,
        time: "2026-12-17T09:26:09.011Z",
        wait: 3,
        wire: 2175,
      },
      {
        at: 4218.29999999702,
        clicked: 1797499574790,
        decoded: 7502,
        elapsed: 12,
        end: 4243.699999999255,
        parts: {
          beforeRequestMs: 10.5,
          bodyReadMs: 12.300000000745058,
          dbCalls: 11,
          dbMs: 2,
          drawMs: 29.599999997764826,
          nativeMs: 89.70000000298023,
          networkMs: 2.300000000745058,
          parseMs: 0.10000000149011612,
          pressMs: 90.30000000074506,
          requestMs: 14.300000000745058,
          serverMs: 12,
          transferMs: 0.6000000014901161,
        },
        path: "/api/v1/comments/35e308e2-6a2c-486f-bf4b-2f58bcd10d8d",
        requestId: "e31aa7a8-1b30-4198-835c-e2fdf2b0dfb0",
        start: 4228.79999999702,
        time: "2026-12-17T09:26:14.850Z",
        wait: 0,
        wire: 2253,
      },
      {
        at: 4222,
        clicked: 1797499580633,
        decoded: 7448,
        elapsed: 1,
        end: 4237.599999997765,
        parts: {
          beforeRequestMs: 11.399999998509884,
          bodyReadMs: 11.600000001490116,
          dbCalls: 7,
          dbMs: 1,
          drawMs: 32.69999999925494,
          nativeMs: 90,
          networkMs: 2.800000000745058,
          parseMs: 0.09999999776482582,
          pressMs: 91.59999999776483,
          requestMs: 3.800000000745058,
          serverMs: 1,
          transferMs: 0.3999999985098839,
        },
        path: "/api/v1/comments/ce551826-b823-464b-a880-7ea31361dd55",
        requestId: "05c75399-ef55-405f-b3ca-e5a76f804a5d",
        start: 4233.39999999851,
        time: "2026-12-17T09:26:20.690Z",
        wait: 0,
        wire: 2175,
      },
    ]
  );
}

const BASE_PARTS = `\`profile ${BASE_PROFILE} desktop spec-comment first parts = before 476, request 10, transfer 104, body-read 117, parse 53, draw 39\``;
const CANDIDATE_PARTS = `\`profile ${CANDIDATE_PROFILE} desktop spec-comment first parts = before 11, request 14, transfer 1, body-read 12, parse 0, draw 33\``;
const GATE_HEADER =
  "| Layout | Kind | n | At bound | No figure | Reads | Two reads | Before read | Read | Decoded bytes | Read to mark | Mark | Source |";
const ESTIMATES_HEADER =
  "| Layout | Kind | Estimates | Supported | Unknown | Missing | Invalid | Unsupported | Missing observations | Unsupported estimates |";
const PARTS_HEADER =
  "| Layout | Kind | n | Press | Native (n) | Own read | Before | Request | Server | DB | DB calls | DB wait | Network | Transfer | Body read | Parse | Draw | Decoded bytes | Wire bytes |";
const rule = (columns: number) => `|${" --- |".repeat(columns)}`;

/** A cause record of the shape the corrected record has, over the copied runs, with the figures
 *  worked out by hand from the copies. */
const RECORD = [
  "# c-causes over the copied runs",
  "",
  "## Tables",
  "",
  "### base at `67cc136db84b`, first presses",
  "",
  `Runs: \`${BASE_GATE}\`.`,
  "",
  GATE_HEADER,
  rule(13),
  "| desktop | spec-comment | 3 | 0 | 0 | 3 | 0 | 450 | 140 | 50714007 | 132 | 719 | frame_bound |",
  "",
  "### candidate at `d2cef9db9d36`, first presses",
  "",
  `Runs: \`${CANDIDATE_GATE}\`.`,
  "",
  GATE_HEADER,
  rule(13),
  "| desktop | spec-comment | 3 | 0 | 0 | 3 | 0 | 9 | 5 | 7447 | 54 | 68 | element |",
  "",
  "### base at `67cc136db84b`, frame estimates by support, first presses",
  "",
  `Runs: \`${BASE_GATE}\`.`,
  "",
  ESTIMATES_HEADER,
  rule(10),
  "| desktop | spec-comment | 3 | 0 | 0 | 3 | 0 | 0 | 3 | 0 |",
  "",
  "### base at `67cc136db84b`, profile parts, first presses",
  "",
  `Runs: \`${BASE_PROFILE}\`.`,
  "",
  PARTS_HEADER,
  rule(19),
  "| desktop | spec-comment | 3 | 716 | 715 (3) | `/api/v1/issues/{key}/comments` | 476 | 10 | 10 | 2 | 7 | 0 | 0 | 104 | 117 | 53 | 39 | 50704597 | 9817899 |",
  "",
  "### candidate at `d2cef9db9d36`, profile parts, first presses",
  "",
  `Runs: \`${CANDIDATE_PROFILE}\`.`,
  "",
  PARTS_HEADER,
  rule(19),
  "| desktop | spec-comment | 3 | 92 | 90 (3) | `/api/v1/comments/{id}` | 11 | 14 | 12 | 2 | 11 | 0 | 3 | 1 | 12 | 0 | 33 | 7448 | 2175 |",
  "",
  "## Causes",
  "",
  "| Id | Cause | Evidence (base) | Repair | Evidence (candidate) |",
  "| --- | --- | --- | --- | --- |",
  `| 188 | 200 ms settle timer before an anchored thread draws | before read \`gate base desktop spec-comment first before-read = 450\` ms; ${BASE_PARTS} | Repaired: the early stage draws the thread from its own read (\`250cbfcd\`) | first p90 \`gate candidate desktop spec-comment first p90 = 76.5\` ms; ${CANDIDATE_PARTS} |`,
  `| 191 | Answered ask's thread waits on the ask read | handler \`profile ${BASE_PROFILE} desktop spec-comment first server = 10\` ms; ${BASE_PARTS} | LINUX-2465: the ask read's server time is its R2 (dispatch://LINUX-2465/comment/4b87411d-d5e3-4086-8239-b58606d31a6a) | ${CANDIDATE_PARTS} |`,
  `| 209b | Request database time stalled on a node disk several Jobs share | ${BASE_PARTS} | R2: Shared node disk | ${CANDIDATE_PARTS} |`,
  `| 215 | A press whose ask a batched read held waited on that batch | ${BASE_PARTS} | Repaired: the press sends the row's own timed read (\`adf14ed2\`) | ${CANDIDATE_PARTS} |`,
  "",
  "## Diagnostic notes",
  "",
  "### Note 192: Agent thread read",
  "",
  "No over-target step names the agent read.",
  "",
  "## Over-target steps",
  "",
  "| Step | Run | Cell | p90 | Cause |",
  "| --- | --- | --- | --- | --- |",
  "| a8ec3ba9 | `20261215T164722Z-a8ec3ba9ee63-e2fd` | phone decision first | 208 | R2: Node contention outside the Job |",
  "| 08be8b34 | `20261215T053152Z-08be8b340883-1e29` | desktop answered-ask first | 775 | row 209b |",
  "",
  "## Bound runs",
  "",
  "### Historical",
  "",
  "LINUX-2409's record counts 10 all-people over-bound marks of 2026-12-11 and 12.",
  "",
  "| Mark | At | Class | Evidence | Reason | Telemetry |",
  "| --- | --- | --- | --- | --- | --- |",
  "| H1 | 2026-12-11T05:07:06.317Z | late content | the stored mark of 2026-12-11T05:07:06.317Z, `request_pending` on `/api/v1/issues/{key}/comments` | - | - |",
  "| H2 | 2026-12-11T05:13:55.933Z | unknown | the stored mark of 2026-12-11T05:13:55.933Z, with no request field | the mark names no read, row or document read | the bound mark's `request_route` and `request_pending` |",
  "| H3 | 2026-12-11T05:42:27.185Z | unknown | the stored mark of 2026-12-11T05:42:27.185Z, with no request field | the mark names no read, row or document read | the bound mark's `request_route` and `request_pending` |",
  "| H4 | 2026-12-11T06:10:00.058Z | unknown | the stored mark of 2026-12-11T06:10:00.058Z, with no request field | the mark names no read, row or document read | the bound mark's `request_route` and `request_pending` |",
  "| H5 | 2026-12-11T16:01:36.646Z | unknown | the stored mark of 2026-12-11T16:01:36.646Z, with no request field | the mark names no read, row or document read | the bound mark's `request_route` and `request_pending` |",
  "| H6 | 2026-12-11T16:23:12.622Z | unknown | the ask read of 14,157 ms in the browser, request-log line `00000000-0000-4000-8000-0000000000a6` with a 69 ms handler | the 13 s between the browser's start and the handler is unattributed | `request_start_ms` (`c2e6ac5f`) |",
  "| H7 | 2026-12-12T21:45:59.118Z | unknown | the comment list read, request-log line `00000000-0000-4000-8000-0000000000a7`, a 304 | a mark names no row and no document read | `missed_paint` (`ae8deb8c`) |",
  "| H8 | 2026-12-12T22:32:02.169Z | unknown | the stored mark of 2026-12-12T22:32:02.169Z, with no request field | the mark names no read, row or document read | the bound mark's `request_route` and `request_pending` |",
  "| H9 | 2026-12-12T22:46:31.344Z | unknown | the stored mark of 2026-12-12T22:46:31.344Z, with no request field | the mark names no read, row or document read | the bound mark's `request_route` and `request_pending` |",
  "| H10 | 2026-12-12T22:49:52.430Z | unknown | the stored mark of 2026-12-12T22:49:52.430Z, with no request field | the mark names no read, row or document read | the bound mark's `request_route` and `request_pending` |",
  "",
  "### Candidate lab bound runs",
  "",
  "| Run | Press | Class | Cause |",
  "| --- | --- | --- | --- |",
  "",
  "## R2 records",
  "",
  "### R2: Node contention outside the Job",
  "",
  "- **Owner:** the build cluster.",
  "- **Why it cannot be changed here:** the node's other tenants run outside the Job's cgroup.",
  "- **Stance against R1's exclusions:** not a browser measurement limitation; it claims no p90 alternative.",
  "",
  "### R2: Shared node disk",
  "",
  "- **Owner:** the build cluster.",
  "- **Why it cannot be changed here:** the node's disk is shared by every pod on the node.",
  "- **Stance against R1's exclusions:** not a browser measurement limitation; it claims no p90 alternative.",
  "",
].join("\n");

function copiedRuns(
  gates: { base?: string; candidate?: string } = {},
  profiles: { candidate?: string } = {}
): Run[] {
  return [
    gates.base ?? baseGate(),
    gates.candidate ?? candidateGate(),
    baseProfile(),
    profiles.candidate ?? candidateProfile(),
  ].map(readRun);
}

/** `record` with its one `from` changed to `to`. */
function changed(record: string, from: string, to: string): string {
  const at = record.indexOf(from);
  if (at === -1 || record.indexOf(from, at + 1) !== -1) {
    throw new Error(`the record holds \`${from}\` ${at === -1 ? "nowhere" : "more than once"}`);
  }
  return record.slice(0, at) + to + record.slice(at + from.length);
}

const ruleAndPlace = (offences: readonly Offence[]): readonly { rule: string; where: string }[] =>
  offences.map(({ rule, where }) => ({ rule, where }));

test("the corrected record's form over copies of the runs of record has no offence", () => {
  expect(checkCauseRecord(RECORD, copiedRuns(), FACTS)).toEqual([]);
});

const row188 = RECORD.split("\n").find((line) => line.startsWith("| 188 |")) ?? "";
const row191 = RECORD.split("\n").find((line) => line.startsWith("| 191 |")) ?? "";
const historical = (mark: string) =>
  RECORD.split("\n").find((line) => line.startsWith(`| ${mark} |`)) ?? "";

test.each([
  {
    form: "(a) row 188 puts the document wait to the database",
    record: changed(
      RECORD,
      row188,
      row188.replace("parts = before 476, request 10,", "parts = before 276, db 200, request 10,")
    ),
    want: [
      {
        rule: "figure",
        where: `\`profile ${BASE_PROFILE} desktop spec-comment first parts = before 276, db 200, request 10, transfer 104, body-read 117, parse 53, draw 39\``,
      },
    ],
  },
  {
    form: "(b) the anchored row with its settle-bearing part removed",
    record: changed(RECORD, row188, row188.replace("parts = before 476, ", "parts = ")),
    want: [{ rule: "parts", where: "row 188" }],
  },
  {
    form: "(c) a browser cause cites only handler ms",
    record: changed(
      RECORD,
      row188,
      `| 188 | 200 ms settle timer before an anchored thread draws | handler \`profile ${BASE_PROFILE} desktop spec-comment first server = 10\` ms | Repaired: the early stage draws the thread from its own read (\`250cbfcd\`) | handler \`profile ${CANDIDATE_PROFILE} desktop spec-comment first server = 12\` ms |`
    ),
    want: [
      { rule: "parts", where: "row 188" },
      { rule: "parts", where: "row 188" },
      { rule: "handler-only", where: "row 188" },
    ],
  },
  {
    form: "(d) a historical unknown gains a CPU figure",
    record: changed(
      RECORD,
      historical("H2"),
      historical("H2").replace(
        "the mark names no read, row or document read",
        "the click handler's 40 ms of CPU"
      )
    ),
    want: [{ rule: "historical", where: "historical mark H2" }],
  },
  {
    form: "(e) row 215's repair emptied",
    record: changed(RECORD, "Repaired: the press sends the row's own timed read (`adf14ed2`)", " "),
    want: [{ rule: "disposition", where: "row 215" }],
  },
  {
    form: "(e) row 215's repair given as none in the product",
    record: changed(
      RECORD,
      "Repaired: the press sends the row's own timed read (`adf14ed2`)",
      "None in the product"
    ),
    want: [{ rule: "disposition", where: "row 215" }],
  },
  {
    form: "(f) the Owner line deleted from an R2 record",
    record: changed(
      RECORD,
      "- **Owner:** the build cluster.\n- **Why it cannot be changed here:** the node's disk",
      "- **Why it cannot be changed here:** the node's disk"
    ),
    want: [{ rule: "r2", where: "R2 record Shared node disk" }],
  },
  {
    form: "(f) the Why line deleted from an R2 record",
    record: changed(
      RECORD,
      "- **Why it cannot be changed here:** the node's other tenants run outside the Job's cgroup.\n",
      ""
    ),
    want: [{ rule: "r2", where: "R2 record Node contention outside the Job" }],
  },
  {
    form: "(g) a browser measurement limitation written as an evidenced unchangeable cause",
    record: `${RECORD}\n### R2: A report Chromium holds past the wait\n\n- **Owner:** Chromium.\n- **Why it cannot be changed here:** Chromium runs Element Timing report callbacks only on successful presentations.\n- **Stance against R1's exclusions:** none stated.\n`,
    want: [{ rule: "r2", where: "- **Owner:** Chromium." }],
  },
  {
    form: "(h) one historical bound item dropped",
    record: changed(RECORD, `${historical("H10")}\n`, ""),
    want: [{ rule: "historical", where: "historical bound marks" }],
  },
  {
    form: "(i) the configured login's count in place of the all-people count",
    record: changed(
      changed(
        changed(
          changed(
            changed(
              changed(RECORD, "counts 10 all-people", "counts 5 all-people"),
              `${historical("H4")}\n`,
              ""
            ),
            `${historical("H6")}\n`,
            ""
          ),
          `${historical("H8")}\n`,
          ""
        ),
        `${historical("H9")}\n`,
        ""
      ),
      `${historical("H10")}\n`,
      ""
    ),
    want: [{ rule: "historical", where: "historical bound marks" }],
  },
  {
    form: "(k) one historical mark's evidence and reason removed",
    record: changed(
      RECORD,
      historical("H3"),
      "| H3 | 2026-12-11T05:42:27.185Z | unknown | - | - | the bound mark's `request_route` and `request_pending` |"
    ),
    want: [
      { rule: "historical", where: "historical mark H3" },
      { rule: "historical", where: "historical mark H3" },
    ],
  },
  {
    form: "(l) one historical unknown's reason deleted",
    record: changed(
      RECORD,
      historical("H5"),
      historical("H5").replace("the mark names no read, row or document read", "-")
    ),
    want: [{ rule: "historical", where: "historical mark H5" }],
  },
  {
    form: "(m) an unexplained run's telemetry disposition removed",
    record: changed(
      RECORD,
      historical("H7"),
      historical("H7").replace("`missed_paint` (`ae8deb8c`)", "-")
    ),
    want: [{ rule: "historical", where: "historical mark H7" }],
  },
  {
    form: "(n) row 191's LINUX-2465 proof removed",
    record: changed(
      RECORD,
      row191,
      row191.replace(" (dispatch://LINUX-2465/comment/4b87411d-d5e3-4086-8239-b58606d31a6a)", "")
    ),
    want: [{ rule: "disposition", where: "row 191" }],
  },
  {
    form: "one figure changed",
    record: changed(
      RECORD,
      "`gate candidate desktop spec-comment first p90 = 76.5`",
      "`gate candidate desktop spec-comment first p90 = 66.5`"
    ),
    want: [{ rule: "figure", where: "`gate candidate desktop spec-comment first p90 = 66.5`" }],
  },
  {
    form: "row 188's base before read as the head's record gave it (P16)",
    record: changed(
      RECORD,
      "`gate base desktop spec-comment first before-read = 450`",
      "`gate base desktop spec-comment first before-read = 419`"
    ),
    want: [{ rule: "figure", where: "`gate base desktop spec-comment first before-read = 419`" }],
  },
  {
    form: "one run id removed",
    record: changed(
      RECORD,
      row188,
      row188.replace(`profile ${CANDIDATE_PROFILE} desktop`, "profile desktop")
    ),
    want: [
      {
        rule: "figure",
        where:
          "`profile desktop spec-comment first parts = before 11, request 14, transfer 1, body-read 12, parse 0, draw 33`",
      },
      { rule: "parts", where: "row 188" },
    ],
  },
  {
    form: "a table cell changed",
    record: changed(
      RECORD,
      "| 3 | 0 | 0 | 3 | 0 | 9 | 5 | 7447 |",
      "| 3 | 0 | 0 | 3 | 0 | 8 | 5 | 7447 |"
    ),
    want: [{ rule: "tables", where: "candidate at `d2cef9db9d36`, first presses" }],
  },
  {
    form: "an over-target step that names the agent read's diagnostic note (ruling Q8)",
    record: changed(RECORD, "| 208 | R2: Node contention outside the Job |", "| 208 | row 192 |"),
    want: [{ rule: "over-target", where: "step a8ec3ba9 phone decision first" }],
  },
])("the check refuses $form", ({ record, want }) => {
  expect(ruleAndPlace(checkCauseRecord(record, copiedRuns(), FACTS))).toEqual(want);
});

test("the check refuses (j) a gate copy with a candidate bound run that no cause row names", () => {
  const runs = copiedRuns({ candidate: candidateGate(["completed", "bound", "completed"]) });

  expect(ruleAndPlace(checkCauseRecord(RECORD, runs, FACTS))).toContainEqual({
    rule: "bound-link",
    where: `${CANDIDATE_GATE} desktop/spec-comment/first-2`,
  });
});

test("a candidate bound run of record linked to its cause row passes", () => {
  const runs = copiedRuns({ candidate: candidateGate(["completed", "bound", "completed"]) });
  const record = changed(
    RECORD,
    "| Run | Press | Class | Cause |\n| --- | --- | --- | --- |\n",
    `| Run | Press | Class | Cause |\n| --- | --- | --- | --- |\n| \`${CANDIDATE_GATE}\` | desktop/spec-comment/first-2 | late content | row 188 |\n`
  );

  expect(
    ruleAndPlace(checkCauseRecord(record, runs, FACTS)).filter(
      (offence) => offence.rule === "bound-link"
    )
  ).toEqual([]);
});

test("the check refuses (b') a stored profile copy with one press's draw cut by 200 ms", () => {
  const runs = copiedRuns({}, { candidate: candidateProfile(200) });

  expect(ruleAndPlace(checkCauseRecord(RECORD, runs, FACTS))).toContainEqual({
    rule: "part-sum",
    where: `${CANDIDATE_PROFILE} desktop/spec-comment/first-1`,
  });
});

test("a candidate cell over the target in the gates of record needs an over-target step", () => {
  const runs = copiedRuns({
    candidate: candidateGate(undefined, { p90: 230.5, p90Range: [230.5, 230.5] }),
  });

  expect(ruleAndPlace(checkCauseRecord(RECORD, runs, FACTS))).toContainEqual({
    rule: "over-target",
    where: `${CANDIDATE_GATE} desktop spec-comment first`,
  });
});

test.each([
  { unknown: "reaching the 90th percentile", p90Range: [76.5, "over the bound"] },
  { unknown: "putting the 90th percentile at 230.5 ms", p90Range: [76.5, 230.5] },
  { unknown: "of no stated count", p90Range: undefined },
])(
  "a candidate cell whose known times are under the target, with opens of unknown time $unknown, needs an over-target step",
  ({ p90Range }) => {
    const runs = copiedRuns({
      candidate: candidateGate(
        undefined,
        p90Range === undefined ? { p90: 76.5 } : { p90: 76.5, p90Range }
      ),
    });

    expect(ruleAndPlace(checkCauseRecord(RECORD, runs, FACTS))).toContainEqual({
      rule: "over-target",
      where: `${CANDIDATE_GATE} desktop spec-comment first`,
    });
  }
);

test("runs with no candidate gate run decide neither the bound links nor the over-target steps", () => {
  const runs = [baseGate(), baseProfile(), candidateProfile()].map(readRun);

  const offences = ruleAndPlace(checkCauseRecord(RECORD, runs, FACTS));
  expect(offences).toContainEqual({ rule: "bound-link", where: "candidate gate runs" });
  expect(offences).toContainEqual({ rule: "over-target", where: "candidate gate runs" });
});

test("a candidate gate run whose report judged no cell decides no over-target step", () => {
  const gate = candidateGate();
  const reportPath = join(gate, "report.json");
  const report = JSON.parse(readFileSync(reportPath, "utf8")) as Record<string, unknown>;
  writeFileSync(reportPath, JSON.stringify({ ...report, sequences: [] }));

  expect(
    ruleAndPlace(checkCauseRecord(RECORD, copiedRuns({ candidate: gate }), FACTS))
  ).toContainEqual({ rule: "over-target", where: CANDIDATE_GATE });
});

test("a request aggregate over access lines with no elapsed time is no figure", () => {
  const gate = candidateGate();
  writeFileSync(
    join(gate, "server.log"),
    `time=2026-12-17T08:05:40.000Z level=INFO msg="dispatch: request" method=GET route=/api/v1/comments/{id} path=/api/v1/comments/c0 user_agent=inbox-open-press/desktop/spec-comment/first/1 status=200\n`
  );
  const record = `${RECORD}\nThe gates' slowest request: \`gate candidate all slowest-request = 0\`; over 100 ms: \`gate candidate all requests-over-100ms = 0\`.\n`;

  expect(ruleAndPlace(checkCauseRecord(record, copiedRuns({ candidate: gate }), FACTS))).toEqual([
    { rule: "figure", where: "`gate candidate all slowest-request = 0`" },
    { rule: "figure", where: "`gate candidate all requests-over-100ms = 0`" },
  ]);
});

test.each([
  {
    fact: "the production record's count of marks",
    facts: { ...FACTS, historicalMarks: 9 },
    want: { rule: "historical", where: "historical bound marks" },
  },
  {
    fact: "the issue a cause row defers to",
    facts: { ...FACTS, deferredIssue: "LINUX-9999" },
    want: { rule: "disposition", where: "row 191" },
  },
])("$fact is the caller's", ({ facts, want }) => {
  expect(ruleAndPlace(checkCauseRecord(RECORD, copiedRuns(), facts))).toContainEqual(want);
});

test("the command exits 0 on an agreeing record, 1 with each offence on a refused one, and 2 on a profile run with no attribution", () => {
  const scratch = mkdtempSync(join(tmpdir(), "inbox-open-cause-check-"));
  made.push(scratch);
  const directories = [baseGate(), candidateGate(), baseProfile(), candidateProfile()];
  const run = (record: string, extra: readonly string[] = []) => {
    writeFileSync(join(scratch, "record.md"), record);
    return Bun.spawnSync(
      [
        process.execPath,
        join(import.meta.dir, "../../scripts/inbox-open-cause-check.ts"),
        join(scratch, "record.md"),
        ...FACT_ARGUMENTS,
        ...directories,
        ...extra,
      ],
      { stderr: "pipe", stdout: "pipe" }
    );
  };
  const unattributed = directory(
    { builtCommit: CANDIDATE, runId: "20261217T092014Z-d2cef9db9d36-9c39", side: "candidate" },
    "profile",
    { attribution: [], presses: [] },
    []
  );

  expect(run(RECORD).exitCode).toBe(0);
  for (const missing of [
    "--historical-marks",
    "--configured-login-marks",
    "--part-sum-tolerance-ms",
    "--deferred-issue",
  ]) {
    const at = FACT_ARGUMENTS.indexOf(missing);
    const without = Bun.spawnSync(
      [
        process.execPath,
        join(import.meta.dir, "../../scripts/inbox-open-cause-check.ts"),
        join(scratch, "record.md"),
        ...FACT_ARGUMENTS.filter((_, index) => index !== at && index !== at + 1),
        ...directories,
      ],
      { stderr: "pipe", stdout: "pipe" }
    );
    expect(
      { code: without.exitCode, usage: without.stderr.toString().startsWith("usage:") },
      missing
    ).toEqual({
      code: 2,
      usage: true,
    });
  }
  const refused = run(
    changed(RECORD, "Repaired: the press sends the row's own timed read (`adf14ed2`)", "None")
  );
  expect(refused.exitCode).toBe(1);
  expect(
    refused.stdout
      .toString()
      .split("\n")
      .filter((line) => line.startsWith("disposition: row 215:"))
  ).toHaveLength(1);
  expect(run(RECORD, [unattributed]).exitCode).toBe(2);
});

/** The candidate profile copy with parts of its first press replaced in its stored attribution. */
function candidateProfileWith(parts: Record<string, number>): string {
  const profile = candidateProfile();
  const reportPath = join(profile, "report.json");
  const report = JSON.parse(readFileSync(reportPath, "utf8")) as {
    attribution: Record<string, unknown>[];
  };
  report.attribution[0] = { ...report.attribution[0], ...parts };
  writeFileSync(reportPath, JSON.stringify(report));
  return profile;
}

const partSums = (profile: string) =>
  ruleAndPlace(checkCauseRecord(RECORD, copiedRuns({}, { candidate: profile }), FACTS)).filter(
    (offence) => offence.rule === "part-sum"
  );

// In the first candidate press, before 10.8 ms and request 24.7 ms put the response's first byte
// at 35.5 ms, where the transfer starts; the body read ends where parse 0 ms and draw 33.9 ms
// before the press's end begin.

test("a body read from the response's first byte holds its transfer, which the part sum counts once", () => {
  // Press 269.4 ms: the 200 ms body read runs from 35.5 to 235.5 ms, the 180 ms transfer inside it.
  expect(
    partSums(candidateProfileWith({ bodyReadMs: 200, pressMs: 269.4, transferMs: 180 }))
  ).toEqual([]);
});

test("a body read that starts once the transfer has ended counts beside it in full", () => {
  // Press 469.4 ms: the 200 ms transfer runs from 35.5 to 235.5 ms, the 200 ms body read from
  // 235.5 to 435.5 ms, so counting only one of the two leaves 200 ms, past the tolerance, unheld.
  expect(
    partSums(candidateProfileWith({ bodyReadMs: 200, pressMs: 469.4, transferMs: 200 }))
  ).toEqual([]);
  // The same press with no transfer: nothing holds 35.5 to 235.5 ms.
  expect(
    partSums(candidateProfileWith({ bodyReadMs: 200, pressMs: 469.4, transferMs: 0 }))
  ).toEqual([{ rule: "part-sum", where: `${CANDIDATE_PROFILE} desktop/spec-comment/first-1` }]);
});

test("the part-sum tolerance is the caller's", () => {
  // The press of the row above with no transfer leaves 200 ms of its time unheld.
  const runs = copiedRuns(
    {},
    { candidate: candidateProfileWith({ bodyReadMs: 200, pressMs: 469.4, transferMs: 0 }) }
  );
  const unheld = { rule: "part-sum", where: `${CANDIDATE_PROFILE} desktop/spec-comment/first-1` };

  expect(ruleAndPlace(checkCauseRecord(RECORD, runs, FACTS))).toContainEqual(unheld);
  expect(
    ruleAndPlace(checkCauseRecord(RECORD, runs, { ...FACTS, partSumToleranceMs: 250 }))
  ).not.toContainEqual(unheld);
});
