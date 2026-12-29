import { describe, expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { text } from "node:stream/consumers";
import { setTimeout as sleep } from "node:timers/promises";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  databaseUrlRefusal,
  holdConnectionsToTheUrl,
  Interrupted,
  otherRunRefusal,
  Supervisor,
  startCheck,
  watchOutput,
} from "./local-instance-support";

const makeDirectory = temporaryDirectories("local-instance-support");

async function stepEnding(argv: readonly string[]): Promise<string> {
  const supervisor = new Supervisor();
  try {
    await supervisor.run(argv, makeDirectory());
    return "finished";
  } catch (error) {
    return error instanceof Error ? error.message : String(error);
  } finally {
    await supervisor.stop();
  }
}

async function pipedEnding(argv: readonly string[]) {
  const directory = makeDirectory();
  const supervisor = new Supervisor();
  const exit = supervisor.firstExit().catch((error: unknown) => String(error));
  try {
    const running = supervisor.startPiped("the stand-in", argv, directory, process.env);
    const watched = watchOutput(running, join(directory, "stand-in.log"), () => {});
    const check = startCheck(watched, supervisor, "the stand-in", (reason) => {
      return new Error(`the stand-in ${reason}`);
    });
    let refused: string | undefined;
    while (refused === undefined) {
      await check("reported fixture readiness").catch((error: unknown) => {
        refused = String(error);
      });
    }
    const { exitCode, signalCode } = running.child;
    return { exitCode, signalCode, exit: await exit, refused };
  } finally {
    await supervisor.stop();
  }
}

function expectPipedDiagnostics(exit: string, refused: string, ending: RegExp): void {
  expect(exit).toContain("stand-in");
  expect(exit).toMatch(ending);
  expect(exit).toMatch(/\bwhile\b.*\bup\b/);
  expect(refused).toContain("stand-in");
  expect(refused).toMatch(ending);
  expect(refused).toMatch(/\bbefore\b.*\breported fixture readiness\b/);
}

describe.if(process.platform === "linux")("a real-time signal", () => {
  test.each([36, 64])("the harness supervisor fails a step ended by signal %d", async (number) => {
    const script = `kill -${number} $$`;
    const said = await stepEnding(["sh", "-c", script]);
    expect(said).toContain(`sh -c ${script}`);
    expect(said).toMatch(new RegExp(`\\bsignal ${number}\\b`));
  });
  test.each([36, 64])(
    "the harness supervisor says signal %d ended a piped child",
    async (number) => {
      const result = await pipedEnding(["sh", "-c", `kill -${number} $$`]);
      expect(result).toMatchObject({ exitCode: null, signalCode: number });
      expectPipedDiagnostics(result.exit, result.refused, new RegExp(`\\bsignal ${number}\\b`));
    }
  );
});

test.each([
  ["exit 3", 3, null, /\bexited 3\b/],
  ["kill -TERM $$", null, "SIGTERM", /\bsignal SIGTERM\b/],
] as const)(
  "the harness supervisor says how a piped child that `%s` ended",
  async (script, exitCode, signalCode, ending) => {
    const result = await pipedEnding(["sh", "-c", script]);
    expect(result).toMatchObject({ exitCode, signalCode });
    expectPipedDiagnostics(result.exit, result.refused, ending);
  }
);

test("the harness supervisor refuses a piped child whose program is missing", async () => {
  const result = await pipedEnding([join(makeDirectory(), "missing-program")]);
  expect(result).toMatchObject({ exitCode: null, signalCode: null });
  expect(result.exit).toContain("ENOENT");
  expect(result.refused).toContain("stand-in");
  expect(result.refused).toContain("ENOENT");
  expect(result.refused).toMatch(/\bstart/);
});

test("the harness supervisor pipes a child's output", async () => {
  const directory = makeDirectory();
  const supervisor = new Supervisor();
  try {
    const script = "echo out; echo err >&2";
    const read = supervisor.startPiped("the reader", ["sh", "-c", script], directory, process.env);
    const errors = supervisor.startPiped(
      "the writer",
      ["sh", "-c", script],
      directory,
      process.env
    );
    const stderr = text(errors.child.stderr);
    const watched = watchOutput(read, join(directory, "reader.log"), () => {});
    await watched.drained;
    expect({
      log: readFileSync(join(directory, "reader.log"), "utf8").split("\n").sort(),
      stderr: await stderr,
      tail: [...watched.tail].sort(),
    }).toEqual({ log: ["", "err", "out"], stderr: "err\n", tail: ["err", "out"] });
  } finally {
    await supervisor.stop();
  }
});

test("the harness supervisor completes a step that exits zero", async () => {
  expect(await stepEnding(["sh", "-c", "exit 0"])).toBe("finished");
});

test.each([
  ["exit 3", /\bexited 3\b/],
  ["kill -TERM $$", /\bsignal SIGTERM\b/],
])("the harness supervisor says how a step that `%s` ended", async (script, ending) => {
  const said = await stepEnding(["sh", "-c", script]);
  expect(said).toContain(`sh -c ${script}`);
  expect(said).toMatch(ending);
});

test("the harness supervisor refuses a step whose program is missing", async () => {
  expect(await stepEnding([join(makeDirectory(), "missing-program")])).toContain("ENOENT");
});

test("the harness supervisor's stop ends a step that still runs", async () => {
  const directory = makeDirectory();
  const pidFile = join(directory, "pid");
  const supervisor = new Supervisor();
  const step = supervisor.run(["sh", "-c", `echo $$ > ${pidFile}; exec sleep 60`], directory);
  const outcome = step.then(
    () => "finished",
    (error: unknown) => error
  );
  while (!existsSync(pidFile) || readFileSync(pidFile, "utf8").trim() === "") await sleep(10);
  const pid = Number(readFileSync(pidFile, "utf8").trim());
  await supervisor.stop();
  expect(await outcome).toBeInstanceOf(Interrupted);
  expect(() => process.kill(pid, 0)).toThrow();
});

test.each([
  "postgres://postgres:secret@127.0.0.1:5432/dispatch?sslmode=disable",
  "postgresql://LOCALHOST/dispatch?",
  "postgres://[::1]:5432/dispatch",
  "postgres://%2Fvar%2Frun%2Fpostgresql/dispatch",
  "postgres://user@/dispatch?host=%2Ftmp%2Fstack&port=5433&sslmode=disable",
  "postgres://db.example.com/dispatch?host=localhost",
  "postgres://127.0.0.1/?user=postgres&password=dispatch&dbname=dispatch&connect_timeout=5",
  "postgres://localhost/dispatch?options=-csearch_path%3Dpublic&client_encoding=UTF8&target_session_attrs=any&channel_binding=prefer&sslrootcert=/ca&sslcert=/cert&sslkey=/key",
])("a command that truncates its database takes %s", (url) => {
  expect(databaseUrlRefusal(url)).toBeUndefined();
});

test.each([
  ["", "not a postgres:// or postgresql:// URL"],
  ["postgres://user:hidden@db.example.com/dispatch", "it names another host"],
  ["postgres://localhost/dispatch?host=localhost&host=db.example.com", "it names another host"],
  ["postgres://localhost/dispatch?host =db.example.com", "it names another host"],
  ["postgres://localhost/dispatch?%68ost=db.example.com", "it names another host"],
  ["postgres://localhost,db.example.com/dispatch", "more than one host"],
  ["postgres://localhost/dispatch?hostaddr=203.0.113.5", "a key other than host, port"],
  ["postgres://localhost/dispatch?service=production", "a key other than host, port"],
  ["postgres:///dispatch", "no host"],
])("it refuses %s and prints no part of it", (url, reason) => {
  const refusal = databaseUrlRefusal(url);
  expect(refusal).toContain(reason);
  expect(refusal).not.toMatch(/hidden|example|203|production/);
});

test.each([
  ["DISPATCH_E2E_STACKS", '[{"DATABASE_URL":"postgres://db.example.com/dispatch"}]'],
  ["PLAYWRIGHT_BASE_URL", "https://dispatch.example.com"],
])("it refuses to start while %s names another run's database", (variable, value) => {
  expect(otherRunRefusal({ [variable]: value })).toContain(`unset ${variable}`);
  expect(otherRunRefusal({ [variable]: "" })).toBeUndefined();
});

test("no variable that moves a connection away from the URL's address is left", () => {
  const env: NodeJS.ProcessEnv = {
    DISPATCH_E2E_PG_RELAY_PORT: "6433",
    PGHOSTADDR: "203.0.113.5",
    PGPORT: "6433",
    PGSERVICE: "production",
    PGSERVICEFILE: "/services.conf",
    PGUSER: "dispatch",
  };
  holdConnectionsToTheUrl(env);
  expect(env).toEqual({ PGPORT: "6433", PGUSER: "dispatch" });

  const unset: NodeJS.ProcessEnv = {};
  holdConnectionsToTheUrl(unset);
  expect(unset).toEqual({ PGPORT: "5432" });
});
