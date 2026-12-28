import { existsSync, mkdirSync, mkdtempSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { homedir, tmpdir } from "node:os";
import { join, resolve } from "node:path";
import {
  CODEX_PROCESS_MARKER,
  CODEX_SQLITE_HOME,
  CODEX_THREAD_ID,
  type CodexLaunch,
  captureCodexLaunch,
  codexConfigArgs,
  codexFilteredCatalog,
  codexLaunchDirectory,
  findCodexAppServer,
} from "../codex-dispatch";
import { CODEX_HELP } from "../dispatch-codex-command";
import { codexRelay } from "./codex-relay";

interface CodexLaunchIo {
  readonly cwd: string;
  readonly stdout: (text: string) => void;
  readonly stderr: (text: string) => void;
}

export async function launchDispatchCodex(
  args: readonly string[],
  env: Readonly<Record<string, string>>,
  io: CodexLaunchIo
): Promise<number> {
  if (args.length === 1 && ["-h", "--help"].includes(args[0] ?? "")) {
    io.stdout(`${CODEX_HELP}\n`);
    return 0;
  }
  const [verb, thread] = args;
  if (
    args.length !== 0 &&
    !(
      args.length === 2 &&
      (verb === "resume" || verb === "fork") &&
      thread !== undefined &&
      CODEX_THREAD_ID.test(thread)
    )
  ) {
    io.stderr(`${CODEX_HELP}\n`);
    return 2;
  }
  if (process.platform !== "linux") {
    io.stderr("dispatch codex requires Linux.\n");
    return 1;
  }
  const executable = Bun.which("codex", { PATH: env.PATH, cwd: io.cwd });
  if (executable === null) {
    io.stderr("dispatch codex: codex is missing from PATH.\n");
    return 1;
  }
  const terminalEnv = { ...env };
  delete terminalEnv[CODEX_PROCESS_MARKER];
  const settings = { cwd: io.cwd, env: terminalEnv };
  const status = Bun.spawn([executable, "login", "status"], {
    ...settings,
    stdout: "ignore",
    stderr: "ignore",
  });
  if ((await status.exited) !== 0) {
    io.stderr("run `codex login` first\n");
    return 1;
  }

  let directory: string | undefined;
  let removeRecord: (() => void) | undefined;
  let stopServer: (() => Promise<unknown>) | undefined;
  let closeRelay: (() => void) | undefined;
  let stopTerminal: (() => void) | undefined;
  const forwardSignal = (): void => stopTerminal?.();
  try {
    const catalogProcess = Bun.spawn([executable, "debug", "models"], {
      ...settings,
      stdout: "pipe",
      stderr: "inherit",
    });
    const [catalog, catalogExit] = await Promise.all([
      new Response(catalogProcess.stdout).text(),
      catalogProcess.exited,
    ]);
    if (catalogExit !== 0) throw new Error(`codex debug models exited ${catalogExit}`);
    const filtered = codexFilteredCatalog(catalog);
    directory = mkdtempSync(join(env.XDG_RUNTIME_DIR || env.TMPDIR || tmpdir(), "dispatch-codex-"));
    const catalogFile = join(directory, "models.json");
    writeFileSync(catalogFile, filtered, { mode: 0o600 });
    const sqlite = join(directory, "sqlite");
    mkdirSync(sqlite, { mode: 0o700 });
    const marker = crypto.randomUUID();
    const backend = join(directory, "sock");
    const app = Bun.spawn(
      [
        executable,
        ...codexConfigArgs(catalogFile),
        "-c",
        `${CODEX_SQLITE_HOME}=${JSON.stringify(sqlite)}`,
        "app-server",
        "--listen",
        `unix://${backend}`,
      ],
      {
        ...settings,
        env: { ...terminalEnv, [CODEX_PROCESS_MARKER]: marker, DISPATCH_HOST: "codex" },
        stdout: "ignore",
        stderr: "inherit",
      }
    );
    stopServer = async () => {
      const kill = setTimeout(() => app.kill("SIGKILL"), 1_000);
      try {
        app.kill();
        await app.exited;
      } finally {
        clearTimeout(kill);
      }
    };
    const until = performance.now() + 15_000;
    while (!existsSync(backend)) {
      if (app.exitCode !== null) throw new Error(`codex app-server exited ${app.exitCode}`);
      if (performance.now() >= until) throw new Error("codex app-server did not open its socket");
      await Bun.sleep(20);
    }
    let verifiedPid: number | undefined;
    const home = resolve(io.cwd, env.CODEX_HOME || join(env.HOME || homedir(), ".codex"));
    const relay = await codexRelay({
      backend,
      appServer: () => verifiedPid,
      pluginData: join(home, "plugins", "data", "codex-envoy-legion-plugins"),
      directory,
      catalog: catalogFile,
      cwd: io.cwd,
      marker,
      resumeThread: verb === "resume" ? thread : undefined,
    });
    closeRelay = relay.close;
    let serverPid = findCodexAppServer(app.pid, catalogFile, backend);
    const identifyBy = Math.min(until, performance.now() + 500);
    while (serverPid === undefined && app.exitCode === null && performance.now() < identifyBy) {
      await Bun.sleep(20);
      serverPid = findCodexAppServer(app.pid, catalogFile, backend);
    }
    if (serverPid === undefined)
      throw new Error("the Codex app server's process could not be identified");
    verifiedPid = serverPid;
    const launch: CodexLaunch = {
      ...captureCodexLaunch(serverPid, marker, directory),
      standbyRegistration: true,
    };
    const launches = codexLaunchDirectory(env);
    mkdirSync(launches, { mode: 0o700, recursive: true });
    const record = join(launches, `${launch.pid}.json`);
    const staged = join(launches, `${marker}.tmp`);
    try {
      writeFileSync(staged, JSON.stringify(launch), { mode: 0o600, flag: "wx" });
      renameSync(staged, record);
    } finally {
      rmSync(staged, { force: true });
    }
    removeRecord = () => rmSync(record, { force: true });
    const relayAddress = `unix://${join(directory, "relay.sock")}`;
    const terminal = Bun.spawn([executable, "--remote", relayAddress, ...args], {
      ...settings,
      stdin: "inherit",
      stdout: "inherit",
      stderr: "inherit",
    });
    stopTerminal = () => terminal.kill();
    process.on("SIGINT", forwardSignal);
    process.on("SIGTERM", forwardSignal);
    const stopped = await Promise.race([terminal.exited, relay.closed]);
    if (stopped === undefined) {
      terminal.kill();
      await terminal.exited;
      throw new Error("the Codex app server disconnected");
    }
    return stopped;
  } catch (error) {
    io.stderr(`dispatch codex: ${error instanceof Error ? error.message : String(error)}\n`);
    return 1;
  } finally {
    process.off("SIGINT", forwardSignal);
    process.off("SIGTERM", forwardSignal);
    removeRecord?.();
    closeRelay?.();
    await stopServer?.();
    if (directory !== undefined) rmSync(directory, { recursive: true, force: true });
  }
}
