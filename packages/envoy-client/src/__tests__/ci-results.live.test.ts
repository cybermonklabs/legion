import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { connect } from "node:net";
import { join } from "node:path";
import { newDpopKey } from "@legion/cipher-client/dpop";
import {
  SPEC_CHECK_OBSERVED_CUT_NOTE,
  SPEC_CHECK_OBSERVED_END,
  SPEC_CHECK_OBSERVED_MAX,
  SPEC_CHECK_OBSERVED_START,
} from "@legion/contracts";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { testCall } from "@legion/test-fixtures/test-call";
import { settled, type Truthy, until } from "@legion/test-fixtures/wait";
import {
  type CIResultsStack,
  DISPATCH_HOST,
  type JobRun,
  type LogLines,
  PROBE_CHECK,
  type StoredResult,
  startCIResultsStack,
  useCIResultsStackDirectory,
  writeProbeSpec,
} from "../../test/ci-results-stack";
import { dispatchStackEnabled } from "../../test/dispatch-stack";
import { runDispatchCli } from "../dispatch-cli";
import { spawnWatched } from "../process-group";

const { PATH: SHELL_PATH = "" } = process.env;

const ENTRY = join(import.meta.dir, "..", "..", "bin", "dispatch.ts");

const REF = "refs/heads/topic/probe";
const JOB = "go-checks";
const SESSION = "session-ci-results-live";

function commit(digit: string): string {
  return digit.repeat(40);
}

const stackDirectory = useCIResultsStackDirectory();
const cliState = temporaryDirectory("ci-results-cli-state");
const specFiles = temporaryDirectory("ci-results-spec");
const unservedFiles = temporaryDirectory("ci-results-unserved-spec");
const lackingFiles = temporaryDirectory("ci-results-lacking-spec");
const observedFiles = temporaryDirectory("ci-results-observed");
const gates = temporaryDirectory("ci-results-gates");

const FOUR_AT_ONCE = `pids=""
for i in 1 2 3 4; do "$@" --observed "write $i of four at once" & pids="$pids $!"; done
status=0
for pid in $pids; do wait "$pid" || status=1; done
exit "$status"`;
const FOUR_IN_TURN = `for i in 1 2 3 4; do "$@" --observed "write $i of one grant" || exit 1; done`;
const GATED = `gate="$1"; shift
"$@" --observed "before the grant ended"
echo "$?" > "$gate/first.exit"
while [ ! -e "$gate/go" ]; do sleep 0.05; done
exec "$@" --observed "after the grant ended"`;

interface Ran {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
}

const RESULT_PLACEHOLDER_PREFIX = "agent-secrets-placeholder-result-";
const CALL_LINE = "airlock proxy: a call to a bound host";
const REFUSAL_LINE = "broker: answer refused";
const PROXY_USER = "agent-secrets";

async function exec(argv: readonly string[], env: Readonly<Record<string, string>>): Promise<Ran> {
  const child = Bun.spawn([...argv], {
    env: { PATH: SHELL_PATH, HOME: cliState, DISPATCH_STATE_DIR: cliState, ...env, ...bunCacheOff },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code, stdout, stderr };
}

function failure({ code }: Ran): string | false {
  return code !== 0 && `the step ended with exit ${code}`;
}

interface Step {
  readonly end: (what: string) => Promise<Ran>;
  readonly until: <T>(
    what: string,
    ruledOut: (ran: Ran) => string | false,
    probe: () => T | PromiseLike<T>
  ) => Promise<Truthy<Awaited<T>>>;
}

async function withStep<T>(
  argv: readonly string[],
  env: Readonly<Record<string, string>>,
  body: (step: Step) => Promise<T>
): Promise<T> {
  const { child, endGroup } = spawnWatched(argv, {
    env: { PATH: SHELL_PATH, HOME: cliState, DISPATCH_STATE_DIR: cliState, ...env, ...bunCacheOff },
    stdout: "pipe",
    stderr: "pipe",
  });
  const output = Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  void output.catch((error: unknown) => {
    console.error("the step's output could not be read:", error);
  });
  const ended = (): boolean => child.exitCode !== null || child.signalCode !== null;
  const closeWatch = (): void => {
    void child.stdin.end();
  };
  const end = async (what: string): Promise<Ran> => {
    const code = await settled(what, child.exited);
    closeWatch();
    const [stdout, stderr] = await settled(`${what}, and its output to close`, output);
    return { code, stdout, stderr };
  };
  const step: Step = {
    end,
    until: (what, ruledOut, probe) => {
      let read = false;
      return until(what, async () => {
        const endedBefore = ended();
        const found = await probe();
        if (found || !endedBefore || read) return found;
        read = true;
        const ran = await end(`${what}: the step's end`);
        const reason = ruledOut(ran);
        if (reason) throw new Error(`${what} cannot come: ${reason}: ${JSON.stringify(ran)}`);
        return found;
      });
    },
  };
  let succeeded = false;
  try {
    const value = await body(step);
    succeeded = true;
    return value;
  } finally {
    if (ended()) closeWatch();
    else endGroup();
    const exited = settled("the step's process to exit after its stop", child.exited);
    if (succeeded) {
      await exited;
    } else {
      await exited.catch((error: unknown) => {
        console.error("the step's process did not exit after its stop:", error);
      });
    }
  }
}

function resultArgv(
  project: string,
  at: string,
  check: string = PROBE_CHECK,
  observed: readonly string[] = ["--observed", "ok  \texample.com/acme/probe\t0.01s"]
): string[] {
  return [
    process.execPath,
    ENTRY,
    "result",
    "--project",
    project,
    "--check",
    check,
    "--verdict",
    "pass",
    "--commit",
    at,
    ...observed,
  ];
}

async function observeQuietWindow<T>(
  read: () => T | Promise<T>,
  done: (value: T) => boolean,
  withinMs: number
): Promise<T> {
  const endsAt = Date.now() + withinMs;
  for (;;) {
    const value = await read();
    if (done(value) || Date.now() >= endsAt) return value;
    await Bun.sleep(100);
  }
}

function callLines(lines: LogLines, checkRunId: number): Record<string, unknown>[][] {
  return lines.brokers.map((records) =>
    records.filter(
      (record) =>
        record["message"] === CALL_LINE && record["ci_check_run_id"] === String(checkRunId)
    )
  );
}

function rawConnect(
  address: string,
  target: string,
  password: string,
  withinMs = 60_000
): Promise<{ readonly status: string; readonly text: string }> {
  const [host = "", port = ""] = address.split(":");
  const { promise, resolve, reject } = Promise.withResolvers<{ status: string; text: string }>();
  const socket = connect({ host, port: Number(port) });
  const chunks: Buffer[] = [];
  const answer = (): { status: string; text: string } => {
    const text = Buffer.concat(chunks).toString("utf8");
    return { status: text.split("\r\n", 1)[0] ?? "", text };
  };
  const timer = setTimeout(() => {
    socket.destroy();
    reject(new Error(`no answer to CONNECT ${target} within ${withinMs} ms: ${answer().text}`));
  }, withinMs);
  socket.on("connect", () => {
    const credential = Buffer.from(`${PROXY_USER}:${password}`).toString("base64");
    socket.write(
      `CONNECT ${target} HTTP/1.1\r\nHost: ${target}\r\nProxy-Authorization: Basic ${credential}\r\n\r\n`
    );
  });
  socket.on("data", (chunk: Buffer) => {
    chunks.push(chunk);
    const text = Buffer.concat(chunks).toString("utf8");
    const head = text.indexOf("\r\n\r\n");
    if (head < 0) return;
    const length = Number(/\r\ncontent-length:\s*(\d+)/i.exec(text.slice(0, head))?.[1] ?? "0");
    if (Buffer.byteLength(text.slice(head + 4)) >= length) {
      clearTimeout(timer);
      socket.destroy();
      resolve(answer());
    }
  });
  socket.on("error", (error) => {
    clearTimeout(timer);
    reject(error);
  });
  socket.on("close", () => {
    clearTimeout(timer);
    resolve(answer());
  });
  return promise;
}

describe.skipIf(!dispatchStackEnabled)(
  "a CI job writes its result with its own identity, and Dispatch keeps it",
  () => {
    let stack: CIResultsStack | undefined;

    function running(): CIResultsStack {
      if (stack === undefined) throw new Error("the CI results stack did not start");
      return stack;
    }

    function cli(args: readonly string[], env: Readonly<Record<string, string>>): Promise<Ran> {
      return exec([process.execPath, ENTRY, ...args], env);
    }

    async function writeResult(
      run: JobRun,
      at: string,
      check: string = PROBE_CHECK,
      observed?: readonly string[]
    ): Promise<Ran> {
      return exec(
        running().jobCommand(resultArgv(running().project, at, check, observed)),
        await running().jobEnv(run)
      );
    }

    function runAt(
      sha: string,
      checkRunId: number,
      overrides: Partial<JobRun> = {},
      files: string = specFiles
    ): JobRun {
      running().setFiles(sha, files);
      return { sha, ref: REF, job: JOB, runAttempt: 1, checkRunId, ...overrides };
    }

    function refused(ran: Ran, code: string): void {
      expect({ code: ran.code, named: `${ran.stderr}${ran.stdout}`.includes(code) }).toEqual({
        code: 1,
        named: true,
      });
    }

    function asSession(): Record<string, string> {
      return {
        DISPATCH_URL: running().dispatch.url,
        DISPATCH_TOKEN: running().dispatch.token,
        DISPATCH_HOST: "omp",
        DISPATCH_SESSION_ID: SESSION,
      };
    }

    async function list(args: readonly string[]): Promise<Ran> {
      let stdout = "";
      let stderr = "";
      const code = await runDispatchCli(["results", ...args], asSession(), {
        stdout: (text) => {
          stdout += text;
        },
        stderr: (text) => {
          stderr += text;
        },
        readText: () => "",
        cwd: cliState,
      });
      return { code, stdout, stderr };
    }

    beforeAll(async () => {
      useRowGuard(600_000);
      writeProbeSpec(specFiles);
      writeProbeSpec(unservedFiles);
      writeFileSync(
        join(unservedFiles, "broken.yaml"),
        "---\ntype: requirement\nid: broken\nkind: behavior\ntext:\n  - No check serves this statement.\n"
      );
      writeProbeSpec(lackingFiles);
      const probe = await Bun.file(join(lackingFiles, "probe.yaml")).text();
      writeFileSync(
        join(lackingFiles, "probe.yaml"),
        probe.replace("failing_example:\n  - A probe test that fails.\n", "")
      );
      stack = await startCIResultsStack({ work: stackDirectory });
    }, 600_000);
    afterAll(async () => {
      await stack?.stop();
    }, 60_000);

    test("a CI job's pass is stored at the commit it tested, under the job its check run names", async () => {
      useRowGuard(120_000);
      const at = commit("1");
      const ran = await writeResult(runAt(at, 101), at);

      if (ran.code !== 0) throw new Error(`the real result command failed: ${JSON.stringify(ran)}`);
      expect({ code: ran.code, stderr: ran.stderr }).toEqual({ code: 0, stderr: "" });
      const stored = JSON.parse(ran.stdout) as {
        id: string;
        seq: number;
        kind: string;
        attestation: {
          subject: { digest: { gitCommit: string } }[];
          predicate: {
            project: string;
            check: string;
            verdict: string;
            job: string;
            leg: string;
            run: {
              run_id: string;
              check_run_id: string;
              attempt: number;
              ref: string;
              event_name: string;
            };
            recorder: { session: string; principal: string };
          };
        };
      };
      const { predicate } = stored.attestation;
      expect({
        kind: stored.kind,
        commit: stored.attestation.subject[0]?.digest.gitCommit,
        project: predicate.project,
        check: predicate.check,
        verdict: predicate.verdict,
        job: predicate.job,
        leg: predicate.leg,
        checkRun: predicate.run.check_run_id,
        attempt: predicate.run.attempt,
        ref: predicate.run.ref,
        event: predicate.run.event_name,
        recorder: predicate.recorder,
      }).toEqual({
        kind: "run",
        commit: at,
        project: running().project,
        check: PROBE_CHECK,
        verdict: "pass",
        job: JOB,
        leg: "",
        checkRun: "101",
        attempt: 1,
        ref: REF,
        event: "push",
        recorder: {
          session: running().resultSession,
          principal: running().resultPrincipal,
        },
      });
      expect(predicate.recorder).not.toHaveProperty("person");

      expect((await running().results(at)).map((row) => row.id)).toEqual([stored.id]);
      const listed = await cli(
        ["results", "--project", running().project, "--commit", at],
        asSession()
      );
      expect({ code: listed.code, stderr: listed.stderr }).toEqual({ code: 0, stderr: "" });
      expect(listed.stdout).toContain(
        `- #${stored.seq} ${PROBE_CHECK}: pass. Job ${JOB}, no leg, run ${predicate.run.run_id} attempt 1, commit ${at}.`
      );
    }, 120_000);

    test("a run token signed by a key the issuer does not publish gets no token at the broker, and nothing is stored", async () => {
      useRowGuard(120_000);
      const at = commit("5");

      refused(await writeResult(runAt(at, 104, { forged: true }), at), "invalid_request");
      expect(await running().results(at)).toEqual([]);
    }, 120_000);

    test("a run on a ref that no result entry lists gets no token, and nothing is stored", async () => {
      useRowGuard(120_000);
      const at = commit("6");
      const ref = "refs/heads/a/b/c";

      const ran = await writeResult(runAt(at, 105, { ref }), at);
      const said = `${ran.stderr}${ran.stdout}`;
      expect({
        code: ran.code,
        named: said.includes("error_description"),
        quoted: said.includes(ref),
      }).toEqual({
        code: 1,
        named: true,
        quoted: false,
      });
      expect(await running().results(at)).toEqual([]);
    }, 120_000);

    test("a random access token with a valid DPoP proof is refused as not active, and nothing is stored", async () => {
      const at = commit("7");
      running().setFiles(at, specFiles);
      const url = `${running().dispatch.url}/api/v2/projects/${running().project}/spec-check-results`;
      const accessToken = crypto.randomUUID();
      const key = await newDpopKey();

      const response = await fetch(url, {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          Authorization: `DPoP ${accessToken}`,
          DPoP: await key.proof({ method: "POST", url, accessToken }),
          ...testCall,
        },
        body: JSON.stringify({ commit: at, check: PROBE_CHECK, verdict: "pass", observed: "" }),
      });
      const body = (await response.json()) as { code?: string };

      expect({ status: response.status, code: body.code }).toEqual({
        status: 401,
        code: "BROKER_TOKEN_NOT_ACTIVE",
      });
      expect(await running().results(at)).toEqual([]);
    }, 120_000);

    test("a session's own token writes no result: the command sends none, and Dispatch refuses it", async () => {
      const at = commit("8");
      running().setFiles(at, specFiles);

      const ran = await cli(
        [
          "result",
          "--project",
          running().project,
          "--check",
          PROBE_CHECK,
          "--verdict",
          "pass",
          "--commit",
          at,
        ],
        asSession()
      );
      expect({
        code: ran.code,
        named: `${ran.stderr}${ran.stdout}`.includes("DISPATCH_RESULTS_TOKEN"),
      }).toEqual({
        code: 2,
        named: true,
      });
      const response = await fetch(
        `${running().dispatch.url}/api/v2/projects/${running().project}/spec-check-results`,
        {
          method: "POST",
          headers: {
            "Content-Type": "application/json",
            Authorization: `Bearer ${running().dispatch.token}`,
            ...testCall,
          },
          body: JSON.stringify({ commit: at, check: PROBE_CHECK, verdict: "pass", observed: "" }),
        }
      );
      const body = (await response.json()) as { code?: string };
      expect({ status: response.status, code: body.code }).toEqual({
        status: 403,
        code: "RESULTS_SCOPE_REQUIRED",
      });
      expect(await running().results(at)).toEqual([]);
    }, 120_000);

    test("the results token reaches no other route: the airlock refuses what its rule does not allow, and Dispatch the rest", async () => {
      useRowGuard(120_000);
      const at = commit("9");
      const project = running().project;

      const env = await running().jobEnv(runAt(at, 106));
      const routes = [
        ["GET", `/api/v1/issues?project=${project}`, null],
        ["POST", "/api/v2/issues", { project, title: "An issue a CI job writes" }],
        ["GET", `/api/v2/projects/${project}/spec-check-results?commit=${at}`, null],
        ["POST", `/api/v2/projects/${project}/artifacts`, { name: "an artifact a CI job writes" }],
      ];
      const probe = `import { ownIdentityDispatch } from ${JSON.stringify(join(import.meta.dir, "..", "dispatch-config.ts"))};
const resolution=ownIdentityDispatch(process.env);
if(!resolution.enabled) throw new Error(resolution.error);
const answers=[];
for(const [method,route,body] of ${JSON.stringify(routes)}) {
 const url=resolution.url+route;
 const response=await fetch(url,{method,headers:{...${JSON.stringify(testCall)},...(body===null?{}:{"Content-Type":"application/json"}),...await resolution.credential.headers(method,url)},...(body===null?{}:{body:JSON.stringify(body)})});
 const text=await response.text();
 const forwarded=response.headers.get("Cipher-Proxy-Forwarded");
 let code=response.headers.get("Cipher-Proxy-Code");
 if (forwarded!=="false") { if (!text.startsWith("{")) throw new Error("scope response: "+response.status+" "+text); code=JSON.parse(text).code; }
 answers.push(method+" "+route+": "+response.status+" "+(forwarded==="false"?"airlock":"dispatch")+" "+code);
}
console.log(JSON.stringify(answers));
`;
      const {
        code,
        stdout: output,
        stderr: errors,
      } = await exec(running().jobCommand([process.execPath, "-e", probe]), env);
      expect({ code, errors }).toEqual({ code: 0, errors: "" });
      const answers = JSON.parse(output);

      expect(answers).toEqual([
        `GET /api/v1/issues?project=${project}: 403 airlock REQUEST_NOT_ALLOWED`,
        "POST /api/v2/issues: 403 airlock REQUEST_NOT_ALLOWED",
        `GET /api/v2/projects/${project}/spec-check-results?commit=${at}: 403 airlock REQUEST_NOT_ALLOWED`,
        `POST /api/v2/projects/${project}/artifacts: 403 dispatch RESULTS_ONLY_TOKEN`,
      ]);
    }, 120_000);

    test("the stored result and the command's output name no person", async () => {
      useRowGuard(120_000);
      const at = commit("a");
      const ran = await writeResult(runAt(at, 107), at);

      expect(ran.code).toBe(0);
      expect(`${ran.stdout}${ran.stderr}`).not.toContain(running().person);
      expect(JSON.stringify(await running().results(at))).not.toContain(running().person);
    }, 120_000);

    test("a result for a check of files the graph logic refuses is refused, and nothing is stored", async () => {
      useRowGuard(120_000);
      for (const [at, files, checkRunId, problem] of [
        [commit("b"), unservedFiles, 108, "broken.yaml:1: broken: leaf-without-check"],
        [
          commit("c"),
          lackingFiles,
          109,
          `probe.yaml:7: ${PROBE_CHECK}: schema: node: missing property 'failing_example'`,
        ],
      ] as const) {
        const ran = await writeResult(runAt(at, checkRunId, {}, files), at);

        expect({ code: ran.code, stored: (await running().results(at)).length }).toEqual({
          code: 1,
          stored: 0,
        });
        refused(ran, "SPEC_FILES_REFUSED");
        expect(ran.stdout).toContain(problem);
      }
    }, 120_000);

    // If this test fails because it is brittle, delete it.
    test("an observed text of 1 MiB is stored as its start and its end, cut to 2000 runes", async () => {
      useRowGuard(120_000);
      const at = commit("d");
      const big = join(observedFiles, "observed-1mib.txt");
      const first = "=== RUN   TestProbe\n";
      const last = "--- FAIL: TestProbe (0.01s)\n";
      writeFileSync(big, `${first}${"x".repeat(1024 * 1024)}${last}`);
      const ran = await writeResult(runAt(at, 110), at, PROBE_CHECK, ["--observed-file", big]);

      expect(ran.code).toBe(0);
      const [row] = await running().results(at);
      const observed = row?.attestation.predicate.observed ?? "";
      expect(observed).toBe(
        `${first}${"x".repeat(SPEC_CHECK_OBSERVED_START - first.length)}${SPEC_CHECK_OBSERVED_CUT_NOTE}` +
          `${"x".repeat(SPEC_CHECK_OBSERVED_END - last.length)}${last}`
      );
      expect(observed.length).toBe(SPEC_CHECK_OBSERVED_MAX);
    }, 120_000);

    test("dispatch results lists more results of one commit than one page holds, each once, as GET /api/v1/projects/{key}/results gives them", async () => {
      const at = commit("e");
      const { dispatch, project } = running();
      const first = await writeResult(runAt(at, 111), at);
      if (first.code !== 0) throw new Error(`the first result failed: ${JSON.stringify(first)}`);
      await dispatch.readDatabase(
        (sql) => sql`
          insert into spec_check_results (project_key, repository, check_id, commit_sha,
            procedure_digest, job, leg, check_run_id, run_id, attempt, verdict, attestation, session)
          select project_key, repository, check_id, commit_sha, procedure_digest, job, leg,
            check_run_id, run_id, attempt, verdict,
            jsonb_set(attestation, '{predicate,observed}', to_jsonb('copy ' || copy)), session
          from spec_check_results, generate_series(1, 204) as copy where commit_sha = ${at}`
      );
      const unpaged = await fetch(
        `${dispatch.url}/api/v1/projects/${project}/results?commit=${at}`,
        { headers: { Authorization: `Bearer ${dispatch.token}`, ...testCall } }
      );
      const { results } = (await unpaged.json()) as { results: StoredResult[] };

      const rows = await list(["--project", project, "--commit", at, "--json"]);
      const lines = await list(["--project", project, "--commit", at]);

      expect(new Set(results.map(({ id }) => id)).size).toBe(205);
      expect(rows).toEqual({
        code: 0,
        stdout: `${JSON.stringify(results, null, 2)}\n`,
        stderr: "",
      });
      expect({ code: lines.code, stderr: lines.stderr }).toEqual({ code: 0, stderr: "" });
      expect(lines.stdout.trimEnd().split("\n")).toEqual([
        `Results of ${project} at ${at}, newest first:`,
        ...results.map(({ seq }) => expect.stringContaining(`- #${seq} ${PROBE_CHECK}: pass. `)),
      ]);
    });

    test("dispatch results of a project that does not exist is refused", async () => {
      const ran = await list(["--project", "NOPE", "--commit", commit("e")]);

      refused(ran, "PROJECT_NOT_FOUND");
    });

    test("a result whose first answer is lost is sent again under its key, and one result is stored", async () => {
      const at = commit("f");
      const env = await running().jobEnv(runAt(at, 112));
      const argv = resultArgv(running().project, at).slice(2);
      const script = `import { runDispatchCli } from ${JSON.stringify(join(import.meta.dir, "..", "dispatch-cli.ts"))};
const sent = [];
const code = await runDispatchCli(${JSON.stringify(argv)}, process.env, {
 stdout: (text) => process.stdout.write(text),
 stderr: (text) => process.stderr.write(text),
 readText: () => "",
 cwd: process.cwd(),
 fetchImpl: async (input, init) => {
  const response = await fetch(input, init);
  sent.push({ route: init.method + " " + new URL(input).pathname, key: new Headers(init.headers).get("Idempotency-Key"), status: response.status });
  if (sent.length > 1) return response;
  await response.arrayBuffer();
  throw Object.assign(new Error("the first answer is lost"), { code: "ECONNRESET" });
 },
});
console.log(JSON.stringify({ code, sent }));
`;

      const ran = await exec(running().jobCommand([process.execPath, "-e", script]), env);

      const stored = await running().results(at);
      const printed = ran.stdout.trimEnd().split("\n");
      const { code, sent } = JSON.parse(printed.pop() ?? "") as {
        code: number;
        sent: { route: string; key: string | null; status: number }[];
      };
      const write = {
        route: `POST /api/v2/projects/${running().project}/spec-check-results`,
        key: sent[0]?.key,
      };
      expect({ code, stderr: ran.stderr, sent }).toEqual({
        code: 0,
        stderr: "",
        sent: [
          { ...write, status: 201 },
          { ...write, status: 201 },
        ],
      });
      expect(write.key).toBeString();
      expect(stored).toHaveLength(1);
      expect(JSON.parse(printed.join("\n"))).toMatchObject({ id: stored[0]?.id });
    });

    async function placeholderOf(env: Readonly<Record<string, string>>): Promise<string> {
      const printed = await exec(running().jobCommand(["printenv", "DISPATCH_RESULTS_TOKEN"]), env);
      if (printed.code !== 0) throw new Error(`no placeholder: ${JSON.stringify(printed)}`);
      return printed.stdout.trim();
    }

    test("A1: a CI job's pass is stored through the airlock while the job holds the placeholder alone", async () => {
      useRowGuard(180_000);
      const at = "a1".repeat(20);
      const checkRunId = 201;
      const env = await running().jobEnv(runAt(at, checkRunId));

      const printed = await withStep(running().jobCommand(["env"]), env, (step) =>
        step.end("the job's env step to end")
      );
      expect({ code: printed.code, stderr: printed.stderr }).toEqual({ code: 0, stderr: "" });
      const environment = new Map<string, string>();
      for (const line of printed.stdout.split("\n")) {
        const split = line.indexOf("=");
        if (split > 0) environment.set(line.slice(0, split), line.slice(split + 1));
      }
      const placeholder = environment.get("DISPATCH_RESULTS_TOKEN") ?? "";
      const live: string[] = [];
      for (const [name, value] of environment) {
        if (value !== "" && (await running().introspect(value)).active) live.push(name);
      }
      expect({
        placeholder: placeholder.startsWith(RESULT_PLACEHOLDER_PREFIX),
        values: environment.size > 0,
        live,
      }).toEqual({ placeholder: true, values: true, live: [] });

      const mark = await running().logMark();
      const { ran, calls } = await withStep(
        running().jobCommand(resultArgv(running().project, at)),
        env,
        async (step) => {
          const ran = await step.end("the job's write to end");
          const calls = await step.until("a broker's proxy to log the job's write", failure, () => {
            const lines = callLines(running().linesSince(mark), checkRunId);
            return lines.flat().length > 0 && lines;
          });
          return { ran, calls };
        }
      );
      const bindings = await running().resultTokenBindings(checkRunId);
      const rows = await running().results(at);
      expect({
        code: ran.code,
        said: ran.code === 0 ? "" : `${ran.stdout}${ran.stderr}`,
        stored: rows.map((row) => row.attestation.predicate.run.check_run_id),
        tokens: {
          minted: bindings.length > 0,
          outsideTheBrokers: bindings.filter((jkt) => !running().thumbprints.includes(jkt)),
        },
        brokersThatLogged: calls.filter((lines) => lines.length > 0).length,
        calls: calls.flat().map((line) => ({
          method: line["method"],
          path: line["path"],
          status: line["status"],
          grant: /^result:[0-9a-f-]{36}$/.test(String(line["grant"])),
          run: line["ci_check_run_id"],
        })),
      }).toEqual({
        code: 0,
        said: "",
        stored: [String(checkRunId)],
        tokens: { minted: true, outsideTheBrokers: [] },
        brokersThatLogged: 1,
        calls: [
          {
            method: "POST",
            path: `/api/v2/projects/${running().project}/spec-check-results`,
            status: 201,
            grant: true,
            run: String(checkRunId),
          },
        ],
      });
    }, 180_000);

    test("A2: a write around the proxy cannot authenticate", async () => {
      useRowGuard(120_000);
      const at = "a2".repeat(20);
      const checkRunId = 202;
      const env = await running().jobEnv(runAt(at, checkRunId));

      const mark = await running().logMark();
      const around = await exec(
        running().jobCommand([
          "env",
          "NO_PROXY=*",
          "no_proxy=*",
          ...resultArgv(running().project, at),
        ]),
        env
      );
      const said = `${around.stdout}${around.stderr}`;
      const calls = await observeQuietWindow(
        () => callLines(running().linesSince(mark), checkRunId),
        (lines) => lines.flat().length > 0,
        2_000
      );
      expect({
        code: around.code,
        neverOpened: ["ENOTFOUND", "EAI_AGAIN"].some((code) =>
          said.includes(`Dispatch at https://${DISPATCH_HOST} is unreachable: getaddrinfo ${code}`)
        )
          ? ""
          : said,
        unknown: said.includes("write_outcome_unknown"),
        stored: (await running().results(at)).length,
        calls: calls.flat().length,
      }).toEqual({ code: 1, neverOpened: "", unknown: false, stored: 0, calls: 0 });

      const placeholder = await placeholderOf(env);
      const url = `${running().dispatch.url}/api/v2/projects/${running().project}/spec-check-results`;
      const key = await newDpopKey();
      const response = await fetch(url, {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          Authorization: `DPoP ${placeholder}`,
          DPoP: await key.proof({ method: "POST", url, accessToken: placeholder }),
          ...testCall,
        },
        body: JSON.stringify({ commit: at, check: PROBE_CHECK, verdict: "pass", observed: "" }),
      });
      const body = (await response.json()) as { code?: string };
      expect({
        placeholder: placeholder.startsWith(RESULT_PLACEHOLDER_PREFIX),
        status: response.status,
        code: body.code,
        stored: (await running().results(at)).length,
      }).toEqual({ placeholder: true, status: 401, code: "BROKER_TOKEN_NOT_ACTIVE", stored: 0 });
    }, 120_000);

    test("A3: two runs cannot use each other's capability", async () => {
      useRowGuard(180_000);
      const x = "a3".repeat(20);
      const y = "b3".repeat(20);
      const first = await running().jobEnv(runAt(x, 11));
      const second = await running().jobEnv(runAt(y, 12));

      refused(
        await exec(running().jobCommand(resultArgv(running().project, y)), first),
        "COMMIT_NOT_THE_RUNS"
      );
      expect(await running().results(y)).toEqual([]);

      const fourAtOnce = (env: Record<string, string>, at: string): Promise<Ran> =>
        exec(
          running().jobCommand([
            "sh",
            "-c",
            FOUR_AT_ONCE,
            "sh",
            ...resultArgv(running().project, at, PROBE_CHECK, []),
          ]),
          env
        );
      const [one, two] = await Promise.all([fourAtOnce(first, x), fourAtOnce(second, y)]);
      const runsAt = async (at: string): Promise<string[]> =>
        (await running().results(at)).map((row) => row.attestation.predicate.run.check_run_id);
      expect({
        one: one.code === 0 ? "" : `${one.stdout}${one.stderr}`,
        two: two.code === 0 ? "" : `${two.stdout}${two.stderr}`,
        x: await runsAt(x),
        y: await runsAt(y),
      }).toEqual({ one: "", two: "", x: ["11", "11", "11", "11"], y: ["12", "12", "12", "12"] });
    }, 180_000);

    test("A5: another private address stays refused", async () => {
      useRowGuard(180_000);
      const env = await running().jobEnv(runAt("a5".repeat(20), 205));
      const password = await placeholderOf(env);
      const answers: Record<string, string | boolean>[] = [];
      for (const target of ["10.11.12.13:443", "198.18.0.10:443"]) {
        const { status, text } = await rawConnect(running().proxyAddress, target, password);
        answers.push({
          target,
          status,
          forwarded: /\r\ncipher-proxy-forwarded:\s*(\S+)/i.exec(text)?.[1] ?? "",
          code: /\r\ncipher-proxy-code:\s*(\S+)/i.exec(text)?.[1] ?? "",
          namesTheRanges: text.includes("BROKER_AIRLOCK_CLUSTER_RANGES"),
        });
      }
      expect({ password: password.startsWith(RESULT_PLACEHOLDER_PREFIX), answers }).toEqual({
        password: true,
        answers: ["10.11.12.13:443", "198.18.0.10:443"].map((target) => ({
          target,
          status: "HTTP/1.1 403 Forbidden",
          forwarded: "false",
          code: "MINTED_GRANT_HOST_ONLY",
          namesTheRanges: false,
        })),
      });
    }, 180_000);

    test("A6: two brokers serve one grant", async () => {
      useRowGuard(180_000);
      const at = "a6".repeat(20);
      const checkRunId = 206;
      const env = await running().jobEnv(runAt(at, checkRunId));

      const mark = await running().logMark();
      const { ran, calls } = await withStep(
        running().jobCommand([
          "sh",
          "-c",
          FOUR_IN_TURN,
          "sh",
          ...resultArgv(running().project, at, PROBE_CHECK, []),
        ]),
        env,
        async (step) => {
          const ran = await step.end("the grant's four writes to end");
          const calls = await step.until(
            "the brokers' proxies to log the grant's four writes",
            failure,
            () => {
              const lines = callLines(running().linesSince(mark), checkRunId);
              return lines.flat().length >= 4 && lines;
            }
          );
          return { ran, calls };
        }
      );
      const rows = await running().results(at);
      expect({
        said: ran.code === 0 ? "" : `${ran.stdout}${ran.stderr}`,
        brokersThatLogged: calls.map((lines) => lines.length > 0),
        grants: new Set(calls.flat().map((line) => String(line["grant"]))).size,
        observed: rows.map((row) => row.attestation.predicate.observed).sort(),
      }).toEqual({
        said: "",
        brokersThatLogged: [true, true],
        grants: 1,
        observed: [1, 2, 3, 4].map((i) => `write ${i} of one grant`),
      });
    }, 180_000);

    test("A7: Dispatch sees the broker's address and not the command's", async () => {
      useRowGuard(120_000);
      const at = "a7".repeat(20);
      const project = running().project;
      const env = await running().jobEnv(runAt(at, 207));
      const resultsPath = `/api/v2/projects/${project}/spec-check-results`;
      const probe = (
        withPlaceholder: boolean
      ): string => `const response = await fetch(process.env.DISPATCH_URL + ${JSON.stringify(resultsPath)}, {
 method: "POST",
 headers: {
  "Content-Type": "application/json",
  "Idempotency-Key": crypto.randomUUID(),
  "X-Forwarded-For": "203.0.113.9",
  ...${JSON.stringify(testCall)},
  ${withPlaceholder ? 'Authorization: "DPoP " + process.env.DISPATCH_RESULTS_TOKEN,' : ""}
 },
 body: ${JSON.stringify(JSON.stringify({ commit: at, check: PROBE_CHECK, verdict: "pass", observed: "A7" }))},
});
await response.text();
console.log(JSON.stringify({ status: response.status, forwarded: response.headers.get("Cipher-Proxy-Forwarded"), code: response.headers.get("Cipher-Proxy-Code") }));
`;
      const answerOf = (ran: Ran): { readonly forwarded: string | null } => {
        if (ran.code !== 0) throw new Error(`the job's fetch failed: ${JSON.stringify(ran)}`);
        try {
          return JSON.parse(ran.stdout) as { forwarded: string | null };
        } catch {
          throw new Error(`the job's fetch printed no JSON answer: ${JSON.stringify(ran)}`);
        }
      };
      const send = async (
        withPlaceholder: boolean
      ): Promise<{ answer: unknown; access: Record<string, unknown>[] }> => {
        const mark = await running().logMark();
        return withStep(
          running().jobCommand([process.execPath, "-e", probe(withPlaceholder)]),
          env,
          async (step) => {
            const answer = answerOf(await step.end("the job's fetch to end"));
            const unforwarded = (): string | false =>
              answer.forwarded !== "true" &&
              `the proxy answered forwarded: ${JSON.stringify(answer.forwarded)}`;
            const resultPosts = (): Record<string, unknown>[] =>
              running()
                .linesSince(mark)
                .access.filter(
                  (record) => record["method"] === "POST" && record["path"] === resultsPath
                );
            if (!withPlaceholder) {
              await running().accessWritten();
              return { answer, access: resultPosts() };
            }
            const access = await step.until(
              "Dispatch's access log to show the job's write",
              unforwarded,
              () => {
                const lines = resultPosts();
                return lines.length > 0 && lines;
              }
            );
            return { answer, access };
          }
        );
      };

      const stored = await send(true);
      expect({
        answer: stored.answer,
        stored: (await running().results(at)).length,
        addresses: stored.access.map((record) => record["address"]),
      }).toEqual({
        answer: { status: 201, forwarded: "true", code: null },
        stored: 1,
        addresses: ["127.0.0.1"],
      });

      const refusedHere = await send(false);
      expect(refusedHere).toEqual({
        answer: { status: 403, forwarded: "false", code: "NO_PLACEHOLDER" },
        access: [],
      });
      expect((await running().results(at)).length).toBe(1);
    }, 120_000);

    test("A4: an ended grant ends the proxy's use", async () => {
      useRowGuard(180_000);
      const live = running();
      const at = "a4".repeat(20);
      live.setFiles(at, specFiles);
      const env = await live.jobEnv({
        sha: at,
        ref: REF,
        job: JOB,
        runAttempt: 1,
        checkRunId: 204,
      });
      const gate = join(gates, "a4");
      mkdirSync(gate);
      const firstExit = join(gate, "first.exit");
      const go = join(gate, "go");

      const { first, storedFirst, endedGrants, mark, ran, refusals } = await withStep(
        live.jobCommand([
          "sh",
          "-c",
          GATED,
          "sh",
          gate,
          ...resultArgv(live.project, at, PROBE_CHECK, []),
        ]),
        env,
        async (step) => {
          const first = await step.until(
            "the gated step's first write to record its exit status",
            () => "the gated step ended",
            () => (existsSync(firstExit) ? readFileSync(firstExit, "utf8").trim() : "")
          );
          const storedFirst = (
            await settled("Dispatch's results at the row's commit", live.results(at))
          ).length;
          const endedGrants = await settled(
            "the brokers to end the grant rows of check run 204",
            live.endResultGrants(204)
          );
          if (endedGrants !== 1) {
            throw new Error(
              `the brokers ended ${endedGrants} grant rows of check run 204, not one`
            );
          }
          const mark = await live.logMark();
          writeFileSync(go, "");
          const ran = await step.end("the gated step to end after its gate's release");
          const unrefused = ({ code, stdout, stderr }: Ran): string | false => {
            if (code !== 1) return `the step ended with exit ${code}`;
            return (
              !`${stdout}${stderr}`.includes('"code":"GRANT_NOT_LIVE"') &&
              "the step printed no GRANT_NOT_LIVE"
            );
          };
          const refusals = await step.until(
            "a broker to log its refusal of the write after the grant",
            unrefused,
            () => {
              const lines = live
                .linesSince(mark)
                .brokers.flat()
                .filter((record) => record["message"] === REFUSAL_LINE);
              return lines.length > 0 && lines;
            }
          );
          return { first, storedFirst, endedGrants, mark, ran, refusals };
        }
      );
      const said = `${ran.stdout}${ran.stderr}`;
      await live.accessWritten();
      const access = live.linesSince(mark).access;
      expect({
        first,
        storedFirst,
        endedGrants,
        code: ran.code,
        tunnelRefused: said.includes("AIRLOCK_TUNNEL_REFUSED"),
        status: said.includes("407 Proxy Authentication Required"),
        nothingSent: said.includes("nothing was sent to Dispatch"),
        printedCode: said.includes('{"airlock_refused":{"status":407,"code":"GRANT_NOT_LIVE",'),
        stored: (await live.results(at)).length,
        refusals: refusals.map((record) => ({
          status: record["status"],
          code: record["code"],
          method: record["method"],
          caller_class: record["caller_class"],
          host: record["host"],
          caller: record["caller"],
        })),
        access,
      }).toEqual({
        first: "0",
        storedFirst: 1,
        endedGrants: 1,
        code: 1,
        tunnelRefused: true,
        status: true,
        nothingSent: true,
        printedCode: true,
        stored: 1,
        refusals: [
          {
            status: 407,
            code: "GRANT_NOT_LIVE",
            method: "CONNECT",
            caller_class: "airlock",
            host: DISPATCH_HOST,
            caller: "",
          },
        ],
        access: [],
      });
    }, 180_000);
  }
);
