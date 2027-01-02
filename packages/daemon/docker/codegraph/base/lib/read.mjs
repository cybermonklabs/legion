// read: how the launcher runs a read action in a checkout whose index came from a base (its index directory holds
// base-receipt.json), so that one hour after a mark no answer from a withdrawn generation leaves the pod (INFRA-6812
// R20). Before the read, and again before releasing any byte of its output, it refreshes the marks of the receipt's
// chain when they are older than one hour. A withdrawn generation before the read runs the pod step again, under the
// pod build lock, with another base; without one, and for a generation found withdrawn after the read ran, it prints
// the state line base-withdrawn and exits 6 with no output.
//
//   read <checkout> -- <codegraph arguments>
//   marks [--max-age <seconds>]      the gc loop's read of every chain the pod knows (every 30 minutes)
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { noteNamed } from "./census.mjs";
import { codegraphCli } from "./engine.mjs";
import {
  bucketNames,
  knownChains,
  readChains,
  readReceipts,
  stale,
  withdrawnOf,
} from "./marks.mjs";
import { storeRoot } from "./podstore.mjs";
import { receiptFor, stateLine } from "./prepare.mjs";
import { openBackend } from "./store.mjs";
import { pausePoint } from "./testhooks.mjs";

export const BASE_WITHDRAWN = 6;

// The checkout's index directory as the launcher names it: CODEGRAPH_DIR when it is one plain component, else .codegraph.
export function indexDirOf(top, env) {
  const name = env.CODEGRAPH_DIR;
  const plain = name && name !== "." && !name.includes("..") && !/[/\\]/.test(name);
  return path.join(top, plain ? name : ".codegraph");
}

// The receipts a read checks for the checkout (readReceipts over receiptFor), or null when its index came from no base.
function receiptsOf(top, env) {
  const dir = indexDirOf(top, env);
  const receipts = readReceipts(dir, receiptFor(dir));
  return receipts.length ? receipts : null;
}

// Whether a generation of receipts is withdrawn: that receipt, else null. An unreadable mark is no withdrawal here.
async function withdrawnIn(receipts, env) {
  try {
    return receipts ? await withdrawnOf(receipts, env) : null;
  } catch {
    return null;
  }
}

// Runs the pod step again for the checkout under the pod build lock, as the launcher runs intercept: its receipts when
// the index then comes from a generation that is not withdrawn, else null.
async function prepareAgain(top, env) {
  const cli = codegraphCli(env);
  const libexec = path.dirname(cli);
  const lock = path.join(libexec, "codegraph-build-lock.py");
  const intercept = path.join(libexec, "codegraph-base", "intercept");
  if (fs.existsSync(lock) && fs.existsSync(intercept))
    spawnSync("python3", ["-I", lock, intercept, "index", top], { env, stdio: ["ignore", 2, 2] });
  else {
    const { intercept: run } = await import("./intercept.mjs");
    await run(["index", top], env);
  }
  const receipts = receiptsOf(top, env);
  return receipts && !(await withdrawnOf(receipts, env)) ? receipts : null;
}

function withdrawnLine(receipt, env, top) {
  noteNamed(env, top, receipt.repositoryId, "state-line");
  return `${stateLine({ state: "base-withdrawn", repo: receipt.repo, engineHash: receipt.engineHash })}; generation ${receipt.generation} is withdrawn\n`;
}

export async function main(args, env = process.env) {
  const at = args.indexOf("--");
  if (at !== 1) {
    process.stderr.write("usage: codegraph-base read <checkout> -- <codegraph arguments>\n");
    return 2;
  }
  const top = args[0];
  const cliArgs = args.slice(at + 1);
  const cli = codegraphCli(env);
  let receipt = receiptsOf(top, env);
  if (receipt) {
    const withdrawn = await withdrawnIn(receipt, env);
    if (withdrawn) {
      process.stderr.write(withdrawnLine(withdrawn, env, top));
      const again = await prepareAgain(top, env);
      if (!again) {
        // No other usable base: the checkout stays on the withdrawn one and answers nothing (the last line says so).
        process.stderr.write(withdrawnLine(withdrawn, env, top));
        return BASE_WITHDRAWN;
      }
      receipt = again;
    }
  }
  const result = spawnSync(cli, cliArgs, {
    env,
    stdio: ["inherit", "pipe", "pipe"],
    maxBuffer: 1 << 30,
  });
  if (result.error) {
    process.stderr.write(`codegraph: cannot run ${cli}: ${result.error.message}\n`);
    return 127;
  }
  // A test pauses here, between the read and the release of its output (lib/testhooks.mjs).
  await pausePoint("read-before-output", env);
  if (receipt) {
    const withdrawn = await withdrawnIn(receipt, env);
    if (withdrawn) {
      process.stderr.write(withdrawnLine(withdrawn, env, top));
      return BASE_WITHDRAWN;
    }
  }
  if (result.stderr?.length) process.stderr.write(result.stderr);
  if (result.stdout?.length) process.stdout.write(result.stdout);
  return result.status ?? 128 + (os.constants.signals[result.signal] || 0);
}

export async function marksMain(args, env = process.env) {
  let maxAgeMs = 0;
  for (let i = 0; i < args.length; i++) {
    if (args[i] === "--max-age" && i + 1 < args.length) maxAgeMs = Number(args[++i]) * 1000;
    else {
      process.stderr.write(`codegraph-base marks: unknown argument at position ${i + 1}\n`);
      return 2;
    }
  }
  const root = storeRoot(env);
  const buckets = bucketNames(env);
  const keys = knownChains(root).filter(
    (key) => !maxAgeMs || stale(root, key, buckets, Date.now(), maxAgeMs)
  );
  if (keys.length === 0) {
    process.stdout.write(`${JSON.stringify({ state: "nothing-to-read", chains: 0 })}\n`);
    return 0;
  }
  const backend = openBackend(env.CODEGRAPH_BASES_BACKEND || "gcs", env);
  const counts = await readChains({ backend, buckets, root, keys, now: Date.now });
  process.stdout.write(
    `${JSON.stringify({ state: counts.failed ? "partial" : "read", chains: keys.length, ...counts })}\n`
  );
  return counts.failed ? 1 : 0;
}
