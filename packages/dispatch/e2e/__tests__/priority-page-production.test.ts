/** What `e2e/acceptance/priority-page-production.sh` decides, the probe of the priority page's
 *  first-rows request in production that the check c-paged-page-production runs: each look that
 *  waits (exit 3), each look that cannot measure (exit 2), and the verdict a look reads from the
 *  probe's access log lines (exit 0 or 1).
 *
 *  Every row runs the script with stand-ins for each program that reaches past this host, as
 *  `priority-list-production.test.ts` does (`production-look-fixture.ts`'s `standInFunctions`):
 *  `curl`, which answers /healthz, the priorities and the issue list and records each request;
 *  `gh`, which answers GitHub's compare; `gcloud`, which answers the read of the fleet's
 *  announcement with the row's entries and each read of the access log with the row's lines, the
 *  probe id its filter names put in each; `sleep`, which records its argument and returns at once;
 *  and, where a row names one, `date`, the host's clock. The request the probe must send is the
 *  one the fixture beside the script holds (`priority-page-request.json`), which this file reads
 *  as data (`pageRequest`); the web package's `web/src/api/issue-pages.test.ts` holds that fixture
 *  equal to the page's own first-page request. This file imports nothing of the web package. */

import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";
import {
  type Announcement,
  accessLogRead,
  announcementAnswer,
  announcementEntry,
  announcementRead,
  anotherSha,
  capturedBrokerEntry,
  capturedTextRequest,
  curlArguments,
  dispatchPackage,
  dispatchUrl,
  distinct,
  fleetCompare,
  fleetSha,
  gcloudCalls,
  gcloudRecord,
  gh,
  healthz,
  inForm,
  type LogLine,
  logReadRefused,
  logReadRefusedReason,
  lookEnv,
  mergeSha,
  type Printed,
  printed,
  probeLogAnswer,
  probeOf,
  recorded,
  requestLine,
  requiredInputs,
  said,
  secondsOf,
  stamp,
  standInFunctions,
  times,
  withAnotherMessage,
} from "./production-look-fixture";

const directories = temporaryDirectories("priority-page-production");

/** The inputs every look requires, and the bearer, which is made up. */
const required: Readonly<Record<string, string>> = {
  ...requiredInputs,
  DISPATCH_TOKEN: "not-a-real-bearer",
};

/** GET /api/v1/priorities as the stand-in answers it: the second priority holds the most open
 *  issues, 609, counted over every status of `work.by_status`, which names the open ones alone. */
const priorities = JSON.stringify({
  priorities: [
    { id: "small-priority", work: { by_status: { todo: 3, in_progress: 1 } } },
    {
      id: "largest-priority",
      work: { by_status: { todo: 400, in_progress: 100, backlog: 100, icebox: 9 } },
    },
  ],
});

/** The script's directory, from the package root. */
const acceptance = "e2e/acceptance";

/** The page's first-page request as the fixture beside the script holds it, read as data: its rows
 *  per page, its path and query with `{priority}` and `{rows}` where the priority's id and the rows
 *  go, and the headers sent with it, `Name: value` each. */
const pageRequest = JSON.parse(
  readFileSync(join(dispatchPackage, acceptance, "priority-page-request.json"), "utf8")
) as { readonly rows: number; readonly path: string; readonly headers: readonly string[] };
/** The first page's request on `largest-priority`, as the probe must send it. */
const pagedPath = pageRequest.path
  .replace("{priority}", "largest-priority")
  .replace("{rows}", String(pageRequest.rows));
/** The request `main`'s page sends first, unpaged (`advancesIssuesQuery`), which only
 *  BEFORE_DEPLOY=1 sends. */
const unpagedPath = "/api/v1/issues?advances=largest-priority&open=true";

/** What the stand-ins answer in one look. */
interface Production {
  /** The status GitHub's compare answers, `ahead` unless given. */
  readonly compare?: string;
  /** What `gcloud logging read` answers the read of the fleet's announcement (`Announcement`). */
  readonly announcement?: Announcement;
  /** Whether /healthz gives no answer at all. */
  readonly healthzUnanswered?: boolean;
  /** The status GET /api/v1/priorities answers, 200 unless given. */
  readonly prioritiesStatus?: number;
  /** Whether curl times every issue read at 1.5 s; else at 40 ms. */
  readonly slow?: boolean;
  /** The status every issue read answers, 200 unless given. */
  readonly issueStatus?: number;
  /** Whether every issue read answers a page that holds no issue. */
  readonly noIssue?: boolean;
  /** Whether this look must send nothing: `curl` then records the request and fails. */
  readonly sendsNothing?: boolean;
  /** The access log's lines, a line or an entry each (`logEntries`), `@PROBE@` standing for the
   *  probe id. */
  readonly log?: readonly LogLine[];
  /** Whether each read of the access log is refused. */
  readonly logRefused?: boolean;
  /** What the host's clock answers `date -u +%s`, where a row names it; else the clock's own. */
  readonly clock?: string;
  /** The text of the fixture beside the script, where a row names one: the look then runs the
   *  script from a directory of its own that holds it. Else the script's own fixture. */
  readonly fixture?: string;
}

function standIns(dir: string, production: Production): Record<string, string> {
  const time = production.slow ? "1.500000" : "0.040000";
  const status = production.issueStatus ?? 200;
  const issues = production.noIssue ? [] : [{ key: "ACME-1", title: "One issue" }];
  const page = JSON.stringify({ issues, total: issues.length, limit: pageRequest.rows, offset: 0 });
  const list = JSON.stringify(issues);
  const curl = [
    // Every argument, the headers among them, before `curlArguments` reads them away.
    'local argv="$*"',
    ...curlArguments,
    `printf '%s %s\\n' "$agent" "$url" >>'${join(dir, "curl-calls")}'`,
    `printf '%s\\n' "$argv" >>'${join(dir, "curl-argv")}'`,
    ...(production.sendsNothing
      ? ["echo 'curl: this look was to send nothing' >&2", "return 7"]
      : []),
    "case $url in",
    production.healthzUnanswered
      ? "  */healthz) echo 'curl: (7) Failed to connect' >&2; return 7 ;;"
      : `  */healthz) printf '%s' '${healthz(undefined)}' >"$out"; echo '200 0.012000' ;;`,
    `  */api/v1/priorities) printf '%s' '${priorities}' >"$out"; echo '${production.prioritiesStatus ?? 200} 0.031000' ;;`,
    `  *'/api/v1/issues?'*'&limit='*) printf '%s' '${page}' >"$out"; echo '${status} ${time}' ;;`,
    `  *'/api/v1/issues?'*) printf '%s' '${list}' >"$out"; echo '${status} ${time}' ;;`,
    `  *) echo "curl: no answer for $url" >&2; return 6 ;;`,
    "esac",
  ];
  const gcloud = [
    gcloudRecord(dir),
    ...announcementAnswer(production.announcement),
    ...(production.logRefused
      ? logReadRefused
      : probeLogAnswer(dir, "priority-page-production", 0, "log", "")),
  ];
  const sleep = [`printf '%s\\n' "$*" >>'${join(dir, "sleeps")}'`];
  const date: Record<string, string[]> =
    production.clock === undefined ? {} : { date: [`echo '${production.clock}'`] };
  return standInFunctions(
    dir,
    { curl, gh: gh(dir, production.compare), gcloud, sleep, ...date },
    production.log
  );
}

/** What one look did: what it printed, and what the stand-ins recorded in the row's directory:
 *  each request `curl` was asked for and its arguments, the arguments of each `gh` and `gcloud`
 *  call, and each pause `sleep` was asked for. */
interface Look extends Printed {
  readonly requests: readonly { readonly agent: string; readonly url: string }[];
  readonly argv: readonly string[];
  readonly gh: readonly string[];
  readonly gcloud: readonly (readonly string[])[];
  readonly sleeps: readonly string[];
}

/** The script to run: the package's own, or, where `production` names a fixture, the script,
 *  `lib.sh` and the jq definitions it reads linked into a directory of `dir`'s beside that
 *  fixture. */
function scriptOf(dir: string, production: Production): string {
  const script = join(acceptance, "priority-page-production.sh");
  if (production.fixture === undefined) return script;
  const own = join(dir, "acceptance");
  mkdirSync(own);
  for (const name of ["priority-page-production.sh", "lib.sh", "dispatch-lines.jq"])
    symlinkSync(join(dispatchPackage, acceptance, name), join(own, name));
  writeFileSync(join(own, "priority-page-request.json"), production.fixture);
  return join(own, "priority-page-production.sh");
}

/** One look: the script run from the package root with the stand-ins of `production` in its
 *  environment, the required inputs with `inputs` over them (an undefined one taken away), and
 *  `label` as DISPATCH_E2E_CASE. */
async function look(
  label: string,
  production: Production,
  inputs: Readonly<Record<string, string | undefined>> = {}
): Promise<Look> {
  const dir = directories();
  const run = await runBounded({
    argv: ["bash", scriptOf(dir, production)],
    bound: "short",
    cwd: dispatchPackage,
    env: lookEnv(label, standIns(dir, production), { ...required, ...inputs }),
    from: import.meta.url,
  });
  return {
    ...printed(run),
    requests: recorded(dir, "curl-calls").map((text) => {
      const space = text.indexOf(" ");
      return { agent: text.slice(0, space), url: text.slice(space + 1) };
    }),
    argv: recorded(dir, "curl-argv"),
    gh: recorded(dir, "gh-calls"),
    gcloud: gcloudCalls(dir),
    sleeps: recorded(dir, "sleeps"),
  };
}

/** The host's clock around a look, in whole seconds: no earlier than the look's start and no later
 *  than its end. */
function clock(): { from: number; to: () => number } {
  const from = Math.floor(Date.now() / 1000);
  return { from, to: () => Math.ceil(Date.now() / 1000) };
}

/** An access log line of a read of the probe `probe` that took `elapsed`. */
function line(
  elapsed: number,
  {
    status = 200,
    method = "GET",
    route = "/api/v1/issues",
    probe = "@PROBE@",
  }: { status?: number; method?: string; route?: string; probe?: string } = {}
): string {
  return requestLine({
    method,
    route,
    path: "/api/v1/issues",
    callerKind: "shared-token",
    caller: '""',
    agent: `priority-page-production/${probe}`,
    status,
    elapsed,
    bytes: 48211,
  });
}

/** Lines the gcloud filter may hand back that are no read of the probe's: another route, another
 *  method, another probe, another message. Each is over 200 ms and answered 500, so counting any
 *  of them changes the verdict. */
const otherLines = [
  line(9000, { status: 500, route: "/api/v1/issues/{key}" }),
  line(9000, { status: 500, method: "POST" }),
  line(9000, { status: 500, probe: `${fleetSha}/fedcba9876543210` }),
  'time=2026-11-25T09:00:00.000Z level=WARN msg="dispatch: request used the previous shared token" user_agent=priority-page-production/@PROBE@',
];

/** The fleet's announcement four hours ago: its three hours have passed. */
const servedLong = (): Announcement => [
  announcementEntry(Math.floor(Date.now() / 1000) - 4 * 3600, fleetSha),
];

/** The regular expression of the check's `run`, the line it greps the log for. */
const passing = /^the first rows: p90 [0-9]+ ms over 200 reads, at most 200 ms$/;

/** The lines of the verdict a look reads from the log. */
function verdict(run: Look): string[] {
  return run.lines.filter((text) => text.startsWith("the first rows: "));
}

/** The issue list reads a look sent, by path. */
function readsOf(run: Look): string[] {
  return run.requests
    .filter(({ url }) => url.includes("/api/v1/issues?"))
    .map(({ url }) => url.slice(dispatchUrl.length));
}

/** The inputs of a look that replays a probe of `fleetSha` made `ago` seconds before now. */
function replaying(ago: number, stopped = "none"): Record<string, string> {
  return {
    PROBE_ID: `${fleetSha}/0123456789abcdef`,
    PROBE_AT: stamp(Math.floor(Date.now() / 1000) - ago),
    PROBE_STOPPED: stopped,
  };
}

/** The `gcloud logging read` of the probe `probe`'s lines, from `at` to two hours after it. */
function probeRead(probe: string, at: string): string[] {
  return accessLogRead(
    `(textPayload:"user_agent=priority-page-production/${probe}" OR jsonPayload.user_agent="priority-page-production/${probe}")`,
    `timestamp>="${at}"`,
    `timestamp<="${stamp(secondsOf(at) + 7200)}"`
  );
}

for (const [unset, reason] of [
  ["DISPATCH_URL", "required environment variable DISPATCH_URL is unset"],
  ["DISPATCH_TOKEN", "set DISPATCH_TOKEN or DISPATCH_TOKEN_FILE to an agent bearer"],
  ["MERGE_SHA", "required environment variable MERGE_SHA is unset"],
  ["LOGGING_PROJECT", "required environment variable LOGGING_PROJECT is unset"],
] as const) {
  test(
    `a look with ${unset} unset cannot measure, and sends and reads nothing`,
    async () => {
      const run = await look(`unset ${unset}`, { sendsNothing: true }, { [unset]: undefined });
      expect(
        {
          code: run.code,
          reason: run.stderr.includes(reason),
          reads: run.requests.length + run.gcloud.length,
        },
        said(run)
      ).toEqual({ code: 2, reason: true, reads: 0 });
    },
    rowLimit("short")
  );
}

for (const [label, inputs, reason] of [
  ["a MERGE_SHA of no commit", { MERGE_SHA: "4f1c2b9e" }, "MERGE_SHA is 4f1c2b9e, not a commit's"],
  [
    "a BEFORE_DEPLOY other than 1",
    { BEFORE_DEPLOY: "yes" },
    "BEFORE_DEPLOY is yes: only 1 sets it",
  ],
  [
    "a PROBE_ID without PROBE_AT and PROBE_STOPPED",
    { PROBE_ID: replaying(600).PROBE_ID },
    "PROBE_ID, PROBE_AT and PROBE_STOPPED come together",
  ],
  [
    "a PROBE_ID that is no probe id",
    { ...replaying(600), PROBE_ID: fleetSha },
    `PROBE_ID is ${fleetSha}, not a commit's 40 hex digits, a slash and 16 hex digits`,
  ],
  [
    "a PROBE_AT as no look prints a time",
    { ...replaying(600), PROBE_AT: "2026-12-05 10:00" },
    "PROBE_AT is 2026-12-05 10:00, not a time as this script prints one",
  ],
  [
    "a PROBE_STOPPED of another script's form",
    { ...replaying(600), PROBE_STOPPED: "page:21" },
    "PROBE_STOPPED is page:21, not none or a form and the reads sent of it, as reads:21",
  ],
  [
    "a PROBE_STOPPED before the stop rule's 21 reads",
    { ...replaying(600), PROBE_STOPPED: "reads:20" },
    "PROBE_STOPPED is reads:20: a probe stops after 21 to 200 reads of a form",
  ],
] as const) {
  test(
    `${label} cannot measure, and the look sends and reads nothing`,
    async () => {
      const run = await look(`refused ${label}`, { sendsNothing: true }, inputs);
      expect(
        {
          code: run.code,
          reason: run.stderr.includes(reason),
          reads: run.requests.length + run.gcloud.length,
        },
        said(run)
      ).toEqual({ code: 2, reason: true, reads: 0 });
    },
    rowLimit("short")
  );
}

for (const [label, fixture] of [
  [
    "a fixture that names no rows per page",
    JSON.stringify({ path: pageRequest.path, headers: pageRequest.headers }),
  ],
  [
    "a fixture whose path names no priority",
    JSON.stringify({ ...pageRequest, path: "/api/v1/issues?open=true&limit={rows}&offset=0" }),
  ],
  ["a fixture that is no JSON", "rows: 200\n"],
] as const) {
  test(
    `${label} cannot say what the page asks for: the look cannot measure, and sends nothing`,
    async () => {
      const run = await look(`fixture ${label}`, { sendsNothing: true, fixture });
      expect(
        {
          code: run.code,
          reason: run.stderr.includes("priority-page-request.json holds no first-page request"),
          reads: run.requests.length + run.gcloud.length,
        },
        said(run)
      ).toEqual({ code: 2, reason: true, reads: 0 });
    },
    rowLimit("short")
  );
}

test(
  "a fleet that does not carry the merge waits, and reads no issue list",
  async () => {
    const run = await look("not carried", { compare: "behind" });
    expect({ code: run.code, last: run.lines.at(-1), reads: readsOf(run) }, said(run)).toEqual({
      code: 3,
      last: `production's fleet serves ${fleetSha}, which does not carry ${mergeSha} (GitHub's compare: behind)`,
      reads: [],
    });
  },
  rowLimit("short")
);

test(
  "a fleet that has served the merge less than three hours waits for them, and reads no issue list",
  async () => {
    const run = await look("young fleet", {
      announcement: [announcementEntry(Math.floor(Date.now() / 1000) - 3600, fleetSha)],
    });
    expect(run.code, said(run)).toBe(3);
    expect(run.lines.at(-1)).toMatch(
      /three hours start at .* read again at or after .* with FLEET_SINCE=\S+ FLEET_COMMIT=/
    );
    expect(readsOf(run)).toEqual([]);
  },
  rowLimit("short")
);

test(
  "200 reads of the page's first-rows request within the bound pass, and a replay of the probe sends nothing and reads the same",
  async () => {
    const log = [...distinct.map((ms) => line(ms)), ...otherLines];
    const run = await look("passes", { announcement: servedLong(), log });
    const probe = probeOf(run);
    const agent = `priority-page-production/${probe.id}`;
    expect(
      {
        code: run.code,
        request: run.lines.filter((text) => text.startsWith("the first rows' request")),
        client: run.lines.filter((text) => text.includes("by curl's clock")),
        verdict: verdict(run),
        passes: run.lines.some((text) => passing.test(text)),
        stopped: probe.stopped,
        reads: readsOf(run),
        agents: [...new Set(run.requests.slice(2).map((request) => request.agent))],
        headers: run.argv
          .slice(2)
          .every((argv) => argv.includes("-H Dispatch-Trees: 1") && /-H @\S+\/auth /.test(argv)),
        logReads: run.gcloud,
      },
      said(run)
    ).toEqual({
      code: 0,
      request: [`the first rows' request: GET ${pagedPath}`],
      client: ["the first rows by curl's clock: p90 40 ms over 200 reads"],
      verdict: ["the first rows: p90 180 ms over 200 reads, at most 200 ms"],
      passes: true,
      stopped: "none",
      reads: times(200, pagedPath),
      agents: [agent],
      headers: true,
      logReads: [announcementRead, probeRead(probe.id, probe.at)],
    });
    expect(run.lines).toContain("priority largest-priority: 609 open issues");

    const replay = await look(
      "passes replay",
      { sendsNothing: true, log },
      { PROBE_ID: probe.id, PROBE_AT: probe.at, PROBE_STOPPED: probe.stopped }
    );
    expect(
      {
        code: replay.code,
        verdict: verdict(replay),
        requests: replay.requests,
        compares: replay.gh,
        logReads: replay.gcloud,
      },
      said(replay)
    ).toEqual({
      code: 0,
      verdict: verdict(run),
      requests: [],
      compares: [fleetCompare],
      logReads: [probeRead(probe.id, probe.at)],
    });
  },
  rowLimit("short", "short")
);

test(
  "the probe sends the fixture's first-page request: its path and the headers the web app sends with it",
  async () => {
    const log = [...distinct.map((ms) => line(ms)), ...otherLines];
    const run = await look("page request", { announcement: servedLong(), log });
    const sends = (argv: string) =>
      pageRequest.headers.every((header) => argv.includes(`-H ${header}`));
    expect(
      {
        headers: pageRequest.headers.length > 0,
        paths: [...new Set(readsOf(run))],
        sent: [...new Set(run.argv.slice(2).map(sends))],
      },
      said(run)
    ).toEqual({ headers: true, paths: [pagedPath], sent: [true] });
  },
  rowLimit("short")
);

for (const [label, elapsed, wanted, code] of [
  [
    "20 reads over 200 ms leave the p90 of 200, the 180th in order, at most 200 ms",
    [...times(180, 200), ...times(20, 9000)],
    "the first rows: p90 200 ms over 200 reads, at most 200 ms",
    0,
  ],
  [
    "21 reads over 200 ms put the p90 of 200 over 200 ms, and the look fails",
    [...times(179, 200), ...times(21, 201)],
    "the first rows: p90 201 ms over 200 reads, over 200 ms",
    1,
  ],
] as const) {
  test(
    label,
    async () => {
      const run = await look(
        `bound ${code}`,
        { sendsNothing: true, log: elapsed.map((ms) => line(ms)) },
        replaying(900)
      );
      expect({ code: run.code, verdict: verdict(run) }, said(run)).toEqual({
        code,
        verdict: [wanted],
      });
    },
    rowLimit("short")
  );
}

test(
  "a probe stopped by 21 reads over 1,000 ms by curl's clock fails where the server's lines hold 21 over 200 ms",
  async () => {
    const run = await look("stopped slow server", {
      announcement: servedLong(),
      slow: true,
      log: times(21, line(1300)),
    });
    expect(
      {
        code: run.code,
        client: run.lines.filter((text) => text.includes("by curl's clock")),
        verdict: verdict(run),
        stopped: probeOf(run).stopped,
        reads: readsOf(run).length,
      },
      said(run)
    ).toEqual({
      code: 1,
      client: ["the first rows by curl's clock: p90 1500 ms over 21 reads"],
      verdict: ["the first rows: p90 1300 ms over 21 reads, over 200 ms"],
      stopped: "reads:21",
      reads: 21,
    });
  },
  rowLimit("short")
);

test(
  "a probe stopped by 21 slow reads whose server lines hold fewer over 200 ms is a look that waits for a new probe an hour on",
  async () => {
    const time = clock();
    const run = await look("stopped slow network", {
      announcement: servedLong(),
      slow: true,
      log: [...times(16, line(150)), ...times(5, line(900))],
    });
    const to = time.to();
    const last = /^read again at or after (\S+) with no PROBE_ID$/.exec(run.lines.at(-1) ?? "");
    const again = secondsOf(last?.[1] ?? "");
    expect(
      {
        code: run.code,
        verdict: verdict(run),
        stopped: probeOf(run).stopped,
        anHourOn: again >= time.from + 3600 && again <= to + 3600,
      },
      said(run)
    ).toEqual({
      code: 3,
      verdict: ["the first rows: stopped after 21 reads, 5 of them over 200 ms on the server"],
      stopped: "reads:21",
      anHourOn: true,
    });
  },
  rowLimit("short")
);

test(
  "the negative control: before the deploy, BEFORE_DEPLOY=1 probes main's unpaged first-rows request on the fleet that does not carry the head, without the wait, and fails; after it, the replay sends nothing and reads the same",
  async () => {
    const log = times(200, line(254));
    const before = await look(
      "control before",
      { compare: "diverged", log },
      { BEFORE_DEPLOY: "1" }
    );
    const probe = probeOf(before);
    expect(
      {
        code: before.code,
        fleet: before.lines[0],
        request: before.lines.filter((text) => text.startsWith("the first rows' request")),
        verdict: verdict(before),
        stopped: probe.stopped,
        reads: readsOf(before),
        sleeps: before.sleeps,
        logReads: before.gcloud,
      },
      said(before)
    ).toEqual({
      code: 1,
      fleet: `production's fleet serves ${fleetSha}, which does not carry ${mergeSha} (GitHub's compare: diverged): BEFORE_DEPLOY=1 measures it`,
      request: [`the first rows' request: GET ${unpagedPath}`],
      verdict: ["the first rows: p90 254 ms over 200 reads, over 200 ms"],
      stopped: "none",
      reads: times(200, unpagedPath),
      sleeps: [],
      logReads: [probeRead(probe.id, probe.at)],
    });

    const after = await look(
      "control after",
      { compare: "behind", sendsNothing: true, log },
      { BEFORE_DEPLOY: "1", PROBE_ID: probe.id, PROBE_AT: probe.at, PROBE_STOPPED: probe.stopped }
    );
    expect(
      { code: after.code, verdict: verdict(after), requests: after.requests },
      said(after)
    ).toEqual({ code: 1, verdict: verdict(before), requests: [] });
  },
  rowLimit("short", "short")
);

test(
  "a line whose status is not 200 fails the look",
  async () => {
    const log = [...distinct.slice(1).map((ms) => line(ms)), line(200, { status: 503 })];
    const run = await look("status 503", { sendsNothing: true, log }, replaying(900));
    expect({ code: run.code, verdict: verdict(run) }, said(run)).toEqual({
      code: 1,
      verdict: [
        "the first rows: p90 180 ms over 200 reads, at most 200 ms",
        "the first rows: 1 of the lines answered a status other than 200 (503)",
      ],
    });
  },
  rowLimit("short")
);

test(
  "a first answer that is not 200 cannot be measured, and the probe stops there",
  async () => {
    const run = await look("first 503", { announcement: servedLong(), issueStatus: 503 });
    expect(
      {
        code: run.code,
        reason: run.stderr.includes(
          `the first rows: the first answer of GET ${pagedPath} is HTTP 503, not 200`
        ),
        reads: readsOf(run),
        logReads: run.gcloud,
      },
      said(run)
    ).toEqual({ code: 2, reason: true, reads: [pagedPath], logReads: [announcementRead] });
  },
  rowLimit("short")
);

test(
  "a first answer that holds no issue fails, and the probe stops there",
  async () => {
    const run = await look("first empty", { announcement: servedLong(), noIssue: true });
    expect(
      { code: run.code, last: run.lines.at(-1), reads: readsOf(run), logReads: run.gcloud },
      said(run)
    ).toEqual({
      code: 1,
      last: `the first rows: the first answer of GET ${pagedPath} holds no issue, so its time shows nothing`,
      reads: [pagedPath],
      logReads: [announcementRead],
    });
  },
  rowLimit("short")
);

for (const [label, production, reason] of [
  [
    "a /healthz that gives no answer",
    { healthzUnanswered: true },
    `GET ${dispatchUrl}/healthz got no answer`,
  ],
  [
    "a priorities read that answers other than 200",
    { announcement: servedLong(), prioritiesStatus: 503 },
    "GET /api/v1/priorities answered HTTP 503",
  ],
] as const) {
  test(
    `${label} cannot be measured, and the look reads no issue list`,
    async () => {
      const run = await look(label, production);
      expect(
        { code: run.code, reason: run.stderr.includes(reason), reads: readsOf(run) },
        said(run)
      ).toEqual({ code: 2, reason: true, reads: [] });
    },
    rowLimit("short")
  );
}

test(
  "lines the log lacks within two hours of PROBE_AT are read again every 30 s for 10 minutes, then the look waits naming the probe",
  async () => {
    const inputs = replaying(600);
    const run = await look(
      "late",
      { sendsNothing: true, log: distinct.slice(0, 150).map((ms) => line(ms)) },
      inputs
    );
    expect(
      { code: run.code, sleeps: run.sleeps, verdict: verdict(run), last: run.lines.at(-1) },
      said(run)
    ).toEqual({
      code: 3,
      sleeps: times(20, "30"),
      verdict: ["the first rows: 150 of the 200 reads sent are in the log"],
      last: expect.stringMatching(
        new RegExp(
          `^read again at or after \\S+ with PROBE_ID=${inputs.PROBE_ID} PROBE_AT=${inputs.PROBE_AT} PROBE_STOPPED=none$`
        )
      ),
    });
  },
  rowLimit("short")
);

test(
  "lines the log lacks two hours after PROBE_AT are lost, and the look waits for a new probe",
  async () => {
    const run = await look(
      "lost",
      { sendsNothing: true, log: distinct.slice(0, 150).map((ms) => line(ms)) },
      replaying(3 * 3600)
    );
    expect({ code: run.code, tail: run.lines.slice(-2) }, said(run)).toEqual({
      code: 3,
      tail: [
        `the lines of probe ${fleetSha}/0123456789abcdef the log lacks are lost: two hours have passed since PROBE_AT`,
        expect.stringMatching(/^read again at or after \S+ with no PROBE_ID$/),
      ],
    });
  },
  rowLimit("short")
);

test(
  "a log that holds no line of the probe after 10 minutes cannot be measured",
  async () => {
    const run = await look("no line", { sendsNothing: true, log: [] }, replaying(600));
    expect(
      {
        code: run.code,
        sleeps: run.sleeps.length,
        reason: run.stderr.includes("reached the log in 10 minutes"),
      },
      said(run)
    ).toEqual({ code: 2, sleeps: 20, reason: true });
  },
  rowLimit("short")
);

test(
  "exit 1 comes before exit 3: held lines with 21 over 200 ms fail the look while the rest are missing",
  async () => {
    const log = [...times(129, line(50)), ...times(21, line(900))];
    const run = await look("fails before waiting", { sendsNothing: true, log }, replaying(600));
    expect({ code: run.code, verdict: verdict(run) }, said(run)).toEqual({
      code: 1,
      verdict: ["the first rows: p90 900 ms over 150 reads, over 200 ms"],
    });
  },
  rowLimit("short")
);

test(
  "a gcloud logging read that fails cannot be measured",
  async () => {
    const run = await look("log refused", { sendsNothing: true, logRefused: true }, replaying(600));
    expect(
      { code: run.code, reason: run.stderr.includes(logReadRefusedReason) },
      said(run)
    ).toEqual({ code: 2, reason: true });
  },
  rowLimit("short")
);

test(
  "a line of the probe that holds no elapsed_ms cannot be measured",
  async () => {
    const run = await look(
      "no elapsed",
      { sendsNothing: true, log: [line(40).replace(/ elapsed_ms=\d+/, "")] },
      replaying(600)
    );
    expect(
      { code: run.code, reason: run.stderr.includes("holds no elapsed_ms:") },
      said(run)
    ).toEqual({ code: 2, reason: true });
  },
  rowLimit("short")
);

for (const [label, compare, inputs] of [
  ["a commit that does not carry the merge", "behind", {}],
  ["a commit that carries the merge under BEFORE_DEPLOY=1", "ahead", { BEFORE_DEPLOY: "1" }],
] as const) {
  test(
    `a probe id of ${label} read another build: the look cannot measure, and reads nothing`,
    async () => {
      const run = await look(
        `another build ${compare}`,
        { compare, sendsNothing: true, log: distinct.map((ms) => line(ms)) },
        { ...replaying(900), ...inputs }
      );
      expect(
        {
          code: run.code,
          reason: run.stderr.includes("it read another build"),
          compares: run.gh,
          reads: run.requests.length + run.gcloud.length,
        },
        said(run)
      ).toEqual({ code: 2, reason: true, compares: [fleetCompare], reads: 0 });
    },
    rowLimit("short")
  );
}

// A replay of a probe that stopped where the server was not slow owes a new probe, an hour from
// now by the host's clock: a clock that answers no count of seconds there ends the look, which
// cannot measure, rather than naming a time an hour after the epoch.
test(
  "a clock that answers no count of seconds for the line a waiting look ends on cannot measure",
  async () => {
    const run = await look(
      "no clock",
      { sendsNothing: true, clock: "not-a-clock", log: times(21, line(40)) },
      replaying(600, "reads:21")
    );
    expect(
      {
        code: run.code,
        verdict: verdict(run),
        reason: run.stderr.includes("date -u +%s answered not-a-clock, not a count of seconds"),
        waits: run.lines.filter((text) => text.startsWith("read again")),
      },
      said(run)
    ).toEqual({
      code: 2,
      verdict: ["the first rows: stopped after 21 reads, 0 of them over 200 ms on the server"],
      reason: true,
      waits: [],
    });
  },
  rowLimit("short")
);

test(
  "reads the fleet's announcement in the text and the JSON form",
  async () => {
    const looks: Record<string, unknown> = {};
    for (const form of ["text", "json"] as const) {
      for (const near of ["the fleet's commit", "another commit", "another message"] as const) {
        const time = clock();
        const at = time.from - 3600;
        const entry =
          near === "another commit"
            ? announcementEntry(at, anotherSha, 0, form)
            : announcementEntry(at, fleetSha, 328_125_677, form);
        const run = await look(`announcement ${form} ${near}`, {
          announcement: [near === "another message" ? withAnotherMessage(entry) : entry],
        });
        const to = time.to();
        const since = secondsOf(
          /three hours start at (\S+):/.exec(run.lines.at(-1) ?? "")?.[1] ?? ""
        );
        looks[`${form}, ${near}`] = {
          code: run.code,
          since:
            since === at + 1
              ? "the entry's time"
              : since >= time.from && since <= to
                ? "now"
                : since,
          reads: readsOf(run),
        };
      }
    }
    const announced = { code: 3, since: "the entry's time", reads: [] };
    const fromNow = { ...announced, since: "now" };
    expect(looks).toEqual({
      "text, the fleet's commit": announced,
      "text, another commit": fromNow,
      "text, another message": fromNow,
      "json, the fleet's commit": announced,
      "json, another commit": fromNow,
      "json, another message": fromNow,
    });
  },
  rowLimit("short", "short", "short", "short", "short", "short")
);

test(
  "the probe reads its lines in the JSON form and in a mixed set as in the text form, and passes over another message, route, method, probe or container",
  async () => {
    const read: Record<string, unknown> = {};
    for (const form of ["text", "json", "mixed"] as const) {
      const run = await look(`forms ${form}`, {
        announcement: servedLong(),
        log: [
          ...inForm([...distinct.map((ms) => line(ms)), ...otherLines], form),
          capturedTextRequest,
          capturedBrokerEntry,
        ],
      });
      read[form] = { code: run.code, verdict: verdict(run) };
    }
    const wanted = {
      code: 0,
      verdict: ["the first rows: p90 180 ms over 200 reads, at most 200 ms"],
    };
    expect(read).toEqual({ text: wanted, json: wanted, mixed: wanted });
  },
  rowLimit("short", "short", "short")
);
