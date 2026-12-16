import { parseArgs } from "node:util";
import { readInboxRepair } from "./expert-path-inbox-open";
import {
  assetPattern,
  commitPattern,
  DAY,
  fail,
  issuePattern,
  loginPattern,
  parseJSON,
  podPattern,
  type RumScope,
  record,
  stamp,
  TimingError,
  text,
  timestamp,
  uuidPattern,
  type Window,
} from "./expert-path-inputs";
import {
  checkRecord,
  deploymentLines,
  md,
  renderReport,
  validEvidence,
} from "./expert-path-record";
import { makeAdmittedReport } from "./expert-path-report";
import {
  type Deployment,
  HISTORICAL_MODE,
  type InboxRepair,
  type ListenerImage,
  MINIMUM,
  type Selection,
  selectionAssets,
} from "./expert-path-schema";
import {
  commitContains,
  file,
  type Logging,
  type ReadOptions,
  readSourceInputs,
  sites,
} from "./expert-path-sources";

const HELP = `Usage: bun packages/dispatch/scripts/expert-path/expert-path-timing.ts [options]
       bun packages/dispatch/scripts/expert-path/expert-path-timing.ts --check-record FILE

Common: --login LOGIN --issue-a KEY --issue-b KEY [--causes FILE]
Historical: --from UTC --to UTC [--logs-from UTC]
Post-roll: --rum --merge SHA --deployments FILE [--to UTC_MIDNIGHT]
           One deployment can instead be given as --browser-build /assets/index-*.js
           --server-build SHA --fleet-since UTC --release-proof HTTPS_URL [--fleet-until UTC]
           RUM scope: --rum-site SITE --rum-application ID --rum-environment ENV
Inbox repair: --inbox-repair FILE (with --rum; RUM and request logs only, no --dispatch-url or --tq)
Logs: --log-file FILE (Dispatch request and Envoy listener logs), or
      --logging-project PROJECT --logging-location REGION --logging-bucket BUCKET
      --logging-view VIEW [--logging-namespace NS]
Events: --dispatch-url ORIGIN
Transcripts: --tq (requires --dispatch-url)

Read credentials: DISPATCH_TOKEN_FILE or DISPATCH_TOKEN for the event journal and historical issue ask lists.
DATADOG_DISPATCH_RUM_READ is required only with --rum. --check-record reads only FILE or stdin (-).
See the Dispatch README for the deployment file, explicit environment settings and source query commands.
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
  "causes",
  "check-record",
  "rum-site",
  "rum-application",
  "rum-environment",
  "deployments",
  "inbox-repair",
  "server-build",
  "browser-build",
  "fleet-since",
  "fleet-until",
  "release-proof",
  "merge",
] as const;
type Flag = (typeof stringFlags)[number];
const part = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/;
// Cloud Logging names its own buckets and views with a leading underscore, such as `_Default`.
const logStore = /^_?[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$/;
const singleDeploymentFlags = [
  "server-build",
  "browser-build",
  "fleet-since",
  "fleet-until",
  "release-proof",
] as const;
const manifestFields = ["deployments", "podBuilds", "listenerImages"];
const deploymentFields = [
  "server",
  "browser",
  "since",
  "until",
  "recordedAt",
  "proof",
  "rumEvidence",
];
const listenerImagePattern =
  /^[a-z0-9][a-z0-9.-]*(?::[0-9]{1,5})?\/[A-Za-z0-9._/-]+@sha256:[0-9a-f]{64}$/;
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

function readDeployments(source: string): Selection {
  const manifest = record(parseJSON(source, "The deployment file"));
  const listed = manifest?.deployments;
  const pods = record(manifest?.podBuilds ?? {});
  if (
    manifest === undefined ||
    Object.keys(manifest).some((key) => !manifestFields.includes(key)) ||
    !Array.isArray(listed) ||
    listed.length === 0 ||
    pods === undefined
  ) {
    fail(
      'The deployment file needs a "deployments" list, and may give a "podBuilds" object and a "listenerImages" list.'
    );
  }
  const deployments = listed.map((item, i): Deployment => {
    const entry = record(item);
    const name = `Deployment ${i + 1} of the deployment file`;
    if (entry === undefined || Object.keys(entry).some((key) => !deploymentFields.includes(key)))
      fail(`${name} may give only ${deploymentFields.join(", ")}.`);
    const time = (key: string) =>
      entry[key] === undefined
        ? undefined
        : (timestamp(entry[key]) ?? fail(`${name} needs ${key} as a UTC timestamp.`));
    const since = time("since") ?? fail(`${name} needs since as a UTC timestamp.`);
    const until = time("until");
    const proof = entry.proof;
    if (until !== undefined && until <= since) fail(`${name} ends before it starts.`);
    if (typeof proof !== "string" || !validEvidence(proof))
      fail(`${name} needs proof as an HTTPS link to its release and serving evidence.`);
    const rumEvidence = entry.rumEvidence;
    if (typeof rumEvidence !== "string" || !validEvidence(rumEvidence))
      fail(`${name} needs rumEvidence as an HTTPS link to its RUM-settings presence evidence.`);
    return {
      server:
        text(entry.server, commitPattern) ?? fail(`${name} needs server as a 40-digit commit.`),
      browser:
        text(entry.browser, assetPattern) ??
        fail(`${name} needs browser as its exact /assets/index-*.js asset.`),
      since,
      until,
      recordedAt: time("recordedAt"),
      proof,
      rumEvidence,
    };
  });
  const latest = Math.max(...deployments.map(({ since }) => since));
  const servers = new Set<string>();
  for (const { server, since, until } of deployments) {
    if (servers.has(server)) fail(`Give server build ${server} as one deployment, not two.`);
    if (until === undefined && since < latest) {
      fail(
        `Server build ${server} started at ${stamp(since)} before another deployment. Give its until time; only the latest-starting deployment may omit until.`
      );
    }
    servers.add(server);
  }
  const podBuilds = new Map<string, string>();
  for (const [pod, server] of Object.entries(pods)) {
    const build = text(server, commitPattern);
    if (!podPattern.test(pod) || build === undefined)
      fail("Each podBuilds entry maps a Kubernetes pod name to a 40-digit server commit.");
    podBuilds.set(pod, build);
  }
  const rawImages = manifest.listenerImages ?? [];
  if (!Array.isArray(rawImages)) fail("Set listenerImages in the deployment file to a list.");
  const listenerImages = rawImages.map((item, i): ListenerImage => {
    const entry = record(item);
    const name = `Listener image ${i + 1} of the deployment file`;
    if (
      entry === undefined ||
      Object.keys(entry).some((key) => !["image", "commit", "proof"].includes(key))
    )
      fail(`${name} needs only image, commit and proof.`);
    const image = text(entry.image, listenerImagePattern);
    const commit = text(entry.commit, commitPattern);
    const proof = entry.proof;
    if (
      image === undefined ||
      commit === undefined ||
      typeof proof !== "string" ||
      !validEvidence(proof)
    )
      fail(
        `${name} needs a sha256-pinned registry image, a 40-digit commit and an HTTPS proof link.`
      );
    return { image, commit, proof };
  });
  return { deployments, podBuilds, listenerImages };
}

function checkCoverage({ deployments }: Selection, { from, to }: Window, now: number): void {
  let covered = from;
  for (const deployment of [...deployments].sort((a, b) => a.since - b.since)) {
    const end = deployment.until ?? now;
    if (deployment.since >= to || end <= from) continue;
    if (deployment.since > covered) {
      fail(
        `No deployment given serves from ${stamp(covered)} to ${stamp(deployment.since)}. Give deployments that leave no gap in the selected window.`
      );
    }
    covered = Math.max(covered, end);
  }
  if (covered < to) {
    fail(
      `No deployment given serves from ${stamp(covered)} to ${stamp(to)}. Give deployments that leave no gap in the selected window.`
    );
  }
}

async function args(
  argv: string[],
  now: number
): Promise<(ReadOptions & { mode: "read" }) | { mode: "help" } | { mode: "check"; path: string }> {
  const options = {
    ...Object.fromEntries(stringFlags.map((name) => [name, { type: "string" as const }])),
    help: { type: "boolean" as const, short: "h" },
    rum: { type: "boolean" as const },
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
    if (Object.keys(values).some((key) => key !== "check-record"))
      fail("Use --check-record without read options.");
    return { mode: "check", path: values["check-record"] };
  }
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
          bucket: need("logging-bucket", logStore),
          view: need("logging-view", logStore),
          namespace:
            get("logging-namespace") === undefined ? "dispatch" : need("logging-namespace", part),
        }
      : undefined;
  // In file-only mode, an inherited Dispatch URL must not silently enable a network read.
  const repairPath = get("inbox-repair");
  if (repairPath !== undefined && (values["dispatch-url"] !== undefined || values.tq))
    fail("Inbox repair reads RUM and request logs only; omit --dispatch-url and --tq.");
  const dispatch =
    repairPath !== undefined
      ? undefined
      : logFile === undefined || values["dispatch-url"] !== undefined
        ? get("dispatch-url")
        : undefined;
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
  let rum: RumScope | undefined;
  let provenance: ReadOptions["provenance"];
  let inboxRepair: InboxRepair | undefined;
  let from: number;
  let to: number;
  if (values.rum) {
    if (repairPath === undefined && (origin === undefined || !values.tq))
      fail("Use --dispatch-url and --tq with --rum.");
    if (values.from !== undefined || values["logs-from"] !== undefined) {
      fail("Use the deployments' serving spans, not --from or --logs-from, with --rum.");
    }
    const site = need("rum-site", part);
    if (!Object.hasOwn(sites, site)) fail("Set --rum-site to a supported Datadog site.");
    const manifest = values.deployments;
    let selection: Selection;
    if (typeof manifest === "string") {
      if (singleDeploymentFlags.some((name) => values[name] !== undefined))
        fail("Use --deployments or the single-deployment flags, not both.");
      selection = readDeployments(await file(manifest, "the deployment file"));
    } else {
      const proof = get("release-proof");
      if (proof === undefined || !validEvidence(proof))
        fail("Use --release-proof with an HTTPS link to the deployed release and asset evidence.");
      const since = when("fleet-since");
      const until = values["fleet-until"] === undefined ? undefined : when("fleet-until");
      if (until !== undefined && until <= since) fail("Set --fleet-until after --fleet-since.");
      selection = {
        deployments: [
          {
            server: need("server-build", commitPattern),
            browser: need("browser-build", assetPattern),
            since,
            until,
            recordedAt: undefined,
            proof,
            rumEvidence: undefined,
          },
        ],
        podBuilds: undefined,
        listenerImages: [],
      };
    }
    if (repairPath !== undefined) {
      if (typeof manifest !== "string")
        fail("Use --deployments with --inbox-repair to qualify serving intervals independently.");
      inboxRepair = await readInboxRepair(repairPath, file, validEvidence, commitContains);
    }
    rum = {
      site,
      application: need("rum-application", uuidPattern),
      environment: need("rum-environment", /^[a-z0-9][a-z0-9_.-]*$/),
      builds: [...selectionAssets(selection)],
      ...(inboxRepair === undefined ? {} : { everyInboxAsset: true }),
    };
    provenance = { merge: need("merge", commitPattern), selection };
    const { deployments } = selection;
    from =
      Math.ceil((inboxRepair?.since ?? Math.min(...deployments.map(({ since }) => since))) / DAY) *
      DAY;
    const spanEnd = Math.min(now, Math.max(...deployments.map(({ until }) => until ?? now)));
    const lastFullDayEnd = Math.floor(spanEnd / DAY) * DAY;
    to = values.to === undefined ? Math.min(lastFullDayEnd, from + 7 * DAY) : when("to");
    if (to % DAY !== 0 || to > lastFullDayEnd || to > from + 7 * DAY || to <= from) {
      fail("Select one to seven completed UTC days within the deployments' joined span.");
    }
    checkCoverage(selection, { from, to }, now);
  } else {
    if (
      [
        "rum-site",
        "rum-application",
        "rum-environment",
        "deployments",
        ...singleDeploymentFlags,
        "merge",
        "inbox-repair",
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
    inboxRepair,
    issues,
    window: { from, to },
    requestWindow: { from: logsFrom, to },
    logFile,
    logging,
    origin,
    withTq: values.tq === true,
    rum,
    provenance,
    causes: get("causes"),
  };
}

async function run(argv: string[]): Promise<string> {
  const opts = await args(argv, Date.now());
  if (opts.mode === "help") return HELP;
  if (opts.mode === "check") {
    checkRecord(
      opts.path === "-" ? await Bun.stdin.text() : await file(opts.path, "the timing record")
    );
    return "The expert-path timing record passes validation.\n";
  }
  const { input, pairs, queries, requestReadWindow, fleet } = await readSourceInputs(opts);
  const summary = makeAdmittedReport(input, pairs);
  const context = [
    `Selected UTC window: ${stamp(opts.window.from)} to ${stamp(opts.window.to)} (end exclusive).`,
    `Request-log reading window: ${stamp(requestReadWindow.from)} to ${stamp(requestReadWindow.to)} (end exclusive).`,
    `Configured login: ${md(opts.login)}. The all-people cohort includes this login.`,
    `Issue A: ${opts.issues[0]}. Issue B: ${opts.issues[1]}.`,
    opts.inboxRepair === undefined
      ? `Real use only: ${opts.rum === undefined ? "" : "a RUM event counts only from the selected RUM application, environment and assets, and names its signed-in login; "}a request line counts only with caller_kind user, or session for an accept. A delivery counts only from a Send a person made as themself (actor kind user, acting for no one) to one session directly, and from that session's first-attempt accept as its user turn. No field marks a probe account or a synthetic session, so these figures depend on there being none, as a person decided.`
      : "Real use only: Inbox opens read every asset in the selected RUM application and environment, with its signed-in login. Client provenance and unknown eligibility are accounted separately. Other steps retain their selected deployment assets. Request lines are read only; no event journal, transcripts or listener logs are queried. No field identifies probe accounts or synthetic use, so these figures depend on there being none.",
    opts.rum === undefined
      ? HISTORICAL_MODE
      : opts.inboxRepair !== undefined
        ? `Inbox repair production mode. The fixed window starts on the first complete UTC day served throughout by repair ${opts.inboxRepair.commit} and grows one day at a time until both cohorts hold ${MINIMUM} judged events, up to seven days.`
        : `Post-roll mode. Exact browser assets: ${opts.rum.builds.map(md).join(", ")}. Each step's window starts at the first completed UTC day the deployments cover and grows by completed UTC day until the step's whole step holds ${MINIMUM} events of each cohort or the selected window ends. Every row of the step reads that window.`,
    ...(opts.provenance !== undefined
      ? deploymentLines(opts.provenance.selection, opts.provenance.merge, opts.window)
      : [
          fleet === undefined
            ? "Fleet commit: no deployment announcement in the selected inputs."
            : `Newest fleet announcement in scope: ${fleet.commit} at ${stamp(fleet.at)}. The announcement does not label an older request or a request with no asset.`,
        ]),
    ...(opts.origin === undefined ? ["No event journal selected."] : []),
    ...(input.transcript === undefined ? ["No transcript metadata source selected."] : []),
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
