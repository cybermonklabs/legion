// codegraph-base: pods start their CodeGraph index of a listed repository from a centrally built base of its default
// branch (INFRA-6812). Runs on the image's Node (/opt/codegraph/node) with no dependency beyond the installed engine.
//
//   classify [--refresh] [<dir>]              0 listed, 10 unlisted, 2 error; one JSON line. --refresh: as R10 before a
//                                             full build, refresh the list from the buckets for a checkout that the
//                                             local lists do not name (the launcher, before a read without an index)
//   prepare [<dir>]                           0 ready, 3 base-missing, 4 disk-low, 5 check-failed, 10 unlisted, 2 error
//   check [<dir>]                             content check of the current index: 0 match, 5 mismatch
//   index-ready <db>                          0 when db is an index (a database with CodeGraph's schema), 1 when not:
//                                             intercept's test (check.mjs indexReady), which the launcher asks before
//                                             a read or a sync
//   intercept <codegraph command line>        the launcher's full builds, under the pod's build lock: none in a listed
//                                             checkout, CodeGraph's CLI in any other
//   build --repo ... --repository-id ... --branch ... (--production-buckets|--test-buckets) <west>,<central> [--backend file://<dir>]
//   count-full-builds --since <RFC3339> <dir>...  0 with a total, 1 UNKNOWN (an index it finds and cannot read, or
//                                             none at all), 2 error
//   sample-full-builds [--interval <s>] [--duration <s>]  each full build's action and process ID, one JSON line each
//   gc                                        one gc pass over the pod store (R5); one JSON line
//   gc-loop [--ensure]                        the pod store's gc loop: its state (0 running, 3 stopped), or start it
//   store-state [--json]                      the pod store's census (c-r19): per repository its counted bytes, limit
//                                             and bases; one JSON line. 0 ok, 1 a repository unread, 3 no store or empty
//   census-report [--log]                     the gc loop's census lines of this pod now (lib/census.mjs), on stdout;
//                                             --log writes them where the loop does (the container log)
//   census --consumers <file> [--started-after <RFC3339>] [--window <min>] [--timeout <s>]  the f2 census of the
//                                             consumer pods from their logs (c-r10-count, c-r19): 0 PASS, 1 FAIL,
//                                             3 UNKNOWN, 2 usage
//
// The pod store is CODEGRAPH_BASES_STORE when it is set (sami-devbox host sessions set it), else
// /legion/scratch/data/codegraph-shared where /legion/scratch/data exists, else /work/.codegraph-shared where /work
// exists, else $XDG_CACHE_HOME/codegraph-shared.
//
// Output names counts, digests and the checkout's own paths; never a path or line of the repository's files.
import path from "node:path";
import { checkIndex, indexReady } from "./lib/check.mjs";
import { loadConfig } from "./lib/config.mjs";
import { engineRoot, loadEngine } from "./lib/engine.mjs";
import { ClassifyError, classify } from "./lib/origin.mjs";
import { localSources } from "./lib/podstore.mjs";
import { EXIT, prepare } from "./lib/prepare.mjs";
import { errorReason } from "./lib/reason.mjs";

function print(value) {
  process.stdout.write(`${JSON.stringify(value)}\n`);
}

// A subcommand in a module of its own, loaded only when it runs: the module exports main(args, env) -> exit code.
export function lazy(file) {
  return async (args, env) => (await import(new URL(file, import.meta.url))).main(args, env);
}

// check and plain classify read no bucket: the list is the baked copy or the one held in the store, whichever is newer.
function where(dir, env) {
  return classify(dir ?? process.cwd(), localSources(env, loadConfig(env)), env);
}

const COMMANDS = {
  async classify(args, env) {
    const refresh = args[0] === "--refresh";
    const dir = (refresh ? args[1] : args[0]) ?? process.cwd();
    try {
      const found = refresh
        ? await (await import("./lib/intercept.mjs")).admit(dir, env)
        : where(dir, env);
      print(found);
      return found.state === "listed" ? 0 : 10;
    } catch (error) {
      if (!(error instanceof ClassifyError)) throw error;
      print({ state: "error", reason: errorReason(error) });
      return 2;
    }
  },
  async prepare(args, env) {
    const receipt = await prepare(args[0] ?? process.cwd(), env);
    print(receipt);
    return EXIT[receipt.state] ?? 2;
  },
  async check(args, env) {
    let found;
    try {
      found = where(args[0], env);
    } catch (error) {
      print({ state: "error", reason: errorReason(error) });
      return 2;
    }
    const engine = loadEngine(engineRoot(env), env);
    try {
      const result = checkIndex({
        db: path.join(found.indexDir, "codegraph.db"),
        root: found.root,
        engine,
        env,
      });
      print({ state: result.ok ? "match" : "mismatch", engineHash: engine.hash, ...result });
      return result.ok ? 0 : 5;
    } catch {
      print({ state: "error", reason: "cannot read the index" });
      return 2;
    }
  },
  "index-ready": async (args) => (args[0] && indexReady(args[0]) ? 0 : 1),
  intercept: async (args, env) => (await import("./lib/intercept.mjs")).intercept(args, env),
  async build(args, env) {
    const { code, result } = await (await import("./lib/build.mjs")).build(args, env);
    if (code !== 0 && result.reason)
      process.stderr.write(`codegraph-base build: ${result.reason}\n`);
    print(result);
    return code;
  },
  async "count-full-builds"(args, env) {
    const { code, result } = (await import("./lib/count.mjs")).countFullBuilds(args, env);
    print(result);
    return code;
  },
  async "sample-full-builds"(args, env) {
    const { code, result } = await (await import("./lib/count.mjs")).sampleFullBuilds(args, env);
    print(result);
    return code;
  },
  trigger: lazy("./trigger.mjs"),
  gc: async (args, env) => (await import("./lib/gc.mjs")).main(["gc", ...args], env),
  "gc-loop": async (args, env) => (await import("./lib/gc.mjs")).main(["gc-loop", ...args], env),
  "store-state": async (args, env) =>
    (await import("./lib/gc.mjs")).main(["store-state", ...args], env),
  // INFRA-6812 f3: the engine gate (R12), withdrawal (R20) and the consumer count by engine (R32).
  engine: async (args, env) => (await import("./lib/gate.mjs")).engineMain(args, env),
  gate: lazy("./lib/gate.mjs"),
  withdraw: lazy("./lib/withdraw.mjs"),
  marks: async (args, env) => (await import("./lib/read.mjs")).marksMain(args, env),
  read: lazy("./lib/read.mjs"),
  "count-engines": lazy("./lib/count-engines.mjs"),
  // INFRA-6812 f2: the census of the consumer pods after the rollout (c-r10-count, c-r19), from the pods' own lines.
  "census-report": async (args, env) =>
    (await import("./lib/gc.mjs")).main(["census-report", ...args], env),
  census: lazy("./lib/census-collect.mjs"),
};

async function main() {
  const [command, ...args] = process.argv.slice(2);
  const run = COMMANDS[command];
  if (!run) {
    process.stderr.write(
      `usage: codegraph-base ${Object.keys(COMMANDS).join("|")} ...\n` +
        "The pod store is CODEGRAPH_BASES_STORE when it is set, else /legion/scratch/data/codegraph-shared, " +
        "/work/.codegraph-shared or $XDG_CACHE_HOME/codegraph-shared.\n"
    );
    return 2;
  }
  return run(args, process.env);
}

main().then(
  (code) => process.exit(code),
  (error) => {
    process.stderr.write(`codegraph-base: ${errorReason(error)}\n`);
    process.exit(2);
  }
);
