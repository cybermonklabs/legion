/** What `e2e/acceptance/release-smoke.sh`, the smoke of one released Dispatch image, decides from
 *  what it reads: the digest the registry names for the tag's image, the digest of the image whose
 *  server the stack's Dispatch process runs, the earlier-page precondition and each row's report.
 *
 *  Every row runs the real script, and the real `with-harness.sh` and `extract-envoy-image.sh`
 *  beside it, from a miniature repository whose one commit carries the tag. Stand-ins of `crane`,
 *  `bun` and `bunx` stand ahead of PATH. The stand-in `crane` serves two images from files: the
 *  tag's, and another release's. The stand-in `bun` is the stack `e2e/harness-up.ts` would start:
 *  for each Dispatch process, a server process run from the binary the harness was handed (a copy
 *  of `sleep` that names its port, which is what the script finds and hashes) and an HTTP server
 *  on that port that answers `/healthz` with the commit beside the binary and serves the web dist
 *  the harness was handed. The stand-in `bunx` is Playwright: it writes the JSON report of the
 *  status the row asks for, for the precondition spec and for each row, and records each run. */

import { beforeAll, expect, test } from "bun:test";
import {
  appendFileSync,
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  readFileSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { dirname, join } from "node:path";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";

const repository = join(import.meta.dir, "../../../..");
const fixtures = temporaryDirectory("release-smoke-fixtures");
const directories = temporaryDirectories("release-smoke");

const tag = "legion-envoy-v1.2.3";
const image = "ghcr.io/example/legion/envoy";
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
    awk -F '\\t' -v reference="$2" '$1 == reference { print $2; found = 1 } END { exit !found }' "$STUB_REGISTRY/tags" ||
      { echo "MANIFEST_UNKNOWN: $2" >&2; exit 1; } ;;
  config) printf '{"config":{"Labels":{"org.opencontainers.image.revision":"%s"}}}\\n' "$(cat "$STUB_REGISTRY/\${digest#sha256:}/commit")" ;;
  export) cat "$STUB_REGISTRY/\${digest#sha256:}/image.tar" ;;
  *) echo "stand-in crane: $*" >&2; exit 64 ;;
esac
`,
  bun: `#!/bin/bash
set -u
[ "\${1:-}" = e2e/harness-up.ts ] || { echo "stand-in bun: $*" >&2; exit 64; }
env > "$STUB_DIR/harness-env"
stack=$(mktemp -d)
children=()
stop() { kill "\${children[@]}" 2>/dev/null; wait 2>/dev/null; rm -rf "$stack"; exit 0; }
trap stop TERM INT
serve() {
  local binary=$1 web=$2 root
  root=$(mktemp -d "$stack/root.XXXXXX")
  cp -R "$web/." "$root/"
  printf '{"ok":true,"commit":"%s"}' "$(tr -d '\\n' < "$(dirname "$binary")/COMMIT")" > "$root/healthz"
  port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
  python3 -m http.server "$port" --bind 127.0.0.1 --directory "$root" > /dev/null 2>&1 &
  children+=($!)
  DISPATCH_PORT=$port DISPATCH_WEB_DIST=$web "\${STUB_SERVER_BINARY:-$binary}" 600 &
  children+=($!)
  until curl -fsS -o /dev/null "http://127.0.0.1:$port/healthz"; do sleep 0.1; done
}
if [ "\${DISPATCH_E2E_PROCESSES:-1}" = 2 ]; then
  serve "$DISPATCH_E2E_BINARY_B" "\${DISPATCH_E2E_WEB_DIST_B:-$DISPATCH_E2E_WEB_DIST}"
  b=$port
  serve "$DISPATCH_E2E_SERVER_BIN" "$DISPATCH_E2E_WEB_DIST"
  echo "export DISPATCH_E2E_PORT=$port DISPATCH_E2E_PORT_A=$port DISPATCH_E2E_PORT_B=$b"
else
  serve "$DISPATCH_E2E_SERVER_BIN" "$DISPATCH_E2E_WEB_DIST"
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
    printf '%s\\n' "$*" >> "$STUB_DIR/rows" ;;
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

  // `tags` maps each reference `crane digest` answers to its digest; the other image has no tag.
  publish("tag", tagCommit, tagDigest);
  publish("other", otherCommit, otherDigest);
  writeFileSync(join(registry, "tags"), `${image}:${tagCommit}\t${tagDigest}\n`);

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

interface SmokeRecord {
  readonly tag: string;
  readonly digest_wanted: string;
  readonly digest_served: string;
  readonly earlier_commit: string | null;
  readonly rows: readonly { readonly row: string; readonly result: string }[];
  readonly result: string;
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
  /** The environment the stand-in harness started with, or undefined where none started. */
  readonly harness: Readonly<Record<string, string>> | undefined;
}

async function smoke(
  args: readonly string[],
  stub: { readonly row?: string; readonly precondition?: string; readonly server?: string } = {}
): Promise<Smoke> {
  const dir = directories();
  const tmp = join(dir, "tmp");
  mkdirSync(tmp);
  writeFileSync(join(dir, "rows"), "");
  writeFileSync(join(dir, "preconditions"), "");
  const result = await runBounded({
    argv: ["bash", join(mini, "packages/dispatch/e2e/acceptance/release-smoke.sh"), ...args],
    bound: "short",
    cwd: dir,
    env: {
      GITHUB_REPOSITORY: "example/legion",
      HOME: process.env.HOME ?? "",
      PATH: `${bin}:${process.env.PATH ?? "/usr/bin:/bin"}`,
      STUB_DIR: dir,
      STUB_PRECONDITION: stub.precondition ?? "expected",
      STUB_REGISTRY: registry,
      STUB_ROW: stub.row ?? "expected",
      ...(stub.server === undefined ? {} : { STUB_SERVER_BINARY: stub.server }),
      TMPDIR: tmp,
    },
    from: import.meta.url,
  });
  const harnessFile = join(dir, "harness-env");
  const stdout = result.stdout.trim();
  return {
    code: result.code,
    harness: existsSync(harnessFile)
      ? Object.fromEntries(
          readFileSync(harnessFile, "utf8")
            .split("\n")
            .filter((line) => line.includes("="))
            .map((line) => [line.slice(0, line.indexOf("=")), line.slice(line.indexOf("=") + 1)])
        )
      : undefined,
    preconditions: readFileSync(join(dir, "preconditions"), "utf8").split("\n").filter(Boolean),
    record: stdout === "" ? undefined : (JSON.parse(stdout) as SmokeRecord),
    rowsRun: readFileSync(join(dir, "rows"), "utf8").split("\n").filter(Boolean),
    stderr: result.stderr,
    stdout,
  };
}

const row = "e2e/smoke.e2e.ts:an anonymous user is sent to Google sign-in";

/** The verdict a run's record and exit code give, with each row's. */
const verdict = (run: Smoke) => ({
  code: run.code,
  digest_served: run.record?.digest_served,
  digest_wanted: run.record?.digest_wanted,
  result: run.record?.result,
  rows: run.record?.rows.map((each) => `${each.row} ${each.result}`),
});

test(
  "a stack that serves the tag's image and a row that passes exit 0, recording both digests",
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
    expect(passed.record?.tag).toBe(tag);
    expect(passed.record?.earlier_commit).toBeNull();
    expect(passed.rowsRun).toHaveLength(1);
    expect(passed.rowsRun[0]).toContain("e2e/smoke.e2e.ts");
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

test(
  "a stack whose Dispatch process runs no image's binary serves an UNKNOWN digest, never the tag's",
  async () => {
    const blind = await smoke([tag, row], { server: join(unrelated, "envoy-dispatch") });
    expect(verdict(blind), blind.stderr).toEqual({
      code: 2,
      digest_served: "UNKNOWN",
      digest_wanted: tagDigest,
      result: "UNKNOWN",
      rows: [`${row} UNKNOWN`],
    });
    expect(blind.rowsRun).toEqual([]);
  },
  rowLimit("short")
);

test(
  "a tag whose image the registry names no digest for reads UNKNOWN and starts no stack",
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

const earlierRow = "e2e/two-builds.multiprocess.e2e.ts:a missing asset answers 404";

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

test(
  "--no-earlier-page starts Dispatch B with the earlier server and no web dist of its own",
  async () => {
    const control = await smoke([tag, earlierRow, "--earlier", earlier, "--no-earlier-page"], {
      precondition: "unexpected",
    });
    expect(control.code, control.stderr).toBe(2);
    expect(control.harness?.DISPATCH_E2E_BINARY_B).toBe(join(earlier, "envoy-dispatch"));
    expect(control.harness?.DISPATCH_E2E_WEB_DIST_B).toBeUndefined();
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
