/** Job: Bun cannot share one Playwright listing across its test workers. The preload and
 * readers use the same content keys so each file starts with its listings already cached,
 * outside its rows' guards. A rejected preload fails that file without starting its rows.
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
  // The cache caps listing children across processes (listing-cache.ts); reading on its own
  // schedule, the first alone and then two at once, one file asks for no more slots than it opens.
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

export async function warmBeforeFile(
  argv: readonly string[],
  {
    specs = harnessListings,
    root = dispatchPackage,
    bypass = process.env.DISPATCH_E2E_NO_LISTING_CACHE === "1",
    read = (spec: HarnessListing) =>
      readHarnessListing(import.meta.url, spec, (state, ms) => {
        console.log(`warm listings: ${spec.name} | ${state} | ${ms} ms`);
      }),
  }: {
    specs?: readonly HarnessListing[];
    root?: string;
    bypass?: boolean;
    read?: (spec: HarnessListing) => Promise<unknown>;
  } = {}
): Promise<void> {
  if (bypass) return;
  const selected = selectListings(specs, argv.slice(1), root);
  await warmListings(selected, async (spec) => {
    await read(spec);
  });
}
