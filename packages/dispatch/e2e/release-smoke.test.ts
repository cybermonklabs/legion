/** What `e2e/acceptance/release-smoke.sh`, the smoke of one released Dispatch image, decides from
 *  what it reads: the digests the registry names for the tag's image under its version tag and its
 *  commit tag, the three readings of each running Dispatch process (its executable's SHA-256, its
 *  `/healthz` commit and the entry chunk it serves) against the build it should run, the
 *  earlier-page precondition and each row's report.
 *
 *  Every row runs the real script, and the real `with-harness.sh` and `extract-envoy-image.sh`
 *  beside it, from a miniature repository whose one commit carries the tag. Stand-ins of `crane`,
 *  `bun` and `bunx` stand ahead of PATH. The stand-in `crane` serves two images from files, the
 *  tag's and another release's, under the references of the run's own tag table. The stand-in
 *  `bun` builds no contracts (it records the call and exits with the status the row asks for) and
 *  is the stack `e2e/harness-up.ts` would start: for each Dispatch process, a server process run
 *  from the binary the harness was handed (a copy of `sleep` that names its port, which is what the
 *  script finds and hashes) and an HTTP server on that port that answers `/healthz` with the commit
 *  beside the binary and serves the web dist the harness was handed. A row replaces any of the
 *  three for process A or B (`STUB_A_BINARY`, `STUB_B_COMMIT`, ...). The stand-in `bunx` is
 *  Playwright: it writes the JSON report of the status the row asks for, for the precondition spec
 *  and for each row, and records each run. */

import { beforeAll, describe, expect, test } from "bun:test";
import {
  appendFileSync,
  chmodSync,
  copyFileSync,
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
const shortChildSeconds = 60;
const rowLimit = (...children: readonly "short"[]) => (children.length * shortChildSeconds + 30) * 1_000;

async function runSmokeChild(argv: string[], cwd: string, env: Record<string, string | undefined>) {
  const child = Bun.spawn(["timeout", "--kill-after=5s", `${shortChildSeconds}s`, ...argv], {
    cwd, env, stdout: "pipe", stderr: "pipe",
  });
  const [code, stdout, stderr] = await Promise.all([
    child.exited, new Response(child.stdout).text(), new Response(child.stderr).text(),
  ]);
  if (code === 124 || code === 137) throw new Error(`release smoke did not end: ${stderr}`);
  return { code, stdout, stderr };
}
// One directory for the suite, removed after it: each run makes its own inside it, since the rows
// run at once and a per-row removal would take a running row's directory with it.
const fixtures = temporaryDirectory("release-smoke-fixtures");

const tag = "legion-envoy-v1.2.3";
const image = "ghcr.io/example/legion/envoy";
const versionReference = `${image}:1.2.3`;
const tagDigest = `sha256:${"a".repeat(64)}`;
const otherDigest = `sha256:${"b".repeat(64)}`;
const otherCommit = "1".repeat(40);
const earlierCommit = "2".repeat(40);
/** The commit the tag names in the miniature repository, read once that repository is made. */
let tagCommit = "";

const mini = join(fixtures, "repository");
const registry = join(fixtures, "registry");
/** The earlier build directory `--earlier` names, as build-dispatch-build.sh writes one. */
const earlier = join(fixtures, "earlier");
/** A build that is no image's: what a harness that ignored DISPATCH_E2E_SERVER_BIN would run. */
const unrelated = join(fixtures, "unrelated");
const bin = join(fixtures, "bin");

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

/** A server binary whose bytes say which build it is: `sleep`, with a marker after its end. */
function serverBinary(path: string, marker: string): void {
  copyFileSync(sleepBinary as string, path);
  appendFileSync(path, `\n${marker}\n`);
  chmodSync(path, 0o755);
}

/** A web dist whose entry chunk is `/assets/index-<name>.js`. */
function webDist(path: string, name: string): void {
  mkdirSync(join(path, "assets"), { recursive: true });
  writeFileSync(
    join(path, "index.html"),
    `<!doctype html><script type="module" crossorigin src="/assets/index-${name}.js"></script>\n`
  );
  writeFileSync(join(path, "assets", `index-${name}.js`), `console.log("${name}");\n`);
}

/** One image of the stand-in registry: a directory named by its digest's hex, holding the
 *  image's files as `crane export` streams them and the commit its revision label names. */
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
# can take a port found free first. Each wait gives up after 30 s.
serve() {
  local name=$1 binary=$2 web=$3 root commit log
  local binary_of=STUB_\${name}_BINARY web_of=STUB_\${name}_WEB commit_of=STUB_\${name}_COMMIT
  web=\${!web_of:-$web}
  commit=\${!commit_of:-$(tr -d '\\n' < "$(dirname "$binary")/COMMIT")}
  root=$(mktemp -d "$stack/root.XXXXXX")
  cp -R "$web/." "$root/"
  printf '{"ok":true,"commit":"%s"}' "$commit" > "$root/healthz"
  log="$root.server"
  python3 -u -m http.server 0 --bind 127.0.0.1 --directory "$root" > "$log" 2>&1 &
  children+=($!)
  port=""
  for _ in $(seq 300); do
    [[ $(< "$log") =~ port\\ ([0-9]+) ]] && { port=\${BASH_REMATCH[1]}; break; }
    sleep 0.1
  done
  [ -n "$port" ] || give_up "the stand-in server of $name named no port within 30 s: $(< "$log")"
  DISPATCH_PORT=$port DISPATCH_WEB_DIST=$web "\${!binary_of:-$binary}" 600 &
  children+=($!)
  for _ in $(seq 300); do
    curl -fsS -o /dev/null "http://127.0.0.1:$port/healthz" 2>/dev/null && return 0
    sleep 0.1
  done
  give_up "the stand-in server of $name did not answer /healthz within 30 s"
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
echo 'export DISPATCH_E2E_REUSE_SERVERS=1'
wait
`,
  bunx: `#!/bin/bash
set -u
[ "\${1:-} \${2:-}" = "playwright test" ] || { echo "stand-in bunx: $*" >&2; exit 64; }
case " $* " in
  *" e2e/acceptance/release-smoke-precondition.spec.ts "*)
    status=$STUB_PRECONDITION
    printf '%s\\n' "$RELEASE_SMOKE_EARLIER_WEB" >> "$STUB_DIR/preconditions" ;;
  *)
    status=$STUB_ROW
    printf '%s\\n' "$*" >> "$STUB_DIR/rows"
    # A damaged result file: every result written before this row's run is overwritten.
    if [ -n "\${STUB_DAMAGE:-}" ]; then
      for written in "$(dirname "$PLAYWRIGHT_JSON_OUTPUT_NAME")"/rows.d/*; do
        [ -f "$written" ] && echo '"damaged"' > "$written"
      done
    fi ;;
esac
tests=""
[ "$status" = none ] || tests="{\\"status\\":\\"$status\\",\\"results\\":[{\\"status\\":\\"$status\\"}]}"
printf '{"suites":[{"title":"spec","specs":[{"title":"row","tests":[%s]}],"suites":[]}],"errors":[]}\\n' "$tests" > "$PLAYWRIGHT_JSON_OUTPUT_NAME"
[ "$status" = expected ]
`,
};

beforeAll(() => {
  if (sleepBinary === null) throw new Error("these rows need sleep on PATH");
  // The miniature repository: the four scripts the smoke runs, linked to this checkout's, in one
  // commit that the tag names.
  for (const path of [
    ".github/scripts/repo-paths.sh",
    "packages/envoy/scripts/extract-envoy-image.sh",
    "packages/dispatch/e2e/acceptance/release-smoke.sh",
    "packages/dispatch/e2e/acceptance/with-harness.sh",
  ]) {
    mkdirSync(dirname(join(mini, path)), { recursive: true });
    symlinkSync(join(repository, path), join(mini, path));
  }
  const git = ["git", "-c", "user.name=smoke", "-c", "user.email=smoke@example.invalid"];
  run([...git, "init", "--quiet"], mini);
  run([...git, "add", "."], mini);
  run([...git, "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "release"], mini);
  run([...git, "tag", tag], mini);
  tagCommit = run(["git", "rev-parse", `${tag}^{commit}`], mini);

  publish("tag", tagCommit, tagDigest);
  publish("other", otherCommit, otherDigest);

  mkdirSync(earlier);
  serverBinary(join(earlier, "envoy-dispatch"), "earlier build");
  webDist(join(earlier, "web"), "earlier");
  writeFileSync(join(earlier, "COMMIT"), `${earlierCommit}\n`);

  mkdirSync(unrelated);
  serverBinary(join(unrelated, "envoy-dispatch"), "built from the checkout");
  writeFileSync(join(unrelated, "COMMIT"), `${tagCommit}\n`);

  mkdirSync(bin);
  for (const [name, text] of Object.entries(standIns)) {
    writeFileSync(join(bin, name), text);
    chmodSync(join(bin, name), 0o755);
  }
});

/** The three readings of one Dispatch process, or of the build it should run. */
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
  readonly rows: readonly { readonly row: string; readonly result: string }[];
  readonly result: string;
}

/** What one stand-in Dispatch process runs in place of what the harness handed it. */
interface StandInServer {
  readonly binary?: string;
  readonly web?: string;
  readonly commit?: string;
}

interface Stub {
  /** The status the stand-in Playwright reports for each row, `expected` unless given. */
  readonly row?: string;
  readonly precondition?: string;
  /** Each reference `crane digest` answers, with its digest or `down` (no answer); the version
   *  tag and the commit tag both name the tag's digest unless given. */
  readonly tags?: Readonly<Record<string, string>>;
  readonly a?: StandInServer;
  readonly b?: StandInServer;
  /** The exit status of the stand-in `bun run build:contracts`, 0 unless given. */
  readonly contracts?: number;
  /** Whether each row's run overwrites the result files written before it. */
  readonly damage?: boolean;
}

interface Smoke {
  readonly code: number | null;
  readonly record: SmokeRecord | undefined;
  readonly stdout: string;
  readonly stderr: string;
  /** The command line of each row the stand-in Playwright ran. */
  readonly rowsRun: readonly string[];
  /** The earlier web dist each precondition run was given. */
  readonly preconditions: readonly string[];
  /** How many times the stand-in `bun run build:contracts` ran. */
  readonly contractBuilds: number;
  /** The environment the stand-in harness started with, or undefined where none started. */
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

async function smoke(args: readonly string[], stub: Stub = {}): Promise<Smoke> {
  const dir = mkdtempSync(join(fixtures, "run-"));
  const tmp = join(dir, "tmp");
  mkdirSync(tmp);
  for (const name of ["rows", "preconditions", "contracts"]) writeFileSync(join(dir, name), "");
  const tags = stub.tags ?? { [versionReference]: tagDigest, [`${image}:${tagCommit}`]: tagDigest };
  writeFileSync(
    join(dir, "tags"),
    Object.entries(tags)
      .map(([reference, digest]) => `${reference}\t${digest}\n`)
      .join("")
  );
  const result = await runSmokeChild(
    ["bash", join(mini, "packages/dispatch/e2e/acceptance/release-smoke.sh"), ...args],
    dir,
    {
      GITHUB_REPOSITORY: "example/legion",
      HOME: process.env.HOME ?? "",
      PATH: `${bin}:${process.env.PATH ?? "/usr/bin:/bin"}`,
      STUB_CONTRACTS_STATUS: String(stub.contracts ?? 0),
      STUB_DIR: dir,
      STUB_PRECONDITION: stub.precondition ?? "expected",
      STUB_REGISTRY: registry,
      STUB_ROW: stub.row ?? "expected",
      STUB_TAGS: join(dir, "tags"),
      ...(stub.damage === true ? { STUB_DAMAGE: "1" } : {}),
      ...serverEnvironment("A", stub.a),
      ...serverEnvironment("B", stub.b),
      TMPDIR: tmp,
    }
  );
  const lines = (name: string) => readFileSync(join(dir, name), "utf8").split("\n").filter(Boolean);
  const harnessFile = join(dir, "harness-env");
  const stdout = result.stdout.trim();
  return {
    code: result.code,
    contractBuilds: lines("contracts").length,
    harness: existsSync(harnessFile)
      ? Object.fromEntries(
          lines("harness-env")
            .filter((line) => line.includes("="))
            .map((line) => [line.slice(0, line.indexOf("=")), line.slice(line.indexOf("=") + 1)])
        )
      : undefined,
    preconditions: lines("preconditions"),
    record: stdout === "" ? undefined : (JSON.parse(stdout) as SmokeRecord),
    rowsRun: lines("rows"),
    stderr: result.stderr,
    stdout,
  };
}

const row = "e2e/smoke.e2e.ts:an anonymous user is sent to Google sign-in";
const earlierRow = "e2e/two-builds.multiprocess.e2e.ts:a missing asset answers 404";

/** The verdict a run's record and exit code give, with each row's. */
const verdict = (run: Smoke) => ({
  code: run.code,
  digest_served: run.record?.digest_served,
  digest_wanted: run.record?.digest_wanted,
  result: run.record?.result,
  rows: run.record?.rows.map((each) => `${each.row} ${each.result}`),
});

/** The readings of a process that differ from its build's. */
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
      const passed = await smoke([tag, row]);
      expect(verdict(passed), passed.stderr).toEqual({
        code: 0,
        digest_served: tagDigest,
        digest_wanted: tagDigest,
        result: "PASS",
        rows: [`${row} PASS`],
      });
      expect(passed.stdout.split("\n")).toHaveLength(1);
      expect(passed.record).toMatchObject({
        commit_tag_digest: tagDigest,
        digest_wanted_from: versionReference,
        earlier_commit: null,
        rows_commit: tagCommit,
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

  // Each reading of Dispatch A broken alone: the run reads the digest served as UNKNOWN, never the
  // tag's, runs no row, and still takes and records the other two readings.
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

  test(
    "with --earlier, Dispatch B runs the earlier build, its commit is recorded, and a failed precondition leaves each row unrun and UNKNOWN",
    async () => {
      const held = await smoke([tag, earlierRow, "--earlier", earlier]);
      expect(verdict(held), held.stderr).toMatchObject({
        code: 0,
        digest_served: tagDigest,
        result: "PASS",
        rows: [`${earlierRow} PASS`],
      });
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
      expect(held.preconditions).toEqual([join(earlier, "web")]);
      expect(held.harness).toMatchObject({
        DISPATCH_E2E_BINARY_B: join(earlier, "envoy-dispatch"),
        DISPATCH_E2E_PROCESSES: "2",
        DISPATCH_E2E_WEB_DIST_B: join(earlier, "web"),
      });

      const refused = await smoke([tag, earlierRow, "--earlier", earlier], {
        precondition: "unexpected",
      });
      expect(verdict(refused), refused.stderr).toMatchObject({
        code: 2,
        result: "UNKNOWN",
        rows: [`${earlierRow} UNKNOWN`],
      });
      expect(refused.rowsRun).toEqual([]);
    },
    rowLimit("short", "short")
  );

  // Each reading of Dispatch B broken alone, the page by --no-earlier-page, under which B serves
  // A's page: the rows are UNKNOWN, and neither a precondition nor a row runs.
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

  test(
    "a requested row whose result cannot be read is UNKNOWN, and the run does not pass on the rows left",
    async () => {
      const second = "e2e/smoke.e2e.ts:a second row";
      const damaged = await smoke([tag, row, second], { damage: true });
      expect(verdict(damaged), damaged.stderr).toMatchObject({
        code: 2,
        result: "UNKNOWN",
        rows: [`${row} UNKNOWN`, `${second} PASS`],
      });
    },
    rowLimit("short")
  );

  test(
    "a contracts build that fails reads UNKNOWN and starts no stack",
    async () => {
      const unbuilt = await smoke([tag, row], { contracts: 1 });
      expect(verdict(unbuilt), unbuilt.stderr).toMatchObject({
        code: 2,
        result: "UNKNOWN",
        rows: [`${row} UNKNOWN`],
      });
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
