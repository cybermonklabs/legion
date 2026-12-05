/** What `e2e/acceptance/priorities-production.sh` decides, the look at production's priorities
 *  read that the check c-both-forms-production runs: each look that waits (exit 3) and the line it
 *  ends on, each look that cannot measure (exit 2), and the verdict a look reads (exit 0 or 1): the
 *  full read's from people's access log lines of GET /api/v1/priorities, told from a summary by
 *  each line's `bytes` and from a probe's by its `user_agent`, and the summary's from the lines of
 *  the probe of 200 reads of GET /api/v1/priorities?summary=true that the look sends itself.
 *
 *  Every row runs the script with stand-ins for each program that reaches past this host or reads
 *  its clock: `curl`, which answers Dispatch's /healthz and the summary from the row's own table
 *  and records each request's User-Agent and URL; `gh`, which answers GitHub's compare with the
 *  row's status and records its arguments; `gcloud`, which answers the `logging read` of the
 *  fleet's announcement with the row's entries, the read of the probe's lines with the row's probe
 *  lines, the probe id its filter names put in each, and the read of the three hours with the row's
 *  people's lines, and records its arguments; `sleep`, which records its argument and returns at
 *  once; and `date`, which answers `date -u +%s` with the row's own now and records its arguments.
 *  Each is a bash function the script's bash imports from its environment (`standInFunctions`), so
 *  the script runs unchanged and calls each by the name it calls the program by. So every time a
 *  row reads is the row's own, PROBE_AT among them, and a row holds the exact line the script
 *  prints; the script's 30 s pauses between reads of the probe's lines cost nothing, and the rows
 *  count them. DISPATCH_URL names a host no row reaches. What this file shares with
 *  `priority-list-production.test.ts`, the stand-in `gh` and the answer to a read of a probe's
 *  lines among it, is `production-look-fixture.ts`'s.
 *
 *  A row of the negative control (WINDOW_START) has a `curl` and a `gh` that fail and are recorded
 *  where they run, so the row holds that the look tested no commit of the fleet and sent no probe.
 *  A row that replays an earlier probe (PROBE_ID, PROBE_AT and PROBE_STOPPED given) has a `curl`
 *  that fails at the summary and is recorded where it runs, so the row holds that the look sent no
 *  read of it.
 */

import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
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
  logReadRefused,
  logReadRefusedReason,
  lookEnv,
  mergeSha,
  nonce,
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
} from "./production-look-fixture";

/** The host's clock in every row that names none of its own. */
const now = "2026-11-25T12:00:00Z";
/** PROBE_AT of the probe a look sends at `now`: one minute before it. */
const probeAt = "2026-11-25T11:59:00Z";

/** The URLs a look reads of Dispatch: /healthz, and the summary its probe reads. */
const healthzUrl = `${dispatchUrl}/healthz`;
const summaryUrl = `${dispatchUrl}/api/v1/priorities?summary=true`;

/** The arguments of `gh` for GitHub's compare of MERGE_SHA with `anotherSha`. */
const anotherCompare = `api repos/cybermonklabs/legion/compare/${mergeSha}...${anotherSha} --jq .status`;

/** What the stand-ins answer in one look. */
interface Production {
  /** /healthz's `fleet_commit`: `fleetSha` unless given, null where no one build serves. */
  readonly fleetCommit?: string | null;
  /** Whether /healthz gives no answer: `curl` then fails as an unreachable host makes it. */
  readonly healthzDown?: boolean;
  /** The status GitHub's compare answers, `ahead` unless given, or `unanswered` where `gh`
   *  fails. */
  readonly compare?: string;
  /** The status GitHub's compare of MERGE_SHA with `anotherSha` answers, where it differs from
   *  `compare`. */
  readonly anotherCompare?: string;
  /** Whether this look must test no commit: `curl` and `gh` then record the call and fail. */
  readonly testsNoCommit?: boolean;
  /** Whether this look must send no read of the summary: `curl` then records it and fails. */
  readonly sendsNoProbe?: boolean;
  /** Whether curl times every read of the summary at 1.5 s; each takes 40 ms otherwise. */
  readonly slowProbe?: boolean;
  /** The status every read of the summary answers, 200 unless given. */
  readonly summaryStatus?: number;
  /** Whether every read of the summary answers its two counts as text, not numbers. */
  readonly countsAsText?: boolean;
  /** People's lines: the text `gcloud logging read` answers the read of the three hours, a line
   *  each. */
  readonly log?: readonly string[];
  /** Whether that read fails, as a refused read does. */
  readonly logRefused?: boolean;
  /** The probe's lines: the text it answers a read of the probe's lines, a line each, `@PROBE@`
   *  standing for the probe id. */
  readonly probeLog?: readonly string[];
  /** How many reads of the probe's lines answer nothing before the reads that answer `probeLog`. */
  readonly lateReads?: number;
  /** What `gcloud logging read` answers the read of the fleet's announcement (`Announcement`). */
  readonly announcement?: Announcement;
  /** The time `date -u +%s` answers, `now` unless given. */
  readonly clock?: string;
}

/** The five stand-ins of a look, as its environment carries them (`standInFunctions`), and the
 *  people's lines in `dir`/log and the probe's in `dir`/probe-log. What they record goes beside
 *  them in `dir`. */
function standIns(dir: string, production: Production): Record<string, string> {
  // `$FUNCNAME` names the stand-in, curl or gh, whose function runs the line.
  const refuse = production.testsNoCommit
    ? ['echo "$FUNCNAME: this look was to test no commit of the fleet" >&2', "return 7"]
    : [];
  const count = production.countsAsText ? '"3"' : "3";
  const summary = `{"priorities":[],"work_under_no_priority":{"count":${count}},"priority_work_parked":{"count":1}}`;
  const time = production.slowProbe ? "1.500000" : "0.040000";
  const curl = [
    ...curlArguments,
    `printf '%s %s\\n' "$agent" "$url" >>'${join(dir, "curl-calls")}'`,
    ...refuse,
    ...(production.healthzDown
      ? [
          "echo 'curl: (6) Could not resolve host: dispatch.internal.example' >&2",
          "printf '000'",
          "return 6",
        ]
      : []),
    "case $url in",
    `  */healthz) printf '%s' '${healthz(production.fleetCommit)}' >"$out"; echo '200 0.012000' ;;`,
    ...(production.sendsNoProbe
      ? [`  *'?summary=true') echo 'curl: this look was to send no probe' >&2; return 7 ;;`]
      : []),
    `  *'/api/v1/priorities?summary=true') printf '%s' '${summary}' >"$out"; echo '${production.summaryStatus ?? 200} ${time}' ;;`,
    `  *) echo "curl: no answer for $url" >&2; return 6 ;;`,
    "esac",
  ];
  const another =
    production.anotherCompare === undefined
      ? []
      : [
          `[[ "$*" != *"...${anotherSha} "* ]] || { echo '${production.anotherCompare}'; return 0; }`,
        ];
  const gcloud = [
    gcloudRecord(dir),
    ...announcementAnswer(production.announcement),
    ...(production.logRefused ? logReadRefused : []),
    ...probeLogAnswer(dir, "priorities-production", production.lateReads, "probe-log"),
    `cat '${join(dir, "log")}'`,
  ];
  const sleep = [`printf '%s\\n' "$*" >>'${join(dir, "sleeps")}'`];
  const epoch = Date.parse(production.clock ?? now) / 1000;
  const date = [
    `printf '%s\\n' "$*" >>'${join(dir, "date-calls")}'`,
    `[ "$*" = '-u +%s' ] || { echo "date: the stand-in answers -u +%s alone, not $*" >&2; return 64; }`,
    `echo ${epoch}`,
  ];
  writeFileSync(
    join(dir, "probe-log"),
    (production.probeLog ?? []).map((line) => `${line}\n`).join("")
  );
  return standInFunctions(
    dir,
    { curl, gh: gh(dir, production.compare, [...refuse, ...another]), gcloud, sleep, date },
    production.log
  );
}

/** What one look did: what it printed, and what the stand-ins recorded: each request `curl` was
 *  asked for, the arguments of each `gh`, `gcloud` and `date` call, and each pause `sleep` was
 *  asked for. */
interface Look extends Printed {
  readonly requests: readonly { readonly agent: string; readonly url: string }[];
  readonly gh: readonly string[];
  readonly gcloud: readonly (readonly string[])[];
  readonly date: readonly string[];
  readonly sleeps: readonly string[];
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
  const functions = standIns(dir, production);
  const run = await runBounded({
    argv: ["bash", "e2e/acceptance/priorities-production.sh"],
    bound: "short",
    cwd: dispatchPackage,
    env: lookEnv(label, functions, { ...requiredInputs, ...inputs }),
    from: import.meta.url,
  });
  return {
    ...printed(run),
    requests: recorded(dir, "curl-calls").map((line) => {
      const space = line.indexOf(" ");
      return { agent: line.slice(0, space), url: line.slice(space + 1) };
    }),
    gh: recorded(dir, "gh-calls"),
    gcloud: gcloudCalls(dir),
    date: recorded(dir, "date-calls"),
    sleeps: recorded(dir, "sleeps"),
  };
}

/** How many programs past the host a look ran: curl, gh and gcloud. */
function reads(run: Look): number {
  return run.requests.length + run.gh.length + run.gcloud.length;
}

/** How many reads of the summary a look sent. */
function summaryReads(run: Look): number {
  return run.requests.filter(({ url }) => url === summaryUrl).length;
}

/** One access log line (`requestLine`) for a read of the priorities that took `elapsed` ms and
 *  sent `bytes`. */
function accessLine(
  elapsed: number,
  bytes: number,
  {
    status = 200,
    method = "GET",
    route = "/api/v1/priorities",
    agent = '"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko)"',
  }: { status?: number; method?: string; route?: string; agent?: string } = {}
): string {
  return requestLine({
    method,
    route,
    path: "/api/v1/priorities",
    callerKind: "user",
    caller: "someone@example.com",
    agent,
    status,
    elapsed,
    bytes,
  });
}

/** The bytes of a full read and of a summary, as production's lines carry them. */
const fullBytes = 25550;
const summaryBytes = 151;

/** A line of the full read, and of a summary a person sent, for each time of `elapsed`. */
function fullLines(elapsed: readonly number[], bytes = fullBytes): string[] {
  return elapsed.map((ms) => accessLine(ms, bytes));
}
function summaryLines(elapsed: readonly number[], bytes = summaryBytes): string[] {
  return elapsed.map((ms) => accessLine(ms, bytes));
}

/** One line of the probe's read of the summary that took `elapsed` ms, by the probe `probe`:
 *  `@PROBE@`, the probe id the read of the probe's lines names, unless given. */
function probeLogLine(
  elapsed: number,
  {
    status = 200,
    method = "GET",
    route = "/api/v1/priorities",
    probe = "@PROBE@",
  }: { status?: number; method?: string; route?: string; probe?: string } = {}
): string {
  return accessLine(elapsed, summaryBytes, {
    status,
    method,
    route,
    agent: `priorities-production/${probe}/summary`,
  });
}

/** The probe's lines, one for each time of `elapsed`. */
function probeLogLines(elapsed: readonly number[]): string[] {
  return elapsed.map((ms) => probeLogLine(ms));
}

/** Lines the gcloud filter may hand back of the three hours that are no GET of the route answered
 *  200. Each took 9 s, so counting any of them in the full read changes its verdict. The first four
 *  are lines of the route, which the count of the route's lines holds; the rest are not. */
const otherLines = [
  accessLine(9000, 400, { method: "POST", status: 201 }),
  accessLine(9000, 120, { status: 500 }),
  accessLine(9000, fullBytes, { status: 304 }),
  accessLine(9000, summaryBytes, {
    status: 500,
    agent: '"probe status=200 elapsed_ms=5 bytes=151 x"',
  }),
  accessLine(9000, fullBytes, { route: "/api/v1/priorities/{id}" }),
  accessLine(9000, fullBytes, { route: "/api/v1/priorities/{id}/relations" }),
  'time=2026-11-25T09:00:00.000Z level=WARN msg="dispatch: request used the previous shared token" route=/api/v1/priorities',
  "",
];

/** Lines the gcloud filter may hand back of the probe that are no line of its read of the summary.
 *  Each took 9 s and answered 500, so counting any of them changes the summary's verdict. */
const otherProbeLines = [
  probeLogLine(9000, { status: 500, route: "/api/v1/priorities/{id}" }),
  probeLogLine(9000, { status: 500, method: "POST" }),
  probeLogLine(9000, { status: 500, probe: `${fleetSha}/fedcba9876543210` }),
  'time=2026-11-25T12:00:00.000Z level=WARN msg="dispatch: request used the previous shared token" user_agent=priorities-production/@PROBE@/summary',
  "",
];

/** The regular expressions of the check's `run`, each line it greps the log for. */
const passingLines = [
  /^the full read: p90 [0-9]+ ms over [0-9]+ reads, at most 200 ms$/,
  /^the summary: p90 [0-9]+ ms over 200 reads, at most 200 ms$/,
];

/** The lines of the verdict a look reads from the log. */
function verdict(run: Look): string[] {
  return run.lines.filter((line) => /^the (full read|summary): /.test(line));
}

/** The `gcloud` arguments of a look at the three hours from `start` to `end`. */
function logRead(start: string, end: string): string[] {
  return accessLogRead(
    'textPayload:"route=/api/v1/priorities "',
    `timestamp>="${start}"`,
    `timestamp<"${end}"`
  );
}

/** The `gcloud` arguments of a look's read of the lines of probe `id`, from `at` to two hours
 *  after it. */
function probeLogRead(id: string, at: string): string[] {
  return accessLogRead(
    `textPayload:"user_agent=priorities-production/${id}/"`,
    `timestamp>="${at}"`,
    `timestamp<="${stamp(secondsOf(at) + 7200)}"`
  );
}

/** The values of a look whose three hours have passed: they start four hours before `now`. */
const settled = { FLEET_SINCE: "2026-11-25T08:00:00Z", FLEET_COMMIT: fleetSha };
/** The line a look at a fleet that carries the merge prints before it reads the log. */
const carriesLine = `production's fleet serves ${fleetSha}, which carries ${mergeSha} (GitHub's compare: ahead): this look reads the three hours from 2026-11-25T08:00:00Z`;
/** The full read's two lines over the 200 lines of `fullLines(distinct)`. */
const fullFast = [
  "the full read: p90 180 ms over 200 reads, at most 200 ms",
  "the full read: smallest 25550 bytes, largest 25550 bytes",
];

/** The inputs of a look that replays a probe of `commit` sent at `at`, after the settled hours. */
function replaying(at: string, stopped = "none", commit = fleetSha): Record<string, string> {
  return { ...settled, PROBE_ID: `${commit}/${nonce}`, PROBE_AT: at, PROBE_STOPPED: stopped };
}

const directories = temporaryDirectories("priorities-production");

for (const [unset, reason] of [
  ["DISPATCH_URL", "required environment variable DISPATCH_URL is unset"],
  ["DISPATCH_TOKEN", "set DISPATCH_TOKEN or DISPATCH_TOKEN_FILE to an agent bearer"],
  ["MERGE_SHA", "required environment variable MERGE_SHA is unset"],
  ["LOGGING_PROJECT", "required environment variable LOGGING_PROJECT is unset"],
] as const) {
  test(
    `a look with ${unset === "DISPATCH_TOKEN" ? "no bearer" : `${unset} unset`} cannot measure, and reads nothing`,
    async () => {
      const run = await look(`unset-${unset}`, {}, { [unset]: undefined });
      expect(
        { code: run.code, reason: run.stderr.includes(reason), reads: reads(run) },
        said(run)
      ).toEqual({ code: 2, reason: true, reads: 0 });
    },
    rowLimit("short")
  );
}

for (const [label, inputs, reason] of [
  ["MERGE_SHA of 7 digits", { MERGE_SHA: "4f1c2b9" }, "MERGE_SHA is 4f1c2b9"],
  [
    "a FLEET_SINCE this script does not print",
    { FLEET_SINCE: "yesterday" },
    "FLEET_SINCE is yesterday",
  ],
  [
    "a WINDOW_START this script does not print",
    { WINDOW_START: "2026-11-23 20:00" },
    "WINDOW_START is 2026-11-23 20:00",
  ],
  [
    "both FLEET_SINCE and WINDOW_START",
    { FLEET_SINCE: settled.FLEET_SINCE, WINDOW_START: "2026-11-23T20:00:00Z" },
    "FLEET_SINCE and WINDOW_START both name the start of the three hours",
  ],
  ["PROBE_ID alone", { PROBE_ID: `${fleetSha}/${nonce}` }, "come together"],
  [
    "a PROBE_STOPPED of another look's form",
    replaying("2026-11-25T11:30:00Z", "page:21"),
    "PROBE_STOPPED is page:21, not none or a form and the reads sent of it, as summary:21",
  ],
  [
    "a PROBE_STOPPED before the 21st read",
    replaying("2026-11-25T11:30:00Z", "summary:20"),
    "PROBE_STOPPED is summary:20: a probe stops after 21 to 200 reads of a form",
  ],
  [
    "a probe beside WINDOW_START",
    {
      WINDOW_START: "2026-11-23T20:00:00Z",
      PROBE_ID: `${fleetSha}/${nonce}`,
      PROBE_AT: "2026-11-25T11:30:00Z",
      PROBE_STOPPED: "none",
    },
    "WINDOW_START sends no probe and reads none back",
  ],
] as const) {
  test(
    `a look with ${label} cannot measure, and reads nothing`,
    async () => {
      const run = await look(`malformed-${label}`, {}, inputs);
      expect(
        { code: run.code, reason: run.stderr.includes(reason), reads: reads(run) },
        said(run)
      ).toEqual({ code: 2, reason: true, reads: 0 });
    },
    rowLimit("short")
  );
}

test(
  "a /healthz that gives no answer cannot be measured, and the look reads no log",
  async () => {
    const run = await look("healthz-down", { healthzDown: true }, settled);
    expect(
      {
        code: run.code,
        reason: run.stderr.includes(
          `GET ${dispatchUrl}/healthz got no answer: curl: (6) Could not resolve host`
        ),
        compares: run.gh.length,
        logReads: run.gcloud.length,
      },
      said(run)
    ).toEqual({ code: 2, reason: true, compares: 0, logReads: 0 });
  },
  rowLimit("short")
);

for (const [label, production, wanted] of [
  [
    "a fleet behind the merge",
    { compare: "behind" },
    `production's fleet serves ${fleetSha}, which does not carry ${mergeSha} (GitHub's compare: behind)`,
  ],
  [
    "a fleet diverged from the merge",
    { compare: "diverged" },
    `production's fleet serves ${fleetSha}, which does not carry ${mergeSha} (GitHub's compare: diverged)`,
  ],
  [
    "a fleet that serves no one commit",
    { fleetCommit: null },
    "production's fleet serves no one commit: GET /healthz answered HTTP 200 with fleet_commit null",
  ],
  [
    "a compare GitHub does not answer",
    { compare: "unanswered" },
    `GitHub did not answer whether ${fleetSha} carries ${mergeSha}: HTTP 502: Bad Gateway (https://api.github.com/repos/cybermonklabs/legion/compare) `,
  ],
] as const) {
  test(
    `${label} is a look that waits, and it reads no log`,
    async () => {
      const run = await look(`waits-${label}`, { ...production, log: otherLines }, settled);
      expect(
        {
          code: run.code,
          lines: run.lines,
          requests: run.requests,
          compares: run.gh,
          logReads: run.gcloud.length,
        },
        said(run)
      ).toEqual({
        code: 3,
        lines: [wanted],
        requests: [{ agent: "", url: healthzUrl }],
        compares: "fleetCommit" in production ? [] : [fleetCompare],
        logReads: 0,
      });
    },
    rowLimit("short")
  );
}

/** The epoch second of `now`, from which a row's announcement counts back. */
const nowSeconds = secondsOf(now);

/** The line that ends a look before the fleet's three hours have run: the commit the fleet
 *  serves, the start of the three hours, the time they end, and that start and the commit again
 *  as the next look takes them. */
function waitingLine(since: string, ends: string): string {
  return `production's fleet serves ${fleetSha}, and its three hours start at ${since}: read again at or after ${ends} with FLEET_SINCE=${since} FLEET_COMMIT=${fleetSha}`;
}

for (const [label, inputs, nanoseconds, since, ends] of [
  ["on a first look", {}, 0, "2026-11-25T11:00:00Z", "2026-11-25T14:00:00Z"],
  [
    "an earlier look's FLEET_SINCE before the announcement, for that commit",
    settled,
    0,
    "2026-11-25T11:00:00Z",
    "2026-11-25T14:00:00Z",
  ],
  [
    "a fraction of a second counted as a whole one",
    {},
    328_125_677,
    "2026-11-25T11:00:01Z",
    "2026-11-25T14:00:01Z",
  ],
] as const) {
  test(
    `a fleet whose newest announcement names its commit an hour ago waits three hours from that time, ${label}`,
    async () => {
      const run = await look(
        `announced-waiting-${label}`,
        { announcement: [announcementEntry(nowSeconds - 3600, fleetSha, nanoseconds)] },
        inputs
      );
      expect({ code: run.code, lines: run.lines, logReads: run.gcloud }, said(run)).toEqual({
        code: 3,
        lines: [waitingLine(since, ends)],
        logReads: [announcementRead],
      });
    },
    rowLimit("short")
  );
}

test(
  "a fleet whose newest announcement names its commit four hours ago has served its three hours: the look reads those hours, not the three before now, and then sends its probe",
  async () => {
    const run = await look("announced-settled", {
      announcement: [announcementEntry(nowSeconds - 4 * 3600, fleetSha)],
      log: fullLines(distinct),
      probeLog: probeLogLines(distinct),
    });
    const probe = probeOf(run);
    expect({ code: run.code, verdict: verdict(run), logReads: run.gcloud }, said(run)).toEqual({
      code: 0,
      verdict: [...fullFast, "the summary: p90 180 ms over 200 reads, at most 200 ms"],
      logReads: [
        announcementRead,
        logRead("2026-11-25T08:00:00Z", "2026-11-25T11:00:00Z"),
        probeLogRead(probe.id, probeAt),
      ],
    });
  },
  rowLimit("short")
);

test(
  "an earlier look's FLEET_SINCE past the announcement stands: the three hours it named are the ones this look reads",
  async () => {
    const run = await look(
      "window-advanced",
      {
        announcement: [announcementEntry(secondsOf("2026-11-25T05:00:00Z"), fleetSha)],
        log: fullLines(distinct),
        probeLog: probeLogLines(distinct),
      },
      settled
    );
    expect(
      { code: run.code, lines: run.lines.slice(0, 2), logReads: run.gcloud.slice(0, 2) },
      said(run)
    ).toEqual({
      code: 0,
      lines: [
        carriesLine,
        "the log from 2026-11-25T08:00:00Z to 2026-11-25T11:00:00Z holds 200 lines of route /api/v1/priorities, 200 of them GET answered 200, 0 of those sent by a probe",
      ],
      logReads: [announcementRead, logRead("2026-11-25T08:00:00Z", "2026-11-25T11:00:00Z")],
    });
  },
  rowLimit("short")
);

/** What the read of the fleet's announcement answers where it does not say when the fleet began
 *  to serve `fleetSha`. Each entry is four hours before `now`, so a look that counted from it
 *  would not wait. */
const silentAnnouncements: readonly (readonly [string, readonly string[]])[] = [
  ["names another commit", [announcementEntry(nowSeconds - 4 * 3600, anotherSha)]],
  [
    "names another commit, whose entry holds no time as Logging writes one",
    [announcementEntry(nowSeconds - 4 * 3600, anotherSha).replace(/^[^\t]*/, "yesterday")],
  ],
  ["finds no line", []],
];

for (const [label, announcement] of silentAnnouncements) {
  test(
    `a look whose read of the fleet's announcement ${label} counts as before: from now on a first look, and from the FLEET_SINCE an earlier look named for the fleet's commit`,
    async () => {
      const first = await look(`announcement-${label}-first`, {
        announcement,
        compare: "identical",
      });
      expect(
        { code: first.code, lines: first.lines, logReads: first.gcloud, clock: first.date },
        said(first)
      ).toEqual({
        code: 3,
        lines: [waitingLine(now, "2026-11-25T15:00:00Z")],
        logReads: [announcementRead],
        clock: ["-u +%s"],
      });

      const later = await look(
        `announcement-${label}-later`,
        { announcement },
        { FLEET_SINCE: "2026-11-25T11:00:00Z", FLEET_COMMIT: fleetSha }
      );
      expect({ code: later.code, lines: later.lines, logReads: later.gcloud }, said(later)).toEqual(
        {
          code: 3,
          lines: [waitingLine("2026-11-25T11:00:00Z", "2026-11-25T14:00:00Z")],
          logReads: [announcementRead],
        }
      );
    },
    rowLimit("short", "short")
  );
}

test(
  "a deploy during the wait starts the three hours over for the new commit",
  async () => {
    const run = await look(
      "fleet-deployed",
      {},
      { FLEET_SINCE: "2026-11-25T07:00:00Z", FLEET_COMMIT: anotherSha }
    );
    expect({ code: run.code, lines: run.lines, logReads: run.gcloud }, said(run)).toEqual({
      code: 3,
      lines: [waitingLine(now, "2026-11-25T15:00:00Z")],
      logReads: [announcementRead],
    });
  },
  rowLimit("short")
);

test(
  "a read of the fleet's announcement that gcloud fails cannot be measured, and the look reads no log",
  async () => {
    const run = await look("announcement-refused", { announcement: "refused" }, settled);
    expect(
      {
        code: run.code,
        reason: run.stderr.includes(logReadRefusedReason),
        verdict: verdict(run),
        logReads: run.gcloud,
      },
      said(run)
    ).toEqual({ code: 2, reason: true, verdict: [], logReads: [announcementRead] });
  },
  rowLimit("short")
);

test(
  "a look whose full read and probe are fast prints the two lines the check greps for and exits 0: the full read over people's lines at or above 2,048 bytes, the summary over the probe's 200 lines; its resume sends no read of the summary and reads the same",
  async () => {
    const log = [
      ...otherLines,
      ...fullLines(distinct.slice(0, 1), 2048),
      ...fullLines(distinct.slice(1, 199)),
      ...fullLines(distinct.slice(199), 90614),
      ...summaryLines(times(27, 90)),
      ...summaryLines([90], 2047),
    ];
    const probeLog = [...otherProbeLines, ...probeLogLines(distinct)];
    const run = await look("fast", { log, probeLog }, settled);
    const probe = probeOf(run);
    const threeHours = [
      carriesLine,
      "the log from 2026-11-25T08:00:00Z to 2026-11-25T11:00:00Z holds 232 lines of route /api/v1/priorities, 228 of them GET answered 200, 0 of those sent by a probe",
      "the three hours hold 28 summaries that people sent, below 2048 bytes: no verdict reads them",
      "the full read: p90 180 ms over 200 reads, at most 200 ms",
      "the full read: smallest 2048 bytes, largest 90614 bytes",
    ];
    const probeLines = [
      `the log holds lines of probe ${probe.id}: 200 of the summary`,
      "the summary: p90 180 ms over 200 reads, at most 200 ms",
    ];
    const logReads = [
      announcementRead,
      logRead("2026-11-25T08:00:00Z", "2026-11-25T11:00:00Z"),
      probeLogRead(probe.id, probeAt),
    ];
    expect(
      {
        code: run.code,
        grepped: passingLines.map(
          (line) => run.lines.filter((printed) => line.test(printed)).length
        ),
        lines: run.lines,
        probeCommit: probe.id.slice(0, 40),
        requests: run.requests,
        compares: run.gh,
        logReads: run.gcloud,
        sleeps: run.sleeps,
      },
      said(run)
    ).toEqual({
      code: 0,
      grepped: [1, 1],
      lines: [
        ...threeHours,
        "the summary by curl's clock: p90 40 ms over 200 reads",
        `PROBE_ID=${probe.id} PROBE_AT=${probeAt} PROBE_STOPPED=none`,
        ...probeLines,
      ],
      probeCommit: fleetSha,
      requests: [
        { agent: "", url: healthzUrl },
        ...times(200, { agent: `priorities-production/${probe.id}/summary`, url: summaryUrl }),
      ],
      compares: [fleetCompare],
      logReads,
      sleeps: [],
    });

    const resume = await look(
      "fast-resume",
      { sendsNoProbe: true, log, probeLog },
      { ...settled, PROBE_ID: probe.id, PROBE_AT: probe.at, PROBE_STOPPED: probe.stopped }
    );
    expect(
      {
        code: resume.code,
        lines: resume.lines,
        requests: resume.requests,
        compares: resume.gh,
        logReads: resume.gcloud,
      },
      said(resume)
    ).toEqual({
      code: 0,
      lines: [
        ...threeHours,
        `PROBE_ID given: this look sends nothing and reads back the lines of probe ${probe.id}`,
        ...probeLines,
      ],
      requests: [{ agent: "", url: healthzUrl }],
      compares: [fleetCompare],
      logReads,
    });
  },
  rowLimit("short", "short")
);

test(
  "people's summaries, below 2,048 bytes, count in no verdict however slow they are",
  async () => {
    const run = await look(
      "people-summaries",
      {
        log: [
          ...fullLines(times(200, 90)),
          ...summaryLines(times(300, 9000)),
          ...summaryLines(times(5, 9000), 2047),
        ],
        probeLog: probeLogLines(times(200, 60)),
      },
      settled
    );
    expect(
      {
        code: run.code,
        people: run.lines.filter((line) => line.startsWith("the three hours hold")),
        verdict: verdict(run),
      },
      said(run)
    ).toEqual({
      code: 0,
      people: [
        "the three hours hold 305 summaries that people sent, below 2048 bytes: no verdict reads them",
      ],
      verdict: [
        "the full read: p90 90 ms over 200 reads, at most 200 ms",
        "the full read: smallest 25550 bytes, largest 25550 bytes",
        "the summary: p90 60 ms over 200 reads, at most 200 ms",
      ],
    });
  },
  rowLimit("short")
);

test(
  "a probe's own lines in the three hours count in neither form, whatever their bytes; a person's user agent that holds the probe's name inside its text counts",
  async () => {
    const earlier = `priorities-production/${fleetSha}/fedcba9876543210/summary`;
    const log = [
      ...fullLines(times(200, 90)),
      // An earlier probe's lines, whose user agent the log writes bare, of either form's bytes.
      ...times(30, accessLine(9000, fullBytes, { agent: earlier })),
      ...times(30, accessLine(9000, summaryBytes, { agent: earlier })),
      // A user agent that starts with the probe's name, which the log quotes for its space.
      accessLine(9000, fullBytes, { agent: `"${earlier} x"` }),
      // People's user agents, each quoted, that hold the probe's name or its field only inside.
      accessLine(90, fullBytes, { agent: `"x ${earlier}"` }),
      accessLine(90, fullBytes, { agent: `"x user_agent=${earlier}"` }),
      accessLine(90, fullBytes, { agent: '"a\\" user_agent=\\"priorities-production/b"' }),
    ];
    const run = await look(
      "probe-lines-in-full",
      { log, probeLog: probeLogLines(times(200, 60)) },
      settled
    );
    expect(
      { code: run.code, lines: run.lines.slice(1, 5), verdict: verdict(run).at(-1) },
      said(run)
    ).toEqual({
      code: 0,
      lines: [
        "the log from 2026-11-25T08:00:00Z to 2026-11-25T11:00:00Z holds 264 lines of route /api/v1/priorities, 264 of them GET answered 200, 61 of those sent by a probe",
        "the three hours hold 0 summaries that people sent, below 2048 bytes: no verdict reads them",
        "the full read: p90 90 ms over 203 reads, at most 200 ms",
        "the full read: smallest 25550 bytes, largest 25550 bytes",
      ],
      verdict: "the summary: p90 60 ms over 200 reads, at most 200 ms",
    });
  },
  rowLimit("short")
);

test(
  "the summary's negative control: probe lines of 250 ms put the summary over 200 ms, and the look fails",
  async () => {
    const run = await look(
      "summary-slow",
      { log: fullLines(distinct), probeLog: probeLogLines(times(200, 250)) },
      settled
    );
    expect(
      {
        code: run.code,
        verdict: verdict(run),
        stopped: probeOf(run).stopped,
        reads: summaryReads(run),
      },
      said(run)
    ).toEqual({
      code: 1,
      verdict: [...fullFast, "the summary: p90 250 ms over 200 reads, over 200 ms"],
      stopped: "none",
      reads: 200,
    });
  },
  rowLimit("short")
);

test(
  "the summary's negative control: 21 reads over 1,000 ms by curl's clock stop the probe, and its 21 lines over 200 ms fail the summary",
  async () => {
    const run = await look(
      "summary-stopped",
      { slowProbe: true, log: fullLines(distinct), probeLog: probeLogLines(times(21, 1300)) },
      settled
    );
    const probe = probeOf(run);
    expect(
      {
        code: run.code,
        client: run.lines.filter((line) => line.includes("by curl's clock")),
        probe: run.lines.filter((line) => line.startsWith("PROBE_ID=")),
        verdict: verdict(run),
        reads: summaryReads(run),
      },
      said(run)
    ).toEqual({
      code: 1,
      client: ["the summary by curl's clock: p90 1500 ms over 21 reads"],
      probe: [`PROBE_ID=${probe.id} PROBE_AT=${probeAt} PROBE_STOPPED=summary:21`],
      verdict: [...fullFast, "the summary: p90 1300 ms over 21 reads, over 200 ms"],
      reads: 21,
    });
  },
  rowLimit("short")
);

test(
  "the summary's negative control: one line of the probe whose status is 500 fails the look",
  async () => {
    const run = await look(
      "summary-500",
      {
        log: fullLines(distinct),
        probeLog: [...probeLogLines(distinct.slice(1)), probeLogLine(200, { status: 500 })],
      },
      settled
    );
    expect({ code: run.code, verdict: verdict(run) }, said(run)).toEqual({
      code: 1,
      verdict: [
        ...fullFast,
        "the summary: p90 180 ms over 200 reads, at most 200 ms",
        "the summary: 1 of its lines answered a status other than 200 (500)",
      ],
    });
  },
  rowLimit("short")
);

test(
  "the p90 of 200 reads is the 180th in order: 20 reads over 200 ms leave a form at most 200 ms, and 21 put it over",
  async () => {
    const run = await look(
      "p90-rank",
      {
        log: fullLines([...times(10, 120), ...times(20, 450), ...times(170, 120)]),
        probeLog: probeLogLines([...times(21, 450), ...times(179, 120)]),
      },
      settled
    );
    expect({ code: run.code, verdict: verdict(run) }, said(run)).toEqual({
      code: 1,
      verdict: [
        "the full read: p90 120 ms over 200 reads, at most 200 ms",
        "the full read: smallest 25550 bytes, largest 25550 bytes",
        "the summary: p90 450 ms over 200 reads, over 200 ms",
      ],
    });
  },
  rowLimit("short")
);

test(
  "a probe stopped by 21 slow reads whose lines hold fewer over 200 ms is a look that waits an hour for a new probe",
  async () => {
    const run = await look(
      "stopped-slow-network",
      {
        slowProbe: true,
        log: fullLines(distinct),
        probeLog: probeLogLines([...times(16, 150), ...times(5, 900)]),
      },
      settled
    );
    expect(
      { code: run.code, verdict: verdict(run), last: run.lines.at(-1), reads: summaryReads(run) },
      said(run)
    ).toEqual({
      code: 3,
      verdict: [
        ...fullFast,
        "the summary: stopped after 21 reads, 5 of them over 200 ms on the server",
      ],
      last: "read again at or after 2026-11-25T13:00:00Z with no PROBE_ID",
      reads: 21,
    });
  },
  rowLimit("short")
);

test(
  "a full read with fewer than 200 reads still sends the probe, and waits for the next three hours with the probe's values, which the next look reads back without a read of the summary",
  async () => {
    const run = await look(
      "fewer",
      { log: fullLines(times(199, 90)), probeLog: probeLogLines(distinct) },
      settled
    );
    const probe = probeOf(run);
    expect({ code: run.code, verdict: verdict(run), last: run.lines.at(-1) }, said(run)).toEqual({
      code: 3,
      verdict: [
        "the full read: p90 90 ms over 199 reads, at most 200 ms",
        "the full read: smallest 25550 bytes, largest 25550 bytes",
        "the full read: 199 reads, fewer than 200",
        "the summary: p90 180 ms over 200 reads, at most 200 ms",
      ],
      last: `read again at or after 2026-11-25T14:00:00Z with FLEET_SINCE=2026-11-25T11:00:00Z FLEET_COMMIT=${fleetSha} PROBE_ID=${probe.id} PROBE_AT=${probeAt} PROBE_STOPPED=none`,
    });

    const next = await look(
      "fewer-next",
      {
        clock: "2026-11-25T14:00:00Z",
        sendsNoProbe: true,
        log: fullLines(distinct),
        probeLog: probeLogLines(distinct),
      },
      {
        FLEET_SINCE: "2026-11-25T11:00:00Z",
        FLEET_COMMIT: fleetSha,
        PROBE_ID: probe.id,
        PROBE_AT: probe.at,
        PROBE_STOPPED: probe.stopped,
      }
    );
    expect(
      {
        code: next.code,
        verdict: verdict(next),
        reads: summaryReads(next),
        logReads: next.gcloud.slice(1),
      },
      said(next)
    ).toEqual({
      code: 0,
      verdict: [...fullFast, "the summary: p90 180 ms over 200 reads, at most 200 ms"],
      reads: 0,
      logReads: [
        logRead("2026-11-25T11:00:00Z", "2026-11-25T14:00:00Z"),
        probeLogRead(probe.id, probeAt),
      ],
    });
  },
  rowLimit("short", "short")
);

test(
  "a full read with fewer than 200 reads beside a probe that owes a new one waits for the next three hours with no PROBE_ID",
  async () => {
    const run = await look(
      "fewer-restart",
      {
        slowProbe: true,
        log: fullLines(times(199, 90)),
        probeLog: probeLogLines(times(21, 150)),
      },
      settled
    );
    expect({ code: run.code, last: run.lines.at(-1) }, said(run)).toEqual({
      code: 3,
      last: `read again at or after 2026-11-25T14:00:00Z with FLEET_SINCE=2026-11-25T11:00:00Z FLEET_COMMIT=${fleetSha} and no PROBE_ID`,
    });
  },
  rowLimit("short")
);

test(
  "exit 1 comes before exit 3: a full read over 200 ms fails the look while it holds fewer than 200 reads and the probe owes a new one",
  async () => {
    const run = await look(
      "fail-before-wait",
      {
        slowProbe: true,
        log: fullLines(times(150, 700)),
        probeLog: probeLogLines(times(21, 150)),
      },
      settled
    );
    expect({ code: run.code, verdict: verdict(run), last: run.lines.at(-1) }, said(run)).toEqual({
      code: 1,
      verdict: [
        "the full read: p90 700 ms over 150 reads, over 200 ms",
        "the full read: smallest 25550 bytes, largest 25550 bytes",
        "the full read: 150 reads, fewer than 200",
        "the summary: stopped after 21 reads, 0 of them over 200 ms on the server",
      ],
      last: "the summary: stopped after 21 reads, 0 of them over 200 ms on the server",
    });
  },
  rowLimit("short")
);

test(
  "the negative control: WINDOW_START reads the three hours from that time, tests no commit of the fleet, sends no probe, and fails the slow full read",
  async () => {
    const log = [
      ...otherLines,
      ...fullLines([...times(2000, 1403), ...times(292, 2868)]),
      ...summaryLines([...times(3000, 150), ...times(451, 522)]),
    ];
    const run = await look(
      "control",
      { testsNoCommit: true, log },
      { WINDOW_START: "2026-11-23T20:00:00Z" }
    );
    const failed = /^the full read: p90 ([0-9]+) ms over [0-9]+ reads, over 200 ms$/.exec(
      run.lines.find((line) => line.startsWith("the full read: p90")) ?? ""
    );
    expect(
      {
        code: run.code,
        overBound: Number(failed?.[1]) > 200,
        grepped: passingLines.map((line) => run.lines.some((printed) => line.test(printed))),
        lines: run.lines,
        tested: run.requests.length + run.gh.length,
        logReads: run.gcloud,
      },
      said(run)
    ).toEqual({
      code: 1,
      overBound: true,
      grepped: [false, false],
      lines: [
        "WINDOW_START=2026-11-23T20:00:00Z: this look reads the three hours from that time and skips the test of the fleet's commit",
        "the log from 2026-11-23T20:00:00Z to 2026-11-23T23:00:00Z holds 5747 lines of route /api/v1/priorities, 5743 of them GET answered 200, 0 of those sent by a probe",
        "the three hours hold 3451 summaries that people sent, below 2048 bytes: no verdict reads them",
        "the full read: p90 2868 ms over 2292 reads, over 200 ms",
        "the full read: smallest 25550 bytes, largest 25550 bytes",
        "the summary: not read under WINDOW_START",
      ],
      tested: 0,
      logReads: [logRead("2026-11-23T20:00:00Z", "2026-11-23T23:00:00Z")],
    });
  },
  rowLimit("short")
);

test(
  "a WINDOW_START whose three hours are still to come is a look that waits, and it reads no log",
  async () => {
    const run = await look(
      "control-early",
      { testsNoCommit: true, log: otherLines },
      { WINDOW_START: "2026-11-25T10:00:00Z" }
    );
    expect({ code: run.code, last: run.lines.at(-1), reads: reads(run) }, said(run)).toEqual({
      code: 3,
      last: "the three hours from 2026-11-25T10:00:00Z end at 2026-11-25T13:00:00Z, which is still to come: read again at or after that time with WINDOW_START=2026-11-25T10:00:00Z",
      reads: 0,
    });
  },
  rowLimit("short")
);

test(
  "the negative control with fewer than 200 reads of the full read waits for the next three hours, and names WINDOW_START",
  async () => {
    const run = await look(
      "control-fewer",
      { testsNoCommit: true, log: fullLines(times(199, 90)) },
      { WINDOW_START: "2026-11-23T20:00:00Z" }
    );
    expect({ code: run.code, verdict: verdict(run), last: run.lines.at(-1) }, said(run)).toEqual({
      code: 3,
      verdict: [
        "the full read: p90 90 ms over 199 reads, at most 200 ms",
        "the full read: smallest 25550 bytes, largest 25550 bytes",
        "the full read: 199 reads, fewer than 200",
        "the summary: not read under WINDOW_START",
      ],
      last: "read again at or after 2026-11-24T02:00:00Z with WINDOW_START=2026-11-23T23:00:00Z",
    });
  },
  rowLimit("short")
);

test(
  "the negative control whose full read passes cannot be measured: WINDOW_START sends no probe, so the summary is not read",
  async () => {
    const run = await look(
      "control-fast",
      { testsNoCommit: true, log: fullLines(distinct) },
      { WINDOW_START: "2026-11-23T20:00:00Z" }
    );
    expect(
      {
        code: run.code,
        reason: run.stderr.includes(
          "WINDOW_START sends no probe: this look measured the full read alone, and not the summary"
        ),
        verdict: verdict(run),
        tested: run.requests.length + run.gh.length,
      },
      said(run)
    ).toEqual({
      code: 2,
      reason: true,
      verdict: [...fullFast, "the summary: not read under WINDOW_START"],
      tested: 0,
    });
  },
  rowLimit("short")
);

test(
  "a first answer of the summary that is not 200 cannot be measured, and the probe stops there",
  async () => {
    const run = await look(
      "first-503",
      { summaryStatus: 503, log: fullLines(distinct), probeLog: probeLogLines(distinct) },
      settled
    );
    expect(
      {
        code: run.code,
        reason: run.stderr.includes(
          "the summary: the first answer of GET /api/v1/priorities?summary=true is HTTP 503, not 200"
        ),
        reads: summaryReads(run),
        logReads: run.gcloud.length,
      },
      said(run)
    ).toEqual({ code: 2, reason: true, reads: 1, logReads: 2 });
  },
  rowLimit("short")
);

test(
  "a first answer of the summary that does not hold its two counts as numbers cannot be measured, and the probe stops there",
  async () => {
    const run = await look(
      "first-text-counts",
      { countsAsText: true, log: fullLines(distinct), probeLog: probeLogLines(distinct) },
      settled
    );
    expect(
      {
        code: run.code,
        reason: run.stderr.includes(
          "the summary: the first answer of GET /api/v1/priorities?summary=true holds no work_under_no_priority.count and priority_work_parked.count as numbers"
        ),
        reads: summaryReads(run),
        logReads: run.gcloud.length,
      },
      said(run)
    ).toEqual({ code: 2, reason: true, reads: 1, logReads: 2 });
  },
  rowLimit("short")
);

for (const [label, status, wanted] of [
  ["that does not carry the merge read another build: the look cannot measure", "behind", 2],
  ["that carries the merge is read back as the fleet's own", "ahead", 0],
] as const) {
  test(
    `a probe id of another commit ${label}, and sends no read of the summary`,
    async () => {
      const run = await look(
        `another-build-${status}`,
        {
          anotherCompare: status,
          sendsNoProbe: true,
          log: fullLines(distinct),
          probeLog: probeLogLines(distinct),
        },
        replaying("2026-11-25T11:30:00Z", "none", anotherSha)
      );
      expect(
        {
          code: run.code,
          refused: run.stderr.includes("it read another build"),
          compares: run.gh,
          reads: summaryReads(run),
        },
        said(run)
      ).toEqual({
        code: wanted,
        refused: wanted === 2,
        compares: [fleetCompare, anotherCompare],
        reads: 0,
      });
    },
    rowLimit("short")
  );
}

test(
  "a log that lacks lines of the probe within two hours of PROBE_AT is read every 30 s for 10 minutes, then the look waits naming the probe",
  async () => {
    const inputs = replaying("2026-11-25T11:30:00Z");
    const run = await look(
      "lines-missing",
      { sendsNoProbe: true, log: fullLines(distinct), probeLog: probeLogLines(times(20, 90)) },
      inputs
    );
    expect(
      {
        code: run.code,
        verdict: verdict(run),
        last: run.lines.at(-1),
        probeReads: run.gcloud.length - 2,
        sleeps: run.sleeps,
        reads: summaryReads(run),
      },
      said(run)
    ).toEqual({
      code: 3,
      verdict: [...fullFast, "the summary: 20 of the 200 reads sent are in the log"],
      last: `read again at or after 2026-11-25T12:10:00Z with PROBE_ID=${inputs.PROBE_ID} PROBE_AT=2026-11-25T11:30:00Z PROBE_STOPPED=none`,
      probeReads: 21,
      sleeps: times(20, "30"),
      reads: 0,
    });
  },
  rowLimit("short")
);

test(
  "a log that lacks lines of the probe two hours after PROBE_AT has lost them, and the look waits an hour for a new probe",
  async () => {
    const run = await look(
      "lines-lost",
      { sendsNoProbe: true, log: fullLines(distinct), probeLog: probeLogLines(times(20, 90)) },
      { ...replaying("2026-11-25T09:00:00Z"), FLEET_SINCE: "2026-11-25T05:00:00Z" }
    );
    expect({ code: run.code, ending: run.lines.slice(-2) }, said(run)).toEqual({
      code: 3,
      ending: [
        `the lines of probe ${fleetSha}/${nonce} the log lacks are lost: two hours have passed since PROBE_AT`,
        "read again at or after 2026-11-25T13:00:00Z with no PROBE_ID",
      ],
    });
  },
  rowLimit("short")
);

test(
  "a log that holds no line of the probe after 10 minutes cannot be measured",
  async () => {
    const run = await look(
      "no-line",
      { sendsNoProbe: true, log: fullLines(distinct), probeLog: [] },
      replaying("2026-11-25T11:30:00Z")
    );
    expect(
      {
        code: run.code,
        reason: run.stderr.includes(
          `no line of probe ${fleetSha}/${nonce} reached the log in 10 minutes: its User-Agent header did not reach it`
        ),
        probeReads: run.gcloud.length - 2,
        sleeps: run.sleeps.length,
      },
      said(run)
    ).toEqual({ code: 2, reason: true, probeReads: 21, sleeps: 20 });
  },
  rowLimit("short")
);

test(
  "a log whose lines of the probe come late is read again until it holds every line",
  async () => {
    const run = await look(
      "late-lines",
      {
        sendsNoProbe: true,
        log: fullLines(distinct),
        probeLog: probeLogLines(distinct),
        lateReads: 2,
      },
      replaying("2026-11-25T11:30:00Z")
    );
    expect(
      {
        code: run.code,
        verdict: verdict(run),
        probeReads: run.gcloud.length - 2,
        sleeps: run.sleeps,
      },
      said(run)
    ).toEqual({
      code: 0,
      verdict: [...fullFast, "the summary: p90 180 ms over 200 reads, at most 200 ms"],
      probeReads: 3,
      sleeps: ["30", "30"],
    });
  },
  rowLimit("short")
);

test(
  "a log read that fails cannot be measured",
  async () => {
    const run = await look("log-refused", { logRefused: true }, settled);
    expect(
      {
        code: run.code,
        reason: run.stderr.includes(logReadRefusedReason),
        verdict: verdict(run),
        reads: summaryReads(run),
      },
      said(run)
    ).toEqual({ code: 2, reason: true, verdict: [], reads: 0 });
  },
  rowLimit("short")
);

test(
  "a line of the route without its user_agent, status, elapsed_ms and bytes cannot be measured, and is named by its time",
  async () => {
    const torn =
      'time=2026-11-25T09:15:00.000Z level=INFO msg="dispatch: request" method=GET route=/api/v1/priorities path=/api/v1/priorities caller_kind=user';
    const run = await look(
      "torn-line",
      { log: [...fullLines(times(200, 50)), torn, ...summaryLines(times(200, 50))] },
      settled
    );
    expect(
      {
        code: run.code,
        reason: run.stderr.includes(
          "the line of /api/v1/priorities at 2026-11-25T09:15:00.000Z holds no user_agent, status, elapsed_ms and bytes"
        ),
        verdict: verdict(run),
        reads: summaryReads(run),
      },
      said(run)
    ).toEqual({ code: 2, reason: true, verdict: [], reads: 0 });
  },
  rowLimit("short")
);
