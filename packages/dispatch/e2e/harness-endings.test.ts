import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { chmodSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const makeDirectory = temporaryDirectories("harness-endings", {
  root: socketRoot("the Postgres fixture", (root) =>
    socketPathRefusal(
      join(root, "harness-endings-XXXXXX/dispatch-e2e-run-XXXXXX/template/.s.PGSQL.5432")
    )
  ),
});
const here = fileURLToPath(new URL(".", import.meta.url));

const standins: Record<string, string> = {
  cc: `if [ ! -s "$6" ]; then
  echo "the compiler did not receive its source" >&2
  exit 7
fi
[ "$STANDIN_KILL" = cc ] || exit 0
: > "$5"
kill -36 $$`,
  cp: `[ "$STANDIN_KILL" = cp ] && kill -36 $$
exec /bin/cp "$@"`,
  docker: `sub=$1
if [ "$STANDIN_KILL" = "docker-$sub" ]; then
  [ "$sub" = logs ] && echo "a log cut off"
  [ "$sub" = wait ] && : > "$STANDIN_WAIT_ENDED"
  kill -36 $$
fi
case "$sub" in
  run) echo container ;;
  logs) echo "the whole log" ;;
  wait) exec sleep 30 ;;
esac
exit 0`,
  flock: `[ "$2" = go ] && [ "$3" = build ] || exit 4
echo "partial compiler diagnostic" >&2
kill -36 $$`,
  psql: `if [ -n "$STANDIN_WAIT_ENDED" ] && [ ! -e "$STANDIN_WAIT_ENDED.psql" ]; then
  while [ ! -e "$STANDIN_WAIT_ENDED" ]; do sleep 0.05; done
  sleep 0.5
  : > "$STANDIN_WAIT_ENDED.psql"
  exit 2
fi
case "$*" in
  *"select 1"*|*pg_read_file*) echo 1 ;;
esac
[ "$STANDIN_KILL" = psql ] && kill -36 $$
exit 0`,
  tar: `data=$4
[ -n "$STANDIN_KEY" ] && cp "$STANDIN_KEY" "$data/dispatch-e2e-template-key"
[ "$STANDIN_KILL" = "tar$1" ] && kill -36 $$
exit 0`,
};

const postgresBinaries: Record<string, string> = {
  initdb: `mkdir -p "$2"
[ "$STANDIN_KILL" = initdb ] && kill -36 $$
exit 0`,
  pg_controldata: `echo "Database cluster state:               shut down"
[ "$STANDIN_KILL" = pg_controldata ] && kill -36 $$
exit 0`,
  pg_ctl: `for last; do :; done
case "$last" in
  start)
    mkdir -p "$2"
    echo $$ > "$2/postmaster.pid"
    [ "$STANDIN_KILL" = pg_ctl-start ] && kill -36 $$
    exit 0 ;;
  stop)
    [ "$STANDIN_KILL" = "pg_ctl-stop-$4" ] && kill -36 $$
    exit 0 ;;
esac
exit 2`,
  postgres: "exec sleep 30",
};

function writeScripts(directory: string, scripts: Record<string, string>): void {
  mkdirSync(directory, { recursive: true });
  for (const [name, body] of Object.entries(scripts)) {
    writeFileSync(join(directory, name), `#!/bin/sh\n${body}\n`);
    chmodSync(join(directory, name), 0o755);
  }
}

interface Stand {
  readonly directory: string;
  readonly env: Record<string, string>;
}

function stand(kill: string, env: Record<string, string> = {}): Stand {
  const directory = makeDirectory();
  writeScripts(join(directory, "path"), standins);
  writeScripts(join(directory, "bin"), postgresBinaries);
  return {
    directory,
    env: {
      DISPATCH_E2E_PG_CONNECTIONS: "10",
      PATH: `${join(directory, "path")}:${process.env.PATH ?? ""}`,
      STANDIN_KILL: kill,
      TMPDIR: directory,
      ...env,
    },
  };
}

async function inChild(code: string, env: Record<string, string>): Promise<string> {
  const child = Bun.spawn([process.execPath, "-e", code], {
    cwd: here,
    env: { ...process.env, ...env },
    stderr: "pipe",
    stdin: "ignore",
    stdout: "pipe",
  });
  const [out, err] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return `${out}${err}`;
}

const module = (name: string) => JSON.stringify(join(here, name));

async function stackStart(
  { directory, env }: Stand,
  options: string,
  stopWithLog = false
): Promise<string> {
  return inChild(
    `
    const { stackPostgres } = await import(${module("harness-postgres.ts")});
    const said = (what, error) => console.log(\`\${what}: \${error instanceof Error ? error.message : error}\`);
    const provider = stackPostgres({ dir: ${JSON.stringify(directory)}, run: "row", ${options} });
    let db;
    try {
      db = await provider.start(0);
      console.log("started");
    } catch (error) {
      said("did not start", error);
      process.exit(0);
    }
    await db.stop(${stopWithLog}).then(() => console.log("stopped"), (error) => said("did not stop", error));
    process.exit(0);
    `,
    env
  );
}

const binaries = (row: Stand) => ({
  ...row,
  env: { ...row.env, DISPATCH_E2E_PG_BIN: join(row.directory, "bin") },
});
const image = (row: Stand) => ({ ...row, env: { ...row.env, DISPATCH_E2E_PG_IMAGE: "standin" } });

describe.if(process.platform === "linux")("Postgres binaries", () => {
  test("starts and stops from the Postgres binaries when no stand-in is killed", async () => {
    const said = await stackStart(binaries(stand("")), "");
    expect(said).toContain("started\n");
    expect(said).toContain("stopped\n");
  });

  test.each([
    ["initdb", "initdb", "initdb -D"],
    ["the template server's `pg_ctl start`", "pg_ctl-start", "pg_ctl -D"],
    ["the template server's `pg_ctl stop`", "pg_ctl-stop-fast", "would not stop"],
    ["the copy of the template", "cp", "cp -a"],
  ])("does not start when a real-time signal ends %s", async (_, kill, named) => {
    const said = await stackStart(binaries(stand(kill)), "");
    expect(said).toContain("did not start: ");
    expect(said).toContain(named);
    expect(said).toMatch(/\bsignal 36\b/);
  });

  test("does not stop when a real-time signal ends its `pg_ctl stop`", async () => {
    const said = await stackStart(binaries(stand("pg_ctl-stop-immediate")), "");
    expect(said).toContain("started\n");
    expect(said).toContain("did not stop: ");
    expect(said).toContain("pg_ctl -D");
    expect(said).toMatch(/\bsignal 36\b/);
  });

  test("does not start when a real-time signal ends the unpacking of its template archive", async () => {
    const row = binaries(stand("tar-xf"));
    const archive = join(row.directory, "template.tar");
    writeFileSync(archive, "");
    const said = await stackStart(row, `templateArchive: ${JSON.stringify(archive)}`);
    expect(said).toContain("did not start: ");
    expect(said).toContain("tar -xf");
    expect(said).toMatch(/\bsignal 36\b/);
  });

  function previous(kill: string): { readonly row: Stand; readonly options: string } {
    const base = binaries(stand(kill));
    const archive = join(base.directory, "previous.tar.gz");
    writeFileSync(archive, "an archive");
    const sha = (path: string) => createHash("sha256").update(readFileSync(path)).digest("hex");
    const key = join(base.directory, "key");
    writeFileSync(key, `release\n${sha(join(base.directory, "bin", "postgres"))}  -`);
    const digest = join(base.directory, "digest");
    writeFileSync(digest, `${sha(archive)}  -\n`);
    return {
      options: `templateArchive: ${JSON.stringify(archive)}`,
      row: {
        ...base,
        env: {
          ...base.env,
          DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE: "release",
          DISPATCH_E2E_PREVIOUS_PG_DIGEST: digest,
          DISPATCH_E2E_PREVIOUS_PG_KEY: key,
          STANDIN_KEY: key,
        },
      },
    };
  }

  test("starts and stops from an earlier release's archive when no stand-in is killed", async () => {
    const { row, options } = previous("");
    const said = await stackStart(row, options);
    expect(said).toContain("started\n");
    expect(said).toContain("stopped\n");
  });

  test.each([
    ["the unpacking of the archive", "tar-xzf", "tar -xzf"],
    ["`pg_controldata`", "pg_controldata", "pg_controldata"],
  ])(
    "does not start from an earlier release's archive when a real-time signal ends %s",
    async (_, kill, named) => {
      const { row, options } = previous(kill);
      const said = await stackStart(row, options);
      expect(said).toContain("did not start:");
      expect(said).toMatch(/\brestore\b.*\barchive\b/);
      expect(said).toContain(named);
      expect(said).toMatch(/\bsignal 36\b/);
    }
  );
});

describe.if(process.platform === "linux")("Postgres image", () => {
  test("starts and stops from an image when no stand-in is killed", async () => {
    const said = await stackStart(image(stand("")), "", true);
    expect(said).toContain("started\n");
    expect(said).toContain("the whole log");
    expect(said).toContain("stopped\n");
  });

  test("does not start from an image when a real-time signal ends `docker run`", async () => {
    const said = await stackStart(image(stand("docker-run")), "");
    expect(said).toContain("did not start:");
    expect(said).toContain("standin");
    expect(said).toContain("docker run");
    expect(said).toMatch(/\bsignal 36\b/);
  });

  test("does not read a container's ended `docker wait` as the container's end", async () => {
    const row = stand("docker-wait");
    const said = await stackStart(
      image({ ...row, env: { ...row.env, STANDIN_WAIT_ENDED: join(row.directory, "wait-ended") } }),
      ""
    );
    expect(said).toContain("started\n");
    expect(said).toContain("stopped\n");
  });

  test("does not show a log that a real-time signal cut off as the container's log", async () => {
    const said = await stackStart(image(stand("docker-logs")), "", true);
    expect(said).toMatch(/\blog\b.*\bnot be read\b/);
    expect(said).toContain("docker logs");
    expect(said).toMatch(/\bsignal 36\b/);
    expect(said).not.toContain("a log cut off");
  });

  test("does not stop when a real-time signal ends `docker rm`", async () => {
    const said = await stackStart(image(stand("docker-rm")), "");
    expect(said).toContain("started\n");
    expect(said).toContain("did not stop:");
    expect(said).toContain("docker rm");
    expect(said).toMatch(/\bsignal 36\b/);
  });
});

describe.if(process.platform === "linux")("Harness commands", () => {
  test("fails a psql call that it ends after psql printed its answer", async () => {
    const { env } = stand("psql");
    const said = await inChild(
      `
      const { sqlAt } = await import(${module("psql.ts")});
      await sqlAt("postgres://postgres@/db?host=/nowhere", ["select 1"]).then(
        (answer) => console.log(\`answered \${answer}\`),
        (error) => console.log(\`failed: \${error.message}\`)
      );
      `,
      env
    );
    expect(said).toContain("failed: psql");
    expect(said).toMatch(/\bsignal 36\b/);
  });

  test("fails the build of the disk stall library that it ends after cc wrote it", async () => {
    const { directory, env } = stand("cc");
    const said = await inChild(
      `
      const { buildStallLibrary } = await import(${module("disk-stall.ts")});
      await buildStallLibrary(${JSON.stringify(join(directory, "stall"))}).then(
        () => console.log("built"),
        (error) => console.log(\`failed: \${error.message}\`)
      );
      `,
      { ...env, CC: "cc" }
    );
    expect(said).toContain("failed:");
    expect(said).toContain("cc -shared");
    expect(said).toMatch(/\bsignal 36\b/);
  });

  test("fails the bus build when flock is killed after reporting a diagnostic", async () => {
    const { directory, env } = stand("");
    const said = await inChild(
      `
      import { stackBus } from "./harness-bus.ts";
      const bus = stackBus({ dir: ${JSON.stringify(directory)} });
      await bus.start(0, undefined).then(
        () => console.log("started"),
        (error) => console.log(\`failed: \${error.message}\`)
      );
      `,
      { ...env, DISPATCH_E2E_BROKER_BIN_DIR: "" }
    );
    expect(said).toContain("failed:");
    expect(said).toContain("go build");
    expect(said).toMatch(/\bsignal 36\b/);
    expect(said).toContain("partial compiler diagnostic");
  });

  test.each([
    ["exits normally", false],
    ["ends by a real-time signal", true],
  ] as const)(
    "the template migration reports its result when the command %s",
    async (_ending, killed) => {
      const { directory, env } = binaries(stand(""));
      const server = join(directory, "path", "stand-in-server");
      const migrated = join(directory, "migrated");
      writeScripts(join(directory, "path"), {
        "stand-in-server": `[ "$1" = migrate ] || exit 4
: > '${migrated}'
${killed ? "kill -36 $$" : "exit 0"}`,
      });
      const said = await inChild(
        `
      import { startStacks, stopStacks } from "./harness-pool.ts";
      try {
        await startStacks(1, { listeners: [] });
        console.log("started");
      } catch (error) {
        console.log(\`failed: \${error.message}\`);
      } finally {
        await stopStacks(false);
      }
      `,
        {
          ...env,
          DATABASE_URL: "",
          DISPATCH_E2E_IDENTITY: "header",
          DISPATCH_E2E_PG_IMAGE: "",
          DISPATCH_E2E_PROCESSES: "1",
          DISPATCH_E2E_SERVER_BIN: server,
          DISPATCH_E2E_SUPERVISED_STACK: "",
        }
      );
      expect(readFileSync(migrated, "utf8")).toBe("");
      if (killed) {
        expect(said).toContain("failed:");
        expect(said).toContain("migrations");
        expect(said).toMatch(/\bsignal 36\b/);
        expect(said).not.toContain("started\n");
      } else {
        expect(said).toContain("started\n");
        expect(said).not.toContain("failed:");
      }
    }
  );
});
