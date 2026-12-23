/** What `priorities-production.test.ts`, `priority-list-production.test.ts` and
 *  `priority-page-production.test.ts` share, the tests of the three looks at production whose
 *  common steps `e2e/acceptance/lib.sh` holds: the commits and the Dispatch every row names, the
 *  inputs every look requires, the stand-in `gh` and the parts of the stand-ins of `curl` and
 *  `gcloud` the files write alike, the answer of the stand-in `gcloud` to a read of a probe's
 *  lines, the bash functions every stand-in runs as, an access log line in each form a build of the
 *  server writes it and the Cloud Logging entry of a line, the entry of the fleet's announcement and
 *  the message it carries, the `gcloud logging read` a look runs, the line that ends a probe, the
 *  reads of what the stand-ins recorded, and the environment a look runs in. It also reads the
 *  Cloud Logging entries of lines a server that installs logging.NewCloudHandler wrote
 *  (`fixtures/dispatch-cloud-lines.json`), which `excerpt-log-lines.test.ts` takes its JSON lines
 *  from as well. It starts no process; each test file runs its look itself, through `runBounded`.
 *  Each helper that writes takes a directory of the test file's own `temporaryDirectories`, whose
 *  hooks remove it. */

import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { cloudLogFields, logFields } from "../../scripts/dispatch-log-line";
import { masked } from "./bounded-subprocess";

/** The directory each look runs from. */
export const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));

/** MERGE_SHA, and the commit production's fleet serves in every row that names none of its own. */
export const mergeSha = "4f1c2b9e8d7a6c5b4a39281706f5e4d3c2b1a090";
export const fleetSha = "9a8b7c6d5e4f30211203f4e5d6c7b8a9f0e1d2c3";
/** DISPATCH_URL in every row: a host no row reaches. */
export const dispatchUrl = "https://dispatch.internal.example";
/** The arguments of `gh` for GitHub's compare of MERGE_SHA with `fleetSha`. */
export const fleetCompare = `api repos/cybermonklabs/legion/compare/${mergeSha}...${fleetSha} --jq .status`;
/** LOGGING_PROJECT in every row, a made-up project. */
const loggingProject = "example-logging-project";

/** The inputs the looks require, the bearer made up. */
export const requiredInputs: Readonly<Record<string, string>> = {
  DISPATCH_URL: dispatchUrl,
  DISPATCH_TOKEN: "not-a-real-bearer",
  MERGE_SHA: mergeSha,
  LOGGING_PROJECT: loggingProject,
};

/** The 16 hex digits of a probe id a row that replays a probe makes up. */
export const nonce = "0123456789abcdef";

/** What one look printed: its exit code and output, and the lines of its stdout but the empty
 *  ones. */
export interface Printed {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
  readonly lines: readonly string[];
}

/** What `run`, one look's run, printed. */
export function printed(run: {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
}): Printed {
  return {
    code: run.code,
    stdout: run.stdout,
    stderr: run.stderr,
    lines: run.stdout.split("\n").filter((line) => line !== ""),
  };
}

/** What a row's failure says of a look: its exit code and all it printed. */
export function said({ code, stdout, stderr }: Printed): string {
  return ` The script exited ${code}. Its stdout read:\n${stdout || "(nothing)"}\nIts stderr read:\n${masked(stderr) || "(nothing)"}`;
}

/** The line that ends a probe, and the values it names. */
export const probeLine =
  /^PROBE_ID=([0-9a-f]{40}\/[0-9a-f]{16}) PROBE_AT=(\S+) PROBE_STOPPED=(\S+)$/;
export function probeOf(run: Printed): { id: string; at: string; stopped: string } {
  const match = run.lines.map((line) => probeLine.exec(line)).find((found) => found !== null);
  if (match === undefined) throw new Error(`no PROBE_ID line.${said(run)}`);
  return { id: match[1] ?? "", at: match[2] ?? "", stopped: match[3] ?? "" };
}

/** The environment of one look: the stand-ins `standIns` carries (`standInFunctions`), this
 *  process's HOME and TMPDIR, each of `inputs` but an undefined one, and `label` as
 *  DISPATCH_E2E_CASE, which the script never reads and which tells the cost lines apart. */
export function lookEnv(
  label: string,
  standIns: Readonly<Record<string, string>>,
  inputs: Readonly<Record<string, string | undefined>>
): Record<string, string> {
  const env: Record<string, string> = {
    DISPATCH_E2E_CASE: label,
    HOME: process.env.HOME ?? "",
    ...standIns,
    ...(process.env.TMPDIR === undefined ? {} : { TMPDIR: process.env.TMPDIR }),
  };
  for (const [name, value] of Object.entries(inputs)) {
    if (value !== undefined) env[name] = value;
  }
  return env;
}

/** /healthz's answer: its `fleet_commit` is `fleetCommit`, `fleetSha` where that is undefined,
 *  and null where no one build serves. */
export function healthz(fleetCommit: string | null | undefined): string {
  const fleet = fleetCommit === undefined ? fleetSha : fleetCommit;
  return JSON.stringify({ ok: true, commit: fleet, fleet_commit: fleet });
}

/** The head of a stand-in `curl`: it reads its arguments into `out` (-o), `agent` (-A) and `url`,
 *  each local to the call, and skips the value of each other option a look passes with one. */
export const curlArguments: readonly string[] = [
  "local out='' agent='' url=''",
  'while [ "$#" -gt 0 ]; do',
  "  case $1 in",
  "    -o) out=$2; shift ;;",
  "    -A) agent=$2; shift ;;",
  "    -w | -H | --max-time) shift ;;",
  "    -*) ;;",
  "    *) url=$1 ;;",
  "  esac",
  "  shift",
  "done",
];

/** A stand-in `gh` that records its arguments in `dir`/gh-calls, runs `before`, and answers
 *  GitHub's compare with `compare`, `ahead` where that is undefined, or fails as a 502 of GitHub's
 *  does where it is `unanswered`. */
export function gh(
  dir: string,
  compare: string | undefined,
  before: readonly string[] = []
): string[] {
  return [
    `printf '%s\\n' "$*" >>'${join(dir, "gh-calls")}'`,
    ...before,
    compare === "unanswered"
      ? "echo 'HTTP 502: Bad Gateway (https://api.github.com/repos/cybermonklabs/legion/compare)' >&2; return 1"
      : `echo '${compare ?? "ahead"}'`,
  ];
}

/** The line of a stand-in `gcloud` that records its arguments in `dir`/gcloud-calls: `call`,
 *  then each argument, each ended by a NUL, which `gcloudCalls` reads back. */
export function gcloudRecord(dir: string): string {
  return `{ printf 'call\\0'; printf '%s\\0' "$@"; } >>'${join(dir, "gcloud-calls")}'`;
}

/** The line of a stand-in `curl` that records the request it was asked for in `dir`/curl-calls:
 *  its User-Agent and its URL, as `curlArguments` read them, which `curlRequests` reads back. */
export function curlRecord(dir: string): string {
  return `printf '%s %s\\n' "$agent" "$url" >>'${join(dir, "curl-calls")}'`;
}

/** The lines of a stand-in `gcloud` that print the entries the shell command `source` writes, as
 *  `--format=json` prints them, in the `--format` the call names: as they are for `json`, and for
 *  `value(<key>,…)` the values of those keys of each entry, tab-separated, a key the entry lacks
 *  empty, as gcloud prints a value format. So a look that asks for another format than the entries
 *  it reads gets what gcloud would print it. */
export function printEntries(source: string): string[] {
  return [
    "local format=json format_argument=''",
    `for format_argument in "$@"; do [[ $format_argument != --format=* ]] || format=\${format_argument#--format=}; done`,
    `${source} | jq -r --arg format "$format" 'if $format == "json" then . else ($format | ltrimstr("value(") | rtrimstr(")") | split(",")) as $keys | .[] | [$keys[] as $key | .[$key] // ""] | join("\\t") end'`,
  ];
}

/** The lines of a stand-in `gcloud` that answer a read of a probe's lines, one whose filter names
 *  the User-Agent `<agent>/<probe id>` with `after` after it (`/`, before a form, unless given; the
 *  page's probe names no form), with the entries of `dir`/`log` with that probe id in place of each
 *  `@PROBE@` (`printEntries`), and return; the first `lateReads` such reads answer nothing, as a log
 *  the lines have not reached yet does. A read whose filter names no probe goes on past these
 *  lines. The probe id, a commit's 40 hex digits, a slash and 16 hex digits, is read with a glob and
 *  not a regular expression, which would set the script's own BASH_REMATCH. */
export function probeLogAnswer(
  dir: string,
  agent: string,
  lateReads = 0,
  log = "log",
  after = "/"
): string[] {
  const field = `user_agent=${agent}/`;
  const probeId = `${"[0-9a-f]".repeat(40)}/${"[0-9a-f]".repeat(16)}`;
  const count = join(dir, "probe-reads");
  return [
    "local reads=0 probe='' argument='' text=''",
    'for argument in "$@"; do',
    `  if [[ $argument == *${field}${probeId}${after}* ]]; then`,
    `    probe=\${argument#*${field}}`,
    `    probe=\${probe:0:57}`,
    "  fi",
    "done",
    "if [[ -n $probe ]]; then",
    `  read -r reads 2>/dev/null <'${count}' || reads=0`,
    "  reads=$((reads + 1))",
    `  printf '%s\\n' "$reads" >'${count}'`,
    `  ((reads > ${lateReads})) || return 0`,
    `  IFS= read -r -d '' text <'${join(dir, log)}' || true`,
    ...printEntries(`printf '%s' "\${text//@PROBE@/"$probe"}"`).map((line) => `  ${line}`),
    "  return 0",
    "fi",
  ];
}

/** Writes `log` into `dir`/log, as the JSON `gcloud logging read --format=json` prints
 *  (`logEntries`), and answers the environment that carries each
 *  stand-in of `bodies`, which is the lines of a bash function: a `BASH_FUNC_<name>%%` variable,
 *  the form in which bash exports a function, so the script's bash imports it and runs it in place
 *  of the program of that name, in the shell that calls it, starting no process. So a body ends
 *  with `return`, never `exit`, which would end the script's own shell, and declares `local` each
 *  variable it sets. Executables of the same names, in `dir`/bin, come first on PATH and only fail,
 *  so a shell that did not import a function reaches nothing past this host. */
export function standInFunctions(
  dir: string,
  bodies: Readonly<Record<string, readonly string[]>>,
  log: readonly LogLine[] = []
): Record<string, string> {
  const bin = join(dir, "bin");
  mkdirSync(bin, { recursive: true });
  const unreached = [
    "#!/bin/sh",
    `echo "$0: this row's stand-in function of that name did not reach the script's shell" >&2`,
    "exit 127",
    "",
  ].join("\n");
  const env: Record<string, string> = { PATH: `${bin}:${process.env.PATH ?? ""}` };
  for (const [name, body] of Object.entries(bodies)) {
    writeFileSync(join(bin, name), unreached, { mode: 0o755 });
    env[`BASH_FUNC_${name}%%`] = ["() {", ...body.map((line) => `  ${line}`), "}"].join("\n");
  }
  writeFileSync(join(dir, "log"), logEntries(log));
  return env;
}

/** The text of a file of `dir`, empty where the file is missing. Any other failure to read it
 *  throws. */
function recordedText(dir: string, name: string): string {
  try {
    return readFileSync(join(dir, name), "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return "";
    throw error;
  }
}

/** The lines a file of `dir` holds, none where the file is missing. */
export function recorded(dir: string, name: string): string[] {
  return recordedText(dir, name).split("\n").slice(0, -1);
}

/** The arguments of each run of the stand-in `gcloud` of `dir`, as `gcloudRecord` wrote them. */
export function gcloudCalls(dir: string): string[][] {
  return recordedText(dir, "gcloud-calls")
    .split("call\0")
    .slice(1)
    .map((call) => call.split("\0").slice(0, -1));
}

/** Each request the stand-in `curl` of `dir` was asked for, as `curlRecord` wrote it. */
export function curlRequests(dir: string): { agent: string; url: string }[] {
  return recorded(dir, "curl-calls").map((line) => {
    const space = line.indexOf(" ");
    return { agent: line.slice(0, space), url: line.slice(space + 1) };
  });
}

/** The `gcloud` arguments of a look's read of the lines of probe `id`, whose User-Agent starts
 *  `agent`, from `at` to two hours after it. */
export function probeLogRead(agent: string, id: string, at: string): string[] {
  return accessLogRead(
    `(textPayload:"user_agent=${agent}/${id}/" OR jsonPayload.user_agent:"${agent}/${id}/")`,
    `timestamp>="${at}"`,
    `timestamp<="${stamp(secondsOf(at) + 7200)}"`
  );
}

/** The arguments of the `gcloud logging read` a look runs, with each of `flags`, for the entries of
 *  the container logs in Dispatch's namespace that each of `terms` matches, as `container_log` of
 *  `e2e/acceptance/lib.sh` builds them. */
export function containerLogRead(flags: readonly string[], ...terms: readonly string[]): string[] {
  const resource = ['resource.type="k8s_container"', 'resource.labels.namespace_name="dispatch"'];
  const filter = [...resource, ...terms].join(" AND ");
  return ["logging", "read", filter, "--project", loggingProject, ...flags];
}

/** The arguments of the `gcloud logging read` a look runs for the access log lines that each of
 *  `terms` matches as well, as `access_log` of `e2e/acceptance/lib.sh` builds its filter: the
 *  access line's message in either form a build writes it. */
export function accessLogRead(...terms: readonly string[]): string[] {
  return containerLogRead(
    ["--format=json"],
    '(textPayload:"msg=\\"dispatch: request\\"" OR jsonPayload.message="dispatch: request")',
    ...terms
  );
}

/** One access log line as this tree's server writes it, through slog's text handler. */
export function requestLine(line: {
  readonly method: string;
  readonly route: string;
  readonly path: string;
  readonly callerKind: string;
  readonly caller: string;
  readonly agent: string;
  readonly status: number;
  readonly elapsed: number;
  readonly bytes: number;
}): string {
  return `time=2026-11-25T09:00:00.000Z level=INFO msg="dispatch: request" method=${line.method} route=${line.route} path=${line.path} caller_kind=${line.callerKind} caller=${line.caller} address=203.0.113.9 peer=10.8.0.12 user_agent=${line.agent} status=${line.status} elapsed_ms=${line.elapsed} bytes=${line.bytes} db_ms=6 db_calls=4 db_wait_ms=0 roster_wait_ms=0`;
}

/** The Cloud Logging entries of lines a server that installs logging.NewCloudHandler wrote, as
 *  `gcloud logging read --format=json` prints them, every name of the deployment a placeholder: an
 *  access line (a signed-in person's read of an ask from a dashboard page), the previous shared
 *  token's warning and the fleet's announcement, each captured from a local start of such a build,
 *  and the two events of a graph excerpt that holds the task form's comment, rendered from their
 *  writer's own message and attributes (`logExcerptComments`) through logging.NewCloudHandler. */
const cloudLines = JSON.parse(
  readFileSync(new URL("./fixtures/dispatch-cloud-lines.json", import.meta.url), "utf8")
) as LogEntry[];

/** The entry of `cloudLines` whose line's message is `message`. */
export function capturedEntry(message: string): LogEntry {
  const entry = cloudLines.find(
    (each) => (each.jsonPayload as Record<string, unknown> | undefined)?.message === message
  );
  if (entry === undefined)
    throw new Error(`fixtures/dispatch-cloud-lines.json holds no ${message}`);
  return entry;
}

/** `entry`, an entry of `cloudLines`, with each member of `values` set in its line, where it
 *  stands, and its timestamps the line's `time` where `values` sets it. A member the line does not
 *  hold is refused: a row varies the values of a line the server wrote, never its members. */
export function withValues(entry: LogEntry, values: Readonly<Record<string, unknown>>): LogEntry {
  const line = entry.jsonPayload as Record<string, unknown>;
  for (const key of Object.keys(values)) {
    if (!(key in line)) throw new Error(`the captured line ${line.message} holds no ${key}`);
  }
  const { time } = values;
  return {
    ...entry,
    jsonPayload: { ...line, ...values },
    ...(time === undefined ? {} : { receiveTimestamp: time, timestamp: time }),
  };
}

/** The line the server wrote to stderr that `entry` holds: its time, its severity, which Logging
 *  lifts out of the line, its message, then its other members in their order. */
export function stderrLine(entry: LogEntry): string {
  const { time, message, ...rest } = entry.jsonPayload as Record<string, unknown>;
  return JSON.stringify({ time, severity: entry.severity, message, ...rest });
}

/** The captured line each severity of `inForm`'s text lines stands for in the JSON form: the access
 *  line, and the warning whose message starts with the access line's, as the near misses do. */
const capturedBySeverity: Readonly<Record<string, string>> = {
  INFO: "dispatch: request",
  WARNING: "dispatch: request authenticated with a previous shared agent token",
};

/** The entry of `line`, a text line as this tree's server writes it, in the JSON form of
 *  logging.NewCloudHandler: the captured entry of its severity (`capturedBySeverity`), with its
 *  time in the form NewCloudHandler writes it and each member both lines hold set to `line`'s
 *  value, a number where the captured value is one. A member only `line` holds is left out, and
 *  one only the captured line holds keeps its captured value, as its message does, which another
 *  build can word otherwise. */
export function jsonForm(line: string): LogEntry {
  const fields = logFields(line);
  const message = capturedBySeverity[String(fields?.severity)];
  if (fields === undefined || message === undefined) {
    throw new Error(`no captured line stands for the level of ${line}`);
  }
  const entry = capturedEntry(message);
  const captured = entry.jsonPayload as Record<string, unknown>;
  const values: Record<string, unknown> = {};
  for (const [key, value] of Object.entries(fields)) {
    if (key !== "message" && key in captured) {
      values[key] = typeof captured[key] === "number" ? Number(value) : value;
    }
  }
  values.time = String(fields.time ?? "").replace(/\.(\d*?)0*Z$/, (_, digits: string) =>
    digits === "" ? "Z" : `.${digits}Z`
  );
  return withValues(entry, values);
}

/** `lines` in `form`: as this tree's server writes them (text), as logging.NewCloudHandler writes
 *  them (json, `jsonForm`), or every other line in each (mixed), as a log holds them through a
 *  rollout between builds of the two forms. An empty line stays as it is. */
export function inForm(lines: readonly string[], form: "text" | "json" | "mixed"): LogLine[] {
  return lines.map((line, index) =>
    line === "" || form === "text" || (form === "mixed" && index % 2 === 0) ? line : jsonForm(line)
  );
}

/** A Cloud Logging entry, as `gcloud logging read --format=json` prints one. */
export type LogEntry = Readonly<Record<string, unknown>>;

/** A line a look's stand-in `gcloud` answers: a line the server writes (`logEntry`), or a whole
 *  entry. */
export type LogLine = string | LogEntry;

/** The Cloud Logging entry of one line a container of Dispatch's namespace wrote to stderr,
 *  `container`'s, Dispatch's own unless given. A line in the JSON form of logging.NewCloudHandler
 *  is the entry's jsonPayload, without its severity, which is the entry's own, and with its time
 *  as the entry's timestamp; any other line, as the slog text line this tree's server writes, is
 *  its textPayload, at the severity Logging gives a line of stderr it does not parse (ERROR), with
 *  the time of its `time=` field. The rest is the shape of the entries production's Logging gave
 *  `gcloud logging read --format=json` on 2026-12-18, each name of the deployment a placeholder. */
export function logEntry(line: string, container = "envoy-dispatch"): LogEntry {
  const app = container === "envoy-dispatch" ? "dispatch" : container;
  const shape = (timestamp: unknown, severity: unknown) => ({
    insertId: "0example0entry00",
    labels: {
      "compute.googleapis.com/resource_name": "example-node",
      "k8s-pod/app": app,
      "k8s-pod/pod-template-hash": "5f6d7c8b9",
      "logging.gke.io/top_level_controller_name": app,
      "logging.gke.io/top_level_controller_type": "Deployment",
    },
    logName: `projects/${loggingProject}/logs/stderr`,
    receiveTimestamp: timestamp,
    resource: {
      labels: {
        cluster_name: "example-cluster",
        container_name: container,
        location: "example-region",
        namespace_name: "dispatch",
        pod_name: `${app}-5f6d7c8b9-x2k4m`,
        project_id: loggingProject,
      },
      type: "k8s_container",
    },
    severity,
    timestamp,
  });
  const fields = cloudLogFields(line);
  if (fields !== undefined) {
    const { severity, ...jsonPayload } = fields;
    return { ...shape(jsonPayload.time, severity), jsonPayload };
  }
  return { ...shape(logFields(line)?.time, "ERROR"), textPayload: line };
}

/** `lines` as `gcloud logging read --format=json` prints them: a JSON list of their entries
 *  (`logEntry`), an empty line of `lines` left out. */
export function logEntries(lines: readonly LogLine[]): string {
  const entries = lines.flatMap((line) =>
    line === "" ? [] : [typeof line === "string" ? logEntry(line) : line]
  );
  return `${JSON.stringify(entries, null, 2)}\n`;
}

/** An entry production's Logging held on 2026-12-18, a slog text line, its names placeholders: an
 *  agent's request to another route, by the server's in-cluster address. */
export const capturedTextRequest = logEntry(
  'time=2026-12-18T17:35:00.634Z level=INFO msg="dispatch: request" method=GET route=/api/v1/agents/{session_id}/answers path=/api/v1/agents/01b2c3d4-e5f6-7a8b-9c0d-1e2f3a4b5c6d/answers caller_kind=broker-token caller=person@example.com host=dispatch.internal.example:8766 address=10.8.0.20 peer=10.8.0.20 user_agent=example-agent/1.0 status=200 elapsed_ms=89 bytes=110 db_ms=89 db_calls=2 db_wait_ms=0 roster_wait_ms=0'
);

/** An entry of another container of Dispatch's namespace, the secrets broker, which writes the JSON
 *  form, as production's Logging held it on 2026-12-18, its names placeholders: a line with a
 *  method, a path and a status that is no access line of Dispatch's. */
export const capturedBrokerEntry = logEntry(
  JSON.stringify({
    time: "2026-12-18T17:34:53.67878179Z",
    severity: "INFO",
    message: "airlock proxy: a call to a bound host",
    allowed: true,
    answer_id: "0123456789abcdef0123456789abcdef",
    enrollment: "00000000-0000-4000-8000-000000000001",
    grant: "00000000-0000-4000-8000-000000000002",
    host: "cluster.internal.example",
    issue: "",
    method: "DELETE",
    path: "/api/v1/namespaces/example/pods/example-pod",
    secret: "EXAMPLE_SECRET",
    status: 200,
    upstream_status: 200,
    way: "mint",
  }),
  "envoy-broker"
);

/** `count` of `value`. */
export function times<T>(count: number, value: T): T[] {
  return Array.from({ length: count }, () => value);
}

/** 200 distinct times from 200 down to 1 ms: their p90, the 180th in ascending order, is 180. */
export const distinct = Array.from({ length: 200 }, (_, index) => 200 - index);

/** The epoch seconds of a time as a look prints one, and the reverse. */
export function secondsOf(time: string): number {
  return Date.parse(time) / 1000;
}
export function stamp(seconds: number): string {
  return new Date(seconds * 1000).toISOString().replace(/\.\d{3}Z$/, "Z");
}

/** A commit that is not the fleet's. */
export const anotherSha = "1234567890abcdef1234567890abcdef12345678";

/** The message Dispatch's server writes once, when every live server process serves one build
 *  (`packages/envoy/internal/dispatch/startup/started.go`), and its field as slog's text handler
 *  writes it. */
export const announcedMessage =
  "dispatch: every live server process serves one build; announced it";
export const announcedMsg = `msg="${announcedMessage}"`;

/** That field with each of its quotes escaped: as a term of a Logging filter holds it, and as
 *  the quoted text of another line's field does. */
export const announcedMsgEscaped = announcedMsg.replaceAll('"', '\\"');

/** The term of the Logging filter a look reads the newest such line with, in either form. */
const announcedTerm = `(textPayload:"${announcedMsgEscaped}" OR jsonPayload.message="${announcedMessage}")`;

/** The arguments of the `gcloud logging read` a look runs for the newest such line of the 7 days
 *  before now. */
export const announcementRead = containerLogRead(
  ["--freshness=7d", "--order=desc", "--limit=1", "--format=json"],
  announcedTerm
);

/** The time of a log entry as Logging writes it: the whole second `seconds` after the epoch, and
 *  the fraction of a second `nanoseconds` after it where that is not 0. */
export function entryTime(seconds: number, nanoseconds = 0): string {
  const whole = stamp(seconds);
  return nanoseconds === 0
    ? whole
    : `${whole.slice(0, -1)}.${String(nanoseconds).padStart(9, "0")}Z`;
}

/** The entry of the fleet's announcement of `commit` (`logEntry`), whose time is `entryTime`'s, in
 *  `form`: slog's text line, in the shape of production's own entry of 2026-12-18, whose own time
 *  holds the milliseconds of the entry's; or the captured JSON line of logging.NewCloudHandler
 *  (`capturedEntry`), its commit and time set. */
export function announcementEntry(
  seconds: number,
  commit: string,
  nanoseconds = 0,
  form: "text" | "json" = "text"
): LogEntry {
  const time = entryTime(seconds, nanoseconds);
  if (form === "json") return withValues(capturedEntry(announcedMessage), { commit, time });
  const written = `${stamp(seconds).slice(0, -1)}.${String(Math.floor(nanoseconds / 1e6)).padStart(3, "0")}Z`;
  return {
    ...logEntry(`time=${written} level=INFO ${announcedMsg} commit=${commit} seq=53 processes=2`),
    timestamp: time,
  };
}

/** `entry`, an entry of the fleet's announcement (`announcementEntry`) in either form, whose
 *  message starts with the announcement's words and goes on. */
export function withAnotherMessage(entry: LogEntry): LogEntry {
  const again = `${announcedMessage} again`;
  return typeof entry.textPayload === "string"
    ? { ...entry, textPayload: entry.textPayload.replace(announcedMessage, again) }
    : { ...entry, jsonPayload: { ...(entry.jsonPayload as object), message: again } };
}

/** What a `gcloud logging read` over logs the look's account may not read prints on stderr. */
const refusal =
  "ERROR: (gcloud.logging.read) PERMISSION_DENIED: Permission denied for all log views.";

/** The lines of a stand-in `gcloud` whose `logging read` is refused, and the reason the look then
 *  prints. */
export const logReadRefused: readonly string[] = [`echo '${refusal}' >&2`, "return 1"];
export const logReadRefusedReason = `gcloud logging read failed: ${refusal}`;

/** What `gcloud logging read` answers the read of the fleet's announcement in one row: the
 *  entries it prints (`announcementEntry`), none where a row names none, or `refused` where that
 *  read fails as a refused read does. */
export type Announcement = readonly LogEntry[] | "refused";

/** The lines of a stand-in `gcloud` that answer the read of the fleet's announcement with
 *  `announcement` (`printEntries`) and return, so no row's count of the reads after it holds that
 *  one. The read is told by its text term, which a filter that names one form holds as well as one
 *  that names both. */
export function announcementAnswer(announcement: Announcement | undefined): string[] {
  return [
    `if [[ "$*" == *'textPayload:"${announcedMsgEscaped}"'* ]]; then`,
    ...(announcement === "refused"
      ? logReadRefused
      : [
          ...printEntries(
            `printf '%s' '${logEntries(announcement ?? []).replaceAll("'", "'\\''")}'`
          ),
          "return 0",
        ]
    ).map((line) => `  ${line}`),
    "fi",
  ];
}
