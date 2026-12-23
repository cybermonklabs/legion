import { afterAll, expect, test } from "bun:test";
import {
  existsSync,
  lstatSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const pod = fileURLToPath(new URL("../tools/job/pod.sh", import.meta.url));
const scratch = mkdtempSync(join(tmpdir(), "pod-selection-"));
afterAll(() => rmSync(scratch, { force: true, recursive: true }));

// CI places some browser targets in a test-x86_64 or test-arm64 leg, so the targets a replay runs
// are every leg's labels among the suite's, not test-browser's alone.
test("the selected targets are every leg's labels among the universe's", () => {
  const p = "//packages/dispatch";
  const selection = join(scratch, "selection.json");
  writeFileSync(
    selection,
    JSON.stringify({
      legs: {
        "test-arm64": [{ labels: ["//tools/quality:census_test"] }],
        "test-browser": [{ labels: [`${p}:e2e_full_shard_1`] }],
        "test-x86_64": [{ labels: [`${p}:e2e_visual`, "//packages/envoy:go_test"] }],
      },
    })
  );
  const universe = join(scratch, "universe.txt");
  writeFileSync(universe, `${p}:e2e_visual\n${p}:e2e_full_shard_1\n${p}:e2e_full_shard_2\n`);
  const ran = Bun.spawnSync(
    ["bash", "-c", 'source "$1" && selected_labels "$2" "$3"', "bash", pod, selection, universe],
    { stderr: "pipe", stdout: "pipe" }
  );
  expect(ran.stderr.toString()).toBe("");
  expect(ran.stdout.toString()).toBe(`${p}:e2e_full_shard_1\n${p}:e2e_visual\n`);
  expect(ran.exitCode).toBe(0);
});

const shard = "//packages/dispatch:e2e_full_shard_1";
const docs = "//docs/site:build";
const buildCalls = ["publish Bun", "build api_generated", "bundle contracts"];
const docsCalls = ["install Chromium", "initdb", "start Postgres", "install vector"];
for (const [name, labels, fault, calls] of [
  ["a browser-only leg starts no docs preparation", [shard], "", buildCalls],
  [
    "a leg with a docs target installs its browser and starts its database",
    [shard, docs],
    "",
    [...buildCalls, ...docsCalls, "stop Postgres"],
  ],
  [
    "a docs-only leg never stages Dispatch OpenAPI",
    [docs],
    "",
    ["publish Bun", ...docsCalls, "stop Postgres"],
  ],
  ["a failed tag query refuses preparation even if it printed a label", [docs], "query", []],
  ["a failed contracts query refuses preparation", [shard], "contracts", []],
  [
    "a failed docs browser install starts no database",
    [docs],
    "install",
    ["publish Bun", "install Chromium"],
  ],
  [
    "a failed database start stops its own postmaster",
    [docs],
    "postgres",
    ["publish Bun", ...docsCalls.slice(0, 3), "stop Postgres"],
  ],
] as const) {
  test(name, () => {
    const tree = mkdtempSync(join(scratch, "prepare-"));
    const artifacts = [
      "generated/dispatch-api-v1/openapi.json",
      "generated/dispatch-api-v2/openapi.json",
      "src/dispatch-api.generated.ts",
      "src/dispatch-api-v2.generated.ts",
    ];
    for (const [i, path] of artifacts.entries()) {
      const source = join(tree, `bazel-output-${i}`);
      const output = join(
        tree,
        "bazel-bin/packages/contracts/api_generated/packages/contracts",
        path
      );
      mkdirSync(dirname(output), { recursive: true });
      writeFileSync(source, `${path}\n`, { mode: 0o444 });
      symlinkSync(source, output);
    }
    mkdirSync(join(tree, "packages/contracts"), { recursive: true });
    mkdirSync(join(tree, "docs/site"), { recursive: true });
    writeFileSync(join(tree, "runnable.txt"), `${labels.join("\n")}\n`);
    const result = Bun.spawnSync(
      [
        "bash",
        "-c",
        String.raw`
source "$1" || exit
cd "$2" || exit
fault=$3 expected_labels=$4
unset LEGION_TEST_PG_DSN
umask 022
bazel() {
  case "$*" in
    "query --output=label somepath(set($expected_labels ), //packages/dispatch:e2e_data)")
      if [[ "$expected_labels" == *//packages/dispatch:e2e_full_shard_1* ]]; then
        printf '%s\n' //packages/dispatch:e2e_full_shard_1 //packages/dispatch:e2e_data
      fi
      [[ "$fault" != contracts ]] ;;
    "query --output=label attr(tags, '[\[, ]leg-prepare:docs-chromium[,\]]', set($expected_labels ))")
      if [[ "$expected_labels" == *//docs/site:build* ]]; then echo //docs/site:build; fi
      [[ "$fault" != query ]] ;;
    "run --config=ci //bazel/tools:publish_bun_checkout") echo "publish Bun" ;;
    "build --config=ci //packages/contracts:api_generated") echo "build api_generated" ;;
    "info --config=ci bazel-bin") echo "$PWD/bazel-bin" ;;
    *) echo "unexpected Bazel call: $*" >&2; return 90 ;;
  esac
}
bun() {
  [[ "$PWD" == */packages/contracts && "$*" == "run build:dispatch" &&
     "$DISPATCH_OPENAPI_PREBUILT" == 1 &&
     -f generated/dispatch-api-v1/openapi.json && -f generated/dispatch-api-v2/openapi.json ]] || return 91
  echo "bundle contracts"
}
bunx() {
  [[ "$PWD" == */docs/site && "$*" == "playwright install chromium" ]] || return 92
  echo "install Chromium"
  [[ "$fault" != install ]]
}
initdb() {
  [[ "$*" == "-D $PWD/docs-db/data -U postgres --auth=trust --no-sync -E UTF8" ]] || return 93
  echo initdb
  mkdir -p "$2"
}
pg_ctl() {
  [[ "$1 $2" == "-D $PWD/docs-db/data" ]] || return 94
  case "$*" in
    *"listen_addresses=127.0.0.1 "*" -w start")
      echo "start Postgres"
      : > "$2/postmaster.pid"
      [[ "$fault" != postgres ]] ;;
    *" -m fast -w stop")
      echo "stop Postgres"
      rm "$2/postmaster.pid" ;;
    *) echo "unexpected pg_ctl call: $*" >&2; return 95 ;;
  esac
}
psql() {
  [[ "$*" == "postgres://postgres@127.0.0.1:55432/template1?sslmode=disable -X -v ON_ERROR_STOP=1 -c create extension vector" ]] || return 96
  echo "install vector"
}
status=0
if ! contracts=$(browser_contract_targets runnable.txt); then
  echo "query for Dispatch browser inputs failed" >&2
  exit 1
fi
prepare_browser runnable.txt "$PWD/docs-db" "$contracts" || status=$?
openapi_paths > openapi-paths.txt || exit
printenv LEGION_TEST_PG_DSN || true
stop_docs_postgres || exit
exit "$status"
`,
        "bash",
        pod,
        tree,
        fault,
        labels.join(" "),
      ],
      { stderr: "pipe", stdout: "pipe" }
    );
    const output = result.stdout.toString();
    const steps = new Set([...buildCalls, ...docsCalls, "stop Postgres"]);
    expect(output.split("\n").filter((line) => steps.has(line))).toEqual([...calls]);
    expect(result.exitCode).toBe(fault ? 1 : 0);
    if (fault) {
      expect(result.stderr.toString()).toContain(
        {
          contracts: "query for Dispatch browser inputs failed",
          query: "bazel query for leg-prepare:docs-chromium failed",
          install: "docs/site's Chromium install failed",
          postgres: "docs/site's PostgreSQL did not start",
        }[fault]
      );
    } else {
      expect(result.stderr.toString()).toBe("");
    }
    for (const path of artifacts) {
      const copy = join(tree, "packages/contracts", path);
      if (!fault && labels.some((label) => label === shard)) {
        const stat = lstatSync(copy);
        expect(stat.isFile()).toBe(true);
        expect(stat.mode & 0o200).toBe(0o200);
        expect(readFileSync(copy, "utf8")).toBe(`${path}\n`);
      } else {
        expect(existsSync(copy)).toBe(false);
      }
    }
    if (fault !== "contracts") {
      const paths = labels.some((label) => label === shard)
        ? artifacts.map((path) => `packages/contracts/${path}`)
        : ["none"];
      expect(readFileSync(join(tree, "openapi-paths.txt"), "utf8")).toBe(`${paths.join("\n")}\n`);
    }
    expect(output.includes("postgres://postgres@127.0.0.1:55432/postgres?sslmode=disable")).toBe(
      labels.some((label) => label === docs) && !fault
    );
  });
}

// A commit that ships dispatch-browser-runtime-inputs.sh runs its own copy; one that predates it
// runs the launcher's copy, the text pod.sh takes as its second argument.
for (const [name, own, ran] of [
  ["the tree's own runtime script runs where the tree has one", true, "own"],
  ["the launcher's copy runs where the tree has no runtime script", false, "launcher"],
] as const) {
  test(name, () => {
    const tree = mkdtempSync(join(scratch, "tree-"));
    const writes = (who: string) => `printf '${who} %s\\n' "$*" > "$2"\n`;
    if (own) {
      mkdirSync(join(tree, ".github/scripts"), { recursive: true });
      writeFileSync(
        join(tree, ".github/scripts/dispatch-browser-runtime-inputs.sh"),
        writes("own")
      );
    }
    const rc = join(scratch, `${ran}.bazelrc`);
    const result = Bun.spawnSync(
      [
        "bash",
        "-c",
        'source "$1" && cd "$2" && browser_runtime_inputs "$3" "$4" dispatch',
        "bash",
        pod,
        tree,
        writes("launcher"),
        rc,
      ],
      { stderr: "pipe", stdout: "pipe" }
    );
    expect(result.stderr.toString()).toBe("");
    expect(result.exitCode).toBe(0);
    expect(readFileSync(rc, "utf8")).toBe(`${ran} --bazelrc ${rc}\n`);
  });
}

test("a docs-only leg keys the container without invoking the Dispatch runtime identity", () => {
  const tree = mkdtempSync(join(scratch, "docs-runtime-"));
  const rc = join(tree, "runtime.bazelrc");
  const result = Bun.spawnSync(
    [
      "bash",
      "-c",
      String.raw`
source "$1" && cd "$2" || exit
export BROWSER_IMAGE="example/browser@sha256:test" BROWSER_CONTAINER_OPTIONS="--user 1001"
# Capture and check the full CLI before letting the stub write its one output.
bazel() {
  [[ $# == 11 && "$1 $2 $3 $4 $5" == "run --config=ci //tools/bazelci/cmd/runtime-inputs -- services" &&
    "$6 $7" == '--images-json {"container":"example/browser@sha256:test"}' &&
    "$8 $9" == '--settings-json {"container":{"options":"--user 1001"}}' ]] || exit 98
  shift 9
  [[ "$1" == --bazelrc ]] || exit 98
  printf 'container only\n' > "$2"
}
browser_runtime_inputs "exit 97" "$3" ""
`,
      "bash",
      pod,
      tree,
      rc,
    ],
    { stderr: "pipe", stdout: "pipe" }
  );
  expect(result.stderr.toString()).toBe("");
  expect(result.exitCode).toBe(0);
  expect(readFileSync(rc, "utf8")).toBe("container only\n");
});
