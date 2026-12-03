import { parseArgs } from "node:util";
import { DISPATCH_TIMING_GET_ROUTES } from "@legion/contracts/dispatch-api-limits";
import { RUM_MARKS } from "../../web/src/lib/timing-contract";
import { shellQuote } from "../local-instance-support";
import {
  ACCEPT_WINDOW,
  addIssueAskAttribution,
  assetPattern,
  commitPattern,
  DAY,
  inWindow,
  issuePattern,
  type JournalEvent,
  journalPosition,
  LISTENER_SEND,
  type ListenerRow,
  loginPattern,
  logsFromFile,
  type Mark,
  namedPressLogWindow,
  parseJSON,
  projectFleet,
  projectJournal,
  projectListener,
  projectLoad,
  projectMark,
  projectRequest,
  projectTurn,
  type RequestRow,
  ROUTES,
  type RumScope,
  record,
  stamp,
  TimingError,
  type Turn,
  text,
  timestamp,
  transcriptLoadsQuery,
  transcriptQuery,
  uuidPattern,
  type Window,
} from "./expert-path-inputs";
import {
  checkRecord,
  type Evidence,
  HISTORICAL_MODE,
  makeReport,
  matchDeliveryRequests,
  md,
  type RecordFormat,
  type ReviewedCause,
  renderReport,
  type Transcript,
  validEvidence,
} from "./expert-path-record";

const HELP = `Usage: bun packages/dispatch/e2e/acceptance/expert-path-timing.ts [options]
       bun packages/dispatch/e2e/acceptance/expert-path-timing.ts --check-record FILE [--legacy-v1 | --legacy-v3]

Common: --login LOGIN --issue-a KEY --issue-b KEY [--causes FILE]
Historical: --from UTC --to UTC [--logs-from UTC]
Post-roll: --rum --browser-build /assets/index-*.js --server-build SHA --merge SHA
           --fleet-since UTC --release-proof HTTPS_URL [--fleet-until UTC] [--to UTC_MIDNIGHT]
           RUM scope: --rum-site SITE --rum-application ID --rum-environment ENV
Logs: --log-file FILE (Dispatch request and Envoy listener logs), or
      --logging-project PROJECT --logging-location REGION --logging-bucket BUCKET
      --logging-view VIEW [--logging-namespace NS]
Events: --dispatch-url ORIGIN [--journal-pages N]
Transcripts: --tq (requires --dispatch-url)

Read credentials: DISPATCH_TOKEN_FILE or DISPATCH_TOKEN for the event journal and historical issue ask lists.
DATADOG_DISPATCH_RUM_READ is required only with --rum. Use --check-record - for stdin.
See the Dispatch README for explicit environment settings and source query commands.
`;

const stringFlags = [
  "login",
  "issue-a",
  "issue-b",
  "from",
  "to",
  "logs-from",
  "log-file",
  "logging-project",
  "logging-location",
  "logging-bucket",
  "logging-view",
  "logging-namespace",
  "dispatch-url",
  "journal-pages",
  "causes",
  "check-record",
  "rum-site",
  "rum-application",
  "rum-environment",
  "server-build",
  "browser-build",
  "fleet-since",
  "fleet-until",
  "release-proof",
  "merge",
] as const;
type Flag = (typeof stringFlags)[number];
const part = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/;
const sites: Readonly<Record<string, string>> = {
  "datadoghq.com": "app.datadoghq.com",
  "us3.datadoghq.com": "us3.datadoghq.com",
  "us5.datadoghq.com": "us5.datadoghq.com",
  "datadoghq.eu": "app.datadoghq.eu",
  "ap1.datadoghq.com": "ap1.datadoghq.com",
  "ap2.datadoghq.com": "ap2.datadoghq.com",
  "uk1.datadoghq.com": "uk1.datadoghq.com",
  "ddog-gov.com": "app.ddog-gov.com",
  "us2.ddog-gov.com": "us2.ddog-gov.com",
};
const inputEnv: Partial<Record<Flag, string>> = {
  "logging-project": "LOGGING_PROJECT",
  "logging-location": "LOGGING_LOCATION",
  "logging-bucket": "LOGGING_BUCKET",
  "logging-view": "LOGGING_VIEW",
  "dispatch-url": "DISPATCH_URL",
  "rum-site": "DISPATCH_RUM_SITE",
  "rum-application": "DISPATCH_RUM_APPLICATION_ID",
  "rum-environment": "DISPATCH_RUM_ENV",
};

function fail(message: string): never {
  throw new TimingError(message);
}

async function file(path: string, name: string): Promise<string> {
  try {
    return await Bun.file(path).text();
  } catch {
    return fail(`Cannot read ${name}.`);
  }
}

interface Logging {
  project: string;
  location: string;
  bucket: string;
  view: string;
  namespace: string;
}

interface ReadOptions {
  mode: "read";
  login: string;
  issues: readonly [string, string];
  window: Window;
  requestWindow: Window;
  logFile: string | undefined;
  logging: Logging | undefined;
  origin: string | undefined;
  withTq: boolean;
  journalPages: number;
  rum: RumScope | undefined;
  provenance: { server: string; merge: string; since: number; proof: string } | undefined;
  causes: string | undefined;
}

function args(
  argv: string[],
  now: number
): ReadOptions | { mode: "help" } | { mode: "check"; path: string; format: RecordFormat } {
  const options = {
    ...Object.fromEntries(stringFlags.map((name) => [name, { type: "string" as const }])),
    help: { type: "boolean" as const, short: "h" },
    rum: { type: "boolean" as const },
    "legacy-v1": { type: "boolean" as const },
    "legacy-v3": { type: "boolean" as const },
    tq: { type: "boolean" as const },
  };
  let values: Record<string, string | boolean | undefined>;
  try {
    values = parseArgs({ args: argv, options, strict: true, allowPositionals: false }).values;
  } catch {
    return fail("Invalid options. Run with --help for usage.");
  }
  if (values.help) return { mode: "help" } as const;
  if (typeof values["check-record"] === "string") {
    if (
      Object.keys(values).some((key) => !["check-record", "legacy-v1", "legacy-v3"].includes(key))
    )
      fail("Use --check-record without read options.");
    if (values["legacy-v1"] && values["legacy-v3"]) fail("Select only one archived record format.");
    return {
      mode: "check",
      path: values["check-record"],
      format: values["legacy-v1"] ? "legacy-v1" : values["legacy-v3"] ? "legacy-v3" : "current",
    } as const;
  }
  if (values["legacy-v1"] || values["legacy-v3"])
    fail("Use --legacy-v1 or --legacy-v3 only with --check-record.");
  const get = (name: Flag): string | undefined => {
    const value = values[name];
    const env = inputEnv[name];
    return typeof value === "string"
      ? value
      : env === undefined
        ? undefined
        : process.env[env] || undefined;
  };
  const need = (name: Flag, pattern: RegExp): string =>
    text(get(name), pattern) ?? fail(`Set --${name} to a valid value.`);
  const when = (name: Flag): number =>
    timestamp(get(name)) ??
    fail(`Set --${name} to a UTC timestamp, for example 2026-01-02T00:00:00Z.`);
  const issues = [need("issue-a", issuePattern), need("issue-b", issuePattern)] as const;
  if (issues[0] === issues[1]) fail("Use two different issue keys.");
  const login = need("login", loginPattern);
  const logFile = get("log-file");
  if (logFile === "") fail("Set --log-file to a path.");
  const logging: Logging | undefined =
    logFile === undefined
      ? {
          project: need("logging-project", part),
          location: need("logging-location", part),
          bucket: need("logging-bucket", part),
          view: need("logging-view", part),
          namespace:
            get("logging-namespace") === undefined ? "dispatch" : need("logging-namespace", part),
        }
      : undefined;
  // In file-only mode, an inherited Dispatch URL must not silently enable a network read.
  const dispatch =
    logFile === undefined || values["dispatch-url"] !== undefined ? get("dispatch-url") : undefined;
  let origin: string | undefined;
  if (dispatch !== undefined) {
    try {
      const url = new URL(dispatch);
      const loopback = ["127.0.0.1", "localhost", "[::1]"].includes(url.hostname);
      if (
        (url.protocol === "https:" || (loopback && url.protocol === "http:")) &&
        !url.username &&
        !url.password &&
        url.pathname === "/" &&
        !url.search &&
        !url.hash
      )
        origin = url.origin;
    } catch {
      // The error below never includes the supplied address.
    }
    if (origin === undefined)
      fail("Set --dispatch-url to an HTTPS origin or a loopback HTTP origin.");
  }
  if (values.tq && origin === undefined) fail("Use --dispatch-url with --tq.");
  const journalPages =
    get("journal-pages") === undefined ? 64 : Number(need("journal-pages", /^\d{1,3}$/));
  if (journalPages < 1 || journalPages > 256)
    fail("Set --journal-pages to a number from 1 to 256.");
  let rum: RumScope | undefined;
  let provenance: ReadOptions["provenance"];
  let from: number;
  let to: number;
  if (values.rum) {
    if (origin === undefined || !values.tq) fail("Use --dispatch-url and --tq with --rum.");
    if (values.from !== undefined || values["logs-from"] !== undefined) {
      fail("Use --fleet-since, not --from or --logs-from, with --rum.");
    }
    const site = need("rum-site", part);
    if (!Object.hasOwn(sites, site)) fail("Set --rum-site to a supported Datadog site.");
    rum = {
      site,
      application: need("rum-application", uuidPattern),
      environment: need("rum-environment", /^[a-z0-9][a-z0-9_.-]*$/),
      build: need("browser-build", assetPattern),
    };
    const since = when("fleet-since");
    const proof = get("release-proof");
    if (proof === undefined || !validEvidence(proof))
      fail("Use --release-proof with an HTTPS link to the deployed release and asset evidence.");
    provenance = {
      since,
      proof,
      server: need("server-build", commitPattern),
      merge: need("merge", commitPattern),
    };
    from = Math.ceil(since / DAY) * DAY;
    const fleetUntil = values["fleet-until"] === undefined ? now : when("fleet-until");
    const lastFullDayEnd = Math.floor(Math.min(now, fleetUntil) / DAY) * DAY;
    to = values.to === undefined ? Math.min(lastFullDayEnd, from + 7 * DAY) : when("to");
    if (to % DAY !== 0 || to > lastFullDayEnd || to > from + 7 * DAY || to <= from) {
      fail("Select one to seven completed UTC days within the proved deployment window.");
    }
  } else {
    if (
      [
        "rum-site",
        "rum-application",
        "rum-environment",
        "server-build",
        "browser-build",
        "fleet-since",
        "fleet-until",
        "release-proof",
        "merge",
      ].some((name) => values[name] !== undefined)
    ) {
      fail("Use --rum with post-roll settings.");
    }
    from = when("from");
    to = when("to");
    if (to <= from || to > now || to - from > 90 * DAY)
      fail("Select a past window of at most 90 days with --from and --to.");
  }
  const logsFrom = values["logs-from"] === undefined ? from : when("logs-from");
  if (logsFrom >= to || to - logsFrom > 90 * DAY)
    fail("Select a request-log window of at most 90 days.");
  return {
    mode: "read",
    login,
    issues,
    window: { from, to },
    requestWindow: { from: logsFrom, to },
    logFile,
    logging,
    origin,
    withTq: values.tq === true,
    journalPages,
    rum,
    provenance,
    causes: get("causes"),
  };
}

// These tools have no reason to inherit the journal bearer, the Datadog token or the broker proxy.
function childEnvironment(command: string): Record<string, string> {
  const env: Record<string, string> = {};
  for (const [name, value] of Object.entries(process.env)) {
    if (
      value !== undefined &&
      (/^(PATH|HOME|USER|LANG|LC_ALL|TMPDIR|XDG_CONFIG_HOME|XDG_CACHE_HOME)$/.test(name) ||
        ((command === "gcloud" || command === "tq") &&
          /^(CLOUDSDK_|GOOGLE_APPLICATION_CREDENTIALS$)/.test(name)) ||
        (command === "tq" && name.startsWith("TRANSCRIPT_STORE_")))
    )
      env[name] = value;
  }
  env.CLOUDSDK_CORE_DISABLE_FILE_LOGGING = "true";
  env.CLOUDSDK_CORE_DISABLE_PROMPTS = "true";
  return env;
}

async function readCommand(argv: string[], source: string, keepWarnings = false) {
  try {
    const proc = Bun.spawn(argv, {
      stdin: "ignore",
      stdout: "pipe",
      stderr: keepWarnings ? "pipe" : "ignore",
      env: childEnvironment(argv[0] ?? ""),
      signal: AbortSignal.timeout(120_000),
    });
    const [out, warnings, exit] = await Promise.all([
      new Response(proc.stdout).text(),
      keepWarnings ? new Response(proc.stderr).text() : "",
      proc.exited,
    ]);
    if (exit === 0) return { out, warnings };
  } catch {
    // Tool output and runtime exceptions may contain private arguments.
  }
  return fail(`${source} failed. Check the tool and its read access.`);
}

async function readAPI(
  url: URL,
  request: RequestInit & { proxy?: false },
  source: string
): Promise<unknown> {
  let response: Response;
  try {
    response = await fetch(url, {
      ...request,
      redirect: "error",
      signal: AbortSignal.timeout(45_000),
    });
  } catch {
    return fail(`${source} did not answer.`);
  }
  if (!response.ok) fail(`${source} returned HTTP ${response.status}.`);
  try {
    return await response.json();
  } catch {
    return fail(`${source} returned invalid JSON.`);
  }
}

const LOG_CAP = 20_000;
const LISTENER_ID_BATCH = 50;
const LISTENER_LOG_CAP = 100;
const LISTENER_READ_CAP = 128;
const LISTENER_FORMAT =
  "--format=json(timestamp,insertId,jsonPayload.time,jsonPayload.msg,jsonPayload.event_id,jsonPayload.target_session,jsonPayload.source,jsonPayload.outcome,jsonPayload.status)";
const PAGE = 1000;
const OVERLAP = 600_000;
function logWindow({ from, to }: Window): string {
  return `timestamp >= ${JSON.stringify(stamp(from))} AND timestamp < ${JSON.stringify(stamp(to))}`;
}

function logNamespace(log: Logging): string {
  return `resource.type="k8s_container" AND resource.labels.namespace_name=${JSON.stringify(log.namespace)}`;
}

function logScope(log: Logging, view: boolean): string[] {
  const project = [`--project=${log.project}`];
  return view
    ? [...project, `--location=${log.location}`, `--bucket=${log.bucket}`, `--view=${log.view}`]
    : project;
}

function logField(field: string, value: string, foldCase = false): string {
  const literal = `${field}=${value}`.replaceAll(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const match = `(^| )${foldCase ? `(?i:${literal})` : literal}( |$)`;
  return `(textPayload =~ ${JSON.stringify(match)} OR jsonPayload.${field}=${JSON.stringify(value)})`;
}

// The text handler writes the route between two fields. Match the bounded literal,
// including any braces in the route template, and let projection check the whole row.
function logRoute(route: string): string {
  return `(textPayload:${JSON.stringify(` route=${route} `)} OR jsonPayload.route=${JSON.stringify(route)})`;
}

function requestMatch(
  routes: readonly string[],
  method: string,
  kind: string,
  status: number
): string {
  return `(${routes.join(" OR ")}) AND ${logField("method", method)} AND ${logField("caller_kind", kind)} AND (${logField("status", String(status))} OR jsonPayload.status=${status})`;
}

type RequestLogGroup = "first-screen" | "supplement" | "telemetry-supplement";

function accessFilter(
  log: Logging,
  window: Window,
  issues: ReadOptions["issues"],
  group: RequestLogGroup
): string {
  const prefix = `${logNamespace(log)} AND ${logWindow(window)} AND (textPayload:"msg=\\"dispatch: request\\"" OR jsonPayload.msg="dispatch: request")`;
  if (group === "first-screen") {
    const reads = [ROUTES.inbox, ROUTES.replies, ROUTES.live].map(logRoute);
    for (const key of issues) reads.push(logField("path", `/api/v1/issues/${key}`, true));
    // Keep this predicate identical to the saved historical first-screen read.
    return `${prefix} AND ((${requestMatch(reads, "GET", "user", 200)}))`;
  }
  // The live messages GET belongs to the first group, even when an Inbox press uses it.
  const timedReads = Object.values(DISPATCH_TIMING_GET_ROUTES);
  const groups = [
    requestMatch(
      timedReads.filter((route) => route !== ROUTES.live).map(logRoute),
      "GET",
      "user",
      200
    ),
    requestMatch([logRoute(ROUTES.askAnswer)], "POST", "user", 200),
    requestMatch(
      [ROUTES.issueComments, ROUTES.live, ROUTES.sendV2].map(logRoute),
      "POST",
      "user",
      201
    ),
    requestMatch([logRoute(ROUTES.accept)], "POST", "session", 200),
    requestMatch([logRoute(ROUTES.acceptV2)], "PUT", "session", 200),
  ];
  if (group === "telemetry-supplement") {
    // Revalidations can supply a press's server time, never a first-screen read.
    groups.push(
      `${requestMatch(timedReads.map(logRoute), "GET", "user", 304)} AND (textPayload:" request_id=" OR jsonPayload.request_id:*)`
    );
  }
  return `${prefix} AND (${groups.map((group) => `(${group})`).join(" OR ")})`;
}

function firstScreenRequest(row: RequestRow, issues: ReadOptions["issues"]): boolean {
  return (
    row.kind === "read" &&
    (row.route === ROUTES.inbox ||
      row.route === ROUTES.replies ||
      row.route === ROUTES.live ||
      (row.route === ROUTES.issue && row.issue !== undefined && issues.includes(row.issue)))
  );
}

function cappedLogMillisecond(entry: unknown, range: Window): number {
  const value = record(entry)?.timestamp;
  // The cursor uses whole milliseconds. Drop extra digits before parsing so they cannot round up.
  const at =
    typeof value === "string" ? timestamp(value.replace(/(\.\d{3})\d{1,6}Z$/, "$1Z")) : undefined;
  if (at === undefined || !inWindow(at, range))
    fail("Cloud Logging returned an invalid envelope timestamp on a capped request page.");
  return at;
}

async function readRequestGroup(
  log: Logging,
  window: Window,
  issues: ReadOptions["issues"],
  group: RequestLogGroup,
  queries: string[],
  projected: RequestRow[]
): Promise<void> {
  const flags = [...logScope(log, true), `--limit=${LOG_CAP}`, "--order=desc", "--format=json"];
  let to = window.to;
  for (let reads = 0; reads < 128; reads++) {
    const range = { from: window.from, to };
    const filter = accessFilter(log, range, issues, group);
    const { out } = await readCommand(
      ["gcloud", "logging", "read", filter, ...flags],
      "Cloud Logging request read"
    );
    const raw = parseJSON(out, "Cloud Logging");
    if (!Array.isArray(raw)) fail("Cloud Logging did not return a request array.");
    let cutoff: number | undefined;
    let kept = raw.length;
    if (raw.length >= LOG_CAP) {
      const oldest = cappedLogMillisecond(raw[kept - 1], range);
      cutoff = oldest + 1;
      if (cutoff >= to)
        fail(
          "Cloud Logging reached 20,000 rows in one millisecond. No complete figures can be reported."
        );
      // Remove the whole oldest millisecond, including entries with different nanoseconds.
      let previous = oldest;
      kept--;
      for (let i = kept - 1; i >= 0; i--) {
        const at = cappedLogMillisecond(raw[i], range);
        if (at < previous)
          fail("Cloud Logging returned capped request rows out of descending timestamp order.");
        previous = at;
        if (at === oldest) kept = i;
      }
    }
    for (let i = 0; i < kept; i++) {
      const row = projectRequest(raw[i]);
      if (row !== undefined && firstScreenRequest(row, issues) === (group === "first-screen")) {
        projected.push(row);
      }
    }
    const count =
      cutoff === undefined
        ? `${kept} returned before exact projection`
        : `${kept} kept before exact projection, capped page cutoff: envelope timestamp >= ${stamp(cutoff)}`;
    queries.push(
      `- Request log (${count}): \`gcloud logging read ${shellQuote(filter)} ${flags.join(" ")}\``
    );
    if (cutoff === undefined) return;
    to = cutoff;
  }
  return fail(
    "The request log needs more than 128 bounded reads. Select a shorter --logs-from window."
  );
}

async function cloudRequests(
  log: Logging,
  window: Window,
  issues: ReadOptions["issues"],
  withRum: boolean,
  queries: string[]
) {
  const projected: RequestRow[] = [];
  await readRequestGroup(log, window, issues, "first-screen", queries, projected);
  await readRequestGroup(
    log,
    window,
    issues,
    withRum ? "telemetry-supplement" : "supplement",
    queries,
    projected
  );
  return projected;
}

function acceptedListenerFilter(log: Logging): string {
  return `${logNamespace(log)} AND resource.labels.container_name="envoy-listener" AND jsonPayload.msg=${JSON.stringify(LISTENER_SEND)} AND jsonPayload.source="dispatch" AND jsonPayload.outcome="accepted" AND jsonPayload.status=200`;
}

async function cloudListeners(
  log: Logging,
  window: Window,
  envelopes: readonly string[],
  queries: string[]
): Promise<ListenerRow[]> {
  const ids = [...new Set(envelopes)].sort();
  if (ids.length === 0) {
    queries.push(
      "- Listener Send log: no matched Send and committed accept supplied an envelope ID."
    );
    return [];
  }
  if (ids.length > LISTENER_ID_BATCH * LISTENER_READ_CAP)
    fail("The listener log needs more than 128 bounded reads. Select a shorter window.");
  const rows: ListenerRow[] = [];
  const flags = [
    ...logScope(log, false),
    `--limit=${LISTENER_LOG_CAP}`,
    "--order=desc",
    LISTENER_FORMAT,
  ];
  const base = `${acceptedListenerFilter(log)} AND ${logWindow(window)}`;
  for (let i = 0; i < ids.length; i += LISTENER_ID_BATCH) {
    const group = ids.slice(i, i + LISTENER_ID_BATCH);
    const exactIDs = group.map((id) => `jsonPayload.event_id=${JSON.stringify(id)}`).join(" OR ");
    const filter = `${base} AND (${exactIDs})`;
    const { out } = await readCommand(
      ["gcloud", "logging", "read", filter, ...flags],
      "Cloud Logging listener Send read"
    );
    const raw = parseJSON(out, "Cloud Logging");
    if (!Array.isArray(raw)) fail("Cloud Logging did not return a listener Send array.");
    if (raw.length >= LISTENER_LOG_CAP)
      fail("A listener Send read reached 100 rows. No complete listener figures can be reported.");
    for (const entry of raw) {
      const row = projectListener(entry);
      if (row !== undefined && group.includes(row.envelope)) rows.push(row);
    }
    queries.push(
      `- Listener Send log (${raw.length} returned before exact projection): \`gcloud logging read ${shellQuote(filter)} ${flags.map(shellQuote).join(" ")}\``
    );
  }
  return rows;
}

async function historicalFleet(log: Logging, { from, to }: Window, queries: string[]) {
  const filter = `${logNamespace(log)} AND ${logWindow({ from: from - 7 * DAY, to })} AND (textPayload:"every live server process serves one build" OR jsonPayload.msg:"every live server process serves one build")`;
  const flags = [...logScope(log, false), "--limit=20", "--order=desc", "--format=json"];
  const { out } = await readCommand(
    ["gcloud", "logging", "read", filter, ...flags],
    "Cloud Logging fleet announcement read"
  );
  const raw = parseJSON(out, "Cloud Logging");
  if (!Array.isArray(raw)) fail("Cloud Logging did not return an announcement array.");
  queries.push(
    `- Newest fleet announcement before the window ends (outside the request view): \`gcloud logging read ${shellQuote(filter)} ${flags.join(" ")}\``
  );
  return raw.map(projectFleet).find((entry) => entry !== undefined);
}

function journalURL(origin: string, pageSize: number, before?: number, after?: number): URL {
  const url = new URL("/api/v2/events", origin);
  url.searchParams.set("sort", after === undefined ? "-id" : "id");
  url.searchParams.set("limit", String(pageSize));
  if (before !== undefined) url.searchParams.set("before", String(before));
  if (after !== undefined) url.searchParams.set("after", String(after));
  return url;
}

async function dispatchReadOptions(): Promise<RequestInit & { proxy?: false }> {
  const token =
    process.env.DISPATCH_TOKEN ||
    (process.env.DISPATCH_TOKEN_FILE
      ? (await file(process.env.DISPATCH_TOKEN_FILE, "DISPATCH_TOKEN_FILE")).trim()
      : "");
  if (!/^[\x21-\x7e]+$/.test(token))
    fail(
      "Set DISPATCH_TOKEN_FILE to a readable file with a Dispatch agent bearer, or set DISPATCH_TOKEN."
    );
  return {
    method: "GET",
    headers: { Authorization: `Bearer ${token}` },
    // The Datadog grant's airlock applies only to its service, never to this bearer.
    ...(process.env.DATADOG_DISPATCH_RUM_READ?.startsWith("agent-secrets-placeholder-")
      ? { proxy: false }
      : {}),
  };
}

async function readAskIssues(
  origin: string,
  issues: ReadOptions["issues"],
  request: RequestInit & { proxy?: false },
  queries: string[]
): Promise<ReadonlyMap<string, string>> {
  const askIssues = new Map<string, string>();
  for (const issue of issues) {
    const url = new URL(`/api/v1/issues/${issue}/asks?state=all`, origin);
    addIssueAskAttribution(
      await readAPI(url, request, "Dispatch issue ask list"),
      issue,
      askIssues
    );
    queries.push(`- Issue ask attribution: GET ${url.href}. Used only \`id\` and \`issue_key\`.`);
  }
  return askIssues;
}

async function readJournal(
  origin: string,
  opts: ReadOptions,
  request: RequestInit & { proxy?: false },
  queries: string[]
) {
  const events: JournalEvent[] = [];
  const relevantFrom = opts.window.from - OVERLAP;
  const relevantTo = opts.window.to + ACCEPT_WINDOW + OVERLAP;
  let before: number | undefined;
  let newest: number | undefined;
  let latestTime = 0;
  let oldestTime = Infinity;
  let oldPages = 0;
  let pages = 0;
  let exhausted = false;
  while (pages < opts.journalPages && oldPages < 2) {
    ++pages;
    const url = journalURL(origin, PAGE, before);
    const body = record(await readAPI(url, request, "Dispatch event journal"));
    if (!Array.isArray(body?.items) || body.items.length > PAGE)
      fail("Dispatch did not return a supported event page.");
    let pageMax = -Infinity;
    for (const raw of body.items) {
      const pos = journalPosition(raw);
      if (before !== undefined && pos.id >= before)
        fail("Dispatch event pagination did not move backward.");
      newest ??= pos.id;
      before = pos.id;
      oldestTime = Math.min(oldestTime, pos.at);
      latestTime = Math.max(latestTime, pos.at);
      pageMax = Math.max(pageMax, pos.at);
      if (pos.at >= relevantFrom && pos.at < relevantTo) {
        const event = projectJournal(raw, pos);
        if (event) events.push(event);
      }
    }
    if (body.items.length < PAGE) {
      exhausted = true;
      break;
    }
    oldPages = pageMax < relevantFrom ? oldPages + 1 : 0;
  }
  const boundary = exhausted || oldPages === 2;
  const ids = newest === undefined ? "none" : `${before} through ${newest}`;
  queries.push(
    `- Event log: GET ${journalURL(origin, PAGE, newest === undefined ? undefined : newest + 1).href}. Follow \`before=<smallest ID>\`. Read ${pages} page(s), IDs ${ids}. Event timestamps are not ordered by ID. ${exhausted ? "The scan reached the oldest event." : oldPages === 2 ? "Two full pages were older than the requested start minus a ten-minute overlap." : "The page cap stopped the scan before the older overlap. Counts are lower coverage and no Send is censored from this scan."} ${latestTime > 0 ? `The scanned timestamps span ${stamp(oldestTime)} to ${stamp(latestTime)}.` : "No event timestamps were returned."} The report measures observed rows, not a complete timestamp-ordered extract.`
  );
  return { events, through: boundary ? latestTime : undefined };
}

// Freshness diagnostics are not data rows. Keep only host IDs from recognized forms. Any other
// warning means a matching transcript row cannot establish that the store was current.
function freshness(warnings: string, stale: Set<string>, unknown: Set<string>): boolean {
  let unrecognized = false;
  for (const line of warnings.split(/\r?\n/)) {
    if (line.trim() === "") continue;
    const lastLoads =
      /^tq: warning: last load from (.+); the store does not have the newer lines of those hosts$/.exec(
        line
      )?.[1];
    if (lastLoads !== undefined) {
      for (const item of lastLoads.split(", ")) {
        const host =
          /^([A-Za-z0-9][A-Za-z0-9_.-]*) \d+(?:\.\d+)? (?:second|minute|hour|day|week|month|year)s? ago$/.exec(
            item
          )?.[1];
        if (host === undefined) unrecognized = true;
        else stale.add(host);
      }
      continue;
    }
    const host =
      /(?:^|\bhost\s+|(?:warning|note):\s+)["']?([A-Za-z0-9][A-Za-z0-9_.-]*)["']?(?=\s+(?:is\s+)?(?:stale|last load|has no|not |has never|was last)|:\s*(?:stale|last load|no load))/i.exec(
        line
      )?.[1];
    if (!host || !/\b(?:stale|last load|no load|has never|not in|not expected)\b/i.test(line))
      unrecognized = true;
    else if (/\b(?:no load|has never|not in|not expected)\b/i.test(line)) unknown.add(host);
    else stale.add(host);
  }
  return unrecognized;
}

async function readTranscripts(
  events: readonly JournalEvent[],
  window: Window,
  observedEnd: number,
  queries: string[]
): Promise<Transcript> {
  const sessions = [
    ...new Set(
      events
        .filter((event) => event.kind === "accept" && inWindow(event.at, window))
        .map((event) => event.session)
    ),
  ].sort();
  const turns: Turn[] = [];
  const stale = new Set<string>();
  const warnedStale = new Set<string>();
  const unknown = new Set<string>();
  let unknownWarning = false;
  const chunk = 100;
  for (let i = 0; i < sessions.length; i += chunk) {
    const query = transcriptQuery(sessions.slice(i, i + chunk), window);
    const { out, warnings } = await readCommand(
      ["tq", "--format", "JSONEachRow", "sql", query],
      "Transcript user-turn read",
      true
    );
    unknownWarning = freshness(warnings, warnedStale, unknown) || unknownWarning;
    for (const line of out.split(/\r?\n/)) {
      if (line.trim() !== "") turns.push(projectTurn(parseJSON(line, "Transcript query")));
    }
    queries.push(`- Transcript user turns: \`tq --format JSONEachRow sql ${shellQuote(query)}\``);
  }
  if (sessions.length === 0)
    queries.push(
      "- Transcript user turns: no observed user-turn acceptance supplied a session to query."
    );
  const hosts = [...new Set([...turns.map(({ host }) => host), ...warnedStale, ...unknown])].sort();
  const lastLoad = new Map<string, number>();
  for (let i = 0; i < hosts.length; i += chunk) {
    const group = hosts.slice(i, i + chunk);
    const query = transcriptLoadsQuery(group);
    const { out, warnings } = await readCommand(
      ["tq", "--format", "JSONEachRow", "sql", query],
      "Transcript freshness read",
      true
    );
    unknownWarning = freshness(warnings, warnedStale, unknown) || unknownWarning;
    for (const line of out.split(/\r?\n/)) {
      if (line.trim() === "") continue;
      const { host, at } = projectLoad(parseJSON(line, "Transcript freshness query"));
      if (!group.includes(host) || lastLoad.has(host))
        fail("The transcript freshness query returned an unexpected host.");
      lastLoad.set(host, at);
    }
    queries.push(
      `- Transcript host freshness: \`tq --format JSONEachRow sql ${shellQuote(query)}\``
    );
  }
  for (const host of hosts) {
    const at = lastLoad.get(host);
    if (at === undefined) unknown.add(host);
    else if (at < observedEnd - 1_800_000) stale.add(host);
  }
  return { turns, stale, unknown, warnedStale, loadedAt: lastLoad, unknownWarning };
}

function rumQuery(scope: RumScope, mark?: Mark): string {
  const action =
    mark === undefined
      ? `(${RUM_MARKS.map((name) => JSON.stringify(name)).join(" OR ")})`
      : JSON.stringify(mark.name);
  const custom = mark === undefined ? " @action.type:custom" : "";
  const id = mark?.action ? ` @action.id:${mark.action}` : "";
  const request = mark?.requestId ? ` @context.request_id:${mark.requestId}` : "";
  return `@type:action${custom} @application.id:${scope.application} env:${scope.environment} version:${JSON.stringify(scope.build.toLowerCase())} @context.web_build:${JSON.stringify(scope.build)} @action.target.name:${action}${id}${request}`;
}

function rumLink(scope: RumScope, window: Window, mark?: Mark): URL {
  const url = new URL(`https://${sites[scope.site]}/rum/explorer`);
  url.searchParams.set("query", rumQuery(scope, mark));
  url.searchParams.set("from_ts", String(window.from));
  url.searchParams.set("to_ts", String(window.to));
  url.searchParams.set("live", "false");
  return url;
}

async function readRum(scope: RumScope, window: Window, queries: string[]): Promise<Mark[]> {
  const token = process.env.DATADOG_DISPATCH_RUM_READ;
  if (!token || !/^[\x21-\x7e]+$/.test(token))
    fail("Run --rum under the DATADOG_DISPATCH_RUM_READ broker grant.");
  const marks = new Map<string, Mark>();
  const url = new URL(`https://api.${scope.site}/api/v2/rum/events/search`);
  for (let from = window.from; from < window.to; from += DAY) {
    const to = from + DAY;
    const filter = { from: stamp(from), to: stamp(to), query: rumQuery(scope) };
    const cursors = new Set<string>();
    let returned = 0;
    let matched = 0;
    let cursor: string | undefined;
    do {
      const response = record(
        await readAPI(
          url,
          {
            method: "POST",
            headers: {
              Authorization: `Bearer ${token}`,
              Accept: "application/json",
              "Content-Type": "application/json",
            },
            body: JSON.stringify({ filter, sort: "timestamp", page: { limit: PAGE, cursor } }),
          },
          "Datadog RUM search"
        )
      );
      const meta = record(response?.meta);
      if (
        meta?.status !== "done" ||
        (meta.warnings !== undefined &&
          (!Array.isArray(meta.warnings) || meta.warnings.length > 0)) ||
        !Array.isArray(response?.data)
      ) {
        fail("Datadog RUM returned incomplete results or warnings. No timing record was written.");
      }
      returned += response.data.length;
      for (const entry of response.data) {
        const mark = projectMark(entry, scope);
        if (mark && inWindow(mark.at, { from, to })) {
          ++matched;
          if (!marks.has(mark.id)) marks.set(mark.id, mark);
        }
      }
      const next = record(meta.page)?.after;
      if (
        next !== undefined &&
        (typeof next !== "string" || next === "" || cursors.has(next) || cursors.size >= 255)
      ) {
        fail("Datadog RUM pagination did not finish within its bound.");
      }
      cursor = typeof next === "string" ? next : undefined;
      if (cursor !== undefined) cursors.add(cursor);
    } while (cursor !== undefined);
    queries.push(
      `- [Datadog RUM actions for ${stamp(from).slice(0, 10)}](<${rumLink(scope, { from, to }).href}>): ${matched} of ${returned} results matched the exact app, environment, asset, view and day. POST ${url.href}: \`${JSON.stringify(filter)}\``
    );
  }
  return [...marks.values()];
}

function logExplorerURL(log: Logging, filter: string, at: number): string {
  const range = `${stamp(at - 60_000)}/${stamp(at + 60_000)}`;
  return `https://console.cloud.google.com/logs/query;query=${encodeURIComponent(filter)};timeRange=${encodeURIComponent(range)}?project=${log.project}`;
}

function evidenceSources(opts: ReadOptions) {
  return {
    request(row: RequestRow): Evidence {
      const id = `request:${row.insertId ?? row.requestId ?? `${row.method}:${row.route}@${row.handlerTime}`}`;
      const { logging } = opts;
      const { insertId, loggedAt } = row;
      if (!logging || !insertId || !loggedAt) return { id };
      return {
        id,
        url: () => {
          const filter = `${logNamespace(logging)} AND timestamp=${JSON.stringify(loggedAt)} AND insertId=${JSON.stringify(insertId)} AND ${logRoute(row.route)}`;
          return logExplorerURL(logging, filter, row.at);
        },
      };
    },
    listener(row: ListenerRow): Evidence {
      const id = `listener:${row.envelope}:${row.session}`;
      const { logging } = opts;
      const { loggedAt, insertId } = row;
      const at = timestamp(loggedAt);
      if (logging === undefined || at === undefined) return { id };
      return {
        id,
        url: () => {
          const entry = insertId === undefined ? "" : ` AND insertId=${JSON.stringify(insertId)}`;
          const filter = `${acceptedListenerFilter(logging)} AND timestamp=${JSON.stringify(loggedAt)}${entry} AND jsonPayload.event_id=${JSON.stringify(row.envelope)} AND jsonPayload.target_session=${JSON.stringify(row.session)}`;
          return logExplorerURL(logging, filter, at);
        },
      };
    },
    journal(event: JournalEvent): Evidence {
      const id = `event:${event.id}`;
      const { origin } = opts;
      return origin === undefined
        ? { id }
        : { id, url: () => journalURL(origin, 1, undefined, event.id - 1).href };
    },
    rum(mark: Mark): Evidence {
      const id = `rum:${mark.id}`;
      const { rum } = opts;
      if (!rum || (!mark.action && !mark.requestId)) return { id };
      return {
        id,
        url: () => rumLink(rum, { from: mark.at - 1000, to: mark.at + 1000 }, mark).href,
      };
    },
    transcript(turn: Turn): Evidence {
      return { id: `transcript:${turn.session}:${turn.host}:${turn.seq}@${stamp(turn.at)}` };
    },
  };
}

async function readCauses(path?: string): Promise<ReviewedCause[]> {
  if (path === undefined) return [];
  const raw = parseJSON(await file(path, "the reviewed-cause file"), "The reviewed-cause file");
  if (!Array.isArray(raw)) fail("The reviewed-cause file must be a JSON array.");
  const used = new Set<string>();
  return raw.map((item) => {
    const row = record(item);
    if (
      typeof row?.row !== "string" ||
      typeof row.sample !== "string" ||
      typeof row.cause !== "string" ||
      typeof row.evidence !== "string" ||
      !validEvidence(row.evidence) ||
      used.has(row.row)
    ) {
      return fail(
        "Each reviewed cause needs a unique row, ranked sample, specific cause and HTTPS evidence link."
      );
    }
    used.add(row.row);
    return { row: row.row, sample: row.sample, cause: row.cause, evidence: row.evidence };
  });
}

async function run(argv: string[]): Promise<string> {
  const opts = args(argv, Date.now());
  if (opts.mode === "help") return HELP;
  if (opts.mode === "check") {
    checkRecord(
      opts.path === "-" ? await Bun.stdin.text() : await file(opts.path, "the timing record"),
      opts.format
    );
    return "The expert-path timing record passes validation.\n";
  }
  const reviewed = await readCauses(opts.causes);
  if (opts.provenance) {
    await readCommand(
      ["git", "merge-base", "--is-ancestor", opts.provenance.merge, opts.provenance.server],
      "Local verification that the server build contains the merge"
    );
  }
  const queries: string[] = [];
  const marks = opts.rum === undefined ? [] : await readRum(opts.rum, opts.window, queries);
  const requestReadWindow =
    opts.rum === undefined
      ? opts.requestWindow
      : {
          from: namedPressLogWindow(opts.window).from,
          to: Math.min(Date.now(), opts.window.to + ACCEPT_WINDOW),
        };
  let requests: RequestRow[];
  let listeners: ListenerRow[];
  if (opts.logFile !== undefined) {
    ({ requests, listeners } = logsFromFile(
      await file(opts.logFile, "the request and listener logs")
    ));
    queries.push(
      "- Request and listener Send logs: local file passed with `--log-file`. No Cloud Logging read."
    );
  } else if (opts.logging !== undefined) {
    requests = await cloudRequests(
      opts.logging,
      requestReadWindow,
      opts.issues,
      opts.rum !== undefined,
      queries
    );
    listeners = [];
  } else return fail("Select a request log source.");
  const pairs = matchDeliveryRequests(requests, opts.requestWindow, opts.rum?.build);
  if (opts.logging !== undefined) {
    // A listener can log completion after the acceptance request starts or the Send exits.
    const listenerWindow = {
      from: opts.requestWindow.from,
      to: Math.min(Date.now(), requestReadWindow.to + ACCEPT_WINDOW),
    };
    const envelopes = pairs.flatMap(({ send }) => send.envelope ?? []);
    listeners = await cloudListeners(opts.logging, listenerWindow, envelopes, queries);
  }
  const fleet =
    opts.provenance || opts.logging === undefined
      ? undefined
      : await historicalFleet(opts.logging, opts.window, queries);
  const dispatchRequest = opts.origin === undefined ? undefined : await dispatchReadOptions();
  const journal =
    opts.origin === undefined || dispatchRequest === undefined
      ? undefined
      : await readJournal(opts.origin, opts, dispatchRequest, queries);
  const events = journal?.events ?? [];
  const transcript = opts.withTq
    ? await readTranscripts(
        events,
        {
          from: opts.window.from,
          to: Math.min(Date.now(), opts.window.to + ACCEPT_WINDOW + OVERLAP),
        },
        opts.window.to,
        queries
      )
    : undefined;
  const askIssues =
    opts.rum === undefined &&
    opts.origin !== undefined &&
    dispatchRequest !== undefined &&
    requests.some((row) => row.askId !== undefined && inWindow(row.at, opts.requestWindow))
      ? await readAskIssues(opts.origin, opts.issues, dispatchRequest, queries)
      : undefined;
  const summary = makeReport(
    {
      window: opts.window,
      requestWindow: opts.requestWindow,
      login: opts.login,
      issues: opts.issues,
      build: opts.rum?.build,
      requests,
      askIssues,
      listeners,
      events,
      journalObservedThrough: journal?.through,
      transcript,
      marks,
      sources: evidenceSources(opts),
      reviewed,
    },
    pairs
  );
  const context = [
    `Observed UTC window: ${stamp(opts.window.from)} to ${stamp(opts.window.to)} (end exclusive).`,
    `Request-log reading window: ${stamp(requestReadWindow.from)} to ${stamp(requestReadWindow.to)} (end exclusive).`,
    `Configured login: ${md(opts.login)}. The all-people cohort includes this login.`,
    `Issue A: ${opts.issues[0]}. Issue B: ${opts.issues[1]}.`,
    opts.rum === undefined
      ? HISTORICAL_MODE
      : `Post-roll mode. Exact browser asset: ${md(opts.rum.build)}. Each part widens by completed UTC day until the cohort has 20 events or the selected window ends.`,
    opts.provenance !== undefined
      ? `Server build: ${opts.provenance.server}. Contains merge ${opts.provenance.merge}. Fleet since ${stamp(opts.provenance.since)}. [Release and asset proof](<${opts.provenance.proof}>).`
      : fleet === undefined
        ? "Fleet commit: no deployment announcement in the selected inputs."
        : `Newest fleet announcement in scope: ${fleet.commit} at ${stamp(fleet.at)}. The announcement does not label an older request or a request with no asset.`,
    ...(journal === undefined ? ["No event journal selected."] : []),
    ...(transcript === undefined ? ["No transcript metadata source selected."] : []),
  ];
  return renderReport(summary, context, queries);
}

if (import.meta.main) {
  try {
    process.stdout.write(await run(process.argv.slice(2)));
  } catch (error) {
    console.error(
      error instanceof TimingError
        ? error.message
        : "The timing reader could not complete the requested read."
    );
    process.exitCode = 2;
  }
}
