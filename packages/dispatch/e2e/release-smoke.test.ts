import { beforeAll, describe, expect, test } from "bun:test";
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

const repository = join(import.meta.dir, "../../..");
const shortChildSeconds = 15;
const rowLimit = (...children: readonly "short"[]) =>
  (children.length * shortChildSeconds + 5) * 1_000;

async function runSmokeChild(
  argv: string[],
  cwd: string,
  env: Record<string, string | undefined>,
  seconds: number
) {
  const child = Bun.spawn(["timeout", "--kill-after=5s", `${seconds}s`, ...argv], {
    cwd,
    env,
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
const fixtures = temporaryDirectory("release-smoke-fixtures");

const tag = "legion-envoy-v1.2.3";
const image = "ghcr.io/example/legion/envoy";
const versionReference = `${image}:1.2.3`;
const tagDigest = `sha256:${"a".repeat(64)}`;
const otherDigest = `sha256:${"b".repeat(64)}`;
const otherCommit = "1".repeat(40);
const tagInstance = "11111111-1111-4111-8111-111111111111";
const earlierInstance = "22222222-2222-4222-8222-222222222222";
const replacementInstance = "33333333-3333-4333-8333-333333333333";
const tagWithoutManifest = "legion-envoy-v9.9.8";
let tagCommit = "";
let rowsCommit = "";
let earlierCommit = "";
let earlierManifestSha256 = "";
let tagManifest = "";

const mini = join(fixtures, "repository");
const registry = join(fixtures, "registry");
const earlier = join(fixtures, "earlier");
const earlierWithoutManifest = join(fixtures, "earlier-without-manifest");
const earlierFixture = join(import.meta.dir, "fixtures/schema-admission/legion-envoy-v44.1.0");
const manifest = "pmdoc/schema/blocks.json";
const sourceManifest = `packages/envoy/internal/dispatch/${manifest}`;
const unrelated = join(fixtures, "unrelated");
const bin = join(fixtures, "bin");

type FixtureProcess = {
  readonly instance: string;
  readonly commit: string;
  readonly schema_version: number;
  readonly schema_creatable: number;
};
type FixtureFleet = [FixtureProcess, FixtureProcess];

const writablePair = () => ({
  verdict: "writable",
  reason: "the earlier page is writable",
  live: [
    { instance: tagInstance, commit: tagCommit, schema_version: 23, schema_creatable: 18 },
    { instance: earlierInstance, commit: earlierCommit, schema_version: 22, schema_creatable: 18 },
  ] satisfies FixtureFleet,
  page: { version: 22, creatable: 18 },
});
const readOnlyPair = () => ({
  verdict: "read-only",
  reason: "Dispatch B's page is read-only",
  live: [
    { instance: tagInstance, commit: tagCommit, schema_version: 23, schema_creatable: 18 },
    { instance: earlierInstance, commit: earlierCommit, schema_version: 16, schema_creatable: 16 },
  ],
  page: { version: 16, creatable: 16 },
});

function psqlRows(live: readonly FixtureProcess[]): string {
  return live
    .map(({ instance, commit, schema_version, schema_creatable }) =>
      [instance, commit, schema_version, schema_creatable].join("|")
    )
    .join("\n");
}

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

const standIns: Record<string, string> = {
  crane: `#!/bin/bash
set -u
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
case "\${1:-} \${2:-}" in
  "run build:contracts") echo build >> "$STUB_DIR/contracts"; exit "\${STUB_CONTRACTS_STATUS:-0}" ;;
  "e2e/acceptance/release-smoke-check-pair.ts ") exec "$STUB_REAL_BUN" "$@" ;;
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
  local name=$1 binary=$2 web=$3 root commit log
  local binary_of=STUB_\${name}_BINARY web_of=STUB_\${name}_WEB commit_of=STUB_\${name}_COMMIT
  local instance_of=STUB_\${name}_INSTANCE
  web=\${!web_of:-$web}
  commit=\${!commit_of:-$(tr -d '\\n' < "$(dirname "$binary")/COMMIT")}
  root=$(mktemp -d "$stack/root.XXXXXX")
  cp -R "$web/." "$root/"
  printf '{"ok":true,"commit":"%s"}' "$commit" > "$root/healthz"
  log="$root.server"
  python3 -u -m http.server 0 --bind 127.0.0.1 --directory "$root" > "$log" 2>&1 &
  children+=($!)
  port=""
  for _ in $(seq 100); do
    [[ $(< "$log") =~ port\\ ([0-9]+) ]] && { port=\${BASH_REMATCH[1]}; break; }
    sleep 0.1
  done
  [ -n "$port" ] || give_up "the stand-in server of $name named no port within 10 s: $(< "$log")"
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
  for _ in $(seq 100); do
    curl -fsS -o /dev/null "http://127.0.0.1:$port/healthz" 2>/dev/null && return 0
    sleep 0.1
  done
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
echo 'export DATABASE_URL=postgresql://smoke@127.0.0.1/smoke'
echo 'export DISPATCH_E2E_REUSE_SERVERS=1'
wait
`,
  bunx: `#!/bin/bash
set -u
[ "\${1:-} \${2:-}" = "playwright test" ] || { echo "stand-in bunx: $*" >&2; exit 64; }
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
  *) result=failed ;;
esac
jq -n --arg status "$status" --arg result "$result" --argjson schema_pairs "$STUB_SCHEMA_PAIRS" \\
  --argjson precondition "$precondition" --argjson omit_page "$STUB_OMIT_PAGE" \\
  --arg row_title "$STUB_ROW_TITLE" --argjson row_annotations "$STUB_ROW_ANNOTATIONS" '
  def spec($title; $status; $result; $annotations; $errors):
    {title: $title, tests: [{status: $status, expectedStatus: "passed", annotations: $annotations,
      results: [{status: $result, annotations: $annotations, errors: $errors}]}]};
  (if $status == "unexpected" then [{message:
    (if $precondition then "Dispatch B\\u0027s page is read-only" else "the row failed" end)}]
    else [] end) as $errors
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
[ "$1" = postgresql://smoke@127.0.0.1/smoke ] || exit 65
case "\${!#}" in
  *"select instance, commit, schema_version, schema_creatable"*"from server_processes"*) ;;
  *) echo "stand-in psql: expected the live fleet read" >&2; exit 65 ;;
esac
echo read >> "$STUB_DIR/fleet-reads"
cat -- "$STUB_DIR/fresh-live"
`,
};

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
  copyFileSync(join(earlierFixture, manifest), join(mini, sourceManifest));
  run([...git, "add", "--", sourceManifest], mini);
  run([...git, "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "earlier release"], mini);
  earlierCommit = run(["git", "rev-parse", "HEAD"], mini);
  earlierManifestSha256 = createHash("sha256")
    .update(readFileSync(join(earlierFixture, manifest)))
    .digest("hex");
  const schema = JSON.parse(readFileSync(join(earlierFixture, manifest), "utf8")) as Record<
    string,
    unknown
  >;
  tagManifest = `${JSON.stringify({ ...schema, version: 23 })}\n`;
  writeFileSync(join(mini, sourceManifest), tagManifest);
  run([...git, "add", "."], mini);
  run([...git, "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "release"], mini);
  run([...git, "tag", tag], mini);
  tagCommit = run(["git", "rev-parse", `${tag}^{commit}`], mini);
  run([...git, "rm", "--", sourceManifest], mini);
  run([...git, "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "rows"], mini);
  rowsCommit = run(["git", "rev-parse", "HEAD"], mini);
  run([...git, "tag", tagWithoutManifest], mini);

  publish("tag", tagCommit, tagDigest);
  publish("other", otherCommit, otherDigest);

  mkdirSync(earlier);
  serverBinary(join(earlier, "envoy-dispatch"), "earlier build");
  webDist(join(earlier, "web"), "earlier", join(earlierFixture, "web/assets/index-fixture.js"));
  writeFileSync(join(earlier, "COMMIT"), `${earlierCommit}\n`);
  cpSync(earlier, earlierWithoutManifest, { recursive: true });
  mkdirSync(dirname(join(earlier, manifest)), { recursive: true });
  copyFileSync(join(earlierFixture, manifest), join(earlier, manifest));

  mkdirSync(unrelated);
  serverBinary(join(unrelated, "envoy-dispatch"), "built from the checkout");
  writeFileSync(join(unrelated, "COMMIT"), `${tagCommit}\n`);

  mkdirSync(bin);
  for (const [name, text] of Object.entries(standIns)) {
    writeFileSync(join(bin, name), text);
    chmodSync(join(bin, name), 0o755);
  }
});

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
  readonly earlier_files: Readings | null;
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
  readonly a?: StandInServer;
  readonly b?: StandInServer;
  readonly contracts?: number;
  readonly damage?: boolean;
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
}

function serverEnvironment(name: "A" | "B", server: StandInServer | undefined) {
  return Object.fromEntries(
    Object.entries(server ?? {}).map(([what, value]) => [
      `STUB_${name}_${what.toUpperCase()}`,
      value,
    ])
  );
}

const socketAnnotation = (value: unknown) => ({
  type: "socket-schema",
  description: JSON.stringify(value),
});

async function smoke(args: readonly string[], stub: Stub = {}): Promise<Smoke> {
  const dir = mkdtempSync(join(fixtures, "run-"));
  const tmp = join(dir, "tmp");
  mkdirSync(tmp);
  for (const name of ["rows", "preconditions", "contracts", "fleet-reads"]) {
    writeFileSync(join(dir, name), "");
  }
  const tags = stub.tags ?? { [versionReference]: tagDigest, [`${image}:${tagCommit}`]: tagDigest };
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
      servingCommit: tagCommit,
      servingInstance: tagInstance,
      page: { version: 23, creatable: 18 },
      live: [writablePair().live[0]],
      expected: "read-write",
      observed: { kind: "authenticated", scope: "read-write" },
    }),
  ];
  const result = await runSmokeChild(
    ["bash", join(mini, "packages/dispatch/e2e/acceptance/release-smoke.sh"), ...args],
    dir,
    {
      GITHUB_REPOSITORY: "example/legion",
      HOME: process.env.HOME ?? "",
      PATH: `${bin}:${process.env.PATH ?? "/usr/bin:/bin"}`,
      RELEASE_SMOKE_TAG_MANIFEST: stub.inheritedTagManifest,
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
      ...(stub.damage === true ? { STUB_DAMAGE: "1" } : {}),
      ...serverEnvironment("A", stub.a),
      ...serverEnvironment("B", stub.b),
      TMPDIR: tmp,
    },
    stub.rowDelay === undefined ? shortChildSeconds : 48
  );
  const lines = (name: string) => readFileSync(join(dir, name), "utf8").split("\n").filter(Boolean);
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

const row = "e2e/smoke.e2e.ts:an anonymous user is sent to Google sign-in";
const earlierRow = "e2e/two-builds.multiprocess.e2e.ts:a missing asset answers 404";

const verdict = (run: Smoke) => ({
  code: run.code,
  digest_served: run.record?.digest_served,
  digest_wanted: run.record?.digest_wanted,
  result: run.record?.result,
  rows: run.record?.rows.map((each) => `${each.row} ${each.result}`),
});

const differing = (served: Readings | null | undefined, files: Readings | null | undefined) => ({
  binary: served?.exe_sha256 !== files?.exe_sha256,
  commit: served?.healthz_commit !== files?.commit,
  web:
    served?.entry_chunk !== files?.entry_chunk ||
    served?.entry_chunk_sha256 !== files?.entry_chunk_sha256,
});

describe.concurrent("release-smoke.sh", () => {
  test(
    "a stack that serves the tag's image and a row that passes exit 0, wanting the version tag's digest",
    async () => {
      const passed = await smoke([tag, row], {
        inheritedTagManifest: join(mini, "unrelated-manifest.json"),
      });
      expect(verdict(passed), passed.stderr).toEqual({
        code: 0,
        digest_served: tagDigest,
        digest_wanted: tagDigest,
        result: "PASS",
        rows: [`${row} PASS`],
      });
      expect(passed.stdout.split("\n")).toHaveLength(1);
      expect(passed.record?.rows[0]?.schema_pair).toBe("UNKNOWN");
      expect(passed.record).toMatchObject({
        commit_tag_digest: tagDigest,
        digest_wanted_from: versionReference,
        earlier_commit: null,
        rows_commit: rowsCommit,
        rows_dirty: false,
        tag,
        version_tag_digest: tagDigest,
      });
      expect(passed.record?.served).toMatchObject({
        exe_sha256: passed.record?.image_files?.exe_sha256,
        healthz_commit: tagCommit,
        entry_chunk: "/assets/index-tag.js",
      });
      expect(differing(passed.record?.served, passed.record?.image_files)).toEqual({
        binary: false,
        commit: false,
        web: false,
      });
      expect(passed.contractBuilds).toBe(1);
      expect(passed.rowsRun).toHaveLength(1);
      expect(passed.rowsRun[0]).toContain("e2e/smoke.e2e.ts");
      expect(passed.rowManifest).toBeUndefined();
    },
    rowLimit("short")
  );

  test(
    "a release with no version tag wants the digest of its commit tag",
    async () => {
      const older = await smoke([tag, row], { tags: { [`${image}:${tagCommit}`]: tagDigest } });
      expect(verdict(older), older.stderr).toMatchObject({ code: 0, digest_wanted: tagDigest });
      expect(older.record).toMatchObject({
        digest_wanted_from: `${image}:${tagCommit}`,
        version_tag_digest: "absent",
      });
    },
    rowLimit("short")
  );

  for (const { name, tags } of [
    {
      name: "a commit tag moved to another image than the version tag's",
      tags: () => ({ [versionReference]: tagDigest, [`${image}:${tagCommit}`]: otherDigest }),
    },
    {
      name: "a version tag the registry did not answer for",
      tags: () => ({ [versionReference]: "down", [`${image}:${tagCommit}`]: tagDigest }),
    },
  ]) {
    test(
      `${name} reads the digest wanted as UNKNOWN and starts no stack`,
      async () => {
        const unread = await smoke([tag, row], { tags: tags() });
        expect(verdict(unread), unread.stderr).toMatchObject({
          code: 2,
          digest_wanted: "UNKNOWN",
          result: "UNKNOWN",
          rows: [`${row} UNKNOWN`],
        });
        expect(unread.record?.digest_wanted_from).toBe("UNKNOWN");
        expect(unread.harness).toBeUndefined();
      },
      rowLimit("short")
    );
  }

  test(
    "a tag this checkout does not hold reads UNKNOWN and starts no stack",
    async () => {
      const unread = await smoke(["legion-envoy-v9.9.9", row]);
      expect(unread.code, unread.stderr).toBe(2);
      expect(unread.record?.digest_wanted).toBe("UNKNOWN");
      expect(unread.record?.result).toBe("UNKNOWN");
      expect(unread.harness).toBeUndefined();
    },
    rowLimit("short")
  );

  test(
    "a stack told to serve another image's digest fails the digest step, and runs no row",
    async () => {
      const wrong = await smoke(["--serve-digest", otherDigest, tag, row]);
      expect(verdict(wrong), wrong.stderr).toEqual({
        code: 1,
        digest_served: otherDigest,
        digest_wanted: tagDigest,
        result: "FAIL",
        rows: [`${row} UNKNOWN`],
      });
      expect(wrong.rowsRun).toEqual([]);
    },
    rowLimit("short")
  );

  for (const { reading, server } of [
    { reading: "binary", server: () => ({ binary: join(unrelated, "envoy-dispatch") }) },
    { reading: "commit", server: () => ({ commit: otherCommit }) },
    { reading: "web", server: () => ({ web: join(earlier, "web") }) },
  ] as const) {
    test(
      `a Dispatch A whose ${reading} is not the image's serves an UNKNOWN digest and runs no row`,
      async () => {
        const blind = await smoke([tag, row], { a: server() });
        expect(verdict(blind), blind.stderr).toEqual({
          code: 2,
          digest_served: "UNKNOWN",
          digest_wanted: tagDigest,
          result: "UNKNOWN",
          rows: [`${row} UNKNOWN`],
        });
        expect(differing(blind.record?.served, blind.record?.image_files)).toEqual({
          binary: reading === "binary",
          commit: reading === "commit",
          web: reading === "web",
        });
        expect(blind.rowsRun).toEqual([]);
      },
      rowLimit("short")
    );
  }

  test("with --earlier, a passing row records Dispatch B's build and the writable schema pair", async () => {
    const held = await smoke([tag, earlierRow, "--earlier", earlier]);
    expect(verdict(held), held.stderr).toMatchObject({
      code: 0,
      digest_served: tagDigest,
      result: "PASS",
      rows: [`${earlierRow} PASS`],
    });
    expect(held.record?.rows[0]?.schema_pair).toEqual(writablePair());
    expect(held.record?.earlier_commit).toBe(earlierCommit);
    expect(held.record?.earlier_served).toMatchObject({
      exe_sha256: held.record?.earlier_files?.exe_sha256,
      healthz_commit: earlierCommit,
      entry_chunk: "/assets/index-earlier.js",
    });
    expect(differing(held.record?.earlier_served, held.record?.earlier_files)).toEqual({
      binary: false,
      commit: false,
      web: false,
    });
    expect(held.preconditions).toEqual([
      [
        join(earlier, "web"),
        earlier,
        tagCommit,
        tagInstance,
        earlierInstance,
        earlierManifestSha256,
      ].join("\t"),
    ]);
    expect(held.harness).toMatchObject({
      DISPATCH_E2E_BINARY_B: join(earlier, "envoy-dispatch"),
      DISPATCH_E2E_PROCESSES: "2",
      DISPATCH_E2E_WEB_DIST_B: join(earlier, "web"),
    });
    expect(held.fleetReads).toBe(1);
    expect(held.preconditionManifest?.text).toBe(tagManifest);
    expect(held.rowManifest).toEqual(held.preconditionManifest);
    expect(dirname(held.preconditionManifest?.path ?? "")).toBe(
      dirname(held.harness?.DISPATCH_E2E_RELEASE_LOG_DIR ?? "")
    );
  }, 55_000);

  test.serial(
    "an ordinary row that fails after 31 seconds still records its error",
    async () => {
      const failed = await smoke([tag, earlierRow, "--earlier", earlier], {
        row: "unexpected",
        rowDelay: 31,
      });
      expect(verdict(failed), failed.stderr).toMatchObject({
        code: 1,
        result: "FAIL",
        rows: [`${earlierRow} FAIL`],
      });
      expect(failed.record?.rows[0]?.detail).toContain("the row failed");
    },
    55_000
  );

  test("a valid read-only pair runs the smoke row and preserves its reading", async () => {
    const pair = readOnlyPair();
    const result = await smoke([tag, earlierRow, "--earlier", earlier], {
      schemaPairs: [JSON.stringify(pair)],
      freshLive: psqlRows(pair.live),
    });
    expect(verdict(result), result.stderr).toMatchObject({
      code: 0,
      result: "PASS",
      rows: [`${earlierRow} PASS`],
    });
    expect(result.record?.rows[0]?.schema_pair).toEqual(pair);
    expect(result.rowsRun).toHaveLength(1);
    expect(result.rowsRun[0]).toContain(earlierRow.split(":")[0] ?? "");
  }, 55_000);

  test("safe-delete smoke requires a valid socket receipt in each required phase", async () => {
    const rowTitle = "safe delete: release smoke: page delete and restore";
    const scopeRow = `e2e/cross-build.multiprocess.e2e.ts:${rowTitle}`;
    const pair = readOnlyPair();
    const reading = (phase: string) => ({
      phase,
      document: "00000000-0000-4000-8000-000000000019",
      pageBuild: "a",
      server: "a",
      servingCommit: tagCommit,
      servingInstance: tagInstance,
      page: { version: 25, creatable: 25 },
      live: pair.live,
      expected: "readonly",
      observed: { kind: "authenticated", scope: "readonly" },
    });
    const before = reading("before delete");
    const after = reading("after restore");
    const annotation = socketAnnotation;
    const missed = await smoke([tag, scopeRow], {
      rowTitle,
      rowAnnotations: [annotation(before)],
    });
    expect(missed.code).toBe(2);
    expect(missed.record?.rows[0]?.detail).toContain("missing socket readings for after restore");

    const invalid = await smoke([tag, scopeRow], {
      rowTitle,
      rowAnnotations: [annotation(before), annotation({ ...after, page: {}, live: [null] })],
    });
    expect(invalid.code).toBe(2);
    expect(invalid.record?.rows[0]?.detail).toContain("invalid socket reading");

    const mixed = await smoke([tag, scopeRow], {
      rowTitle,
      rowAnnotations: [
        annotation(before),
        annotation({ ...after, document: "00000000-0000-4000-8000-000000000020" }),
      ],
    });
    expect(mixed.code).toBe(2);
    expect(mixed.record?.rows[0]?.detail).toContain("invalid socket reading");

    const passed = await smoke([tag, scopeRow], {
      rowTitle,
      rowAnnotations: [annotation(before), annotation(after)],
    });
    expect(passed.code, passed.stderr).toBe(0);
    expect(passed.rowManifest?.text).toBe(tagManifest);
    expect(passed.record?.rows[0]?.socket_schema).toEqual([before, after]);
  }, 40_000);

  test(
    "a smoke row with no socket phase table entry is UNKNOWN",
    async () => {
      const rowTitle = "safe delete: release smoke: an unlisted row";
      const result = await smoke([tag, `e2e/cross-build.multiprocess.e2e.ts:${rowTitle}`], {
        rowTitle,
        rowAnnotations: [],
      });
      expect(result.code, result.stderr).toBe(2);
      expect(result.record?.rows[0]).toMatchObject({
        result: "UNKNOWN",
        detail: `no socket-phase table entry for ${rowTitle}`,
      });
    },
    rowLimit("short")
  );

  test("each smoke socket phase title identifies one browser test", () => {
    const source = readFileSync(join(import.meta.dir, "cross-build.multiprocess.e2e.ts"), "utf8");
    const titles = [...source.matchAll(/\btest\(\s*["`]([^"`\n]*)/gu)].map(
      ([, title]) => title ?? ""
    );
    const phases = JSON.parse(
      readFileSync(join(import.meta.dir, "acceptance/release-smoke-phases.json"), "utf8")
    ) as Record<string, { prefix?: boolean }>;
    expect(Object.keys(phases).length).toBeGreaterThan(0);
    for (const [title, entry] of Object.entries(phases)) {
      expect(
        titles.filter((actual) => (entry.prefix ? actual.startsWith(title) : actual === title)),
        title
      ).toHaveLength(1);
    }
  });

  test("a failed precondition with an unreadable schema annotation still writes the row", async () => {
    const refused = await smoke([tag, earlierRow, "--earlier", earlier], {
      precondition: "unexpected",
      schemaPairs: ["{"],
    });
    expect(verdict(refused), refused.stderr).toMatchObject({
      code: 2,
      result: "UNKNOWN",
      rows: [`${earlierRow} UNKNOWN`],
    });
    expect(refused.record?.rows[0]?.schema_pair).toBe("UNKNOWN");
    expect(refused.rowsRun).toEqual([]);
  }, 55_000);

  const incompletePair = JSON.stringify({ verdict: "writable", reason: "no readings supplied" });

  for (const { name, annotations } of [
    { name: "no schema annotation", annotations: () => [] },
    {
      name: "a writable annotation without live and page readings",
      annotations: () => [incompletePair],
    },
    {
      name: "conflicting schema annotations",
      annotations: () => [JSON.stringify(writablePair()), JSON.stringify(readOnlyPair())],
    },
    {
      name: "a complete annotation alongside an incomplete annotation",
      annotations: () => [JSON.stringify(writablePair()), incompletePair],
    },
  ]) {
    test(`passing precondition tests with ${name} leave the row unrun and UNKNOWN`, async () => {
      const missing = await smoke([tag, earlierRow, "--earlier", earlier], {
        precondition: "expected",
        schemaPairs: annotations(),
      });
      expect(verdict(missing), missing.stderr).toMatchObject({
        code: 2,
        result: "UNKNOWN",
        rows: [`${earlierRow} UNKNOWN`],
      });
      expect(missing.record?.rows[0]?.schema_pair).toBe("UNKNOWN");
      expect(missing.record?.rows[0]?.detail).toContain("usable schema-pair annotation");
      expect(missing.rowsRun).toEqual([]);
    }, 55_000);
  }

  test("a valid schema row with another Dispatch A instance cannot start the row", async () => {
    const pair = writablePair();
    const refused = await smoke([tag, earlierRow, "--earlier", earlier], {
      schemaPairs: [
        JSON.stringify({
          ...pair,
          live: [{ ...pair.live[0], instance: replacementInstance }, pair.live[1]],
        }),
      ],
    });
    expect(verdict(refused), refused.stderr).toMatchObject({
      code: 2,
      result: "UNKNOWN",
      rows: [`${earlierRow} UNKNOWN`],
    });
    expect(refused.record?.rows[0]?.schema_pair).toBe("UNKNOWN");
    expect(refused.rowsRun).toEqual([]);
  }, 55_000);

  test("a passing writable report missing the named page precondition cannot start the row", async () => {
    const refused = await smoke([tag, earlierRow, "--earlier", earlier], {
      omitPagePrecondition: true,
    });
    expect(verdict(refused), refused.stderr).toMatchObject({
      code: 2,
      result: "UNKNOWN",
      rows: [`${earlierRow} UNKNOWN`],
    });
    expect(refused.record?.rows[0]?.schema_pair).toBe("UNKNOWN");
    expect(refused.record?.rows[0]?.detail).toContain("the page of Dispatch B");
    expect(refused.rowsRun).toEqual([]);
  }, 55_000);

  test("a writable report is rejected when its matching live numbers cannot admit the page", async () => {
    const pair = writablePair();
    pair.live[0] = { ...pair.live[0], schema_version: 17, schema_creatable: 17 };
    const refused = await smoke([tag, earlierRow, "--earlier", earlier], {
      freshLive: psqlRows(pair.live),
      schemaPairs: [JSON.stringify(pair)],
    });
    expect(verdict(refused), refused.stderr).toMatchObject({
      code: 2,
      result: "UNKNOWN",
      rows: [`${earlierRow} UNKNOWN`],
    });
    expect(refused.record?.rows[0]?.schema_pair).toBe("UNKNOWN");
    expect(refused.record?.rows[0]?.detail).toMatch(/writable.*read-only|does not admit/);
    expect(refused.rowsRun).toEqual([]);
  }, 55_000);

  for (const { name, change } of [
    { name: "a live row disappears", change: ([, b]: FixtureFleet) => [b] },
    {
      name: "Dispatch A has a new instance",
      change: ([a, b]: FixtureFleet) => [{ ...a, instance: replacementInstance }, b],
    },
    {
      name: "Dispatch A's schema numbers change without making the page read-only",
      change: ([a, b]: FixtureFleet) => [{ ...a, schema_version: 24 }, b],
    },
  ]) {
    test(`a bound writable report cannot start a row if ${name} after the precondition`, async () => {
      const refused = await smoke([tag, earlierRow, "--earlier", earlier], {
        freshLive: psqlRows(change(writablePair().live)),
      });
      expect(verdict(refused), refused.stderr).toMatchObject({
        code: 2,
        result: "UNKNOWN",
        rows: [`${earlierRow} UNKNOWN`],
      });
      expect(refused.record?.rows[0]?.schema_pair).toBe("UNKNOWN");
      expect(refused.record?.rows[0]?.detail).toMatch(/live fleet|live process/);
      expect(refused.rowsRun).toEqual([]);
    }, 55_000);
  }

  test("a failed Playwright report cannot preserve a read-only verdict contradicted by its numbers", async () => {
    const pair = { ...writablePair(), verdict: "read-only" };
    const refused = await smoke([tag, earlierRow, "--earlier", earlier], {
      schemaPairs: [JSON.stringify(pair)],
      precondition: "unexpected",
    });
    expect(verdict(refused), refused.stderr).toMatchObject({
      code: 2,
      result: "UNKNOWN",
      rows: [`${earlierRow} UNKNOWN`],
    });
    expect(refused.record?.rows[0]?.schema_pair).toBe("UNKNOWN");
    expect(refused.record?.rows[0]?.detail).toMatch(/read-only.*writable/);
    expect(refused.rowsRun).toEqual([]);
  }, 55_000);

  test("an earlier build without its schema manifest is refused before starting the stack", async () => {
    const refused = await smoke([tag, earlierRow, "--earlier", earlierWithoutManifest]);
    expect(refused.code, refused.stderr).toBe(2);
    expect(refused.stdout).toBe("");
    expect(refused.stderr).toContain(
      `git show ${earlierCommit}:packages/envoy/internal/dispatch/${manifest} > ${join(earlierWithoutManifest, manifest)}`
    );
    expect(refused.contractBuilds).toBe(0);
    expect(refused.harness).toBeUndefined();
  }, 55_000);

  test("a tag commit without its schema manifest is refused before starting the stack", async () => {
    const refused = await smoke([tagWithoutManifest, earlierRow, "--earlier", earlier], {
      tags: { [`${image}:9.9.8`]: tagDigest, [`${image}:${rowsCommit}`]: tagDigest },
    });
    expect(refused.code, refused.stderr).toBe(2);
    expect(refused.harness).toBeUndefined();
    expect(refused.contractBuilds).toBe(0);
    expect(refused.stderr).toContain(sourceManifest);
    expect(refused.rowsRun).toEqual([]);
  }, 55_000);

  for (const { reading, args, server } of [
    { reading: "binary", args: [], server: () => ({ binary: join(unrelated, "envoy-dispatch") }) },
    { reading: "commit", args: [], server: () => ({ commit: otherCommit }) },
    { reading: "web", args: ["--no-earlier-page"], server: () => ({}) },
  ] as const) {
    test(
      `a Dispatch B whose ${reading} is not the earlier build's makes each row UNKNOWN, unrun`,
      async () => {
        const stray = await smoke([tag, earlierRow, "--earlier", earlier, ...args], {
          b: server(),
        });
        expect(verdict(stray), stray.stderr).toEqual({
          code: 2,
          digest_served: tagDigest,
          digest_wanted: tagDigest,
          result: "UNKNOWN",
          rows: [`${earlierRow} UNKNOWN`],
        });
        expect(stray.record?.rows[0]?.schema_pair).toBe("UNKNOWN");
        expect(differing(stray.record?.earlier_served, stray.record?.earlier_files)).toEqual({
          binary: reading === "binary",
          commit: reading === "commit",
          web: reading === "web",
        });
        expect({ preconditions: stray.preconditions, rows: stray.rowsRun }).toEqual({
          preconditions: [],
          rows: [],
        });
        if (reading === "web") {
          expect(stray.harness?.DISPATCH_E2E_BINARY_B).toBe(join(earlier, "envoy-dispatch"));
          expect(stray.harness?.DISPATCH_E2E_WEB_DIST_B).toBeUndefined();
        }
      },
      rowLimit("short")
    );
  }

  test(
    "a skipped row fails the smoke, and a row that matched no test is UNKNOWN",
    async () => {
      const skipped = await smoke([tag, row], { row: "skipped" });
      expect(verdict(skipped), skipped.stderr).toMatchObject({
        code: 1,
        result: "FAIL",
        rows: [`${row} FAIL`],
      });
      const none = await smoke([tag, row], { row: "none" });
      expect(verdict(none), none.stderr).toMatchObject({
        code: 2,
        result: "UNKNOWN",
        rows: [`${row} UNKNOWN`],
      });
    },
    rowLimit("short", "short")
  );

  test("a requested row whose result cannot be read is UNKNOWN, and the run does not pass on the rows left", async () => {
    const second = "e2e/smoke.e2e.ts:a second row";
    const damaged = await smoke([tag, row, second], { damage: true });
    expect(verdict(damaged), damaged.stderr).toMatchObject({
      code: 2,
      result: "UNKNOWN",
      rows: [`${row} UNKNOWN`, `${second} PASS`],
    });
  }, 55_000);

  test("an unreadable row result is UNKNOWN but keeps its separate schema reading", async () => {
    const second = "e2e/two-builds.multiprocess.e2e.ts:a second row";
    const damaged = await smoke([tag, earlierRow, second, "--earlier", earlier], {
      damage: true,
    });
    expect(verdict(damaged), damaged.stderr).toMatchObject({
      code: 2,
      result: "UNKNOWN",
      rows: [`${earlierRow} UNKNOWN`, `${second} PASS`],
    });
    expect(damaged.record?.rows.map((each) => each.schema_pair)).toEqual([
      writablePair(),
      writablePair(),
    ]);
  }, 55_000);

  test(
    "a contracts build that fails reads UNKNOWN and starts no stack",
    async () => {
      const unbuilt = await smoke([tag, row], { contracts: 1 });
      expect(verdict(unbuilt), unbuilt.stderr).toMatchObject({
        code: 2,
        result: "UNKNOWN",
        rows: [`${row} UNKNOWN`],
      });
      expect(unbuilt.record?.rows[0]?.schema_pair).toBe("UNKNOWN");
      expect(unbuilt.contractBuilds).toBe(1);
      expect(unbuilt.harness).toBeUndefined();
    },
    rowLimit("short")
  );

  test(
    "a call without a row, or with a row that names no spec, is refused before any read",
    async () => {
      for (const args of [[tag], [tag, "smoke"], ["--earlier", earlier, tag]]) {
        const refused = await smoke(args);
        expect({ args, code: refused.code, stdout: refused.stdout }).toEqual({
          args,
          code: 2,
          stdout: "",
        });
      }
    },
    rowLimit("short", "short", "short")
  );
});
