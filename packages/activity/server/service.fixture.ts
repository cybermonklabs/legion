import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { settled } from "@legion/test-fixtures/wait";
import { z } from "zod";
import type { ApiRoute } from "../shared/routes";
import { abortedResult, defineRoute } from "./http";
import { runService, type ServiceEntry, start } from "./index";
import { storeAnswer, withReplicaFixture } from "./sources/store.fixture";
import { spawnSurfaceChild } from "./surface-child";
import { loadSurfaceModules, type SurfaceChild, type SurfaceModule } from "./surface-modules";

/** Lists child commands using the kernel's per-thread lists or process parent IDs. */
export function childProcesses(pid: number): string {
  const read = (path: string) => {
    try {
      return readFileSync(path, "utf8");
    } catch {
      return null;
    }
  };
  let tasks: string[] = [];
  try {
    tasks = readdirSync(`/proc/${pid}/task`);
  } catch {
    return "";
  }
  const perTask = tasks.flatMap((task) => read(`/proc/${pid}/task/${task}/children`) ?? []);
  const children = new Set(
    perTask.length > 0
      ? perTask.join(" ").trim().split(/\s+/)
      : readdirSync("/proc").filter((entry) => {
          if (!/^\d+$/.test(entry)) return false;
          const stat = read(`/proc/${entry}/stat`);
          return (
            stat !== null && stat.slice(stat.lastIndexOf(")") + 2).split(" ")[1] === String(pid)
          );
        })
  );
  return [...children]
    .filter(Boolean)
    .map((child) => {
      const command = read(`/proc/${child}/cmdline`)?.split("\0").join(" ").trim();
      return command && `${child} ${command}`;
    })
    .filter(Boolean)
    .join("\n");
}

export const fixtureServiceRoutes = {
  eager: "/api/eager",
  probeAsk: "/api/probe/ask",
  probeStart: "/api/probe/start",
  probeAnswers: "/api/probe/answers",
  probeRunning: "/api/probe/running",
  probeAborts: "/api/probe/aborts",
  probeMain: "/api/probe/main",
} as const;
export type ServiceRoute =
  | ApiRoute
  | (typeof fixtureServiceRoutes)[keyof typeof fixtureServiceRoutes];

/** Reads its read model while it builds its routes, as a surface that prepares statements does. */
const eager: SurfaceModule = {
  routes({ model }) {
    const { db } = model;
    const one = db.query<{ one: number }, []>("SELECT 1 AS one");
    return [
      defineRoute({
        path: fixtureServiceRoutes.eager,
        schema: z.int(),
        handle: () => one.get()?.one ?? 0,
      }),
    ];
  },
};

const answerSchema = z.strictObject({
  type: z.literal("answer"),
  pid: z.int(),
  question: z.string(),
  database: z.string(),
  store: z.string(),
  /** The child's read model holds the saved generation's packed activity points. */
  points: z.boolean(),
});
const questionSchema = z.strictObject({ question: z.string() });

/** Its main routes start a child process that answers from its own read model. The question
 * `hang` gets no answer. `/api/probe/ask` answers with the child's answer, so its deadline counts
 * the child's start; `/api/probe/start` answers at once and `/api/probe/answers` lists the answers
 * that came, so no deadline counts a slow start. */
const probe: SurfaceModule = {
  routes: () => [],
  mainRoutes(deps) {
    const usedDependencies = new Set<string>();
    function readDependency<Key extends keyof typeof deps>(key: Key) {
      usedDependencies.add(key);
      return deps[key];
    }
    const running = new Set<number>();
    // The status each aborted ask would answer: 499 when its caller hung up, 504 at its deadline.
    const aborts: number[] = [];
    const answers: z.infer<typeof answerSchema>[] = [];
    function spawn(question: string) {
      const answered = Promise.withResolvers<z.infer<typeof answerSchema>>();
      const child: SurfaceChild = readDependency("spawnSurface")("probe", (message) => {
        const answer = answerSchema.safeParse(message);
        if (answer.success) return answered.resolve(answer.data);
        child.send({ question } satisfies z.infer<typeof questionSchema>);
      });
      void child.started.then(
        (pid) => {
          running.add(pid);
          void child.exited.then(() => running.delete(pid));
        },
        () => undefined
      );
      return { child, answered: answered.promise };
    }
    return [
      defineRoute({
        path: fixtureServiceRoutes.probeAsk,
        parameters: [{ name: "question", required: true, description: "Question for the child." }],
        schema: answerSchema,
        async handle({ url, signal }) {
          const { child, answered } = spawn(url.searchParams.get("question") ?? "");
          signal.addEventListener(
            "abort",
            () => {
              aborts.push(abortedResult(signal).status);
              child.kill("SIGKILL");
            },
            { once: true }
          );
          try {
            await child.started;
            return await answered;
          } finally {
            child.kill("SIGKILL");
          }
        },
      }),
      defineRoute({
        path: fixtureServiceRoutes.probeStart,
        parameters: [{ name: "question", required: true, description: "Question for the child." }],
        schema: z.null(),
        handle({ url }) {
          const { child, answered } = spawn(url.searchParams.get("question") ?? "");
          void answered.then((answer) => {
            answers.push(answer);
            child.kill("SIGKILL");
          });
          return null;
        },
      }),
      defineRoute({
        path: fixtureServiceRoutes.probeAnswers,
        schema: z.array(answerSchema),
        handle: () => [...answers],
      }),
      defineRoute({
        path: fixtureServiceRoutes.probeRunning,
        schema: z.array(z.int()),
        handle: () => [...running],
      }),
      defineRoute({
        path: fixtureServiceRoutes.probeAborts,
        schema: z.array(z.int()),
        handle: () => [...aborts],
      }),
      defineRoute({
        path: fixtureServiceRoutes.probeMain,
        parameters: [{ name: "project", required: true, description: "Project to check." }],
        schema: z.strictObject({
          pid: z.int(),
          hasDispatchOrigin: z.boolean(),
          dispatchOrigin: z.string().optional(),
          otherDependencies: z.array(z.string()),
          held: z.boolean(),
          witnessIssue: z.string().nullable(),
        }),
        handle({ url }) {
          const dispatchOrigin = readDependency("dispatchOrigin");
          const visibility = readDependency("issueTimelineVisibility")([
            url.searchParams.get("project") ?? "",
          ]);
          return {
            pid: process.pid,
            hasDispatchOrigin: Object.hasOwn(deps, "dispatchOrigin"),
            dispatchOrigin,
            otherDependencies: Object.keys(deps).filter((key) => !usedDependencies.has(key)),
            held: visibility.held,
            witnessIssue: visibility.witnesses?.[0]?.issueKey ?? null,
          };
        },
      }),
    ];
  },
  surfaceProcess: {
    name: "probe",
    async run({ model, store }, channel) {
      channel.receive((message) => {
        const { question } = questionSchema.parse(message);
        if (question === "hang") return;
        channel.send({
          type: "answer",
          pid: process.pid,
          question,
          database: model.db.filename,
          store: typeof store,
          points: model.activityPointsFor(model.current()?.id ?? "") !== undefined,
        } satisfies z.infer<typeof answerSchema>);
      });
      channel.send({ type: "ready" });
    },
  },
};

/** The fixture's own surfaces: `/api/eager` and the probe's main routes and child process. */
export const probeSurfaces: readonly SurfaceModule[] = [eager, probe];

/** The Activity surfaces with probe surfaces, served by this file in every service process. */
export async function serviceEntry(): Promise<ServiceEntry> {
  return { path: import.meta.path, surfaces: [...(await loadSurfaceModules()), ...probeSurfaces] };
}

/**
 * A service of the probe surfaces alone, for rows that use no Activity surface. Writes its entry
 * file in `directory`, a folder Bun loads modules from, and returns it. Each process that runs the
 * file runs `prelude` first, then loads no Activity surface module, which took most of a read
 * worker's or surface child's start on a busy host. Its writer publishes nothing: it waits until
 * the service goes, as no row of such a service reads a generation.
 */
export async function probeServiceEntry(directory: string, prelude = ""): Promise<ServiceEntry> {
  const path = join(directory, "probe-entry.ts");
  await Bun.write(
    path,
    `${prelude}
if (process.argv[2] === "--refresh") {
  process.once("disconnect", () => process.exit(0));
  await new Promise(() => {});
}
// Imported here, not at the top: a static import loads before the prelude and the writer's wait.
const { runService } = await import(${JSON.stringify(join(import.meta.dir, "index.ts"))});
const { probeSurfaces } = await import(${JSON.stringify(import.meta.path)});
await runService(() => ({ path: import.meta.path, surfaces: probeSurfaces }));
`
  );
  return { path, surfaces: probeSurfaces };
}

/**
 * Starts the probe surface's child from `entry` (this file, or a `probeServiceEntry` file) with
 * `settings` as its environment, as the service's `spawnSurface` does, and returns its answer to
 * `question`. No service, read worker or writer starts.
 */
export async function askProbeChild(
  settings: Record<string, string>,
  question: string,
  entry: string = import.meta.path
) {
  const answered = Promise.withResolvers<z.infer<typeof answerSchema>>();
  const child = spawnSurfaceChild(entry, settings, "probe", (message) => {
    const answer = answerSchema.safeParse(message);
    if (answer.success) return answered.resolve(answer.data);
    child.send({ question } satisfies z.infer<typeof questionSchema>);
  });
  try {
    await settled("the probe child to start", child.started);
    return await settled("the probe child's answer", answered.promise);
  } finally {
    child.kill("SIGKILL");
    await settled("the probe child to exit", child.exited);
  }
}

/** Service settings with a built web app and a database in `directory`. */
export async function serviceSettings(directory: string, store: URL) {
  const web = join(directory, "web");
  await Bun.write(join(web, "index.html"), "<!doctype html>");
  return {
    ACTIVITY_WEB_DIST: web,
    ACTIVITY_DB_PATH: join(directory, "data", "model.sqlite"),
    ACTIVITY_PORT: "0",
    ACTIVITY_TRANSCRIPT_STORE_URL: store.href,
    ACTIVITY_REFRESH_SECONDS: "3600",
    ACTIVITY_READ_WORKERS: "1",
  };
}

/**
 * The environment of a service child process: this process's, without any activity store setting
 * the host has for its own use, and then `settings`. The service refuses a store token or identity
 * of one prefix beside a store URL of the other, so a host setting left in would stop the child.
 */
export function serviceEnvironment(settings: Record<string, string>) {
  const inherited = Object.entries(process.env).filter(
    ([name]) => !/^(?:ACTIVITY_)?TRANSCRIPT_STORE_/u.test(name)
  );
  return { ...Object.fromEntries(inherited), ...settings };
}

/** Starts the service in this process with a loopback store. */
export async function startService(
  directory: string,
  entry?: ServiceEntry,
  overrides: { ACTIVITY_DISPATCH_URL?: string; ACTIVITY_REFRESH_HOURS?: string } = {},
  fetchStore: (request: Request) => Response | Promise<Response> = () => storeAnswer("")
) {
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: withReplicaFixture(fetchStore),
  });
  let stopService: (() => Promise<void>) | undefined;
  let closing: Promise<void> | undefined;
  async function close() {
    try {
      await stopService?.();
    } finally {
      await store.stop(true);
    }
  }
  const stop = () => (closing ??= close());
  try {
    const settings = {
      ...(await serviceSettings(directory, store.url)),
      ...overrides,
    };
    const started = await start(settings, entry ?? (await serviceEntry()));
    stopService = started.stop;
    await settled("the fixture service to start serving", started.ready);
    return {
      settings,
      get: (route: ServiceRoute, query = "", signal?: AbortSignal) => {
        const url = new URL(route, started.server.url);
        url.search = query;
        return fetch(url, { headers: { "Tailscale-User-Login": "operator@example.com" }, signal });
      },
      stop,
    };
  } catch (cause) {
    await stop();
    throw cause;
  }
}

if (import.meta.main) {
  await runService(serviceEntry);
}
