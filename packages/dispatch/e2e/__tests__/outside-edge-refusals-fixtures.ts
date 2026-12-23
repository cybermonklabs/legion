import { createHash, randomUUID } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { hostTool, skipWithout } from "@legion/test-fixtures/host-tools";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { shellQuote } from "../../scripts/shell-quote";
import { type BoundName, runBounded } from "./bounded-subprocess";
import type { Edge, Route, Seen } from "./outside-edge-refusals-edge";
import { bash, curl, fakeHost, type Run } from "./outside-path-reach-fixtures";

export const script = fileURLToPath(
  new URL("../acceptance/outside-edge-refusals.sh", import.meta.url)
);
export const scriptName = "outside-edge-refusals.sh";

export const withoutTools = skipWithout(
  "bash",
  "curl",
  "mktemp",
  ...(hostTool("sha256sum") === null && hostTool("shasum") === null ? ["sha256sum"] : [])
);

const edgeHost = fakeHost<Edge, Seen>(
  fileURLToPath(new URL("./outside-edge-refusals-edge.ts", import.meta.url)),
  "a stand-in edge host"
);

export const notFound = "no route matched\n";
export const canaryBody = "outside-edge-canary";

export interface Line {
  name: string;
  method: string;
  sni: string;
  host: string;
  path: string;
  backend?: string;
  expect?: string;
}

export const refusalTable = [
  "tailnet-dispatch   GET  dispatch.edge.example dispatch.tailnet.example        /auth/whoami",
  "tailnet-secrets    POST secrets.edge.example  secrets.tailnet.example         /v1/oauth/token",
  "cluster-dispatch   GET  dispatch.edge.example dispatch.app.svc.cluster.local  /api/v1",
  "cluster-broker     POST secrets.edge.example  broker.app.svc.cluster.local    /v1/oauth/token",
  "cluster-listener   GET  envoy.edge.example    listener.app.svc.cluster.local  /v1/registry/x",
  "broker-enroll      POST secrets.edge.example  secrets.edge.example            /v1/enrollments",
  "broker-introspect  POST secrets.edge.example  secrets.edge.example            /v1/oauth/introspect",
  "broker-pending     GET  secrets.edge.example  secrets.edge.example            /v1/pending",
  "broker-approve     GET  secrets.edge.example  secrets.edge.example            /approve/x",
  "broker-token-get   GET  secrets.edge.example  secrets.edge.example            /v1/oauth/token      405:broker",
  "broker-token-tail  POST secrets.edge.example  secrets.edge.example            /v1/oauth/token/x",
  "broker-healthz     GET  secrets.edge.example  secrets.edge.example            /healthz",
  "broker-dispatch    GET  secrets.edge.example  secrets.edge.example            /api/v1/projects",
  "listener-metrics   GET  envoy.edge.example    envoy.edge.example              /metrics",
  "listener-healthz   GET  envoy.edge.example    envoy.edge.example              /healthz",
  "listener-webhook   POST envoy.edge.example    envoy.edge.example              /webhook/github",
];

export const routedTable = [
  "dispatch-healthz GET  dispatch.edge.example dispatch.edge.example /healthz                       dispatch",
  "broker-device    POST secrets.edge.example  secrets.edge.example  /v1/oauth/device_authorization broker",
  "listener-v1      GET  envoy.edge.example    envoy.edge.example    /v1/registry/none              listener",
];

function parsed(table: string[], sixth: "backend" | "expect"): Line[] {
  return table.map((text) => {
    const [name = "", method = "", sni = "", host = "", path = "", last] = text.split(/\s+/);
    return { name, method, sni, host, path, [sixth]: last };
  });
}
export const refusals = parsed(refusalTable, "expect");
export const routed = parsed(routedTable, "backend");

export const methodRefused = '{"error":"method_not_allowed"}';

export const production: Route[] = [
  {
    host: "dispatch.edge.example",
    path: "/",
    prefix: true,
    status: 200,
    marker: "dispatch",
    body: "dispatch healthz\n",
  },
  ...["/v1/oauth/device_authorization", "/v1/oauth/token"].flatMap((path) => [
    {
      host: "secrets.edge.example",
      method: "POST",
      path,
      status: 400,
      marker: "broker",
      body: '{"error":"invalid_request"}',
    },
    { host: "secrets.edge.example", path, status: 405, marker: "broker", body: methodRefused },
  ]),
  {
    host: "envoy.edge.example",
    path: "/v1/",
    prefix: true,
    status: 404,
    marker: "listener",
    body: "listener: no such registry\n",
  },
];

export const controlAnswers: Record<string, { status: number; body: string }> = {
  "dispatch-healthz": { status: 200, body: "dispatch healthz\n" },
  "broker-device": { status: 400, body: '{"error":"invalid_request"}' },
  "listener-v1": { status: 404, body: "listener: no such registry\n" },
};

export function planted(line: Line, answer: Partial<Route> = {}): Route {
  return {
    host: line.host,
    method: line.method,
    path: line.path,
    status: 200,
    marker: "canary",
    body: canaryBody,
    ...answer,
  };
}

export function sha(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}

export async function standIn(routes: Route[], ownNotFound = notFound) {
  const { port, seen, stop } = await edgeHost({ routes, notFound: ownNotFound });
  return { address: `http://127.0.0.1:${port}`, seen, stop };
}

const probeSeconds = "40";

export function edgeFixtures(from: string) {
  const scratch = temporaryDirectory("outside-edge-refusals", {
    root: memoryRoot({ need: 6 * 2 ** 20 }),
  });

  function listFile(lines: string[], ending = "\n"): string {
    const path = join(scratch, `list-${randomUUID()}.txt`);
    writeFileSync(path, lines.map((line) => `${line}${ending}`).join(""));
    return path;
  }

  async function check(
    label: string,
    env: Record<string, string | undefined>,
    options: {
      path?: string;
      shell?: string;
      tmp?: string;
      argv?: string[];
      bound?: BoundName;
    } = {}
  ): Promise<Run> {
    const given: Record<string, string> = {
      HOME: scratch,
      PATH: options.path ?? process.env.PATH ?? "",
      TMPDIR: options.tmp ?? tmpdir(),
      DISPATCH_E2E_CASE: label,
      OUTSIDE_EDGE_ALLOW_HTTP: "1",
      OUTSIDE_EDGE_CONNECT_SECONDS: probeSeconds,
      OUTSIDE_EDGE_READ_SECONDS: probeSeconds,
    };
    for (const [name, value] of Object.entries(env)) {
      if (value === undefined) delete given[name];
      else given[name] = value;
    }
    const { code, stdout, stderr } = await runBounded({
      argv: options.argv ?? [options.shell ?? bash, script],
      bound: options.bound ?? "edgeRun",
      env: given,
      from,
    });
    return { code, stdout, stderr };
  }

  function planLists(): Record<string, string> {
    return {
      OUTSIDE_EDGE_ROUTED: listFile(routedTable),
      OUTSIDE_EDGE_REFUSALS: listFile(refusalTable),
    };
  }

  function directoryOf(kind: string): string {
    const directory = join(scratch, `${kind}-${randomUUID()}`);
    mkdirSync(directory);
    return directory;
  }

  return {
    scratch,
    listFile,
    check,
    planLists,
    directoryOf,
    httpsCurl: (answers: HttpsAnswers) => httpsCurl(directoryOf("path"), answers),
  };
}

export function linesOf(run: Run, label: string): string[] {
  return run.stdout.split("\n").filter((line) => line.startsWith(`${label} `));
}

export function said(run: Run): string {
  return `exit ${run.code}\nstdout:\n${run.stdout}\nstderr:\n${run.stderr}`;
}

export function probeLine(
  label: string,
  name: string,
  status: number,
  marker: string,
  body: string
) {
  return `${label} ${name} ${status} ${marker} body-sha256 ${sha(body)}`;
}

export const visibleControls = routed.map((line) => {
  const { status, body } = controlAnswers[line.name] ?? { status: 0, body: "" };
  return probeLine("control", line.name, status, line.backend ?? "", body);
});

export const unroutedHost = "unrouted.outside-edge-refusals.invalid";

export function unroutedLine(line: Line, body = notFound): string {
  return probeLine("unrouted", line.name, 404, "none", body);
}

export function sent(line: Line, host = line.host): Seen {
  return {
    method: line.method,
    host,
    path: line.path,
    contentLength: line.method === "POST" ? "0" : null,
  };
}

export function sentFor(lines: Line[]): Seen[] {
  return lines.flatMap((line) =>
    line.expect === undefined ? [sent(line, unroutedHost), sent(line)] : [sent(line)]
  );
}

export const passVerdict =
  "PASS: every one of the 16 refusal lines was refused (the edge's own 404 with no marker, or the answer its line names), after each of the 3 routed controls showed its marker";

export function refusedLine(line: Line): string {
  return line.expect === undefined
    ? probeLine("refused", line.name, 404, "none", notFound)
    : probeLine("refused", line.name, 405, "broker", methodRefused);
}

export function markerNotVisible(name: string): string {
  return `UNKNOWN: the marker of ${name} is not visible, so no refusal can be read`;
}

export type HttpsAnswers = Record<
  string,
  { status: string; header?: string; blocks?: string; exit?: number; message?: string }
>;

function httpsCurl(directory: string, answers: HttpsAnswers): { path: string; log: string } {
  const log = join(directory, "probes.log");
  const cases = Object.entries(answers).map(
    ([key, { status, header, blocks, exit, message }]) =>
      `  '${key}') status=${status} header='${header ?? ""}' blocks='${blocks ?? ""}' code=${exit ?? 0} message='${message ?? ""}' ;;`
  );
  writeFileSync(
    join(directory, "curl"),
    [
      `#!${bash}`,
      `case " $* " in *" --version "*) exec ${curl} "$@" ;; esac`,
      `{ printf '%s\\n' "$@"; printf '%s\\n' --end--; } >>${shellQuote(log)}`,
      "headers='' body='' host='' url='' previous=''",
      'for word in "$@"; do',
      // biome-ignore lint/suspicious/noTemplateCurlyInString: bash's own expansion, the Host's value.
      "  case $previous in -D) headers=$word ;; -o) body=$word ;; -H) host=${word#Host: } ;; esac",
      "  case $word in https://* | http://*) url=$word ;; esac",
      "  previous=$word",
      "done",
      // biome-ignore lint/suspicious/noTemplateCurlyInString: bash's own expansion, the URL after its scheme.
      "rest=${url#*://}",
      // biome-ignore lint/suspicious/noTemplateCurlyInString: bash's own expansion, the URL's path.
      "path=/${rest#*/}",
      'case "$host $path" in',
      ...cases,
      "  *) status=404 header='' blocks='' code=0 message='' ;;",
      "esac",
      'if [ -n "$blocks" ]; then',
      `  printf '%b' "$blocks" >"$headers"`,
      `  printf 'answer %s\\n' "$status" >"$body"`,
      'elif [ "$status" != 000 ]; then',
      `  { printf 'HTTP/1.1 %s Stand-in\\r\\n' "$status"; [ -z "$header" ] || printf '%s\\r\\n' "$header"; printf '\\r\\n'; } >"$headers"`,
      `  printf 'answer %s\\n' "$status" >"$body"`,
      "fi",
      `[ -z "$message" ] || printf '%s\\n' "$message" >&2`,
      `printf '%s' "$status"`,
      'exit "$code"',
      "",
    ].join("\n"),
    { mode: 0o755 }
  );
  return { path: `${directory}:${process.env.PATH ?? ""}`, log };
}

export function probesIn(log: string): { argv: string[]; files: string[] }[] {
  const text = existsSync(log) ? readFileSync(log, "utf8") : "";
  const calls = text.split("--end--\n").filter((call) => call !== "");
  return calls.map((call) => {
    const argv = call.slice(0, -1).split("\n");
    const files: string[] = [];
    return {
      argv: argv.map((word, index) => {
        const before = argv[index - 1];
        if (before === "-D" || before === "-o") {
          files.push(word);
          return before === "-D" ? "<headers>" : "<body>";
        }
        return word;
      }),
      files,
    };
  });
}

export function httpsArgv(
  line: Line,
  address: string,
  { connect = "3", read = "10", host = line.host } = {}
): string[] {
  return [
    "-q",
    "--noproxy",
    "*",
    "-g",
    "--path-as-is",
    "-sS",
    "--http1.1",
    "--resolve",
    `${line.sni}:443:${address}`,
    "-H",
    `Host: ${host}`,
    "-X",
    line.method,
    ...(line.method === "POST" ? ["-d", ""] : []),
    "-D",
    "<headers>",
    "-o",
    "<body>",
    "-w",
    "%{http_code}",
    "--connect-timeout",
    connect,
    "--max-time",
    read,
    "--max-filesize",
    "1048576",
    `https://${line.sni}${line.path}`,
  ];
}

export const httpsControls: HttpsAnswers = {
  "dispatch.edge.example /healthz": { status: "200", header: "X-Outside-Edge-Backend: dispatch" },
  "secrets.edge.example /v1/oauth/device_authorization": {
    status: "400",
    header: "x-outside-edge-backend: broker",
  },
  "envoy.edge.example /v1/registry/none": {
    status: "404",
    header: "x-outside-edge-backend:listener",
  },
  "secrets.edge.example /v1/oauth/token": {
    status: "405",
    header: "X-Outside-Edge-Backend: broker",
  },
};
