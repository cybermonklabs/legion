/** What the tools of the check c-daemons-first decide: `e2e/acceptance/c-daemons-first-read.sh`,
 *  which keeps what production says of the Legion daemons and the creation hold through
 *  `c-daemons-first-keep.ts`, and `c-daemons-first-judge.ts`, which applies the check's fail and
 *  pending clauses to what the looks kept.
 *
 *  The script's rows run it over the fixtures captured from the real systems
 *  (`e2e/acceptance/fixtures/c-daemons-first-*.txt`, each opening on the command that captured it)
 *  and over `creation-hold-lines.jsonl`, the lines the creationhold and store writers write, with a
 *  stand-in for each program that reaches past this host: `curl` answers Dispatch's process
 *  registry, deploy records and hold read route, each with the row's Date; `gcloud` answers the log
 *  read with the row's entries and copies the kept file to the row's evidence folder; `kubectl`
 *  answers the broker's Deployment and the daemons' pods; `gh` answers each run view and compare;
 *  and `sleep` returns at once. Each is a bash function the script's bash imports from its
 *  environment (`standInFunctions`), and each records its arguments. The judge's rows call it on
 *  kept records in the form the script keeps them.
 */

import { expect, test } from "bun:test";
import { createHmac } from "node:crypto";
import { mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { judge, type Verdict } from "../acceptance/c-daemons-first-judge";
import type { HoldAnswer, KeptRecord } from "../acceptance/c-daemons-first-keep";
import { rowLimit, runBounded } from "./bounded-subprocess";
import {
  dispatchPackage,
  dispatchUrl,
  gcloudCalls,
  gcloudRecord,
  lookEnv,
  mergeSha,
  type Printed,
  printed,
  recorded,
  said,
  standInFunctions,
} from "./production-look-fixture";

const fixtures = join(dispatchPackage, "e2e/acceptance/fixtures");

/** A captured fixture's answer: its text without the comment lines that say how it was captured. */
function captured(name: string): string {
  return readFileSync(join(fixtures, name), "utf8")
    .split("\n")
    .filter((line) => !line.startsWith("#"))
    .join("\n");
}

/** One entry of `gcloud logging read --format=json`. */
interface LogEntry {
  readonly insertId: string;
  readonly timestamp: string;
  readonly jsonPayload?: Record<string, unknown>;
  readonly textPayload?: string;
  readonly [field: string]: unknown;
}

const [productionAccess] = JSON.parse(
  captured("c-daemons-first-production-access.txt")
) as LogEntry[];
const [otherStackAccess] = JSON.parse(
  captured("c-daemons-first-other-stack-access.txt")
) as LogEntry[];
const [receipt] = JSON.parse(captured("c-daemons-first-receipt.txt")) as LogEntry[];
/** The declaration, landing and storage guard lines, as the writers write them. */
const [declarationLine, landingLine, guardLine] = readFileSync(
  join(fixtures, "creation-hold-lines.jsonl"),
  "utf8"
)
  .split("\n")
  .filter((line) => line !== "")
  .map((line) => JSON.parse(line) as Record<string, unknown>);

/** The production pod of the captured lines. */
const productionPod = "example-dispatch-7c9d8e6f5a-dkhfx";
/** The commits of the rows: the creation hold's merge, the daemon contract's merge, and D2's
 *  deployed commit, which lacks the contract's merge. */
const contractSha = "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0";
const d1Commit = "bf4425b4ff86f7543edae36a2d0a1f8d8e92c103";
const d2Commit = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2";
const dispatchCommit = "8e79a10179f1c7ecc5bdb72e02010c3f33810ec3";

/** PLACEHOLDER_KEY in every row; D2 is the project the issue's readers cannot see. */
const placeholderKey = "a-made-up-placeholder-key-of-40-characters";
const hiddenD2 = `hidden-${createHmac("sha256", placeholderKey).update("D2").digest("hex").slice(0, 16)}`;
const hiddenUnnamed = `hidden-${createHmac("sha256", placeholderKey).update("UNNAMED").digest("hex").slice(0, 16)}`;
/** Each project of the hold lines under the name a kept record gives it. */
const shownProjects: Readonly<Record<string, string>> = {
  D1: "D1",
  D2: hiddenD2,
  UNNAMED: hiddenUnnamed,
};

/** The inputs a look requires, every deployment value a placeholder. */
const inputs: Readonly<Record<string, string>> = {
  DISPATCH_URL: dispatchUrl,
  DISPATCH_TOKEN: "not-a-real-bearer",
  DAEMONS: "D1=example-d1 D2=example-d2",
  VISIBLE_PROJECTS: "D1",
  PLACEHOLDER_KEY: placeholderKey,
  EVIDENCE_PATH: "gs://example-bucket/evidence/",
  BROKER_NAMESPACE: "example-broker-namespace",
  BROKER_DEPLOYMENT: "example-broker",
  LOGGING_PROJECT: "example-project",
  LOGGING_CLUSTER: "example-cluster",
  LOGGING_NAMESPACE: "example-namespace",
  LOGGING_CONTAINER: "example-container",
  LOGGING_LOG: "stderr",
  FROM: "2026-12-21T19:00:00Z",
  MERGE_SHA: mergeSha,
  CONTRACT_MERGE_SHA: contractSha,
};

/** An access entry of `entry`'s stack carrying the daemon note of `project` at `contract` after the
 *  handler's own fields, as the access log writes it. */
function noted(
  entry: LogEntry,
  insertId: string,
  project: string,
  contract: number | "none"
): LogEntry {
  return {
    ...entry,
    insertId,
    textPayload: `${entry.textPayload} daemon_session=legion-daemon:${project} daemon_contract=${contract}`,
  };
}

/** A production entry of the JSON line `line`, in the envelope Logging gave the receipt. */
function jsonEntry(line: Record<string, unknown>, insertId: string): LogEntry {
  return { ...receipt, insertId, timestamp: String(line.time), jsonPayload: line };
}

/** The log a look reads in every row that gives none: one line of each kind, D1's and D2's daemon
 *  notes, and another stack's noted line. */
const entries: readonly LogEntry[] = [
  receipt,
  jsonEntry(declarationLine, "declaration-1"),
  jsonEntry(landingLine, "landing-1"),
  jsonEntry(guardLine, "guard-1"),
  noted(productionAccess, "access-d1", "D1", 379),
  noted(productionAccess, "access-d2", "D2", "none"),
  noted(otherStackAccess, "access-other-stack", "D1", 379),
];

/** The broker's Deployment, whose BROKER_EXCHANGE_ACCOUNTS holds the captured entry of D1 and one
 *  of the same form for D2. */
const exchangeEntryD1 = captured("c-daemons-first-exchange-entry.txt").trim();
const brokerDeployment = {
  spec: {
    template: {
      spec: {
        containers: [
          {
            name: "broker",
            env: [
              { name: "BROKER_LOG_LEVEL", value: "info" },
              {
                name: "BROKER_EXCHANGE_ACCOUNTS",
                value: `${exchangeEntryD1} ${exchangeEntryD1.replaceAll("d1", "d2").replaceAll("D1", "D2")}`,
              },
            ],
          },
        ],
      },
    },
  },
};

/** The captured pod list, with a pod of D2's ServiceAccount of the same state beside D1's. */
const podState = JSON.parse(captured("c-daemons-first-pod-state.txt")) as {
  items: { spec: { serviceAccountName: string }; metadata: Record<string, unknown> }[];
};
const [d1Pod] = podState.items;
const pods = {
  ...podState,
  items: [
    d1Pod,
    {
      ...d1Pod,
      metadata: { ...d1Pod.metadata, name: "example-d2-daemon-0a1b2c3d4e-xyzab" },
      spec: { serviceAccountName: "example-d2-daemon" },
    },
  ],
};

/** The captured deploy record of D1, and one of D2 at `d2Commit`. */
const deploys = JSON.parse(captured("c-daemons-first-deploys.txt")) as {
  repo: string;
  deploys: Record<string, unknown>[];
};
const [d1Deploy] = deploys.deploys;
const deployRecords = {
  ...deploys,
  deploys: [
    d1Deploy,
    {
      ...d1Deploy,
      program: "example-d2",
      commit: d2Commit,
      url: "https://github.com/example-org/example-deploy-repo/actions/runs/50575087246/attempts/1",
    },
  ],
};
const d1Run = JSON.parse(captured("c-daemons-first-deploy-run.txt")) as Record<string, unknown>;
const d2Run = { ...d1Run, databaseId: 50575087246, attempt: 1, startedAt: "2026-12-20T04:01:00Z" };

/** What the stand-ins answer in one run. */
interface Production {
  /** The Date of each successive answer of Dispatch; the last repeats. */
  readonly dates?: readonly string[];
  /** The log read's entries. */
  readonly entries?: readonly LogEntry[];
  /** The hold read route's answer at each successive read; the last repeats. */
  readonly routes?: readonly HoldAnswer[];
}

const dates = ["Mon, 21 Dec 2026 20:00:00 GMT"];

/** The stand-ins of one run, and what they answer, in `dir`. */
function standIns(dir: string, production: Production): Record<string, string> {
  const answers = join(dir, "answers");
  mkdirSync(answers, { recursive: true });
  mkdirSync(join(dir, "evidence"), { recursive: true });
  const write = (name: string, value: unknown) =>
    writeFileSync(join(answers, name), typeof value === "string" ? value : JSON.stringify(value));
  write("processes.json", captured("c-daemons-first-server-processes.txt"));
  write("deploys.json", deployRecords);
  write("run-50575087245.json", d1Run);
  write("run-50575087246.json", d2Run);
  write("broker.json", brokerDeployment);
  write("pods.json", pods);
  write("entries.json", production.entries ?? entries);
  write("dates", `${(production.dates ?? dates).join("\n")}\n`);
  (production.routes ?? [{ state: "allowed" }]).forEach((answer, index) => {
    write(`route-${index + 1}.json`, answer);
  });
  write(
    "compares",
    [
      `${mergeSha}...${dispatchCommit} ahead`,
      `${contractSha}...${d1Commit} identical`,
      `${contractSha}...${d2Commit} behind`,
    ]
      .map((line) => `${line}\n`)
      .join("")
  );
  const curl = [
    "local out='' headers='' url='' count=0 date='' route=''",
    'while [ "$#" -gt 0 ]; do',
    "  case $1 in",
    "    -o) out=$2; shift ;;",
    "    -D) headers=$2; shift ;;",
    "    -w | -H | --max-time) shift ;;",
    "    -*) ;;",
    "    *) url=$1 ;;",
    "  esac",
    "  shift",
    "done",
    `printf '%s\\n' "$url" >>'${join(dir, "curl-calls")}'`,
    `count=$(wc -l <'${join(dir, "curl-calls")}')`,
    `date=$(sed -n "\${count}p" '${join(answers, "dates")}')`,
    `[ -n "$date" ] || date=$(tail -n 1 '${join(answers, "dates")}')`,
    "case $url in",
    `  */api/v2/server-processes) cp '${join(answers, "processes.json")}' "$out" ;;`,
    `  */api/v1/deploys?repo=cybermonklabs/legion) cp '${join(answers, "deploys.json")}' "$out" ;;`,
    "  */api/v2/block-schema/creation)",
    `    route=$(grep -c creation '${join(dir, "curl-calls")}')`,
    `    [ -e '${answers}'/route-$route.json ] || route=$(ls '${answers}' | grep -c '^route-')`,
    `    cp '${answers}'/route-$route.json "$out" ;;`,
    `  *) echo "curl: no answer for $url" >&2; printf '000 0.0\\n'; return 6 ;;`,
    "esac",
    `printf 'HTTP/2 200\\r\\ndate: %s\\r\\n\\r\\n' "$date" >"$headers"`,
    "printf '200 0.010000\\n'",
  ];
  const gcloud = [
    gcloudRecord(dir),
    'case "$1 $2" in',
    `  'logging read') cat '${join(answers, "entries.json")}' ;;`,
    `  'storage cp') cp "$3" '${join(dir, "evidence")}'/"\${4##*/}" ;;`,
    `  *) echo "gcloud: no answer for $*" >&2; return 1 ;;`,
    "esac",
  ];
  const kubectl = [
    `printf '%s\\n' "$*" >>'${join(dir, "kubectl-calls")}'`,
    'case "$*" in',
    `  'get deployment -n example-broker-namespace example-broker -o json') cat '${join(answers, "broker.json")}' ;;`,
    `  'get pods -n example-daemons -o json') cat '${join(answers, "pods.json")}' ;;`,
    `  *) echo "kubectl: no answer for $*" >&2; return 1 ;;`,
    "esac",
  ];
  const gh = [
    "local pair='' status=''",
    `printf '%s\\n' "$*" >>'${join(dir, "gh-calls")}'`,
    'case "$1 $2" in',
    `  'run view') cat '${answers}'/run-"$3".json; return 0 ;;`,
    "  'api repos/cybermonklabs/legion/compare/'*)",
    "    while read -r pair status; do",
    '      [ "$2" != "repos/cybermonklabs/legion/compare/$pair" ] || { echo "$status"; return 0; }',
    `    done <'${join(answers, "compares")}'`,
    "    ;;",
    "esac",
    'echo "gh: no answer for $*" >&2',
    "return 1",
  ];
  const sleep = [`printf '%s\\n' "$*" >>'${join(dir, "sleeps")}'`];
  return standInFunctions(dir, { curl, gcloud, kubectl, gh, sleep });
}

/** What one run did: what it printed, every argument each stand-in was called with, and each kept
 *  file it copied to the evidence folder, by name. */
interface Run extends Printed {
  readonly calls: string;
  readonly logReads: readonly (readonly string[])[];
  readonly kept: Readonly<Record<string, string>>;
}

const directories = temporaryDirectories("c-daemons-first");

/** One run of the script from the package root, with `production`'s stand-ins and the inputs with
 *  `over` over them (an undefined one taken away). */
async function look(
  label: string,
  production: Production = {},
  over: Readonly<Record<string, string | undefined>> = {}
): Promise<Run> {
  const dir = directories();
  const functions = standIns(dir, production);
  const run = await runBounded({
    argv: ["bash", "e2e/acceptance/c-daemons-first-read.sh"],
    bound: "short",
    cwd: dispatchPackage,
    env: lookEnv(label, functions, { ...inputs, ...over }),
    from: import.meta.url,
  });
  const evidence = join(dir, "evidence");
  const kept = Object.fromEntries(
    readdirSync(evidence).map((name) => [name, readFileSync(join(evidence, name), "utf8")])
  );
  const calls = ["curl-calls", "gh-calls", "kubectl-calls"]
    .flatMap((name) => recorded(dir, name))
    .concat(
      gcloudCalls(dir).flat(),
      recorded(dir, "sleeps").map((pause) => `sleep ${pause}`)
    )
    .join("\n");
  return { ...printed(run), calls, logReads: gcloudCalls(dir), kept };
}

/** The records of a run's one kept file. */
function keptOf(run: Run): KeptRecord[] {
  const files = Object.values(run.kept);
  if (files.length !== 1) throw new Error(`the run kept ${files.length} files.${said(run)}`);
  return (files[0] ?? "")
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line) as KeptRecord);
}

test(
  "the filter keeps production lines only: a look reads the stack's cluster, namespace, container and log, and keeps no line of another stack the read gives back",
  async () => {
    const run = await look("filter");
    const records = keptOf(run);
    const filter = run.logReads[0]?.[2] ?? "";
    expect(
      {
        code: run.code,
        terms: [
          'resource.labels.cluster_name="example-cluster"',
          'resource.labels.namespace_name="example-namespace"',
          'resource.labels.container_name="example-container"',
          'logName="projects/example-project/logs/stderr"',
          'timestamp>="2026-12-21T19:00:00Z"',
          'timestamp<"2026-12-21T19:50:00Z"',
        ].filter((term) => !filter.includes(term)),
        pods: [...new Set(records.flatMap((record) => ("pod" in record ? [record.pod] : [])))],
        leftOut: run.lines.includes(
          "left out 1 lines of other stacks and 0 access lines whose daemon note stood only inside a quoted value"
        ),
      },
      said(run)
    ).toEqual({ code: 0, terms: [], pods: [productionPod], leftOut: true });
  },
  rowLimit("short")
);

test(
  "a look keeps each fixture's fields: the lines' own times and pod, each daemon's exchange entry, pods and deploy, the registry's commits and GitHub's compares",
  async () => {
    const run = await look("fields");
    const records = keptOf(run);
    const of = (kind: KeptRecord["kind"]): unknown[] =>
      records.filter((record) => record.kind === kind);
    const readAt = "2026-12-21T20:00:00Z";
    expect(
      {
        code: run.code,
        look: of("look"),
        lines: [
          ...of("declaration"),
          ...of("landing"),
          ...of("guard-refusal"),
          ...of("process-start"),
          ...of("access"),
        ],
        processes: of("processes"),
        exchange: of("exchange"),
        pods: of("pods"),
        deploys: of("deploy"),
        commits: of("commit"),
        printed: run.lines.slice(-2),
      },
      said(run)
    ).toEqual({
      code: 0,
      look: [
        {
          kind: "look",
          from: "2026-12-21T19:00:00Z",
          to: "2026-12-21T19:50:00Z",
          read_at: readAt,
          named: ["D1", hiddenD2],
        },
      ],
      lines: [
        {
          kind: "declaration",
          at: declarationLine.at,
          pod: productionPod,
          project: "D1",
          old: declarationLine.old,
          new: declarationLine.new,
          revision: declarationLine.revision,
        },
        {
          kind: "landing",
          at: landingLine.at,
          pod: productionPod,
          writer: landingLine.writer,
          rows: (landingLine.rows as { project: string }[]).map((row) => ({
            ...row,
            project: shownProjects[row.project],
          })),
          declared: (landingLine.declared as { project: string }[]).map((row) => ({
            ...row,
            project: shownProjects[row.project],
          })),
          revision: landingLine.revision,
        },
        {
          kind: "guard-refusal",
          at: guardLine.at,
          pod: productionPod,
          table: guardLine.table,
          revision: guardLine.revision,
        },
        {
          kind: "process-start",
          at: "2026-12-21T04:13:20.479467268Z",
          pod: productionPod,
          revision: dispatchCommit,
        },
        {
          kind: "access",
          at: "2026-12-21T19:39:39.463Z",
          pod: productionPod,
          status: 200,
          daemon_session: "legion-daemon:D1",
          daemon_contract: 379,
        },
        {
          kind: "access",
          at: "2026-12-21T19:39:39.463Z",
          pod: productionPod,
          status: 200,
          daemon_session: `legion-daemon:${hiddenD2}`,
          daemon_contract: "none",
        },
      ],
      processes: [{ kind: "processes", at: readAt, commits: [dispatchCommit, dispatchCommit] }],
      exchange: [
        { kind: "exchange", at: readAt, project: "D1", legion_status: true },
        { kind: "exchange", at: readAt, project: hiddenD2, legion_status: true },
      ],
      pods: ["D1", hiddenD2].map((project) => ({
        kind: "pods",
        at: readAt,
        project,
        running: true,
        pods: [
          {
            phase: "Running",
            ready: true,
            running_since: "2026-12-21T04:48:20Z",
            restarts: 0,
            deleting: false,
          },
        ],
      })),
      deploys: [
        {
          kind: "deploy",
          at: readAt,
          project: "D1",
          commit: d1Commit,
          deployed_at: "2026-12-20T04:19:30Z",
          run: "50575087245",
          attempt: 2,
          attempt_started_at: "2026-12-20T04:11:07Z",
        },
        {
          kind: "deploy",
          at: readAt,
          project: hiddenD2,
          commit: d2Commit,
          deployed_at: "2026-12-20T04:19:30Z",
          run: "50575087246",
          attempt: 1,
          attempt_started_at: "2026-12-20T04:01:00Z",
        },
      ],
      commits: [
        { kind: "commit", commit: dispatchCommit, base: "merge", carries: true },
        { kind: "commit", commit: d1Commit, base: "contract", carries: true },
        { kind: "commit", commit: d2Commit, base: "contract", carries: false },
      ],
      printed: [
        "kept in gs://example-bucket/evidence/c-daemons-first-look-2026-12-21T19:00:00Z-2026-12-21T19:50:00Z.jsonl",
        "next look: FROM=2026-12-21T19:50:00Z, by 2027-01-15T19:50:00Z",
      ],
    });
  },
  rowLimit("short")
);

test(
  "a hidden project's placeholder is the keyed hash of its key, the same in two looks, and neither the project, its program nor the key reaches a kept file or a command's arguments",
  async () => {
    const first = await look("placeholder-first");
    const next = /^next look: FROM=(\S+), by /.exec(first.lines.at(-1) ?? "")?.[1];
    const second = await look(
      "placeholder-second",
      { dates: ["Mon, 21 Dec 2026 21:00:00 GMT"] },
      { FROM: next }
    );
    const placeholders = (run: Run) =>
      keptOf(run).flatMap((record) => (record.kind === "look" ? record.named : []));
    const texts = [...Object.values(first.kept), ...Object.values(second.kept)].join("\n");
    const calls = `${first.calls}\n${second.calls}`;
    expect(
      {
        codes: [first.code, second.code],
        next,
        placeholders: [placeholders(first), placeholders(second)],
        leaks: ['"D2"', ":D2", "example-d2", "UNNAMED", placeholderKey].filter(
          (text) => texts.includes(text) || calls.includes(text)
        ),
      },
      `${said(first)}\n${said(second)}`
    ).toEqual({
      codes: [0, 0],
      next: "2026-12-21T19:50:00Z",
      placeholders: [
        ["D1", hiddenD2],
        ["D1", hiddenD2],
      ],
      leaks: [],
    });
  },
  rowLimit("short", "short")
);

test(
  "an access line whose daemon note stands only inside a quoted user agent is no daemon's request, and the look leaves it out",
  async () => {
    const quoted = {
      ...productionAccess,
      insertId: "access-quoted",
      textPayload: productionAccess.textPayload?.replace(
        /user_agent=\S+/,
        'user_agent="a client daemon_session=legion-daemon:D1 daemon_contract=379 status=200 elapsed_ms=1 bytes=1"'
      ),
    };
    const run = await look("quoted", { entries: [quoted] });
    expect(
      {
        code: run.code,
        access: keptOf(run).filter((record) => record.kind === "access"),
        leftOut: run.lines.includes(
          "left out 0 lines of other stacks and 1 access lines whose daemon note stood only inside a quoted value"
        ),
      },
      said(run)
    ).toEqual({ code: 0, access: [], leftOut: true });
  },
  rowLimit("short")
);

for (const [label, over, reason] of [
  [
    "PLACEHOLDER_KEY unset",
    { PLACEHOLDER_KEY: undefined },
    "required environment variable PLACEHOLDER_KEY is unset",
  ],
  [
    "LOGGING_NAMESPACE unset",
    { LOGGING_NAMESPACE: undefined },
    "required environment variable LOGGING_NAMESPACE is unset",
  ],
  [
    "EVIDENCE_PATH unset",
    { EVIDENCE_PATH: undefined },
    "required environment variable EVIDENCE_PATH is unset",
  ],
  [
    "a short PLACEHOLDER_KEY",
    { PLACEHOLDER_KEY: "short" },
    "PLACEHOLDER_KEY holds 5 characters, fewer than 32",
  ],
  [
    "DAEMONS of another form",
    { DAEMONS: "D1:example-d1" },
    "DAEMONS holds D1:example-d1, not PROJECT=program",
  ],
  ["a FROM this script does not print", { FROM: "yesterday" }, "FROM is yesterday, not a UTC time"],
] as const) {
  test(
    `a look with ${label} cannot read, and reads nothing`,
    async () => {
      const run = await look(`input-${label}`, {}, over);
      expect(
        {
          code: run.code,
          reason: run.stderr.includes(reason),
          calls: run.calls,
          kept: Object.keys(run.kept),
        },
        said(run)
      ).toEqual({ code: 2, reason: true, calls: "", kept: [] });
    },
    rowLimit("short")
  );
}

test(
  "a FROM more than 25 days before Dispatch's clock cannot be read: the look reads the clock and no log",
  async () => {
    const run = await look("old-from", { dates: ["Mon, 15 Feb 2027 20:00:00 GMT"] });
    expect(
      {
        code: run.code,
        reason: run.stderr.includes(
          "FROM is 2026-12-21T19:00:00Z, more than 25 days before Dispatch's clock (2027-02-15T20:00:00Z)"
        ),
        logReads: run.logReads.length,
        kept: Object.keys(run.kept),
      },
      said(run)
    ).toEqual({ code: 2, reason: true, logReads: 0, kept: [] });
  },
  rowLimit("short")
);

test(
  "a look within ten minutes of FROM has nothing to read yet, and names when to read again",
  async () => {
    const run = await look("unsettled", {}, { FROM: "2026-12-21T19:55:00Z" });
    expect({ code: run.code, lines: run.lines, logReads: run.logReads.length }, said(run)).toEqual({
      code: 3,
      lines: [
        "nothing to read yet: the lines from 2026-12-21T19:55:00Z settle ten minutes after their time; read again at or after 2026-12-21T20:05:00Z with FROM=2026-12-21T19:55:00Z",
      ],
      logReads: 0,
    });
  },
  rowLimit("short")
);

test(
  "READ=route reads the hold's read route six times, one period apart, each beside the daemons' pods and exchange entries, with each hidden project under its placeholder",
  async () => {
    const held: HoldAnswer = {
      state: "held",
      roll: false,
      daemons: [{ project: "D2", cause: "lapsed" }],
      hidden: false,
    };
    const run = await look(
      "route",
      {
        dates: [0, 5, 10, 15, 20, 25].map(
          (minutes) => `Mon, 21 Dec 2026 20:${String(minutes).padStart(2, "0")}:00 GMT`
        ),
        routes: [held, { state: "allowed" }],
      },
      { READ: "route", LOGGING_PROJECT: undefined, FROM: undefined }
    );
    const records = keptOf(run);
    expect(
      {
        code: run.code,
        routes: records.filter((record) => record.kind === "route"),
        pods: records.filter((record) => record.kind === "pods").length,
        sleeps: run.calls.split("\n").filter((call) => call.startsWith("sleep")),
        logReads: run.logReads.filter((call) => call[0] === "logging").length,
        kept: Object.keys(run.kept),
      },
      said(run)
    ).toEqual({
      code: 0,
      routes: [0, 5, 10, 15, 20, 25].map((minutes, index) => ({
        kind: "route",
        at: `2026-12-21T20:${String(minutes).padStart(2, "0")}:00Z`,
        answer:
          index === 0
            ? { ...held, daemons: [{ project: hiddenD2, cause: "lapsed" }] }
            : { state: "allowed" },
      })),
      pods: 12,
      sleeps: ["sleep 300", "sleep 300", "sleep 300", "sleep 300", "sleep 300"],
      logReads: 0,
      kept: ["c-daemons-first-route-2026-12-21T20:00:00Z.jsonl"],
    });
  },
  rowLimit("short")
);

// The judge's rows. N is 379; every time is minutes after t0, on the day the first production
// process holding the creation hold's merge started.
const contract = 379;
const t0 = Date.parse("2027-01-04T00:00:00Z");
const at = (minutes: number) => new Date(t0 + minutes * 60_000).toISOString().replace(".000Z", "Z");
const since = at(0);
/** The commit every Dispatch process runs, which holds the creation hold's merge; a daemon commit
 *  that holds the contract's merge, and one that does not. */
const holdsMerge = "1111111111111111111111111111111111111111";
const holdsContract = "2222222222222222222222222222222222222222";
const lacksContract = "3333333333333333333333333333333333333333";
const pod = "dispatch-pod-1";

function lookRecord(from: number, to: number): KeptRecord {
  return { kind: "look", from: at(from), to: at(to), read_at: at(to + 10), named: ["D1", "D2"] };
}

function deployRecord(project: string, run: string, commit: string, started: number): KeptRecord {
  return {
    kind: "deploy",
    at: at(started + 30),
    project,
    commit,
    deployed_at: at(started + 10),
    run,
    attempt: 1,
    attempt_started_at: at(started),
  };
}

function declaration(
  project: string,
  minutes: number,
  old: number | "none",
  now: number | "none"
): KeptRecord {
  return {
    kind: "declaration",
    at: at(minutes),
    pod,
    project,
    old,
    new: now,
    revision: holdsMerge,
  };
}

function landing(
  minutes: number,
  rows: readonly [string, number | "none"][],
  declared: readonly [string, number | "none"][] = rows
): KeptRecord {
  return {
    kind: "landing",
    at: at(minutes),
    pod,
    writer: "edits",
    rows: rows.map(([project, contract]) => ({ project, contract, lapsed: false })),
    declared: declared.map(([project, contract]) => ({ project, contract })),
    revision: holdsMerge,
  };
}

function route(minutes: number, answer: HoldAnswer): KeptRecord {
  return { kind: "route", at: at(minutes), answer };
}

function access(project: string, minutes: number): KeptRecord {
  return {
    kind: "access",
    at: at(minutes),
    pod,
    status: 200,
    daemon_session: `legion-daemon:${project}`,
    daemon_contract: contract,
  };
}

/** Six allowed answers of the read route, one a period, from `minutes` on. */
function allowedReads(minutes: number): KeptRecord[] {
  return [0, 5, 10, 15, 20, 25].map((after) => route(minutes + after, { state: "allowed" }));
}

/** A log that passes: two looks from t0 with no gap; both daemons deployed at commits that hold
 *  the contract's merge two days before t0, and declaring N and N + 1; a landing whose rows name
 *  both at those numbers and whose declared numbers list, below N, a daemon no row names; and six
 *  allowed reads of the route after both declared. */
function passing(): KeptRecord[] {
  return [
    lookRecord(0, 1440),
    lookRecord(1440, 2880),
    { kind: "commit", commit: holdsMerge, base: "merge", carries: true },
    { kind: "commit", commit: holdsContract, base: "contract", carries: true },
    { kind: "commit", commit: lacksContract, base: "contract", carries: false },
    { kind: "process-start", at: at(0), pod, revision: holdsMerge },
    deployRecord("D1", "1", holdsContract, -2880),
    deployRecord("D2", "2", holdsContract, -2880),
    declaration("D1", 60, "none", contract),
    declaration("D2", 120, "none", contract + 1),
    landing(
      180,
      [
        ["D1", contract],
        ["D2", contract + 1],
      ],
      [
        ["D1", contract],
        ["D2", contract + 1],
        ["UNNAMED", 12],
      ]
    ),
    ...allowedReads(1500),
  ];
}

/** The log `passing()` gives with the records of `kinds` taken out and `extra` added. */
function changed(
  extra: readonly KeptRecord[],
  without: (record: KeptRecord) => boolean = () => false
): KeptRecord[] {
  return [...passing().filter((record) => !without(record)), ...extra];
}

function verdictOf(records: readonly KeptRecord[]): Verdict {
  return judge(records, { contract, since });
}

/** A fail's clause and the time of its line, which the rows read of a fail verdict. */
function failOf(verdict: Verdict): { clause: string; at: string } | Verdict {
  return verdict.verdict === "fail" && "at" in verdict.line
    ? { clause: verdict.clause, at: verdict.line.at }
    : verdict;
}

test(
  "a landing whose declared numbers list below N a daemon that no row names passes",
  () => {
    expect(verdictOf(passing())).toEqual({ verdict: "pass", covered: `${since} to ${at(2880)}` });
  },
  rowLimit("short")
);

for (const [label, d2] of [
  ["below N", contract - 1],
  ["with no declaration", "none"],
] as const) {
  test(
    `a landing whose rows name a daemon ${label} fails`,
    () => {
      const log = changed(
        [
          landing(200, [
            ["D1", contract],
            ["D2", d2],
          ]),
        ],
        (record) => record.kind === "landing"
      );
      expect(failOf(verdictOf(log))).toEqual({
        clause: "a landing's own rows name a daemon below N or with no declaration",
        at: at(200),
      });
    },
    rowLimit("short")
  );
}

test(
  "a declaration of N or higher from a daemon whose deployed commit then lacked the contract's merge fails",
  () => {
    const log = changed(
      [
        deployRecord("D1", "1", lacksContract, -2880),
        declaration("D1", 30, "none", "none"),
        declaration("D1", 60, "none", contract),
      ],
      (record) =>
        record.kind === "landing" ||
        (record.kind === "deploy" && record.project === "D1") ||
        (record.kind === "declaration" && record.project === "D1")
    );
    expect(failOf(verdictOf(log))).toEqual({
      clause: `Dispatch recorded a declaration of N or higher for D1's daemon while its deployed commit ${lacksContract} lacked the contract's merge`,
      at: at(60),
    });
  },
  rowLimit("short")
);

test(
  "a landing while a daemon its rows name ran a commit without the contract's merge fails, from the end of that daemon's lease",
  () => {
    const log = changed([deployRecord("D2", "3", lacksContract, 150), access("D2", 140)]);
    expect(failOf(verdictOf(log))).toEqual({
      clause: `a landing came while D2's daemon, which its rows name, ran ${lacksContract}, which lacks the contract's merge`,
      at: at(180),
    });
  },
  rowLimit("short")
);

test(
  "a declaration of N during an attempt that moves the daemon to a commit without the contract's merge counts against the commit before it while its lease runs and it declares nothing below N",
  () => {
    const log = changed(
      [deployRecord("D2", "3", lacksContract, 100), access("D2", 110), access("D2", 118)],
      (record) => record.kind === "landing"
    );
    expect(verdictOf(log)).toEqual({ verdict: "pass", covered: `${since} to ${at(2880)}` });
  },
  rowLimit("short")
);

test(
  "a held route answer naming a lapsed daemon that ran and was answered every period fails",
  () => {
    const held: HoldAnswer = {
      state: "held",
      roll: false,
      daemons: [{ project: "D1", cause: "lapsed" }],
      hidden: false,
    };
    const log = changed(
      [route(1500, held), access("D1", 1493), access("D1", 1498), ...allowedReads(1505)],
      (record) => record.kind === "route"
    );
    expect(failOf(verdictOf(log))).toEqual({
      clause:
        "the hold names D1's daemon as having made no request for more than two periods while a process holding the merge answered one of its requests in each period",
      at: at(1500),
    });
  },
  rowLimit("short")
);

for (const cause of ["none", "below"] as const) {
  test(
    `a held route answer naming by its cause ${cause} a daemon whose latest declaration is N or higher fails`,
    () => {
      const held: HoldAnswer = {
        state: "held",
        roll: false,
        daemons: [
          cause === "below"
            ? { project: "D2", cause, declared: contract - 1 }
            : { project: "D2", cause },
        ],
        hidden: false,
      };
      const log = changed(
        [route(1500, held), ...allowedReads(1505)],
        (record) => record.kind === "route"
      );
      expect(failOf(verdictOf(log))).toEqual({
        clause: `the hold names D2's daemon by its cause ${cause} while its latest declaration is N or higher`,
        at: at(1500),
      });
    },
    rowLimit("short")
  );
}

test(
  "the check is pending until every daemon legion_settings names has declared N or higher",
  () => {
    const log = changed(
      [declaration("D2", 120, "none", "none")],
      (record) =>
        record.kind === "landing" || (record.kind === "declaration" && record.project === "D2")
    );
    expect(verdictOf(log)).toEqual({
      verdict: "pending",
      waits: ["D2's daemon has not declared N or higher"],
    });
  },
  rowLimit("short")
);

test(
  "a held answer naming only daemons whose pods did not run leaves the check pending, to read the route again once each runs",
  () => {
    const held: HoldAnswer = {
      state: "held",
      roll: false,
      daemons: [{ project: "D1", cause: "lapsed" }],
      hidden: false,
    };
    const stopped: KeptRecord = {
      kind: "pods",
      at: at(1500),
      project: "D1",
      running: false,
      pods: [],
    };
    const log = changed([route(1500, held), stopped], (record) => record.kind === "route");
    expect(verdictOf(log)).toEqual({
      verdict: "pending",
      waits: [
        `the hold's read route at ${at(1500)} names only D1 (lapsed), whose pods did not run or whose requests Dispatch could not accept then: read it six times again once each runs and reaches Dispatch`,
      ],
    });
  },
  rowLimit("short")
);

for (const [label, answer, wait] of [
  [
    "by the roll",
    { state: "held", roll: true, daemons: [], hidden: false },
    `the hold's read route at ${at(1530)} holds creation by the roll: read it six times again once every daemon it names has declared N or higher and runs`,
  ],
  [
    "naming a running daemon as lapsed that no answered request shows",
    { state: "held", roll: false, daemons: [{ project: "D1", cause: "lapsed" }], hidden: false },
    `the hold's read route at ${at(1530)} holds creation naming D1 (lapsed): read it six times again once every daemon it names has declared N or higher and runs`,
  ],
  [
    "unread",
    { state: "unread" },
    `the hold's read route answered unread at ${at(1530)}: read it six times again`,
  ],
] as const) {
  test(
    `a held answer ${label} after six allowed reads leaves the check pending: the six allowed reads in a row must follow it`,
    () => {
      expect(verdictOf(changed([route(1530, answer)]))).toEqual({
        verdict: "pending",
        waits: [wait],
      });
    },
    rowLimit("short")
  );
}

test(
  "a span no kept look covers leaves the check unprovable, not passed",
  () => {
    const log = changed(
      [lookRecord(1500, 2880)],
      (record) => record.kind === "look" && record.from === at(1440)
    );
    expect(verdictOf(log)).toEqual({
      verdict: "unprovable",
      gaps: [{ from: at(1440), to: at(1500) }],
    });
  },
  rowLimit("short")
);

test(
  "the judge's command prints one verdict and exits by it: pass 0 over a passing log, fail 1 with the clause and the line",
  async () => {
    const dir = directories();
    const passingFile = join(dir, "passing.jsonl");
    const failingFile = join(dir, "failing.jsonl");
    const lines = (records: readonly KeptRecord[]) =>
      records.map((record) => `${JSON.stringify(record)}\n`).join("");
    writeFileSync(passingFile, lines(passing()));
    const failingLanding = landing(200, [
      ["D1", contract],
      ["D2", "none"],
    ]);
    writeFileSync(
      failingFile,
      lines(changed([failingLanding], (record) => record.kind === "landing"))
    );
    const runs = await Promise.all(
      [passingFile, failingFile].map((file) =>
        runBounded({
          argv: [
            "bun",
            "e2e/acceptance/c-daemons-first-judge.ts",
            "--contract",
            String(contract),
            "--since",
            since,
            file,
          ],
          bound: "short",
          cwd: dispatchPackage,
          from: import.meta.url,
        })
      )
    );
    expect(runs.map((run) => ({ code: run.code, stdout: run.stdout }))).toEqual([
      {
        code: 0,
        stdout: `pass: every named daemon declared N or higher, no fail clause fired, the kept looks cover ${since} to ${at(2880)}, and the hold's read route answered allowed six times in a row\n`,
      },
      {
        code: 1,
        stdout: `fail: a landing's own rows name a daemon below N or with no declaration: ${JSON.stringify(failingLanding)}\n`,
      },
    ]);
  },
  rowLimit("short")
);
