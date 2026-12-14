/** Job: neither bun test nor Playwright shares a listing across processes, so these rows hold
 * the cache to one producer per key, a waiter that never starts a second one, and two run slots
 * that every process shares, the first of a run alone.
 */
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
import { beforeDeadline, bounds, runBounded, whether } from "./bounded-subprocess";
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
  // The run's marker stays while its run lives; no lock or run slot is left.
  expect(readdirSync(options.cacheDir).filter((name) => !name.startsWith("run-first."))).toEqual([
    `${key}.json`,
  ]);
  expect(JSON.parse(readFileSync(join(options.cacheDir, `${key}.json`), "utf8"))).toEqual(listing);
});

test("different keys run together once a second slot is open, neither waiting for the other's entry", async () => {
  const options = setup();
  // The run's first listing runs alone; once it is made, two run at once.
  await cachedListing({ ...options, extra: ["--project=first"], run: async () => listing });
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
  try {
    const second = cachedListing({
      ...options,
      extra: ["--project=webkit"],
      run: async () => {
        calls.push("second");
        firstWasPending = !existsSync(firstEntry);
        return otherListing;
      },
    });
    expect(await beforeDeadline(second, performance.now() + bounds.harnessChild)).toEqual(
      otherListing
    );
  } finally {
    result.resolve(listing);
  }
  expect(await first).toEqual(listing);
  expect(calls).toEqual(["first", "second"]);
  expect(firstWasPending).toBe(true);
  expect(readdirSync(options.cacheDir).filter((name) => name.endsWith(".json"))).toHaveLength(3);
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

test("makers in other processes share two run slots, the run's first alone, past a stale marker", async () => {
  const options = setup();
  const dir = options.roots.repository;
  const paths = {
    holding: join(dir, "holding"),
    release: join(dir, "release-holder"),
    requested: join(dir, "requested"),
    running: join(dir, "running"),
    events: join(dir, "events"),
  };
  mkdirSync(paths.requested);
  mkdirSync(paths.running);
  mkdirSync(options.cacheDir, { recursive: true });
  // A marker of an earlier run whose bun test had this PID, and one of a run that has ended.
  const ownStat = existsSync("/proc/self/stat") ? readFileSync("/proc/self/stat", "utf8") : "";
  const ownStart = Number(ownStat.slice(ownStat.lastIndexOf(")") + 2).split(" ")[19] ?? 0);
  const reused = join(options.cacheDir, `run-first.${process.pid}.${ownStart + 1}`);
  const ended = join(options.cacheDir, `run-first.${deadPid}.1`);
  writeFileSync(reused, "");
  writeFileSync(ended, "");
  const makers = ["x1", "x2", "x3"];
  const modulePath = fileURLToPath(new URL("./listing-cache.ts", import.meta.url));
  const pollerPath = fileURLToPath(new URL("./bounded-subprocess.ts", import.meta.url));
  const script = join(dir, "maker.ts");
  writeFileSync(
    script,
    `
    import { appendFileSync, existsSync, readdirSync, rmSync, writeFileSync } from "node:fs";
    import { join } from "node:path";
    import { cachedListing } from ${JSON.stringify(modulePath)};
    import { eventually } from ${JSON.stringify(pollerPath)};
    const paths = ${JSON.stringify(paths)};
    const [name, holder] = process.argv.slice(2);
    const holderAlive = () => {
      try {
        process.kill(Number(holder), 0);
        return true;
      } catch {
        return false;
      }
    };
    const made = cachedListing({
      ...${JSON.stringify(options)},
      extra: ["--project=" + name],
      log: () => {},
      run: async () => {
        if (holder === undefined) {
          writeFileSync(paths.holding, String(process.pid));
          await eventually("the parent kills this holder", () => existsSync(paths.release), "harnessChild");
        }
        writeFileSync(join(paths.running, name), "");
        const running = readdirSync(paths.running).length;
        appendFileSync(paths.events, ["start", name, running, holderAlive()].join(" ") + "\\n");
        await eventually("every maker asks", () => readdirSync(paths.requested).length === ${makers.length}, "harnessChild");
        appendFileSync(paths.events, "end " + name + "\\n");
        rmSync(join(paths.running, name));
        return ${JSON.stringify(listing)};
      },
    });
    // Written after the call: a maker the cap does not hold has started its run by now.
    if (holder !== undefined) writeFileSync(join(paths.requested, name), "");
    await made;
  `
  );
  const holder = retained(
    runBounded({
      argv: [process.execPath, script, "holder"],
      bound: "harnessChild",
      from: import.meta.url,
    })
  );
  try {
    expect(await whether(() => existsSync(paths.holding), "harnessChild")).toBe(true);
    // census: checks how source is written: reads no code but the PID the holding child wrote to its file
    const holderPid = readFileSync(paths.holding, "utf8");
    const others = makers.map((name) =>
      retained(
        runBounded({
          argv: [process.execPath, script, name, holderPid],
          bound: "harnessChild",
          from: import.meta.url,
        })
      )
    );
    expect(
      await whether(() => readdirSync(paths.requested).length === makers.length, "harnessChild")
    ).toBe(true);
    process.kill(Number(holderPid), "SIGKILL");
    for (const { code, stderr } of await Promise.all(others)) expect(code, stderr).toBe(0);
    // census: checks how source is written: reads no code but the start and end events the makers appended
    const events = readFileSync(paths.events, "utf8").trim().split("\n");
    const starts = events
      .filter((line) => line.startsWith("start "))
      .map((line) => line.split(" "));
    expect(
      starts.map(([, , , alive]) => alive),
      events.join("\n")
    ).toEqual(["false", "false", "false"]);
    const peak = Math.max(...starts.map(([, , running]) => Number(running)));
    expect(peak, events.join("\n")).toBeLessThanOrEqual(2);
    expect(events[1], events.join("\n")).toBe(`end ${starts[0][1]}`);
    expect([existsSync(reused), existsSync(ended)]).toEqual([false, false]);
  } finally {
    writeFileSync(paths.release, "released");
    await holder.catch(() => undefined);
  }
});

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
