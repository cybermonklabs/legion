/** The stand-ins `outside-agent-acceptance.test.ts` runs the tailnet leg against: a git checkout
 *  whose commits the pins name, a deployment repository and a workflow behind a stand-in `gh`, an
 *  `agent-secrets` and an `agent-secrets-helper` that act as the broker would, a Dispatch that
 *  names its serving build and answers the full member's browser session, a read sweep and a public
 *  leg. `prepareStandIn` makes one run ready; it starts no leg. `runPreparedLeg` runs it, a
 *  bounded child under `legBound`, which is the one place a leg run's bound is named, through
 *  `runBounded` of `bounds.ts`; each row that waits for a leg takes its guard from `rowGuard` of
 *  the same file. Each helper that makes a directory takes the test file's own `scratch`, whose
 *  directories that file's hooks remove, and `prepareStandIn` its `blankFree` too, for the
 *  scripts the leg names in a command line it splits on blanks. */

import { randomUUID } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { shellQuote } from "@legion/envoy-client/shell-quote";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";
import { type BoundName, runBounded } from "./bounds";
import { closedPort } from "./host-fixtures";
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

/* The tailnet leg against stand-ins of what it drives, so the rows it judges by its own controls
 * can be read PASS, FAIL and UNKNOWN: a git checkout whose commits the pins name; a deployment
 * repository the pins are read from through a stand-in `gh`; an `agent-secrets` and an
 * `agent-secrets-helper` that act as a broker holding the enrollment refusal would; a Dispatch
 * that names its serving build and answers the full member's browser session, as the private
 * origin does; a read sweep beside the leg; and a public leg that approves the scratch login and
 * writes the TSV and artifacts the workflow would. No listener is named but in the runs of a T5
 * window, so the peer starts in no other run. */

const memberRefusal = "403 RESTRICTED_MEMBER_ENROLLS_NOTHING: a restricted member enrolls nothing";
export const fullLogin = "full@example.com";
export const proxyRepository = "example-owner/private-repo";
const deployRepository = "example-owner/example-deploy";
export const workflowRepository = "example-owner/example-workflows";
/** The inputs `outside-edge-e2e.yaml` declares under `workflow_dispatch`, in the deployment
 *  repository at 0b57ecd8ba, with the browser gate's three, `routed_controls`,
 *  `sweep_member_issue` and `grants_probe_id`, which that repository's pull requests for the
 *  browser gate add; GitHub refuses a dispatch carrying any other with a 422. */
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
/** The full member's personal token the stand-in Dispatch takes (inputs/token). */
const fullToken = "example-token";
/** Represents the existing service-holder grant: no approver and no operator. It never appears on
 *  the full member's person-facing list; only the holder self adapter can discover it. */
export const serviceGrant = "5f0c3a9b-1d2e-4f3a-8b4c-6d7e8f9a0b1c";
export const serviceEnrollment = "6a2d4f8b-1c3e-4a5d-9b7f-0e2c4a6d8b1f";

/** The real selfResponse/requests.Grant shape, with explicit nulls and no list-only fields. */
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
/** The ids of the stand-in writer's comment and direct message, in Dispatch's lowercase
 *  8-4-4-4-12 form. */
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
  /** Whether OUTSIDE_FULL_COOKIE_FILE is given. */
  readonly cookie?: "given" | "absent";
  /** A change made to the copy of the leg, as a plant of its own text. */
  readonly legChange?: (text: string) => string;
  /** A scripted peer that sees T5's window open, a public leg that ends on removal or after
   *  `holdSeconds` (default 30), and a T5-agent row that last traded `lastAnsweredAfter` seconds
   *  after the leg started. */
  readonly window?: { readonly lastAnsweredAfter: number; readonly holdSeconds?: number };
  /** How the public leg starts: the local command (default), or the workflow through `gh`, its
   *  other inputs those `OUTSIDE_WORKFLOW_INPUTS` holds (default the invite link alone), its
   *  repository's visibility as `gh repo view` reads it (default PRIVATE; INTERNAL and PUBLIC as
   *  GitHub names them; empty, unreadable), and that view's exit status (default 0). */
  readonly workflow?: {
    readonly inputs?: string;
    readonly visibility?: string;
    readonly viewExit?: number;
  };
  /** T3's register sends the leg a TERM, as an operator's Ctrl-C or a killed job would, after the
   *  full member's helper was approved. */
  readonly t3Kills?: boolean;
  /** The preparation throws once its stand-in Dispatch runs, as a failed step after it would. */
  readonly failAfterDispatch?: boolean;
  /** The leg's TMPDIR is a directory whose path is 120 bytes or more, as a dev box's on a data
   *  disk can be: no unix socket path under a directory made there fits the 107 bytes a socket
   *  path holds on Linux. */
  readonly longTmpdir?: boolean;
  /** The browser gate (OUTSIDE_GATE=browser): the workflow through `gh`, whose run writes the
   *  browser checks' artifacts and runs its step `The delisting window`, the owner commands, which
   *  keep the access list in the state, and a `dispatch` that finds the scratch project's issue.
   *  Each field plants one fault; with none, every row passes. */
  readonly browser?: BrowserStandIns;
}

interface BrowserStandIns {
  /** What the owner's invite answers: a link for an address on the list and 409
   *  PERSON_NOT_LISTED for any other (default), or 403 BROWSER_SESSION_REQUIRED for every address,
   *  as Dispatch answers a token that is no owner's browser session. */
  readonly invite?: "listed" | "browser-session";
  /** OUTSIDE_UNLISTED_PERSON names an address the list already holds, so the owner's invite makes
   *  it a link. */
  readonly unlistedListed?: boolean;
  /** The owner's remove command exits 0 and takes nobody off the list. */
  readonly removeNothing?: boolean;
  readonly publicCommand?: boolean;
  readonly ownerByCookie?: boolean;
  /** The same existing holder is read on both sides of the workflow; each response can fail or
   *  print arbitrary evidence. "absent" leaves OUTSIDE_GRANTS_SELF_COMMAND unset. */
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
  /** The commit every image is built from, a child of `held`. */
  readonly built: string;
}

/** Runs `git`, the git binary itself (`gitBinary`), in `dir` with a home of the checkout's own. */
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

/** A PATH of the text tools, the few more the stand-in run reads with, the git binary itself
 *  (`git`, from `gitBinary`, so no wrapper a machine puts first on PATH answers for it), and the
 *  stand-ins of `agent-secrets`, `agent-secrets-helper` and `gh`, which keep their state in
 *  `state`, and for the browser gate of `dispatch`. The `gh` stand-in runs `publicCommand` as the
 *  workflow's run. */
function standInPath(
  scratch: Scratch,
  state: string,
  publicCommand: string,
  git: string,
  browser: boolean
): string {
  const bin = textToolPath(scratch, ["base64", "sh", "printenv", "cp", "bun"]);
  symlinkSync(git, join(bin, "git"));
  // The helper's one duty here is its socket, which the leg waits for; Bun makes it. Bun binds a
  // path past the 107 bytes a socket path holds on Linux (103 on macOS), and agent-secrets-helper,
  // a Go program, does not (docs/testing/unix-sockets-in-go-tests.md), so the stand-in refuses one
  // as Go does.
  script(
    join(bin, "agent-secrets-helper"),
    `#!/usr/bin/env bash\nexec ${shellQuote(process.execPath)} -e 'const path = process.env.AGENT_SECRETS_HELPER_SOCK; if (Buffer.byteLength(path) > (process.platform === "linux" ? 107 : 103)) { console.error(\`listen unix \${path}: bind: invalid argument\`); process.exit(1); } Bun.listen({ unix: path, socket: { data() {} } });'\n`
  );
  // `gh api repos/<repo>/contents/<path>?ref=main --jq .content` reads the deployment
  // repository's main: the file under state/deploy, base64. `gh workflow run` keeps its words in
  // state/workflow-args and its stdin in state/workflow-inputs.json, refuses an input the
  // workflow does not declare as GitHub does (422), and otherwise starts the public command as the
  // run, with the code the inputs carry; `gh run view`, `watch` and `download` read that run. `gh
  // repo view` prints the visibility state/visibility holds, or nothing where there is none. A
  // browser gate's run (state/browser) starts its step `The delisting window` at once, kept in
  // state/window; `gh run view --json status,jobs` prints `<run status> <that step's status>`, as
  // the leg's jq asks, and counts each read in state/window-reads.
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
  // A session of the box's own (no operator file) or of the full member's helper is enrolled and
  // granted the canary; the test person's scratch helper's session and request are refused with
  // the member-kind refusal. A machine login completes once the stand-in Dispatch or the public
  // leg marks its code approved.
  // Each call's words go to state/agent-secrets-calls.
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
  // The browser gate's `dispatch`: the scratch project's issue the issue row finds, by the title
  // the leg gives it, which names the repository the row reads; any other command fails.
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
  /** Each request it answered so far, `METHOD path`. */
  seen(): string[];
  stop(): void;
}

const standInDispatchFile = fileURLToPath(
  new URL("./outside-agent-stand-in-dispatch.ts", import.meta.url)
);
const liveDispatches = new Set<number>();

/** How many stand-in Dispatches run now: none once every run's preparation and run have ended,
 *  however they ended. */
export function liveStandInDispatches(): number {
  return liveDispatches.size;
}

/** The stand-in Dispatch (`outside-agent-stand-in-dispatch.ts`) as a process of its own, its
 *  /healthz naming the pinned build: no event loop of a test worker holds its answers.
 *  The child binds a port of the
 *  kernel's choosing and writes it to `<state>/dispatch-port`, so no port chosen here and closed
 *  can be taken by another process before the child binds it; and it answers `/_ready` with a
 *  nonce made here, so another run's stand-in on that port can never pass for this one. It
 *  answers before this returns. */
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
  // Its readiness, read as the rest of the preparation is, before any leg starts: the port the
  // child bound, answering this nonce at /_ready, read for at most 10 s by the clock, plus the 1 s
  // of the last read, so a port that takes connections and never answers holds it 11 s at most.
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

/** A copy of the tailnet leg ready to run against the stand-ins, with a stand-in read sweep beside
 *  it and a public leg that approves the scratch login and writes what the workflow's would. Every
 *  step that waits (the checkout's git, the files, the links, the stand-in Dispatch's start) is
 *  here, before any leg starts. */
export interface PreparedStandIn {
  readonly leg: string;
  readonly env: Record<string, string>;
  readonly dispatch: StandInDispatch;
  readonly state: string;
  readonly repo: Checkout;
}

/** The probe the leg runs as its scripted peer in a run of a T5 window: ready at once, and then it
 *  sees the window open. */
const standInPeerProbe = `
const [command] = Bun.argv.slice(2);
if (command === "peer") {
  process.stdout.write(JSON.stringify({ ready: true }) + "\\n");
  process.stdout.write("outside-e2e t5-open example at 1\\n");
  await Bun.sleep(600000);
} else {
  process.stdout.write(JSON.stringify({ unknown: "the stand-in probe has no " + command }) + "\\n");
}
`;

/** The bound of one leg run against these stand-ins: `tailnetLeg`, whose reading `bounds.ts`
 *  holds. A leg starts a few hundred processes one after another, so it is no `short` child, which
 *  starts nothing. A row states its guard from this name and `runPreparedLeg` stops a leg at it,
 *  so the two cannot differ. */
export const legBound = "tailnetLeg" satisfies BoundName;

/** The prepared leg's one run, `bash <leg> EXAMPLE` in `cwd`, a bounded child under `legBound`
 *  whose cost line names `from`, the test file. Its stand-in Dispatch stops when it ends. */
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

/** The address row unlisted asks a link for where `BrowserStandIns.unlistedListed` puts it on the
 *  list; otherwise the leg makes its own address, which no list names. */
export const unlistedPerson = "outside-e2e-unlisted@example.com";
/** The text every link the stand-in owner's invite makes holds, which no output of the leg may. */
export const linkToken = "owner-made-token";

/** The browser gate's stand-ins: the owner commands, which keep the access list in state/listed and
 *  each link they made in state/links, and the workflow's run. The run writes the browser checks'
 *  artifacts (each `.txt` and `.code`, the driver's outside-edge.tsv and the sweep's two files),
 *  then waits up to 30 s for the owner's removal (state/removed), writes outside-edge-t5.tsv with
 *  T5-cookie's and T5-passkey's `at=` one and two seconds after it, and ends the step. It exits
 *  with the worst exit it recorded. Returns the run's script and the leg's environment beside it.
 *  Each script sets `state` once, quoted for its shell, and sits in `words`, a directory whose path
 *  holds no whitespace: the leg splits each `OUTSIDE_*_COMMAND` that names one on blanks, by
 *  design (OUTSIDE_GRANTS_SELF_COMMAND, the four OUTSIDE_OWNER_*_COMMAND and
 *  OUTSIDE_PUBLIC_COMMAND). */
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
      // A link here is left out: the browser gate's link is the owner invite's.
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

/** The leg's HOME and TMPDIR (`legDirectories`); with `longTmpdir`, its TMPDIR is a directory made
 *  below that one whose path is 120 bytes or more. */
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

/** One run's stand-ins, ready. `blankFree` makes the directory of every script the leg names in a
 *  command line it splits on blanks, by design: OUTSIDE_PUBLIC_COMMAND's,
 *  OUTSIDE_IMAGE_REVISION_COMMAND's and the browser gate's (`browserStandIn`). The files the leg
 *  reads by path alone (the pins, the cookie and the token) stay in `scratch`, whose path may hold
 *  a blank; each pins line names a file of the deployment repository, never a path. */
export async function prepareStandIn(
  scratch: Scratch,
  blankFree: BlankFreeScratch,
  standIns: StandIns
): Promise<PreparedStandIn> {
  // The ports the broker and the listener are named at: refused, each held bound and never
  // listening by this process (`closedPort`), so no other program can bind the number and answer.
  const brokerPort = await closedPort();
  const listenerPort = await closedPort();
  const state = scratch("state");
  // The fills the sweep's fills mode writes, version 4: the project, the SHA-256 of the origin they
  // were made at, of the routes.txt and of the deployment they were made from and at, when, the
  // repository, and a `can_fail` line for each proxy read.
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
  // The writer's line and the runner's last line, as files, since a sweep's own words may hold a
  // quote no shell string may.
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
  if (standIns.window !== undefined) {
    writeFileSync(join(legDir, "outside-agent-probe.ts"), standInPeerProbe);
  }
  // The writer is stopped by the leg when the public leg ends: on a TERM it
  // ends. A writer the leg failed to stop is killed later by the bounded child's own stop, with
  // a SIGKILL. Fills mode and the writer need the full member's token.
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
  // The pins at the deployment repository's main (state/deploy). The browser gate's edge-listener
  // line names a file the repository lacks: that gate reads no edge listener's pin.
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
  // T5-agent's line of public.sh below, in a run of a T5 window.
  const lastAnswered =
    standIns.window === undefined
      ? ""
      : `printf 'T5-agent\\tthe agent part\\tno trade refused; last_answered_at=%s refused_at=none\\tUNKNOWN\\n' "$(( $(date -u +%s) + ${standIns.window.lastAnsweredAfter} ))" >>"$out/outside-agent-public.tsv"`;
  const publicLegCommand = script(
    join(words, "public.sh"),
    `#!/usr/bin/env bash
state=${shellQuote(state)}
: >"$state/approved-$OUTSIDE_TAILNET_USER_CODE"
out=$OUTSIDE_PUBLIC_RESULTS
cp "$state/public.tsv" "$out/outside-agent-public.tsv"
${lastAnswered}
printf 'revoke-cred-%s\\trevoked\\tstatus 200\\tPASS\\n' "$(printf '%s' "$OUTSIDE_TAILNET_USER_CODE" | tr 'A-Z' 'a-z')" >>"$out/outside-edge-revocations.tsv"
: >"$state/revoked"
{ printf 'the workflow note\\nlive window 2026-01-01T00:00:00Z 2026-01-01T00:00:09Z\\n'; cat "$state/sweep-verdict"; } >"$out/restricted-sweep.log"
echo 0 >"$out/restricted-sweep.exit"
${
  standIns.window === undefined
    ? ""
    : `# The stand-in keeps the window open until the owner removes the person or this bound.
hold_seconds=${standIns.window.holdSeconds ?? 30}
closes=$((SECONDS + hold_seconds))
while [ ! -f "$state/removed" ] && [ "$SECONDS" -lt "$closes" ]; do sleep 0.05; done
[ -f "$state/removed" ] || echo "the stand-in public leg: no removal within $hold_seconds s of its window" >&2`
}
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
    const remove = script(
      join(inputs, "remove.sh"),
      `#!/bin/sh\nexec curl -q -sS -X POST '${dispatch.origin}/_remove' -o /dev/null\n`
    );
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
      ...(standIns.window === undefined
        ? {}
        : {
            OUTSIDE_PEER: "probe",
            OUTSIDE_LISTENER_URL: `http://127.0.0.1:${listenerPort}`,
            OUTSIDE_OWNER_REMOVE_COMMAND: `sh ${remove}`,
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
    // A step after the stand-in Dispatch started threw: stop it, so no process outlives the row.
    dispatch.stop();
    throw error;
  }
}

export const passingControls: StandIns = {};
