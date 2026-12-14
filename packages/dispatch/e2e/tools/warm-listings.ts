/** Fill the harness's listing cache before Bun starts its test workers. Bun and Playwright
 * cannot share one Playwright listing among many Bun processes (INFRA-7720 R4); this step and
 * the workers use the same content keys. Each listing keeps its own subprocess bound.
 *
 * `test:harness` passes its argv here and to `bun test`. Only test file paths select listings;
 * Bun's flags and their values are not passed to Playwright or to the listing scheduler.
 */
import { statSync } from "node:fs";
import { isAbsolute, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import {
  type HarnessListing,
  harnessListings,
  readHarnessListing,
} from "../__tests__/harness-listings";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));

// Bun test options whose value can be a separate argument. In particular, --preload and
// --reporter-outfile can name existing files but do not select those files for testing.
const optionsWithValues: Record<string, true> = {
  "-t": true,
  "--test-name-pattern": true,
  "--preload": true,
  "--reporter": true,
  "--reporter-outfile": true,
  "--coverage-reporter": true,
  "--coverage-dir": true,
  "--path-ignore-patterns": true,
  "--timings": true,
  "--seed": true,
  "--rerun-each": true,
  "--retry": true,
  "--timeout": true,
  "--max-concurrency": true,
  "--parallel-delay": true,
  "--shard": true,
};

export function selectListings(
  specs: readonly HarnessListing[],
  args: readonly string[],
  root = dispatchPackage
): readonly HarnessListing[] {
  const files = new Set<string>();
  let literal = false;
  for (const [index, arg] of args.entries()) {
    if (!literal && arg === "--") {
      literal = true;
      continue;
    }
    if (!literal && (arg.startsWith("-") || Object.hasOwn(optionsWithValues, args[index - 1]))) {
      continue;
    }
    const absolute = resolve(root, arg);
    const file = relative(root, absolute);
    if (file === ".." || file.startsWith("../") || isAbsolute(file)) continue;
    const stat = statSync(absolute, { throwIfNoEntry: false });
    if (stat?.isDirectory()) return specs;
    if (stat?.isFile()) files.add(file);
  }
  if (files.size === 0) return specs;
  return specs.filter((spec) => spec.readers.some((file) => files.has(file)));
}

export async function warmListings(
  specs: readonly HarnessListing[],
  warm: (spec: HarnessListing) => Promise<void>
): Promise<void> {
  let failure: Error | undefined;
  const pending = specs.values();
  const run = async (spec: HarnessListing) => {
    try {
      await warm(spec);
    } catch (error) {
      failure ??= new Error(`warm listings: ${spec.name} failed`, { cause: error });
    }
  };
  // Playwright shares its transform cache across keys. Let the first read fill it before
  // another Node process tries the same transform; then allow at most two listings at once.
  const first = pending.next();
  if (!first.done) await run(first.value);
  const worker = async () => {
    while (!failure) {
      const next = pending.next();
      if (next.done) return;
      await run(next.value);
    }
  };
  await Promise.all([worker(), worker()]);
  if (failure) throw failure;
}

async function main(args: readonly string[]): Promise<void> {
  const started = performance.now();
  if (process.env.DISPATCH_E2E_NO_LISTING_CACHE === "1") {
    console.log("warm listings: bypassed (DISPATCH_E2E_NO_LISTING_CACHE=1)");
    return;
  }
  const specs = selectListings(harnessListings, args);
  await warmListings(specs, async (spec) => {
    await readHarnessListing(import.meta.url, spec, (state, ms) => {
      console.log(`warm listings: ${spec.name} | ${state} | ${ms} ms`);
    });
  });
  console.log(
    `warm listings: ${specs.length} total | ${Math.round(performance.now() - started)} ms`
  );
}

if (import.meta.main) {
  try {
    await main(process.argv.slice(2));
  } catch (error) {
    console.error(error);
    process.exitCode = 1;
  }
}
