import { afterAll, describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync } from "node:fs";
import { rm } from "node:fs/promises";
import { basename, dirname, join, resolve } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { markRow } from "@legion/test-fixtures/deadline";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { buildServer } from "./build";
import { type ServiceEntry, start } from "./index";
import { openModel, openReadModel } from "./model";
import { processRow } from "./process-row";
import {
  askProbeChild,
  childProcesses,
  probeServiceEntry,
  serviceEnvironment,
  serviceSettings,
} from "./service.fixture";
import { storeAnswer } from "./sources/store.fixture";
import type { Sources } from "./sources/types";
import { residentBytes } from "./surface-child";
import type { MainRouteDependencies, SurfaceChild, SurfaceModule } from "./surface-modules";

// A busy shared disk must not set the time of a row that writes SQLite files. Each row makes its
// folders in one folder of the file, which is removed once after the last row: each removal
// starts a process. The folder holds each row's read model and one server build at the end.
const tempRoot = temporaryDirectory("activity-surface-child", {
  root: memoryRoot({ need: 32 * 1024 * 1024 }),
});
const temp = () => mkdtempSync(join(tempRoot, "row-"));
const entryRoot = temporaryDirectory("activity-surface-entry", { root: bunModuleRoot() });
const entries = () => mkdtempSync(join(entryRoot, "row-"));
// The probe service's entry for the rows that need no prelude, written once.
let probeWritten: Promise<ServiceEntry> | undefined;
const probeEntry = () => (probeWritten ??= probeServiceEntry(entryRoot));
const headers = { "Tailscale-User-Login": "operator@example.com" };

function alive(pid: number) {
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
}

// Fails if a service child takes the host's own activity store settings beside the test's store,
// which the service refuses before it is ready.
test("a service child takes the test's store settings and none of the host's", () => {
  const host = {
    TRANSCRIPT_STORE_URL: "https://store.example.test/",
    TRANSCRIPT_STORE_TOKEN_FILE: "/host/token",
    ACTIVITY_TRANSCRIPT_STORE_IDENTITY_URL: "https://identity.example.test/",
  };
  const before = Object.fromEntries(Object.keys(host).map((name) => [name, process.env[name]]));
  Object.assign(process.env, host);
  try {
    const env = serviceEnvironment({ ACTIVITY_TRANSCRIPT_STORE_URL: "http://127.0.0.1:1/" });
    expect(Object.keys(env).filter((name) => name.includes("TRANSCRIPT_STORE_"))).toEqual([
      "ACTIVITY_TRANSCRIPT_STORE_URL",
    ]);
    expect(env.PATH).toBe(process.env.PATH);
  } finally {
    for (const [name, value] of Object.entries(before)) {
      if (value === undefined) delete process.env[name];
      else process.env[name] = value;
    }
  }
});

// Fails if the reading is not the process's resident memory, or if a process that is gone reads
// as zero instead of unknown.
test("residentBytes reads a live process's resident memory and nothing for a gone one", async () => {
  const own = residentBytes(process.pid);
  expect(own).toBeGreaterThan(10_000_000);
  expect(Math.abs((own ?? 0) - process.memoryUsage().rss)).toBeLessThan(200_000_000);
  const child = Bun.spawn([process.execPath, "-e", "0"]);
  await child.exited;
  expect(residentBytes(child.pid)).toBeUndefined();
});

// Fails if the server's build, run as it is or compiled the way the preview's executable is,
// cannot find its launcher's worker script, or if its child does not run in its own mode. Also
// fails if a worker whose script is gone does not log that script's path, or rejects the child's
// start with no error, which the Ask surface logs as "unknown error", or if a launcher that throws
// after its child started is logged as a script that could not run.
processRow(
  "a built server and an executable compiled from it start a surface child through the launcher beside the service",
  async () => {
    const directory = entries();
    const entry = join(directory, "entry.ts");
    await Bun.write(
      entry,
      `import { checkSurfaceLauncher, spawnSurfaceChild } from ${JSON.stringify(join(import.meta.dir, "surface-child.ts"))};
if (process.argv[2] === "--surface") {
  process.send?.({ mode: process.argv.slice(2) });
} else if (process.argv[2] === "--unchecked") {
  // A child asked for without the start's check, as when the script goes after the service starts.
  const child = spawnSurfaceChild(import.meta.path, {}, "probe", () => undefined);
  const rejected = await child.started.then(() => false, (cause) => cause instanceof Error);
  console.log(JSON.stringify({ rejected, exited: await child.exited }));
} else {
  checkSurfaceLauncher();
  const child = spawnSurfaceChild(import.meta.path, {}, "probe", (message) => {
    console.log(JSON.stringify(message));
    child.kill("SIGTERM");
  });
  await child.started;
  console.log(JSON.stringify({ exited: await child.exited }));
}
`
    );
    const files = await buildServer(join(directory, "bundle"), entry);
    const [service = "", launcher = ""] = files;
    async function run(cmd: string[]) {
      const child = Bun.spawn({ cmd, cwd: "/", stdout: "pipe", stderr: "pipe" });
      const [printed, errors, code] = await Promise.all([
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
        child.exited,
      ]);
      return { printed, errors, code };
    }
    const executable = join(directory, "service");
    async function compileAndRun() {
      const compile = Bun.spawn({
        cmd: [process.execPath, "build", ...files, "--compile", "--outfile", executable],
        stdout: "ignore",
        stderr: "pipe",
      });
      const [errors, code] = await Promise.all([
        new Response(compile.stderr).text(),
        compile.exited,
      ]);
      expect([code, errors]).toEqual([0, ""]);
      return run([executable]);
    }
    // Each fault gets its own copy of the build, so that the four runs go at once.
    async function copyBuild(name: string, launcherScript?: string) {
      const copy = {
        service: join(directory, name, basename(service)),
        launcher: join(directory, name, basename(launcher)),
      };
      await Bun.write(copy.service, Bun.file(service));
      if (launcherScript !== undefined) await Bun.write(copy.launcher, launcherScript);
      return copy;
    }
    const gone = await copyBuild("gone");
    const throwing = await copyBuild(
      "throwing",
      `import { parentPort } from "node:worker_threads";
parentPort.on("message", () => {
  parentPort.postMessage({ type: "started", pid: process.pid });
  throw new Error("planted launcher fault");
});
`
    );
    const [script, compiled, unchecked, thrown] = await Promise.all([
      run([process.execPath, service]),
      compileAndRun(),
      run([process.execPath, gone.service, "--unchecked"]),
      run([process.execPath, throwing.service, "--unchecked"]),
    ]);
    for (const [cmd, { printed, errors, code }] of [
      [[process.execPath, service], script],
      [[executable], compiled],
    ] as const) {
      expect([cmd, code, errors]).toEqual([cmd, 0, ""]);
      expect(
        printed
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line))
      ).toEqual([{ mode: ["--surface", "probe"] }, { exited: expect.any(Number) }]);
    }
    expect([unchecked.code, JSON.parse(unchecked.printed)]).toEqual([
      0,
      { rejected: true, exited: 1 },
    ]);
    expect(unchecked.errors).toContain(`The surface launcher's worker failed ${gone.launcher}`);
    expect([thrown.code, JSON.parse(thrown.printed)]).toEqual([0, { rejected: false, exited: 1 }]);
    expect(thrown.errors).toContain(`The surface launcher's worker failed ${throwing.launcher}`);
    expect(thrown.errors).toContain("planted launcher fault");
    expect(thrown.errors).not.toContain("could not run");
  }
);

// Fails if a built server starts without its launcher's worker script beside it, which would fail
// each surface child later, or if its refusal does not name the missing file.
processRow(
  "a built server refuses to start when its surface launcher's script is not beside it",
  async () => {
    const directory = temp();
    const [service = "", launcher = ""] = await buildServer(join(directory, "bundle"));
    await rm(launcher);
    const store = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => storeAnswer("") });
    const run = Bun.spawn({
      cmd: [process.execPath, service],
      cwd: "/",
      env: await serviceSettings(directory, store.url),
      stdout: "pipe",
      stderr: "pipe",
    });
    try {
      const [printed, errors, code] = await settled(
        "the built server to refuse to start",
        Promise.all([new Response(run.stdout).text(), new Response(run.stderr).text(), run.exited])
      );
      expect(code).toBe(1);
      expect(printed).not.toContain("Activity listening");
      expect(errors).toContain(
        `The surface launcher's script ${launcher} is missing. Keep it beside the server's script`
      );
    } finally {
      run.kill("SIGKILL");
      await store.stop(true);
    }
  }
);

// One session of one host: a publish of it prepares the Timeline's indexes, so a read model that
// preloads holds the generation's packed activity points.
const oneSession: Sources = {
  async *issues() {},
  async *memberships() {},
  async *activity() {
    yield { host: "good", sessionId: "a-0", at: 50, count: 1 };
  },
  async *intervals() {},
  async *markers() {},
  async coverage() {
    return [];
  },
  async transcript() {
    return [];
  },
};

// Fails if a surface child's read model loads the saved generation's packed activity points,
// which no read pool's check would load again after the next publish. The child starts as the
// service's launcher starts it, on a read model this test publishes, with no service.
processRow(
  "a surface child opens the read model without packed activity points, which no pool would refresh",
  async () => {
    const store = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => storeAnswer("") });
    try {
      const settings = await serviceSettings(temp(), store.url);
      const path = resolve(settings.ACTIVITY_DB_PATH);
      mkdirSync(dirname(path), { recursive: true });
      const model = openModel(path);
      try {
        await model.refresh(oneSession, { from: 0, to: 100 }, new AbortController().signal);
      } finally {
        model.close();
      }
      const worker = openReadModel(path);
      try {
        expect(worker.activityPointsFor(worker.current()?.id ?? "")).toBeDefined();
      } finally {
        worker.close();
      }
      const { path: entry } = await probeEntry();
      expect((await askProbeChild(settings, "points", entry)).points).toBe(false);
    } finally {
      await store.stop(true);
    }
  }
);

// Fails if a main route can start a child after the service has begun to stop, because the stop
// kills only the children it knows of when it begins. The service gives its main routes their
// dependencies as it starts, so the row stops it before any read worker or writer starts.
processRow("a main route cannot start a surface child once the service stops", async () => {
  const entry = await probeEntry();
  let deps: MainRouteDependencies | undefined;
  const capture: SurfaceModule = {
    routes: () => [],
    mainRoutes(given) {
      deps = given;
      return [];
    },
  };
  const service = await start(await serviceSettings(temp(), new URL("http://127.0.0.1:1/")), {
    ...entry,
    surfaces: [...entry.surfaces, capture],
  });
  await service.stop();
  let child: SurfaceChild | undefined;
  try {
    expect(() => {
      child = deps?.spawnSurface("probe", () => undefined);
    }).toThrow("The Activity service is stopping.");
    expect(deps).toBeDefined();
  } finally {
    child?.kill("SIGKILL");
  }
});

// Each service process a row starts, until it is stopped: the file's end stops any a row left.
const serviceProcesses = new Set<() => Promise<void>>();

/** Starts a service process from `entry` with the test's store, and resolves once it is ready. */
async function startServiceProcess(entry: string) {
  const store = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => storeAnswer("") });
  const settings = await serviceSettings(temp(), store.url);
  const service = Bun.spawn({
    cmd: [process.execPath, entry],
    env: serviceEnvironment(settings),
    stdout: "pipe",
    stderr: "ignore",
  });
  let stopping: Promise<void> | undefined;
  const stop = () =>
    (stopping ??= (async () => {
      service.kill("SIGKILL");
      await service.exited;
      await store.stop(true);
      serviceProcesses.delete(stop);
    })());
  serviceProcesses.add(stop);
  try {
    const lines = service.stdout.getReader();
    let printed = "";
    // The service listens at once and serves data once it says it is ready.
    while (!printed.includes("Activity ready")) {
      const chunk = await lines.read();
      if (chunk.done) throw new Error("The service stopped before it was ready.");
      printed += new TextDecoder().decode(chunk.value);
    }
    // Its later lines are dropped as they come, so a full pipe never holds the service up.
    lines.releaseLock();
    void service.stdout.pipeTo(new WritableStream()).catch(() => undefined);
    const url = /Activity listening at (\S+)/.exec(printed)?.[1] ?? "";
    return {
      settings,
      process: service,
      get: (route: string, query = "", signal?: AbortSignal) => {
        const target = new URL(route, url);
        target.search = query;
        return fetch(target, { headers, signal });
      },
      stop,
    };
  } catch (cause) {
    await stop();
    throw cause;
  }
}

// These rows share one service process. Each start of one waits for a read worker and starts
// the writer and two more, which took most of each row on a busy host. Its entry fails a launcher
// worker thread that runs it. The first row to run starts it within its own guard: in a setup
// hook, the start took more than half of the hook's 5 s guard on a busy host. Each row leaves no
// surface child running for the next. The SIGTERM row takes the service for itself, so a row
// after it starts another.
describe("", () => {
  let shared: ReturnType<typeof startServiceProcess> | undefined;
  const sharedService = () => {
    shared ??= probeServiceEntry(
      entries(),
      `import { isMainThread } from "node:worker_threads";
if (!isMainThread) throw new Error("The launcher worker loaded the service entry.");`
    ).then(({ path }) => startServiceProcess(path));
    return settled("the service process to be ready", shared);
  };
  afterAll(async () => {
    shared = undefined;
    if (serviceProcesses.size === 0) return;
    markRow();
    await settled(
      "the service processes to stop",
      Promise.all([...serviceProcesses].map((stop) => stop()))
    );
  });

  // Fails if the launcher's worker thread runs the service's entry, which loads all of the
  // service's modules for each launch: only the child process may run it.
  processRow(
    "a main route starts its surface's child process, which answers over IPC from its own read model and store",
    async () => {
      const service = await sharedService();
      // The answer comes over IPC after the child's start, which no request deadline counts.
      expect((await service.get("/api/probe/start", "question=where")).status).toBe(200);
      const answer = await until(
        "the child's answer",
        async () => (await (await service.get("/api/probe/answers")).json())[0]
      );
      expect(answer).toEqual({
        type: "answer",
        pid: expect.any(Number),
        question: "where",
        database: resolve(service.settings.ACTIVITY_DB_PATH),
        store: "function",
        points: expect.any(Boolean),
      });
      expect(answer.pid).not.toBe(service.process.pid);
      await until("the answered child to exit", () => !alive(answer.pid));
      await until("the service to list no running child", async () => {
        const running = await (await service.get("/api/probe/running")).json();
        return running.length === 0;
      });
    }
  );

  processRow(
    "a main route that kills its child on cancel stops the child when the caller hangs up",
    async () => {
      const service = await sharedService();
      const caller = new AbortController();
      const asked = service.get("/api/probe/ask", "question=hang", caller.signal);
      const pid: number = await until(
        "the child to start",
        async () => (await (await service.get("/api/probe/running")).json())[0]
      );
      expect(alive(pid)).toBe(true);
      caller.abort();
      await expect(asked).rejects.toThrow();
      await until("the cancelled child to exit", async () => {
        const running = await (await service.get("/api/probe/running")).json();
        return running.length === 0;
      });
      // The route's 4 s deadline also aborts its signal and kills the child. The route saw the
      // caller's hang-up (499), not its deadline (504), so the hang-up stopped the child.
      expect(await (await service.get("/api/probe/aborts")).json()).toEqual([499]);
      expect(alive(pid)).toBe(false);
    }
  );

  processRow(
    "the service process exits on SIGTERM and stops the surface child processes it started",
    async () => {
      const service = await sharedService();
      shared = undefined;
      try {
        const children = () => childProcesses(service.process.pid);
        // The route answers at once; the child is running from the launch on, loaded or not.
        expect((await service.get("/api/probe/start", "question=hang")).status).toBe(200);
        const pid: number = await until(
          "the child to start",
          async () => (await (await service.get("/api/probe/running")).json())[0]
        );
        expect(children()).toContain(`--surface probe`);
        service.process.kill("SIGTERM");
        expect(await settled("the service to exit", service.process.exited)).toBe(0);
        expect(children()).toBe("");
        expect(alive(pid)).toBe(false);
      } finally {
        await service.stop();
      }
    }
  );
});
