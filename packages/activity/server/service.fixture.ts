import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { z } from "zod";
import { defineRoute } from "./http";
import { runService, type ServiceEntry, start } from "./index";
import { loadSurfaceModules, type SurfaceChild, type SurfaceModule } from "./surface-modules";

/** The child processes of `pid` with their command lines, one per line. Reads /proc directly:
 * `pgrep` scans every process and takes seconds on a loaded box. A kernel built without
 * `CONFIG_PROC_CHILDREN` has no `/proc/<pid>/task/<tid>/children`; there the parent field of each
 * `/proc/<id>/stat`, the second field after the command name that ends at the last ")", names
 * the children. */
export function childProcesses(pid: number): string {
  const read = (path: string) => {
    try {
      return readFileSync(path, "utf8");
    } catch {
      return "";
    }
  };
  let tasks: string[] = [];
  try {
    tasks = readdirSync(`/proc/${pid}/task`);
  } catch {
    return "";
  }
  const childFiles = tasks.map((task) => `/proc/${pid}/task/${task}/children`);
  const children = childFiles.every((path) => !existsSync(path))
    ? readdirSync("/proc").filter((id) => {
        const stat = read(`/proc/${id}/stat`);
        return /^\d+$/.test(id) && stat.slice(stat.lastIndexOf(")") + 2).split(" ")[1] === `${pid}`;
      })
    : new Set(childFiles.flatMap((path) => read(path).trim().split(/\s+/)));
  return [...children]
    .filter(Boolean)
    .map((child) => {
      const command = read(`/proc/${child}/cmdline`).split("\0").join(" ").trim();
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
        schema: z.strictObject({ pid: z.int(), dependencies: z.array(z.string()) }),
        handle: () => ({ pid: process.pid, dependencies: Object.keys(deps).sort() }),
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

/** Starts the service in this process, with a store that returns no rows. */
export async function startService(directory: string, entry?: ServiceEntry) {
  const store = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => new Response("") });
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
