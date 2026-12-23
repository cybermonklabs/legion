import { randomUUID } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";

import { shellQuote } from "../../scripts/shell-quote";
import { type BoundName, runBounded } from "./bounded-subprocess";
import {
  type BlankFreeScratch,
  copyLeg,
  type LegRun,
  legDirectories,
  publicRows,
  type Scratch,
  script,
  tailnetLeg,
  textToolPath,
} from "./outside-agent-fixture";
import { closedPort } from "./outside-path-reach-fixtures";

const memberRefusal = "403 RESTRICTED_MEMBER_ENROLLS_NOTHING: a restricted member enrolls nothing";
export const fullLogin = "full@example.com";
export const proxyRepository = "example-owner/private-repo";
const deployRepository = "example-owner/example-deploy";
export const workflowRepository = "example-owner/example-workflows";
export const workflowInputs = [
  "checks",
  "invite_url",
  "project",
  "peer_session",
  "tailnet_user_code",
  "sweep_project",
  "sweep_fills",
  "routed_controls",
  "sweep_member_issue",
  "grants_probe_id",
];
const fullToken = "example-token";
export const serviceGrant = "5f0c3a9b-1d2e-4f3a-8b4c-6d7e8f9a0b1c";
export const serviceEnrollment = "6a2d4f8b-1c3e-4a5d-9b7f-0e2c4a6d8b1f";

export function holderSelf(
  self: Readonly<Record<string, unknown>> = {},
  grant: Readonly<Record<string, unknown>> = {}
): string {
  return JSON.stringify({
    enrollment_id: serviceEnrollment,
    kind: "pod",
    lease_expires_at: "2099-01-01T00:00:00Z",
    operator: null,
    slot: null,
    projects: [],
    grants: [
      {
        grant_id: serviceGrant,
        request_id: "7c3e5a9d-2b4f-4c6e-8a0d-1f3b5c7e9a2d",
        approver: null,
        expires_at: null,
        ...grant,
      },
    ],
    ...self,
  });
}
export const inviteUrl = "https://dispatch.edge.example/enroll#example-invite-token";
const writeIds = {
  c1: "3f1c2a9e-8b7d-4c11-9e2a-5d6f7a8b9c0d",
  m1: "7a2b9c1d-3e4f-4a5b-8c6d-1e2f3a4b5c6d",
} as const;

function fullGrantsList(): string {
  return JSON.stringify({
    grants: [
      {
        grant_id: "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d",
        granted: "approval",
        record_id: "record-0a1b2c3d",
        enrollment: { kind: "pod", runtime_id: "pod-0a1b2c3d", operator: fullLogin, slot: null },
        names: ["EXAMPLE_SECRET"],
        approver: fullLogin,
        decided_by: fullLogin,
        expires_at: null,
        created_at: "2026-01-01T00:00:00Z",
      },
    ],
  });
}

export interface StandIns {
  readonly cookie?: "given" | "absent";
  readonly legChange?: (text: string) => string;
  readonly workflow?: {
    readonly inputs?: string;
    readonly visibility?: string;
    readonly viewExit?: number;
  };
  readonly t3Kills?: boolean;
  readonly failAfterDispatch?: boolean;
  readonly longTmpdir?: boolean;
  readonly browser?: BrowserStandIns;
}

interface BrowserStandIns {
  readonly invite?: "listed" | "browser-session";
  readonly unlistedListed?: boolean;
  readonly removeNothing?: boolean;
  readonly publicCommand?: boolean;
  readonly ownerByCookie?: boolean;
  readonly self?:
    | "absent"
    | {
        readonly before?: { readonly stdout?: string; readonly exit?: number };
        readonly after?: { readonly stdout?: string; readonly exit?: number };
      };
  readonly grantRows?: readonly [string, string] | "none";
}

export interface StandInRun extends LegRun {
  readonly seen: readonly string[];
  readonly state: string;
  readonly repo: Checkout;
}

interface Checkout {
  readonly dir: string;
  readonly held: string;
  readonly built: string;
}

function runGit(git: string, dir: string, ...args: string[]): string {
  const ran = Bun.spawnSync([git, "-C", dir, "-c", "init.defaultBranch=main", ...args], {
    env: {
      PATH: process.env.PATH ?? "",
      HOME: dir,
      GIT_CONFIG_NOSYSTEM: "1",
      GIT_AUTHOR_NAME: "example",
      GIT_AUTHOR_EMAIL: "example@example.com",
      GIT_COMMITTER_NAME: "example",
      GIT_COMMITTER_EMAIL: "example@example.com",
    },
  });
  if (!ran.success) throw new Error(`git ${args.join(" ")}: ${ran.stderr.toString()}`);
  return ran.stdout.toString().trim();
}

function checkout(scratch: Scratch, git: string): Checkout {
  const dir = scratch("checkout");
  runGit(git, dir, "init", "-q", "--template=");
  runGit(git, dir, "commit", "-q", "--allow-empty", "-m", "held");
  const held = runGit(git, dir, "rev-parse", "HEAD");
  runGit(git, dir, "commit", "-q", "--allow-empty", "-m", "built");
  const built = runGit(git, dir, "rev-parse", "HEAD");
  return { dir, held, built };
}

function standInPath(
  scratch: Scratch,
  state: string,
  publicCommand: string,
  git: string,
  browser: boolean
): string {
  const bin = textToolPath(scratch, ["base64", "sh", "printenv", "cp", "bun"]);
  symlinkSync(git, join(bin, "git"));
  script(
    join(bin, "agent-secrets-helper"),
    `#!/usr/bin/env bash\nexec ${shellQuote(process.execPath)} -e 'const path = process.env.AGENT_SECRETS_HELPER_SOCK; if (Buffer.byteLength(path) > (process.platform === "linux" ? 107 : 103)) { console.error(\`listen unix \${path}: bind: invalid argument\`); process.exit(1); } Bun.listen({ unix: path, socket: { data() {} } });'\n`
  );
  script(
    join(bin, "gh"),
    `#!/usr/bin/env bash
state=${shellQuote(state)}
case $1 in
  repo)
    [ ! -f "$state/visibility" ] || cat "$state/visibility"
    exit "$(cat "$state/view-exit" 2>/dev/null || echo 0)"
    ;;
  api)
    path=\${2#repos/${deployRepository}/contents/}
    path=\${path%%\\?ref=main}
    [ -f "$state/deploy/$path" ] || exit 1
    base64 <"$state/deploy/$path" | tr -d '\\n'
    echo
    ;;
  workflow)
    printf '%s\\n' "$@" >"$state/workflow-args"
    cat >"$state/workflow-inputs.json"
    unexpected=$(DECLARED='${workflowInputs.join(" ")}' ${shellQuote(process.execPath)} -e 'const declared = new Set(process.env.DECLARED.split(" ")); const inputs = JSON.parse(await Bun.stdin.text()); console.log(Object.keys(inputs).filter((name) => !declared.has(name)).join(","));' <"$state/workflow-inputs.json")
    if [ -n "$unexpected" ]; then
      echo "could not create workflow dispatch event: HTTP 422: Unexpected inputs provided: [\\"$unexpected\\"]" >&2
      exit 1
    fi
    inputs=$(cat "$state/workflow-inputs.json")
    code=\${inputs#*\\"tailnet_user_code\\":\\"}
    code=\${code%%\\"*}
    mkdir -p "$state/run"
    if [ -f "$state/browser" ]; then
      echo in_progress >"$state/window"
    fi
    (
      OUTSIDE_TAILNET_USER_CODE=$code OUTSIDE_PUBLIC_RESULTS="$state/run" bash ${shellQuote(publicCommand)}
      echo "$?" >"$state/run-exit"
    ) >/dev/null 2>&1 </dev/null &
    echo "https://github.com/${workflowRepository}/actions/runs/4242"
    ;;
  run)
    case "$2 $*" in
      'view '*'--json status,jobs'*)
        echo read >>"$state/window-reads"
        printf '%s %s\\n' "$(if [ -f "$state/run-exit" ]; then echo completed; else echo in_progress; fi)" "$(cat "$state/window" 2>/dev/null || echo absent)"
        ;;
      'view '*'--json status'*) if [ -f "$state/run-exit" ]; then echo completed; else echo in_progress; fi ;;
      'view '*'--json conclusion'*) if [ "$(cat "$state/run-exit")" = 0 ]; then echo success; else echo failure; fi ;;
      'watch '*) while [ ! -f "$state/run-exit" ]; do sleep 0.2; done ;;
      'download '*)
        name='' dir=''
        while [ "$#" -gt 0 ]; do
          case $1 in -n) name=$2 && shift ;; -D) dir=$2 && shift ;; esac
          shift
        done
        for file in "$state/run/$name".*; do [ ! -f "$file" ] || cp "$file" "$dir/"; done
        ;;
    esac
    ;;
  *) exit 1 ;;
esac
`
  );
  script(
    join(bin, "agent-secrets"),
    `#!/usr/bin/env bash
state=${shellQuote(state)}
printf '%s\\n' "$*" >>"$state/agent-secrets-calls"
operator=''
[ -z "\${AGENT_SECRETS_OPERATOR_FILE:-}" ] || operator=$(cat "$AGENT_SECRETS_OPERATOR_FILE")
case $operator in ${fullLogin}) code=FULL-0001 ;; *) code=TEST-0001 ;; esac
granted=no
case $operator in '' | ${fullLogin}) granted=yes ;; esac
case $1 in
  identity) echo 'key-dir:existing-service-pod' ;;
  self)
    phase=before
    [ ! -f "$state/workflow-inputs.json" ] || phase=after
    printf '%s\\tkey-dir:existing-service-pod\\n' "$phase" >>"$state/self-reads"
    echo 'holder adapter private diagnostic' >&2
    cat "$state/self-$phase.json"
    exit "$(cat "$state/self-$phase.exit")"
    ;;
  machine)
    if [ "$2" = login ]; then
      echo "machine login code: $code"
      while [ ! -f "$state/approved-$code" ] && [ -e "$AGENT_SECRETS_HELPER_SOCK" ]; do
        sleep 0.1
      done
      [ -f "$state/approved-$code" ] || exit 1
      printf '{"credential_id":"cred-%s"}\\n' "$(printf '%s' "$code" | tr 'A-Z' 'a-z')" >"$AGENT_SECRETS_MACHINE_FILE"
    elif [ "\${3:-}" = --json ]; then
      printf '[{"credential_id":"cred-%s","approved_by":"%s"}]\\n' "$(printf '%s' "$code" | tr 'A-Z' 'a-z')" "$operator"
    elif [ -f "$state/revoked" ]; then
      echo 'agent-secrets: LAUNCHER_INVALID' >&2
      exit 1
    fi
    ;;
  register)
    session=$3
    case $session in *-t3-*)
      # The leg runs this register in the foreground, so its TERM trap runs once this exits.
      [ ! -f "$state/t3-kills" ] || { kill -TERM "$PPID"; exit 1; }
      ;;
    esac
    while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
    shift
    [ "$granted" = no ] || exec "$@"
    echo "agent-secrets: register $session: ${memberRefusal}" >&2
    "$@"
    exit 1
    ;;
  whoami) [ "$granted" = yes ] || exit 1 ;;
  request) [ "$granted" = yes ] || { echo '${memberRefusal}' >&2; exit 1; } ;;
  *)
    [ "$granted" = yes ] || exit 1
    name=$1
    shift 2
    export "$name=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
    exec "$@"
    ;;
esac
`
  );
  if (browser) {
    script(
      join(bin, "dispatch"),
      `#!/usr/bin/env bash
case $1 in
  issues) printf 'EXAMPLE-7\\topen\\tOutside acceptance: the repository the edge relays to the project\\n' ;;
  read) printf 'EXAMPLE-7: Outside acceptance\\nRepository: example-owner/example-repo\\n' ;;
  *) exit 1 ;;
esac
`
    );
  }
  return bin;
}

interface StandInDispatch {
  readonly origin: string;
  seen(): string[];
  stop(): void;
}

const standInDispatchFile = fileURLToPath(
  new URL("./outside-agent-stand-in-dispatch.ts", import.meta.url)
);
const liveDispatches = new Set<number>();

export function liveStandInDispatches(): number {
  return liveDispatches.size;
}

function standInDispatch(state: string, repo: Checkout): StandInDispatch {
  const nonce = randomUUID();
  const portFile = join(state, "dispatch-port");
  const child = Bun.spawn([process.execPath, standInDispatchFile], {
    env: {
      PATH: process.env.PATH ?? "",
      OUTSIDE_STAND_IN_DISPATCH: JSON.stringify({
        nonce,
        state,
        commit: repo.built,
        fullLogin,
        fullToken,
        linkToken,
        proxyRepository,
      }),
    },
    stdin: "ignore",
    stdout: "ignore",
    stderr: "inherit",
  });
  liveDispatches.add(child.pid);
  const ready = Bun.spawnSync([
    "bash",
    "-c",
    'deadline=$((SECONDS + 10)); while [ "$SECONDS" -lt "$deadline" ]; do if [ -s "$0" ]; then p=$(cat "$0"); [ "$(curl -q -sf --max-time 1 "http://127.0.0.1:$p/_ready")" = "$1" ] && { echo "$p"; exit 0; }; fi; sleep 0.05; done; exit 1',
    portFile,
    nonce,
  ]);
  const port = ready.stdout.toString().trim();
  if (!ready.success || !/^[0-9]+$/.test(port)) {
    child.kill();
    liveDispatches.delete(child.pid);
    throw new Error(
      "the stand-in Dispatch did not answer its own nonce at the port it wrote within 10 s"
    );
  }
  const origin = `http://127.0.0.1:${port}`;
  const seenFile = join(state, "dispatch-seen");
  return {
    origin,
    seen: () =>
      existsSync(seenFile)
        ? readFileSync(seenFile, "utf8")
            .split("\n")
            .filter((line) => line !== "")
        : [],
    stop: () => {
      child.kill();
      liveDispatches.delete(child.pid);
    },
  };
}

export interface PreparedStandIn {
  readonly leg: string;
  readonly env: Record<string, string>;
  readonly dispatch: StandInDispatch;
  readonly state: string;
  readonly repo: Checkout;
}

export const legBound = "tailnetLeg" satisfies BoundName;

export async function runPreparedLeg(
  prepared: PreparedStandIn,
  cwd: string,
  from: string
): Promise<StandInRun> {
  try {
    const { code, stdout, stderr } = await runBounded({
      argv: ["bash", prepared.leg, "EXAMPLE"],
      bound: legBound,
      cwd,
      env: prepared.env,
      from,
    });
    return {
      code,
      stdout,
      stderr,
      seen: prepared.dispatch.seen(),
      state: prepared.state,
      repo: prepared.repo,
    };
  } finally {
    prepared.dispatch.stop();
  }
}

export const unlistedPerson = "outside-e2e-unlisted@example.com";
export const linkToken = "owner-made-token";

function browserStandIn(
  state: string,
  words: string,
  browser: BrowserStandIns
): { readonly run: string; readonly env: Record<string, string> } {
  writeFileSync(join(state, "browser"), "");
  writeFileSync(join(state, "full-grants.json"), fullGrantsList());
  for (const phase of ["before", "after"] as const) {
    const read = browser.self === "absent" ? undefined : browser.self?.[phase];
    writeFileSync(join(state, `self-${phase}.json`), read?.stdout ?? holderSelf());
    writeFileSync(join(state, `self-${phase}.exit`), String(read?.exit ?? 0));
  }
  const self = script(
    join(words, "holder-self.sh"),
    `#!/usr/bin/env bash
source=$(agent-secrets identity --source) || exit 2
case $source in key-dir:*) ;; *) exit 2 ;; esac
exec agent-secrets self --json
`
  );
  writeFileSync(
    join(state, "listed"),
    browser.unlistedListed === true ? `${unlistedPerson}\n` : ""
  );
  const add = script(
    join(words, "owner-add.sh"),
    `#!/usr/bin/env bash
state=${shellQuote(state)}
while IFS= read -r each; do [ "$each" != "$1" ] || exit 0; done <"$state/listed"
printf '%s\\n' "$1" >>"$state/listed"
`
  );
  const list = script(
    join(words, "owner-list.sh"),
    `#!/usr/bin/env bash\nstate=${shellQuote(state)}\ncat "$state/listed"\n`
  );
  const remove = script(
    join(words, "owner-remove.sh"),
    `#!/usr/bin/env bash
state=${shellQuote(state)}
${
  browser.removeNothing === true
    ? ""
    : `kept=''
while IFS= read -r each; do [ "$each" = "$1" ] || kept="$kept$each"$'\\n'; done <"$state/listed"
printf '%s' "$kept" >"$state/listed"`
}
: >"$state/removed"
`
  );
  const invite = script(
    join(words, "owner-invite.sh"),
    `#!/usr/bin/env bash
state=${shellQuote(state)}
${browser.invite === "browser-session" ? "echo '403 BROWSER_SESSION_REQUIRED'\nexit 1" : ""}
while IFS= read -r each; do
  if [ "$each" = "$1" ]; then
    link="https://dispatch.edge.example/enroll#${linkToken}-$RANDOM$RANDOM"
    printf '%s\\n' "$link" >>"$state/links"
    printf '%s\\n' "$link"
    exit 0
  fi
done <"$state/listed"
echo '409 PERSON_NOT_LISTED'
exit 1
`
  );
  const run = script(
    join(words, "browser-run.sh"),
    `#!/usr/bin/env bash
state=${shellQuote(state)}
out=$OUTSIDE_PUBLIC_RESULTS
worst=0
# check NAME CODE LINE: the check's output and exit (0 or 2).
check() {
  printf 'the check began\\n%s\\n' "$3" >"$out/$1.txt"
  echo "$2" >"$out/$1.code"
  [ "$2" != 2 ] || worst=2
}
check outside-edge-refusals 0 'PASS: every refusal line was refused'
check outside-path-reach 0 'PASS: every target is unreachable from this device'
check outside-edge 0 'the driver wrote its rows'
${
  browser.grantRows === "none"
    ? ""
    : `printf 'grants-list\\tthe list\\tlisted 0 grants\\t%s\\ngrants-revoke\\tthe revoke\\trefused 403 RESTRICTED_MEMBER\\t%s\\n' '${browser.grantRows?.[0] ?? "PASS"}' '${browser.grantRows?.[1] ?? "PASS"}' >"$out/outside-edge-grants.tsv"`
}
check outside-edge-grants 0 'the grants probe wrote its rows'
printf 'row\\twant\\tgot\\tverdict\\nsign-in\\tthe sign-in\\tsigned in at https://dispatch.edge.example as the invited person\\tPASS\\nprojects\\tthe projects\\t[EXAMPLE]\\tPASS\\n' >"$out/outside-edge.tsv"
printf 'limit-1-60s\\tat most 10 requests in 60 s\\tpeak 1 in 60 s from dispatch.edge.example\\tPASS\\n' >>"$out/outside-edge.tsv"
{ printf 'the workflow note\\nlive window 2026-01-01T00:00:00Z 2026-01-01T00:00:09Z\\n'; cat "$state/sweep-verdict"; } >"$out/restricted-sweep.log"
echo 0 >"$out/restricted-sweep.exit"
waited=0
while [ ! -f "$state/removed" ] && [ "$waited" -lt 300 ]; do
  sleep 0.1
  waited=$((waited + 1))
done
now=$(date -u +%s)
if [ -f "$state/removed" ]; then
  printf 'T5-cookie\\tthe cookie\\t401 at=%s\\tPASS\\nT5-passkey\\tthe passkey\\trefused at=%s: 403\\tPASS\\n' "$((now + 1))" "$((now + 2))" >"$out/outside-edge-t5.tsv"
  check outside-edge-t5 0 'the window ended'
else
  printf 'T5-cookie\\tthe cookie\\tstill 200 at the deadline\\tUNKNOWN\\nT5-passkey\\tthe passkey\\tnot tried\\tUNKNOWN\\n' >"$out/outside-edge-t5.tsv"
  check outside-edge-t5 2 'the window ended with no 401'
fi
echo completed >"$state/window"
exit "$worst"
`
  );
  return {
    run,
    env: {
      OUTSIDE_GATE: "browser",
      OUTSIDE_WORKFLOW_REPO: workflowRepository,
      OUTSIDE_WORKFLOW_INPUTS: `invite_url=${inviteUrl}`,
      ...(browser.self === "absent" ? {} : { OUTSIDE_GRANTS_SELF_COMMAND: `bash ${self}` }),
      ...(browser.ownerByCookie === true
        ? {}
        : {
            OUTSIDE_OWNER_ADD_COMMAND: `bash ${add}`,
            OUTSIDE_OWNER_LIST_COMMAND: `bash ${list}`,
            OUTSIDE_OWNER_INVITE_COMMAND: `bash ${invite}`,
            OUTSIDE_OWNER_REMOVE_COMMAND: `bash ${remove}`,
          }),
      ...(browser.unlistedListed === true ? { OUTSIDE_UNLISTED_PERSON: unlistedPerson } : {}),
      ...(browser.publicCommand === true ? { OUTSIDE_PUBLIC_COMMAND: `bash ${run}` } : {}),
    },
  };
}

function standInDirectories(
  scratch: Scratch,
  longTmpdir: boolean
): { HOME: string; TMPDIR: string } {
  const directories = legDirectories(scratch);
  if (!longTmpdir) return directories;
  const pad = Math.max(1, 120 - Buffer.byteLength(directories.TMPDIR) - 1);
  const tmp = join(directories.TMPDIR, "l".repeat(pad));
  mkdirSync(tmp);
  return { ...directories, TMPDIR: tmp };
}

export async function prepareStandIn(
  scratch: Scratch,
  blankFree: BlankFreeScratch,
  standIns: StandIns
): Promise<PreparedStandIn> {
  const brokerPort = await closedPort();
  const state = scratch("state");
  const canFail = [
    "GET /api/github/rest/repos/{owner}/{repo}/pulls/{number}",
    "GET /api/github/rest/repos/{owner}/{repo}/issues/{number}",
    "GET /api/github/rest/repos/{owner}/{repo}/commits/{sha}/check-runs",
    "GET /api/github/rest/repos/{owner}/{repo}/actions/runs?head_sha={sha}",
    "GET /api/v1/github/app-installation/{owner}/{repo}",
  ];
  writeFileSync(
    join(state, "fills"),
    [
      "restricted-sweep-fills\t4",
      "project\tPRIV",
      `origin_sha256\t${"e".repeat(64)}`,
      `routes\t${"a".repeat(64)}`,
      `deployment\t${"b".repeat(64)}`,
      `made_at\t${Math.floor(Date.now() / 1000)}`,
      `proxy_repo\t${proxyRepository}`,
      ...canFail.map((read) => `can_fail\t${read}`),
      "",
    ].join("\n")
  );
  const tab = "\t";
  const publicTsv = [
    ["row", "want", "got", "verdict"],
    ...publicRows.map((name) => [name, `the row ${name}`, `what ${name} read`, "PASS"]),
    ["revocations", "every login revoked", "the revoke command exited 0", "PASS"],
    ["verdict", "every row PASS", "as read", "PASS"],
  ]
    .map((fields) => fields.join(tab))
    .join("\n");
  writeFileSync(join(state, "public.tsv"), `${publicTsv}\n`);
  writeFileSync(
    join(state, "writer-line"),
    `write 2026-01-01T00:00:04Z 2026-01-01T00:00:05Z ${writeIds.c1} ${writeIds.m1} delivered\n`
  );
  writeFileSync(join(state, "sweep-verdict"), "PASS: every read refused\n");
  const git = await gitBinary(scratch("git"));
  const repo = checkout(scratch, git);
  const inputs = scratch("inputs");
  const words = blankFree("words");
  const leg = copyLeg(scratch, tailnetLeg, standIns.legChange);
  const legDir = leg.slice(0, leg.lastIndexOf("/"));
  script(
    join(legDir, "restricted-sweep.sh"),
    `#!/usr/bin/env bash
state=${shellQuote(state)}
[ -n "\${SWEEP_FULL_TOKEN:-}" ] || { echo 'UNKNOWN: SWEEP_FULL_TOKEN is required'; exit 2; }
case $SWEEP_MODE in
  fills)
    cat "$state/fills" >"$SWEEP_FILLS_FILE"
    ;;
  writer)
    cat "$state/writer-line"
    sleep 600 &
    child=$!
    trap 'kill "$child"; exit 0' TERM
    wait "$child"
    ;;
esac
`
  );
  mkdirSync(join(state, "deploy"), { recursive: true });
  const pins: string[] = [];
  for (const name of ["broker", "dispatch", "edge-listener"]) {
    if (standIns.browser === undefined || name !== "edge-listener") {
      writeFileSync(
        join(state, "deploy", `${name}.yaml`),
        `example:image: registry.example/${name}@sha256:0\n`
      );
    }
    pins.push(`${name} ${name}.yaml example:image`);
  }
  writeFileSync(join(inputs, "pins.txt"), `${pins.join("\n")}\n`);
  if (standIns.t3Kills === true) writeFileSync(join(state, "t3-kills"), "");
  const visibility = standIns.workflow?.visibility ?? "PRIVATE";
  if (visibility !== "") writeFileSync(join(state, "visibility"), `${visibility}\n`);
  writeFileSync(join(state, "view-exit"), `${standIns.workflow?.viewExit ?? 0}\n`);
  const publicLegCommand = script(
    join(words, "public.sh"),
    `#!/usr/bin/env bash
state=${shellQuote(state)}
: >"$state/approved-$OUTSIDE_TAILNET_USER_CODE"
out=$OUTSIDE_PUBLIC_RESULTS
cp "$state/public.tsv" "$out/outside-agent-public.tsv"
printf 'revoke-cred-%s\\trevoked\\tstatus 200\\tPASS\\n' "$(printf '%s' "$OUTSIDE_TAILNET_USER_CODE" | tr 'A-Z' 'a-z')" >>"$out/outside-edge-revocations.tsv"
: >"$state/revoked"
{ printf 'the workflow note\\nlive window 2026-01-01T00:00:00Z 2026-01-01T00:00:09Z\\n'; cat "$state/sweep-verdict"; } >"$out/restricted-sweep.log"
echo 0 >"$out/restricted-sweep.exit"
exit 0
`
  );
  const browserRun =
    standIns.browser === undefined ? undefined : browserStandIn(state, words, standIns.browser);
  const revision = script(join(words, "revision.sh"), `#!/bin/sh\necho ${repo.built}\n`);
  writeFileSync(join(inputs, "cookie"), "session=full\n");
  writeFileSync(join(inputs, "token"), `${fullToken}\n`);
  const dispatch = standInDispatch(state, repo);
  try {
    if (standIns.failAfterDispatch === true) {
      throw new Error("a step after the stand-in Dispatch started failed, as the row asks");
    }
    const env: Record<string, string> = {
      PATH: standInPath(
        scratch,
        state,
        browserRun?.run ?? publicLegCommand,
        git,
        browserRun !== undefined
      ),
      ...standInDirectories(scratch, standIns.longTmpdir === true),
      BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
      OUTSIDE_ALLOW_HTTP: "1",
      OUTSIDE_PINS: join(inputs, "pins.txt"),
      OUTSIDE_PINS_REPO: deployRepository,
      OUTSIDE_IMAGE_REVISION_COMMAND: `sh ${revision}`,
      OUTSIDE_LEGION_CHECKOUT: repo.dir,
      OUTSIDE_ENROLL_REFUSAL_COMMIT: repo.held,
      OUTSIDE_DISPATCH_COMMITS: repo.held,
      OUTSIDE_TAILNET_BROKER_URL: `http://127.0.0.1:${brokerPort}`,
      OUTSIDE_TAILNET_DISPATCH_URL: dispatch.origin,
      ...(standIns.cookie === "absent" ? {} : { OUTSIDE_FULL_COOKIE_FILE: join(inputs, "cookie") }),
      OUTSIDE_PERSON: "outside-e2e@example.com",
      OUTSIDE_CANARY: "EXAMPLE_CANARY",
      OUTSIDE_REPOSITORY: "example-owner/example-repo",
      OUTSIDE_SWEEP_PROJECT: "PRIV",
      OUTSIDE_SWEEP_FULL_TOKEN_FILE: join(inputs, "token"),
      OUTSIDE_SWEEP_CONVERSATION_FILE: "example-session/example-slug",
      OUTSIDE_SWEEP_WRITE_ISSUE: "PRIV-1",
      ...(standIns.workflow === undefined
        ? { OUTSIDE_PUBLIC_COMMAND: `bash ${publicLegCommand}` }
        : {
            OUTSIDE_WORKFLOW_REPO: workflowRepository,
            OUTSIDE_WORKFLOW_INPUTS: standIns.workflow.inputs ?? `invite_url=${inviteUrl}`,
          }),
    };
    if (browserRun !== undefined) {
      for (const name of [
        "OUTSIDE_TAILNET_BROKER_URL",
        "OUTSIDE_CANARY",
        "OUTSIDE_PUBLIC_COMMAND",
      ]) {
        delete env[name];
      }
      Object.assign(env, browserRun.env);
    }
    return { leg, env, dispatch, state, repo };
  } catch (error) {
    dispatch.stop();
    throw error;
  }
}

export const passingControls: StandIns = {};
