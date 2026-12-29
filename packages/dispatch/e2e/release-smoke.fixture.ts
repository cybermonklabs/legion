import { beforeAll } from "bun:test";
import { createHash } from "node:crypto";
import {
  appendFileSync,
  chmodSync,
  copyFileSync,
  cpSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { withoutReadCredentials } from "./acceptance/production-read-receipt";

const repository = join(import.meta.dir, "../../..");
// The cap a child of a row gets. A child's own work measured 5-15 s at a 1-minute load of 4-11 on
// this 4-CPU quota and grew past 15 s above that, so a 15 s cap read a loaded machine as a hung
// child. 45 s is three times the measured p90 and above every child seen to finish, and still ends
// a child that has stopped making progress.
const shortChildSeconds = 45;
// A child whose row sleeps carries that delay on top of the same work, so it gets its own cap.
const delayedChildSeconds = 48;
// The work of a row outside its children: the directory and stand-ins the fixture writes for each
// run and the result files it reads back, measured at up to 7 s under load.
const rowSlackSeconds = 15;
export type SmokeChild = "short" | "delayed";
export const rowLimit = (...children: readonly SmokeChild[]) => {
  const seconds = children.reduce(
    (total, child) => total + (child === "delayed" ? delayedChildSeconds : shortChildSeconds),
    0
  );
  return (seconds + rowSlackSeconds) * 1_000;
};

async function runSmokeChild(
  argv: string[],
  cwd: string,
  env: Record<string, string | undefined>,
  seconds: number
) {
  const child = Bun.spawn(["timeout", "--kill-after=5s", `${seconds}s`, ...argv], {
    cwd,
    env: withoutReadCredentials(env),
    stdout: "pipe",
    stderr: "pipe",
  });
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  if (code === 124 || code === 137) throw new Error(`release smoke did not end: ${stderr}`);
  return { code, stdout, stderr };
}

export const tag = "legion-envoy-v1.2.3";
export const image = "ghcr.io/example/legion/envoy";
export const versionReference = `${image}:1.2.3`;
export const tagDigest = `sha256:${"a".repeat(64)}`;
export const otherDigest = `sha256:${"b".repeat(64)}`;
export const otherCommit = "1".repeat(40);
export const tagInstance = "11111111-1111-4111-8111-111111111111";
export const earlierInstance = "22222222-2222-4222-8222-222222222222";
export const replacementInstance = "33333333-3333-4333-8333-333333333333";
export const tagWithoutManifest = "legion-envoy-v9.9.8";

const earlierFixture = join(import.meta.dir, "fixtures/schema-admission/legion-envoy-v44.1.0");
export const manifest = "pmdoc/schema/blocks.json";
export const sourceManifest = `packages/envoy/internal/dispatch/${manifest}`;

type FixtureProcess = {
  readonly instance: string;
  readonly commit: string;
  readonly schema_version: number;
  readonly schema_creatable: number;
};
export type FixtureFleet = [FixtureProcess, FixtureProcess];

export function psqlRows(live: readonly FixtureProcess[]): string {
  return live
    .map(({ instance, commit, schema_version, schema_creatable }) =>
      [instance, commit, schema_version, schema_creatable].join("|")
    )
    .join("\n");
}

const sleepBinary = Bun.which("sleep");

function serverBinary(path: string, marker: string): void {
  copyFileSync(sleepBinary as string, path);
  // The copied tool may have a read-only mode.
  chmodSync(path, 0o755);
  appendFileSync(path, `\n${marker}\n`);
}

function webDist(path: string, name: string, entryAsset?: string): void {
  mkdirSync(join(path, "assets"), { recursive: true });
  writeFileSync(
    join(path, "index.html"),
    `<!doctype html><script type="module" crossorigin src="/assets/index-${name}.js"></script>\n`
  );
  const entry = join(path, "assets", `index-${name}.js`);
  if (entryAsset === undefined) writeFileSync(entry, `console.log("${name}");\n`);
  else copyFileSync(entryAsset, entry);
}

// The smoke hands each child only the variables its call names, so a stand-in reads its own inputs
// from the stub.env beside it, which smoke() writes for each run, and does not export them.
const standIns: Record<string, string> = {
  crane: `#!/bin/bash
set -u
. "\${0%/*}/stub.env" || exit 65
digest=\${2##*@}
case $1 in
  digest)
    answer=$(awk -F '\\t' -v reference="$2" '$1 == reference { print $2 }' "$STUB_TAGS")
    case $answer in
      "") echo "GET https://ghcr.io/v2/: MANIFEST_UNKNOWN: manifest unknown" >&2; exit 1 ;;
      down) echo "GET https://ghcr.io/v2/: dial tcp: connection refused" >&2; exit 1 ;;
      *) echo "$answer" ;;
    esac ;;
  config) printf '{"config":{"Labels":{"org.opencontainers.image.revision":"%s"}}}\\n' "$(cat "$STUB_REGISTRY/\${digest#sha256:}/commit")" ;;
  export) cat "$STUB_REGISTRY/\${digest#sha256:}/image.tar" ;;
  *) echo "stand-in crane: $*" >&2; exit 64 ;;
esac
`,
  bun: `#!/bin/bash
set -u
. "\${0%/*}/stub.env" || exit 65
case "\${1:-} \${2:-}" in
  "run build:contracts")
    env >> "$STUB_DIR/contracts-env"
    echo build >> "$STUB_DIR/contracts"
    exit "\${STUB_CONTRACTS_STATUS:-0}" ;;
  "e2e/acceptance/release-smoke-check-pair.ts ")
    env >> "$STUB_DIR/child-env"
    exec "$STUB_REAL_BUN" "$@" ;;
  "e2e/harness-up.ts ") ;;
  *) echo "stand-in bun: $*" >&2; exit 64 ;;
esac
env > "$STUB_DIR/harness-env"
stack=$(mktemp -d)
children=()
stop() { kill "\${children[@]}" 2>/dev/null; wait 2>/dev/null; rm -rf "$stack"; exit 0; }
give_up() { echo "stand-in bun: $1" >&2; kill "\${children[@]}" 2>/dev/null; rm -rf "$stack"; exit 1; }
trap stop TERM INT
# Each stand-in server binds port 0 and the port is read from what it prints, so no other program
# can take a port found free first.
serve() {
  local name=$1 binary=$2 web=$3 root commit log listener_output listening
  local binary_of=STUB_\${name}_BINARY web_of=STUB_\${name}_WEB commit_of=STUB_\${name}_COMMIT
  local instance_of=STUB_\${name}_INSTANCE
  web=\${!web_of:-$web}
  commit=\${!commit_of:-$(tr -d '\\n' < "$(dirname "$binary")/COMMIT")}
  root=$(mktemp -d "$stack/root.XXXXXX")
  cp -R "$web/." "$root/"
  printf '{"ok":true,"commit":"%s"}' "$commit" > "$root/healthz"
  log="$root.server"
  exec {listener_output}< <(exec python3 -u -m http.server 0 --bind 127.0.0.1 --directory "$root" 2>"$log")
  children+=($!)
  if ! IFS= read -r -t 10 -u "$listener_output" listening || [[ ! $listening =~ port\\ ([0-9]+) ]]; then
    give_up "the stand-in server of $name named no port within 10 s: $(< "$log")"
  fi
  port=\${BASH_REMATCH[1]}
  exec {listener_output}<&-
  (
    export DISPATCH_PORT="$port" DISPATCH_WEB_DIST="$web"
    if [ -n "\${DISPATCH_E2E_RELEASE_LOG_DIR:-}" ]; then
      export DISPATCH_E2E_RELEASE_LOG="$DISPATCH_E2E_RELEASE_LOG_DIR/$BASHPID.log"
      printf 'level=INFO msg="dispatch: registered this server process" instance=%s\\n' \\
        "\${!instance_of}" > "$DISPATCH_E2E_RELEASE_LOG"
    fi
    exec "\${!binary_of:-$binary}" 600
  ) &
  children+=($!)
  curl -fsS --max-time 10 -o /dev/null "http://127.0.0.1:$port/healthz" 2>/dev/null ||
    give_up "the stand-in server of $name did not answer /healthz within 10 s"
}
if [ "\${DISPATCH_E2E_PROCESSES:-1}" = 2 ]; then
  serve B "$DISPATCH_E2E_BINARY_B" "\${DISPATCH_E2E_WEB_DIST_B:-$DISPATCH_E2E_WEB_DIST}"
  b=$port
  serve A "$DISPATCH_E2E_SERVER_BIN" "$DISPATCH_E2E_WEB_DIST"
  echo "export DISPATCH_E2E_PORT=$port DISPATCH_E2E_PORT_A=$port DISPATCH_E2E_PORT_B=$b"
else
  serve A "$DISPATCH_E2E_SERVER_BIN" "$DISPATCH_E2E_WEB_DIST"
  echo "export DISPATCH_E2E_PORT=$port"
fi
if [ -n "\${STUB_BUILD_B_CHANGE:-}" ]; then
  selected="\${DISPATCH_E2E_RELEASE_LOG_DIR%/*}/build-b.json"
  case "$STUB_BUILD_B_CHANGE" in
    wrong) jq '.page_commit = "1111111111111111111111111111111111111111"' "$selected" > "$selected.changed" &&
      mv -- "$selected.changed" "$selected" || exit 65 ;;
    missing) rm -- "$selected" || exit 65 ;;
  esac
fi
echo 'export DATABASE_URL=postgresql://smoke@127.0.0.1/smoke'
echo 'export DISPATCH_TOKEN=fixture-harness-token'
echo 'export DISPATCH_E2E_REUSE_SERVERS=1'
wait
`,
  bunx: `#!/bin/bash
set -u
. "\${0%/*}/stub.env" || exit 65
[ "\${1:-} \${2:-}" = "playwright test" ] || { echo "stand-in bunx: $*" >&2; exit 64; }
env >> "$STUB_DIR/child-env"
precondition=false
case " $* " in
  *" e2e/acceptance/release-smoke-precondition.spec.ts "*)
    precondition=true
    status=$STUB_PRECONDITION
    printf '%s\\t%s\\t%s\\t%s\\t%s\\t%s\\n' "$RELEASE_SMOKE_EARLIER_WEB" \\
      "\${RELEASE_SMOKE_EARLIER_DIR:-}" "\${RELEASE_SMOKE_TAG_COMMIT:-}" \\
      "\${RELEASE_SMOKE_TAG_INSTANCE:-}" "\${RELEASE_SMOKE_EARLIER_INSTANCE:-}" \\
      "\${RELEASE_SMOKE_EARLIER_MANIFEST_SHA256:-}" >> "$STUB_DIR/preconditions"
    manifest_receipt=precondition-manifest ;;
  *)
    status=$STUB_ROW
    printf '%s\\n' "$*" >> "$STUB_DIR/rows"
    manifest_receipt=row-manifest
    [ "$STUB_ROW_DELAY" = 0 ] || sleep "$STUB_ROW_DELAY"
    # A damaged result file: every result written before this row's run is overwritten.
    if [ -n "\${STUB_DAMAGE:-}" ]; then
      for written in "$(dirname "$PLAYWRIGHT_JSON_OUTPUT_NAME")"/rows.d/*; do
        [ -f "$written" ] && echo '"damaged"' > "$written"
      done
    fi ;;
esac
if [ -n "\${RELEASE_SMOKE_TAG_MANIFEST:-}" ]; then
  printf '%s\\n' "$RELEASE_SMOKE_TAG_MANIFEST" > "$STUB_DIR/$manifest_receipt-path"
  cp -- "$RELEASE_SMOKE_TAG_MANIFEST" "$STUB_DIR/$manifest_receipt" || exit 65
fi
case "$status" in
  expected) result=passed ;;
  skipped) result=skipped ;;
  unexpected | none) result=failed ;;
  *) echo "stand-in bunx: no report shape for the status $status" >&2; exit 64 ;;
esac
jq -n --arg status "$status" --arg result "$result" --argjson schema_pairs "$STUB_SCHEMA_PAIRS" \\
  --argjson precondition "$precondition" --argjson omit_page "$STUB_OMIT_PAGE" \\
  --arg row_title "$STUB_ROW_TITLE" --argjson row_annotations "$STUB_ROW_ANNOTATIONS" '
  def spec($title; $status; $result; $annotations; $errors):
    {title: $title, tests: [{status: $status, expectedStatus: "passed", annotations: $annotations,
      results: [{status: $result, annotations: $annotations, errors: $errors}]}]};
  ({unexpected: [{message:
      (if $precondition then "Dispatch B\\u0027s page is read-only" else "the row failed" end)}],
    expected: [], skipped: [], none: []}
    | if has($status) then .[$status]
      else error("stand-in bunx: no errors for the status " + $status) end) as $errors
  | {suites: [{title: "spec", specs:
      (if $status == "none" then []
       elif $precondition then
         (if $omit_page then []
          else [spec("the page of Dispatch B is the earlier build\\u0027s, and sends no capability";
            "expected"; "passed"; []; [])] end)
         + (if ($schema_pairs | length) == 0 then []
            else [spec("the processes and page of Dispatch B have a readable schema pair"; $status; $result;
              [$schema_pairs[] | {type: "schema-pair", description: .}]; $errors)] end)
       else [spec($row_title; $status; $result; $row_annotations; $errors)] end)}], errors: []}
' > "$PLAYWRIGHT_JSON_OUTPUT_NAME" || exit 1
if $precondition; then
  printf '%s\\n' "$STUB_FRESH_LIVE" > "$STUB_DIR/fresh-live"
fi
[ "$status" = expected ] || [ "$status" = skipped ]
`,
  psql: `#!/bin/bash
set -u
. "\${0%/*}/stub.env" || exit 65
[ "$1" = postgresql://smoke@127.0.0.1/smoke ] || exit 65
case "\${!#}" in
  *"select instance, commit, schema_version, schema_creatable"*"from server_processes"*) ;;
  *) echo "stand-in psql: expected the live fleet read" >&2; exit 65 ;;
esac
echo read >> "$STUB_DIR/fleet-reads"
cat -- "$STUB_DIR/fresh-live"
`,
};

interface Readings {
  readonly exe_sha256: string;
  readonly entry_chunk: string;
  readonly [reading: string]: string;
}

interface SmokeRecord {
  readonly tag: string;
  readonly rows_commit: string;
  readonly rows_dirty: boolean | string;
  readonly digest_wanted: string;
  readonly digest_wanted_from: string;
  readonly version_tag_digest: string;
  readonly commit_tag_digest: string;
  readonly digest_served: string;
  readonly served: Readings | null;
  readonly image_files: Readings | null;
  readonly earlier_commit: string | null;
  readonly earlier_served: Readings | null;
  readonly earlier_detail: string | null;
  readonly earlier_files: Readings | null;
  readonly build_b: {
    readonly server_commit: string;
    readonly server_exe_sha256: string;
    readonly page_commit: string;
  } | null;
  readonly rows: readonly {
    readonly row: string;
    readonly result: string;
    readonly detail: string;
    readonly schema_pair: unknown;
    readonly socket_schema?: readonly unknown[];
  }[];
  readonly result: string;
}

interface StandInServer {
  readonly binary?: string;
  readonly web?: string;
  readonly commit?: string;
}

interface Stub {
  readonly row?: string;
  readonly rowTitle?: string;
  readonly rowAnnotations?: readonly { type: string; description: string }[];
  readonly rowDelay?: number;
  readonly precondition?: string;
  readonly schemaPairs?: readonly string[];
  readonly omitPagePrecondition?: boolean;
  readonly freshLive?: string;
  readonly inheritedTagManifest?: string;
  readonly tags?: Readonly<Record<string, string>>;
  readonly buildBChange?: "wrong" | "missing";
  readonly a?: StandInServer;
  readonly b?: StandInServer;
  readonly contracts?: number;
  readonly damage?: boolean;
  /** Variables the smoke itself inherits, beside the ones every run gets. */
  readonly inherited?: Readonly<Record<string, string>>;
}

interface Smoke {
  readonly code: number | null;
  readonly record: SmokeRecord | undefined;
  readonly stdout: string;
  readonly stderr: string;
  readonly rowsRun: readonly string[];
  readonly preconditions: readonly string[];
  readonly contractBuilds: number;
  readonly fleetReads: number;
  readonly preconditionManifest: { readonly path: string; readonly text: string } | undefined;
  readonly rowManifest: { readonly path: string; readonly text: string } | undefined;
  readonly harness: Readonly<Record<string, string>> | undefined;
  /** The environment of each Playwright run and pair recheck, one `env` listing after another. */
  readonly childEnv: readonly string[];
  /** The environment of the contracts build, which inherits the smoke's own. */
  readonly contractsEnv: readonly string[];
}

function serverEnvironment(name: "A" | "B", server: StandInServer | undefined) {
  return Object.fromEntries(
    Object.entries(server ?? {}).map(([what, value]) => [
      `STUB_${name}_${what.toUpperCase()}`,
      value,
    ])
  );
}

function shellAssignments(values: Readonly<Record<string, string | undefined>>): string {
  return Object.entries(values)
    .filter((entry): entry is [string, string] => entry[1] !== undefined)
    .map(([name, value]) => `${name}='${value.replaceAll("'", "'\\''")}'\n`)
    .join("");
}

export const socketAnnotation = (value: unknown) => ({
  type: "socket-schema",
  description: JSON.stringify(value),
});

export const earlierRow = "e2e/two-builds.multiprocess.e2e.ts:a missing asset answers 404";

export const verdict = (run: Smoke) => ({
  code: run.code,
  digest_served: run.record?.digest_served,
  digest_wanted: run.record?.digest_wanted,
  result: run.record?.result,
  rows: run.record?.rows.map((each) => `${each.row} ${each.result}`),
});

export const differing = (
  served: Readings | null | undefined,
  files: Readings | null | undefined
) => ({
  binary: served?.exe_sha256 !== files?.exe_sha256,
  commit: served?.healthz_commit !== files?.commit,
  web:
    served?.entry_chunk !== files?.entry_chunk ||
    served?.entry_chunk_sha256 !== files?.entry_chunk_sha256,
});

export function releaseSmokeFixture() {
  const fixtures = temporaryDirectory("release-smoke-fixtures");
  const mini = join(fixtures, "repository");
  const registry = join(fixtures, "registry");
  const earlier = join(fixtures, "earlier");
  const pageOnly = join(fixtures, "web-only");
  const earlierWithoutManifest = join(fixtures, "earlier-without-manifest");
  const unrelated = join(fixtures, "unrelated");

  const release = {
    tagCommit: "",
    rowsCommit: "",
    earlierCommit: "",
    pageCommit: "",
    earlierManifestSha256: "",
    tagManifest: "",
  };

  const writablePair = () => ({
    verdict: "writable",
    reason: "the earlier page is writable",
    live: [
      {
        instance: tagInstance,
        commit: release.tagCommit,
        schema_version: 23,
        schema_creatable: 18,
      },
      {
        instance: earlierInstance,
        commit: release.earlierCommit,
        schema_version: 22,
        schema_creatable: 18,
      },
    ] satisfies FixtureFleet,
    page: { version: 22, creatable: 18 },
  });
  const readOnlyPair = () => ({
    verdict: "read-only",
    reason: "Dispatch B's page is read-only",
    live: [
      {
        instance: tagInstance,
        commit: release.tagCommit,
        schema_version: 23,
        schema_creatable: 18,
      },
      {
        instance: earlierInstance,
        commit: release.earlierCommit,
        schema_version: 16,
        schema_creatable: 16,
      },
    ],
    page: { version: 16, creatable: 16 },
  });

  function run(argv: readonly string[], cwd: string): string {
    const result = Bun.spawnSync([...argv], {
      cwd,
      env: { HOME: fixtures, PATH: process.env.PATH ?? "/usr/bin:/bin" },
    });
    if (result.exitCode !== 0) {
      throw new Error(`${argv.join(" ")} exited ${result.exitCode}: ${result.stderr.toString()}`);
    }
    return result.stdout.toString().trim();
  }

  function publish(name: string, commit: string, digest: string): void {
    const root = join(registry, digest.slice("sha256:".length));
    const files = join(root, "files");
    mkdirSync(join(files, "usr/local/bin"), { recursive: true });
    serverBinary(join(files, "usr/local/bin/envoy-dispatch"), `image ${name}`);
    serverBinary(join(files, "usr/local/bin/envoy-broker"), `broker ${name}`);
    webDist(join(files, "srv/dispatch-web"), name);
    run(["tar", "-cf", join(root, "image.tar"), "-C", files, "usr", "srv"], fixtures);
    writeFileSync(join(root, "commit"), commit);
  }

  beforeAll(() => {
    if (sleepBinary === null) throw new Error("these rows need sleep on PATH");
    for (const path of [
      ".github/scripts/repo-paths.sh",
      "packages/envoy/scripts/extract-envoy-image.sh",
      "packages/dispatch/e2e/acceptance/release-smoke.sh",
      "packages/dispatch/e2e/acceptance/release-smoke-phases.json",
      "packages/dispatch/e2e/acceptance/with-harness.sh",
      "packages/dispatch/e2e/acceptance/release-smoke-check-pair.ts",
    ]) {
      mkdirSync(dirname(join(mini, path)), { recursive: true });
      symlinkSync(join(repository, path), join(mini, path));
    }
    const git = ["git", "-c", "user.name=smoke", "-c", "user.email=smoke@example.invalid"];
    run([...git, "init", "--quiet"], mini);
    mkdirSync(dirname(join(mini, sourceManifest)), { recursive: true });
    const pageManifest = join(
      repository,
      "packages/dispatch/e2e/fixtures/schema-admission/legion-envoy-v37.0.0",
      manifest
    );
    copyFileSync(pageManifest, join(mini, sourceManifest));
    run([...git, "add", "--", sourceManifest], mini);
    run([...git, "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "earlier page"], mini);
    release.pageCommit = run(["git", "rev-parse", "HEAD"], mini);
    webDist(join(pageOnly, "web"), "earlier-page");
    writeFileSync(join(pageOnly, "COMMIT"), `${release.pageCommit}\n`);
    copyFileSync(pageManifest, join(pageOnly, "blocks.json"));
    copyFileSync(join(earlierFixture, manifest), join(mini, sourceManifest));
    run([...git, "add", "--", sourceManifest], mini);
    run([...git, "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "earlier release"], mini);
    release.earlierCommit = run(["git", "rev-parse", "HEAD"], mini);
    writeFileSync(
      join(mini, "packages/envoy/scripts/dispatch-build-pins.txt"),
      `ROLLBACK_FLOOR_COMMIT=${release.earlierCommit}\n`
    );
    release.earlierManifestSha256 = createHash("sha256")
      .update(readFileSync(join(earlierFixture, manifest)))
      .digest("hex");
    const schema = JSON.parse(readFileSync(join(earlierFixture, manifest), "utf8")) as Record<
      string,
      unknown
    >;
    release.tagManifest = `${JSON.stringify({ ...schema, version: 23 })}\n`;
    writeFileSync(join(mini, sourceManifest), release.tagManifest);
    run([...git, "add", "."], mini);
    run([...git, "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "release"], mini);
    run([...git, "tag", tag], mini);
    release.tagCommit = run(["git", "rev-parse", `${tag}^{commit}`], mini);
    run([...git, "rm", "--", sourceManifest], mini);
    run([...git, "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "rows"], mini);
    release.rowsCommit = run(["git", "rev-parse", "HEAD"], mini);
    run([...git, "tag", tagWithoutManifest], mini);

    publish("tag", release.tagCommit, tagDigest);
    publish("other", otherCommit, otherDigest);

    mkdirSync(earlier);
    serverBinary(join(earlier, "envoy-dispatch"), "earlier build");
    webDist(join(earlier, "web"), "earlier", join(earlierFixture, "web/assets/index-fixture.js"));
    writeFileSync(join(earlier, "COMMIT"), `${release.earlierCommit}\n`);
    cpSync(earlier, earlierWithoutManifest, { recursive: true });
    mkdirSync(dirname(join(earlier, manifest)), { recursive: true });
    copyFileSync(join(earlierFixture, manifest), join(earlier, manifest));

    mkdirSync(unrelated);
    serverBinary(join(unrelated, "envoy-dispatch"), "built from the checkout");
    writeFileSync(join(unrelated, "COMMIT"), `${release.tagCommit}\n`);
  });

  async function smoke(args: readonly string[], stub: Stub = {}): Promise<Smoke> {
    const dir = mkdtempSync(join(fixtures, "run-"));
    const tmp = join(dir, "tmp");
    const runBin = join(dir, "bin");
    mkdirSync(tmp);
    mkdirSync(runBin);
    for (const [name, text] of Object.entries(standIns)) {
      writeFileSync(join(runBin, name), text);
      chmodSync(join(runBin, name), 0o755);
    }
    for (const name of [
      "rows",
      "preconditions",
      "contracts",
      "fleet-reads",
      "child-env",
      "contracts-env",
    ]) {
      writeFileSync(join(dir, name), "");
    }
    const tags = stub.tags ?? {
      [versionReference]: tagDigest,
      [`${image}:${release.tagCommit}`]: tagDigest,
    };
    writeFileSync(
      join(dir, "tags"),
      Object.entries(tags)
        .map(([reference, digest]) => `${reference}\t${digest}\n`)
        .join("")
    );
    const rowAnnotations = stub.rowAnnotations ?? [
      socketAnnotation({
        phase: "before CLI delete",
        document: "00000000-0000-4000-8000-000000000019",
        pageBuild: "a",
        server: "a",
        servingCommit: release.tagCommit,
        servingInstance: tagInstance,
        page: { version: 23, creatable: 18 },
        live: [writablePair().live[0]],
        expected: "read-write",
        observed: { kind: "authenticated", scope: "read-write" },
      }),
    ];
    writeFileSync(
      join(runBin, "stub.env"),
      shellAssignments({
        STUB_A_INSTANCE: tagInstance,
        STUB_B_INSTANCE: earlierInstance,
        STUB_CONTRACTS_STATUS: String(stub.contracts ?? 0),
        STUB_DIR: dir,
        STUB_FRESH_LIVE: stub.freshLive ?? psqlRows(writablePair().live.reverse()),
        STUB_OMIT_PAGE: String(stub.omitPagePrecondition ?? false),
        STUB_PRECONDITION: stub.precondition ?? "expected",
        STUB_REAL_BUN: process.execPath,
        STUB_REGISTRY: registry,
        STUB_ROW: stub.row ?? "expected",
        STUB_ROW_TITLE: stub.rowTitle ?? "safe delete: release smoke: CLI delete and restore",
        STUB_ROW_ANNOTATIONS: JSON.stringify(rowAnnotations),
        STUB_ROW_DELAY: String(stub.rowDelay ?? 0),
        STUB_SCHEMA_PAIRS: JSON.stringify(stub.schemaPairs ?? [JSON.stringify(writablePair())]),
        STUB_TAGS: join(dir, "tags"),
        ...(stub.buildBChange ? { STUB_BUILD_B_CHANGE: stub.buildBChange } : {}),
        ...(stub.damage === true ? { STUB_DAMAGE: "1" } : {}),
        ...serverEnvironment("A", stub.a),
        ...serverEnvironment("B", stub.b),
      })
    );
    const result = await runSmokeChild(
      ["bash", join(mini, "packages/dispatch/e2e/acceptance/release-smoke.sh"), ...args],
      dir,
      {
        GITHUB_REPOSITORY: "example/legion",
        HOME: process.env.HOME ?? "",
        PATH: `${runBin}:${process.env.PATH ?? "/usr/bin:/bin"}`,
        RELEASE_SMOKE_TAG_MANIFEST: stub.inheritedTagManifest,
        TMPDIR: tmp,
        ...(args.includes("--earlier")
          ? { RELEASE_SMOKE_EXPECTED_SERVER_COMMIT: release.earlierCommit }
          : {}),
        ...(args.includes("--earlier-page")
          ? { RELEASE_SMOKE_EXPECTED_PAGE_COMMIT: release.pageCommit }
          : {}),
        ...stub.inherited,
      },
      stub.rowDelay === undefined ? shortChildSeconds : delayedChildSeconds
    );
    const lines = (name: string) =>
      readFileSync(join(dir, name), "utf8").split("\n").filter(Boolean);
    const manifestReceipt = (name: string) => {
      const path = join(dir, name);
      return existsSync(path)
        ? { path: readFileSync(`${path}-path`, "utf8").trimEnd(), text: readFileSync(path, "utf8") }
        : undefined;
    };
    const harnessFile = join(dir, "harness-env");
    const stdout = result.stdout.trim();
    return {
      code: result.code,
      childEnv: lines("child-env"),
      contractsEnv: lines("contracts-env"),
      fleetReads: lines("fleet-reads").length,
      contractBuilds: lines("contracts").length,
      harness: existsSync(harnessFile)
        ? Object.fromEntries(
            lines("harness-env")
              .filter((line) => line.includes("="))
              .map((line) => [line.slice(0, line.indexOf("=")), line.slice(line.indexOf("=") + 1)])
          )
        : undefined,
      preconditions: lines("preconditions"),
      preconditionManifest: manifestReceipt("precondition-manifest"),
      record: stdout === "" ? undefined : (JSON.parse(stdout) as SmokeRecord),
      rowManifest: manifestReceipt("row-manifest"),
      rowsRun: lines("rows"),
      stderr: result.stderr,
      stdout,
    };
  }

  return {
    earlier,
    earlierWithoutManifest,
    mini,
    pageOnly,
    readOnlyPair,
    release,
    smoke,
    unrelated,
    writablePair,
  };
}
