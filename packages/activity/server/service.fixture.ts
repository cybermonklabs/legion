import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { z } from "zod";
import { defineRoute } from "./http";
import { runService, type ServiceEntry, start } from "./index";
import { storeAnswer, withReplicaFixture } from "./sources/store.fixture";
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

/** Reads its read model while it builds its routes, as a surface that prepares statements does. */
const eager: SurfaceModule = {
  routes({ model }) {
    const { db } = model;
    const one = db.query<{ one: number }, []>("SELECT 1 AS one");
    return [
      defineRoute({ path: "/api/eager", schema: z.int(), handle: () => one.get()?.one ?? 0 }),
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
 * `hang` gets no answer. */
const probe: SurfaceModule = {
  routes: () => [],
  mainRoutes(deps) {
    const running = new Set<number>();
    function spawn(question: string) {
      const ready = Promise.withResolvers<void>();
      const answered = Promise.withResolvers<z.infer<typeof answerSchema>>();
      const child: SurfaceChild = deps.spawnSurface("probe", (message) => {
        const answer = answerSchema.safeParse(message);
        if (answer.success) return answered.resolve(answer.data);
        child.send({ question } satisfies z.infer<typeof questionSchema>);
        ready.resolve();
      });
      running.add(child.pid);
      void child.exited.then(() => running.delete(child.pid));
      return { child, ready: ready.promise, answered: answered.promise };
    }
    return [
      defineRoute({
        path: "/api/probe/ask",
        parameters: [{ name: "question", required: true, description: "Question for the child." }],
        schema: answerSchema,
        async handle({ url, signal }) {
          const { child, answered } = spawn(url.searchParams.get("question") ?? "");
          signal.addEventListener("abort", () => child.kill("SIGKILL"), { once: true });
          try {
            return await answered;
          } finally {
            child.kill("SIGKILL");
          }
        },
      }),
      defineRoute({
        path: "/api/probe/keep",
        schema: z.int(),
        async handle() {
          const { child, ready } = spawn("hang");
          await ready;
          return child.pid;
        },
      }),
      defineRoute({
        path: "/api/probe/running",
        schema: z.array(z.int()),
        handle: () => [...running],
      }),
      defineRoute({
        path: "/api/probe/main",
        parameters: [{ name: "project", required: true, description: "Project to check." }],
        schema: z.strictObject({
          pid: z.int(),
          originConfigured: z.boolean(),
          canLaunchChild: z.boolean(),
          extraDependencies: z.array(z.string()),
          held: z.boolean(),
          witnessIssue: z.string().nullable(),
        }),
        handle({ url }) {
          const { dispatchOrigin, spawnSurface, issueTimelineVisibility, ...extra } = deps;
          const visibility = issueTimelineVisibility([url.searchParams.get("project") ?? ""]);
          return {
            pid: process.pid,
            originConfigured: Object.hasOwn(deps, "dispatchOrigin") && dispatchOrigin === undefined,
            canLaunchChild: typeof spawnSurface === "function",
            extraDependencies: Object.keys(extra),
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

/** The Activity surfaces with probe surfaces, served by this file in every service process. */
export async function serviceEntry(): Promise<ServiceEntry> {
  return { path: import.meta.path, surfaces: [...(await loadSurfaceModules()), eager, probe] };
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

/** Starts the service in this process, with a store that returns no rows. */
export async function startService(directory: string, entry?: ServiceEntry) {
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: withReplicaFixture(() => storeAnswer("")),
  });
  const settings = await serviceSettings(directory, store.url);
  const service = await start(settings, entry ?? (await serviceEntry()));
  await service.ready;
  return {
    settings,
    get: (path: string, signal?: AbortSignal) =>
      fetch(new URL(path, service.server.url), {
        headers: { "Tailscale-User-Login": "operator@example.com" },
        signal,
      }),
    async stop() {
      await service.stop();
      await store.stop(true);
    },
  };
}

if (import.meta.main) await runService(await serviceEntry());
