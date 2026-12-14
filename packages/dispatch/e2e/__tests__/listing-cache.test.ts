import { expect, test } from "bun:test";
import {
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  utimesSync,
  writeFileSync,
} from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { Listing } from "../configurations";
import { runBounded, whether } from "./bounded-subprocess";
import { cachedListing, computeInputDigest, INPUT_GROUPS, listingKey } from "./listing-cache";
import { retained } from "./playwright-listing";

const scratch = temporaryDirectories("listing-cache");
const request = {
  from: import.meta.url,
  configPath: "e2e/playwright.config.ts",
  cwd: import.meta.dir,
  env: { HOME: "/home/listing", PATH: "/bin" },
  extra: [],
  reporters: [],
  bound: "listing",
} as const;
const listing: Listing = { config: { projects: [{ name: "chromium" }] } };
const otherListing: Listing = { config: { projects: [{ name: "webkit" }] } };
const deadPid = 2 ** 31 - 1;

function setup() {
  const repository = scratch("repo");
  return {
    ...request,
    roots: { repository },
    cacheDir: join(repository, "cache"),
    bypass: false,
  };
}

function keyFor(options: typeof request & { roots: { repository: string } }): string {
  return listingKey(options, computeInputDigest(options.roots));
}

function put(path: string, text: string): void {
  mkdirSync(dirname(path), { recursive: true });
  writeFileSync(path, text);
}

test("two concurrent callers share one producer and a later caller hits the cache", async () => {
  const options = setup();
  let calls = 0;
  const result = Promise.withResolvers<Listing>();
  const read = () =>
    cachedListing({
      ...options,
      run: () => {
        calls += 1;
        return result.promise;
      },
    });
  const first = read();
  const second = read();
  result.resolve(listing);
  expect(await Promise.all([first, second])).toEqual([listing, listing]);
  expect(await read()).toEqual(listing);
  expect(calls).toBe(1);
  const key = keyFor(options);
  expect(readdirSync(options.cacheDir)).toEqual([`${key}.json`]);
  expect(JSON.parse(readFileSync(join(options.cacheDir, `${key}.json`), "utf8"))).toEqual(listing);
});

test("different keys each run once without waiting for the other entry", async () => {
  const options = setup();
  const firstEntry = join(options.cacheDir, `${keyFor(options)}.json`);
  const calls: string[] = [];
  let firstWasPending = false;
  const result = Promise.withResolvers<Listing>();
  const first = cachedListing({
    ...options,
    run: () => {
      calls.push("first");
      return result.promise;
    },
  });
  const second = cachedListing({
    ...options,
    extra: ["--project=webkit"],
    run: async () => {
      calls.push("second");
      firstWasPending = !existsSync(firstEntry);
      return otherListing;
    },
  });
  result.resolve(listing);
  expect(await Promise.all([first, second])).toEqual([listing, otherListing]);
  expect(calls).toEqual(["first", "second"]);
  expect(firstWasPending).toBe(true);
  expect(readdirSync(options.cacheDir).filter((name) => name.endsWith(".json"))).toHaveLength(2);
});

test("mutating a file in every input group changes the listing key", () => {
  const { roots } = setup();
  // This inventory must not come from INPUT_GROUPS: removing a group there must fail here.
  const samples = {
    e2e: ["packages/dispatch/e2e/__tests__/fixtures/example.ts", "packages/dispatch/e2e/added.mjs"],
    web: ["packages/dispatch/web/src/example.tsx", "packages/dispatch/web/src/added.json"],
    contracts: ["packages/contracts/src/example.ts", "packages/contracts/dist/added.js"],
    workspacePackages: [
      "packages/proof-editor/src/example.ts",
      "packages/cipher-client/src/added.ts",
    ],
    manifests: ["packages/dispatch/package.json", "bun.lock"],
  } as const;
  for (const [file] of Object.values(samples)) put(join(roots.repository, file), "before");
  const baseline = listingKey(request, computeInputDigest(roots));
  for (const [group, [file, added]] of Object.entries(samples)) {
    const path = join(roots.repository, file);
    const { atime, mtime } = statSync(path);
    writeFileSync(path, "after!");
    utimesSync(path, atime, mtime);
    expect(listingKey(request, computeInputDigest(roots)), `${group} content edit`).not.toBe(
      baseline
    );
    writeFileSync(path, "before");
    put(join(roots.repository, added), "before");
    expect(listingKey(request, computeInputDigest(roots)), `${group} file added`).not.toBe(
      baseline
    );
    rmSync(join(roots.repository, added));
    expect(listingKey(request, computeInputDigest(roots)), `${group} file removed`).toBe(baseline);
  }
  const withoutWeb = INPUT_GROUPS.filter(({ name }) => name !== "web");
  const brokenKey = listingKey(request, computeInputDigest(roots, withoutWeb));
  put(join(roots.repository, samples.web[0]), "after!");
  expect(listingKey(request, computeInputDigest(roots, withoutWeb))).toBe(brokenKey);
  expect(listingKey(request, computeInputDigest(roots))).not.toBe(baseline);
});

test("key arguments and environment affect selection but environment order does not", () => {
  const digest = computeInputDigest(setup().roots);
  const baseline = listingKey(request, digest);
  expect(listingKey({ ...request, env: { PATH: "/bin", HOME: "/home/listing" } }, digest)).toBe(
    baseline
  );
  for (const change of [
    { configPath: "e2e/another.config.ts" },
    { env: { ...request.env, HOME: "/other" } },
    { env: { ...request.env, DISPATCH_E2E_PROCESSES: "2" } },
    { extra: ["--grep", "@pr"] },
    { reporters: ["./shard-reporter.ts"] },
  ]) {
    expect(listingKey({ ...request, ...change }, digest)).not.toBe(baseline);
  }
});

test("a producer failure leaves no entry or lock and the next caller tries again", async () => {
  const options = setup();
  const failure = new Error("Playwright failed");
  await expect(cachedListing({ ...options, run: () => Promise.reject(failure) })).rejects.toBe(
    failure
  );
  expect(readdirSync(options.cacheDir)).toEqual([]);
  expect(await cachedListing({ ...options, run: async () => listing })).toEqual(listing);
});

test.each(["dead owner", "abandoned empty lock"])(
  "a %s can be reclaimed without waiting",
  async (kind) => {
    const options = setup();
    const lock = join(options.cacheDir, `${keyFor(options)}.lock`);
    if (kind === "dead owner") {
      put(join(lock, "pid"), String(deadPid));
    } else {
      mkdirSync(lock, { recursive: true });
      const old = new Date(Date.now() - 3000);
      utimesSync(lock, old, old);
    }
    expect(await cachedListing({ ...options, run: async () => listing })).toEqual(listing);
    expect(existsSync(lock)).toBe(false);
  }
);

test.each(["published", "failed", "died"] as const)(
  "a separate process waiting on the same key never starts a second producer (%s)",
  async (outcome) => {
    const options = setup();
    const ready = join(options.roots.repository, "producer-ready");
    const release = join(options.roots.repository, "release-producer");
    const modulePath = fileURLToPath(new URL("./listing-cache.ts", import.meta.url));
    const pollerPath = fileURLToPath(new URL("./bounded-subprocess.ts", import.meta.url));
    const producer = join(options.roots.repository, "producer.ts");
    const lock = join(options.cacheDir, `${keyFor(options)}.lock`);
    writeFileSync(
      producer,
      `
      import { cachedListing } from ${JSON.stringify(modulePath)};
      import { eventually } from ${JSON.stringify(pollerPath)};
      import { existsSync, writeFileSync } from "node:fs";
      await cachedListing({
        ...${JSON.stringify(options)},
        run: async () => {
          writeFileSync(${JSON.stringify(ready)}, "ready");
          await eventually("the parent releases the producer", () => existsSync(${JSON.stringify(release)}), "harnessChild");
          ${outcome === "failed" ? 'throw new Error("planted listing failure");' : ""}
          ${outcome === "died" ? "process.exit(23);" : ""}
          return ${JSON.stringify(listing)};
        },
      });
  `
    );
    const child = retained(
      runBounded({
        argv: [process.execPath, producer],
        bound: "harnessChild",
        from: import.meta.url,
      })
    );
    try {
      expect(await whether(() => existsSync(ready), "harnessChild")).toBe(true);
      const owner = readFileSync(join(lock, "pid"), "utf8");
      const waiting = cachedListing({
        ...options,
        name: "waiter-control",
        run: async () => {
          throw new Error("the waiter started a second producer");
        },
      });
      writeFileSync(release, "released");
      if (outcome === "published") {
        expect(await waiting).toEqual(listing);
      } else {
        await expect(waiting).rejects.toThrow(
          `listing waiter-control from ${options.from} found no entry from ${lock} (owner PID ${owner})`
        );
      }
    } finally {
      writeFileSync(release, "released");
      const { code, stderr } = await child;
      expect(code, stderr).toBe({ published: 0, failed: 1, died: 23 }[outcome]);
    }
  }
);

test("the environment bypass ignores a disk entry and calls the producer every time", async () => {
  const options = setup();
  const file = `${keyFor(options)}.json`;
  const cached = JSON.stringify(otherListing);
  put(join(options.cacheDir, file), cached);
  let calls = 0;
  const run = async () => {
    calls += 1;
    return listing;
  };
  const previous = process.env.DISPATCH_E2E_NO_LISTING_CACHE;
  process.env.DISPATCH_E2E_NO_LISTING_CACHE = "1";
  try {
    expect(await cachedListing({ ...options, bypass: undefined, run })).toEqual(listing);
    expect(await cachedListing({ ...options, bypass: undefined, run })).toEqual(listing);
  } finally {
    if (previous === undefined) delete process.env.DISPATCH_E2E_NO_LISTING_CACHE;
    else process.env.DISPATCH_E2E_NO_LISTING_CACHE = previous;
  }
  expect(calls).toBe(2);
  expect(readdirSync(options.cacheDir)).toEqual([file]);
  expect(readFileSync(join(options.cacheDir, file), "utf8")).toBe(cached);
});

test("a bound failure names the listing, lock path and blocking PID", async () => {
  const options = setup();
  const lock = join(options.cacheDir, `${keyFor(options)}.lock`);
  put(join(lock, "pid"), String(process.pid));
  await expect(
    cachedListing({
      ...options,
      waitBoundMs: 5,
      run: async () => {
        throw new Error("a live owner's lock was taken over");
      },
    })
  ).rejects.toThrow(
    `listing ${options.configPath} from ${options.from} waited 5 ms for ${lock} (owner PID ${process.pid})`
  );
  expect(existsSync(lock)).toBe(true);
});
