import { expect, test } from "bun:test";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  readlinkSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { ORIGINAL_THREAD, QUEUED_MESSAGE_ID } from "../../test/codex-launch-server-fixture";
import {
  captureCodexLaunch,
  codexDispatchAdmission,
  codexWorkerForPid,
  findCodexAppServer,
} from "../codex-dispatch";
import { runDispatchCli } from "../dispatch-cli";

const fixture = fileURLToPath(
  new URL("../../test/codex-launch-server-fixture.ts", import.meta.url)
);
const installedFixture = `#!${process.execPath}\nimport { runCodexFixture } from ${JSON.stringify(fixture)};\nawait runCodexFixture();\n`;
const signedOut = '#!/bin/sh\nprintf "%s\\n" "$*" >> "$CODEX_TEST_CALLS"\nexit 1\n';
const signedIn = { script: installedFixture };

async function runFixture(
  argv: readonly string[],
  options: { env?: Record<string, string>; script?: string } = {}
) {
  const root = mkdtempSync(join(tmpdir(), "dispatch-codex-test-"));
  const callsFile = join(root, "calls");
  writeFileSync(join(root, "codex"), options.script ?? signedOut, { mode: 0o700 });
  let output = "";
  try {
    const code = await runDispatchCli(
      argv,
      {
        HOME: root,
        PATH: root,
        TMPDIR: root,
        CODEX_TEST_CALLS: callsFile,
        ...options.env,
      },
      {
        cwd: root,
        readText: (path) => readFileSync(path, "utf8"),
        stdout: (line) => {
          output += line;
        },
        stderr: (line) => {
          output += line;
        },
        fetchImpl: Object.assign(() => {
          throw new Error("Dispatch was contacted");
        }, fetch),
      }
    );
    return {
      code,
      output,
      calls: existsSync(callsFile) ? readFileSync(callsFile, "utf8") : "",
      createdLaunchDirectory: existsSync(join(root, ".local/state/claude-envoy/codex/launches")),
    };
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
}

test.each([
  { args: ["--enable", "send_message_to_user_async"] },
  { args: ["--enable=send_message_to_user_async"] },
  { args: ["-c", "tools.experimental_request_user_input.enabled=true"] },
  { args: ["--remote", "unix:///other.sock"] },
  { args: ["resume"] },
])("dispatch codex rejects unapproved launcher arguments ($args)", async ({ args }) => {
  const result = await runFixture(["codex", ...args]);
  expect(result).toMatchObject({ code: 2, calls: "" });
  expect(result.output).toContain("Usage: dispatch codex");
});

test("dispatch codex tells the signed-out user how to sign in before starting an app server", async () => {
  const result = await runFixture(["codex"]);
  expect(result).toEqual({
    code: 1,
    calls: "login status\n",
    output: "run `codex login` first\n",
    createdLaunchDirectory: false,
  });
});

test("the Dispatch CLI refuses a Codex host before looking for a thread or contacting Dispatch", async () => {
  const result = await runFixture(["ask", "--dry-run"], { env: { DISPATCH_HOST: "codex" } });
  expect(result).toEqual({
    code: 1,
    calls: "",
    output: "Start Codex with `dispatch codex` to use Dispatch.\n",
    createdLaunchDirectory: false,
  });
});

test.skipIf(process.platform !== "linux")(
  "the worker policy admits only the attested native process, thread and generation",
  async () => {
    const home = mkdtempSync(join(tmpdir(), "dispatch-worker-policy-"));
    const directory = join(home, ".legion-dispatch");
    const proof = join(directory, "1.json");
    const codex = join(home, "codex");
    mkdirSync(directory, { mode: 0o700 });
    writeFileSync(
      codex,
      `#!${process.execPath}
console.log("ready");
await Bun.stdin.text();
`,
      { mode: 0o700 }
    );
    const env = {
      CODEX_HOME: home,
      LEGION_GENERATION: "1",
      LEGION_CODEX_THREAD_FILE: join(home, "thread-1.json"),
      LEGION_CODEX_DISPATCH_PROOF: proof,
    };
    const worker = Bun.spawn([codex], { env, stdin: "pipe", stdout: "pipe" });
    const plain = Bun.spawn([codex], { env, stdin: "pipe", stdout: "pipe" });
    try {
      for (const child of [worker, plain]) {
        const reader = child.stdout.getReader();
        const first = await reader.read();
        reader.releaseLock();
        expect(new TextDecoder().decode(first.value)).toBe("ready\n");
      }
      expect(codexWorkerForPid(worker.pid, env)).toBeUndefined();
      const { pid, start, device, inode } = captureCodexLaunch(worker.pid, crypto.randomUUID(), home);
      const receipt = {
        pid, start, device, inode, threadId: ORIGINAL_THREAD, generation: 1,
        catalog: join(directory, "models-1.json"),
      };
      writeFileSync(proof, JSON.stringify(receipt), { mode: 0o600 });
      const admitted = codexWorkerForPid(worker.pid, env);
      expect(admitted).toEqual(receipt);
      expect(codexDispatchAdmission({ worker: admitted }, ORIGINAL_THREAD)).toBe("admitted");
      expect(codexDispatchAdmission({ worker: admitted }, crypto.randomUUID())).toBe("refused");
      expect(codexWorkerForPid(plain.pid, env)).toBeUndefined();
      expect(codexWorkerForPid(worker.pid, { ...env, LEGION_GENERATION: "2" })).toBeUndefined();
      writeFileSync(proof, JSON.stringify({ ...receipt, start: "0" }));
      expect(codexWorkerForPid(worker.pid, env)).toBeUndefined();
    } finally {
      worker.kill();
      plain.kill();
      await Promise.all([worker.exited, plain.exited]);
      rmSync(home, { recursive: true, force: true });
    }
  }
);

function eventsFrom(calls: string) {
  return calls
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line));
}

test("the relay is the only backend client and filters thread settings and account changes", async () => {
  const answer = await runFixture(["codex", "resume", ORIGINAL_THREAD], signedIn);
  expect(answer.code, answer.output).toBe(0);
  const events = eventsFrom(answer.calls);
  expect(events.filter((event) => event === "backend connection")).toHaveLength(1);
  expect(events.find((event) => event.terminal)).toEqual({
    terminal: ["resume", ORIGINAL_THREAD],
    hasMarker: false,
  });
  const launched = events.find((event) => event.appArgs);
  expect(launched.catalog).toEqual({
    models: [{ slug: "model", experimental_supported_tools: ["exec"], description: "fixture" }],
  });
  expect(launched.appArgs).toContain("tools.experimental_request_user_input.enabled=false");
  expect(launched.appArgs).toContain("features.send_message_to_user_async=false");
  const calls = events.filter((event) => event.method);
  const resumed = calls.findIndex((event) => event.method === "thread/resume");
  expect(resumed).toBeGreaterThan(0);
  expect(calls[resumed].params.config).toEqual({
    tools: { other: 1 },
    features: { other: true },
    "unrelated.option": "kept",
  });
  expect(
    calls
      .slice(0, resumed)
      .some((event) => event.method === "config/read" && event.params.includeLayers)
  ).toBe(true);
  expect(calls.slice(resumed + 1).map((event) => event.method)).toContain("config/read");
  expect(
    calls.filter((event) => ["accountSession/switch", "account/login/start"].includes(event.method))
  ).toEqual([]);
  expect(
    calls.find((event) => event.method === "initialize").params.capabilities.experimentalApi
  ).toBe(true);
}, 15_000);

test.each([
  { args: ["resume", ORIGINAL_THREAD], policy: "none", shouldRegister: true },
  { args: ["resume", ORIGINAL_THREAD], policy: "feature", shouldRegister: false },
  { args: [], policy: "none", shouldRegister: false },
])(
  "only a launcher-requested admitted resume supplies a record ($args $policy)",
  async ({ args, policy, shouldRegister }) => {
    const answer = await runFixture(["codex", ...args], {
      ...signedIn,
      env: { CODEX_TEST_INITIAL_POLICY: policy },
    });
    expect(answer.code, answer.output).toBe(0);
    const observed = eventsFrom(answer.calls).find((event) => "resumedRecord" in Object(event));
    expect(observed.resumedRecord).toEqual(
      shouldRegister
        ? {
            thread: ORIGINAL_THREAD,
            cwd: observed.cwd,
            transcript: join(observed.cwd, `${ORIGINAL_THREAD}.jsonl`),
          }
        : null
    );
  },
  15_000
);

test.each(["system", "feature", "sqlite", "catalog", "after:feature"])(
  "the relay refuses the affected thread for life when %s supplies protected policy",
  async (scenario) => {
    const answer = await runFixture(["codex"], {
      ...signedIn,
      env: { CODEX_TEST_SCENARIO: scenario },
    });
    expect(answer.code, answer.output).toBe(0);
    const probe = eventsFrom(answer.calls).find((event) => event.initial);
    expect(probe.initial).toMatchObject({
      code: 0,
      text: expect.stringContaining("Usage: dispatch"),
    });
    expect(probe.original).toEqual(probe.initial);
    const refusal = { code: 1, text: "Start Codex with `dispatch codex` to use Dispatch." };
    expect(probe.copiedMarker).toEqual(refusal);
    expect(probe.refused).toEqual(refusal);
    expect(probe.afterClearing).toEqual(refusal);
  },
  15_000
);

test("a Codex subagent inherits Dispatch admission from its recorded parent", async () => {
  const answer = await runFixture(["codex"], {
    ...signedIn,
    env: { CODEX_TEST_SCENARIO: "subagent" },
  });
  expect(answer.code, answer.output).toBe(0);
  const refused = { code: 1, text: "Start Codex with `dispatch codex` to use Dispatch." };
  expect(eventsFrom(answer.calls).find((event) => event.subagent)?.subagent).toEqual({
    admittedParent: { code: 0, text: "Usage: dispatch <command> [flags]" },
    completed: refused,
    unknownParent: refused,
    refusedParent: refused,
  });
}, 15_000);

test.each(["direct", "wrapped"] as const)(
  "a fork with inherited arguments cannot displace the %s Codex app server",
  async (shape) => {
    const bash = Bun.which("bash");
    if (bash === null) throw new Error("bash is required for the Codex process fixture");
    const directory = mkdtempSync(join(tmpdir(), "dispatch-codex-fork-"));
    const socket = join(directory, "listener socket");
    const listener = Bun.listen({ unix: socket, socket: { data() {} } });
    try {
      if (!("fd" in listener) || typeof listener.fd !== "number") {
        throw new Error("the Unix listener has no descriptor to pass to the process fixture");
      }
      const descriptor = readlinkSync(`/proc/self/fd/${listener.fd}`);
      const codex = join(directory, "codex");
      const catalog = join(directory, "catalog.json");
      symlinkSync(bash, codex);
      const command = [
        codex,
        "-c",
        `exec 4<&0
(exec 3>&- 1>&-; read -r -u 4) &
printf '%s %s\\n' "$BASHPID" "$!"
exec 1>&-
wait "$!"`,
        "codex",
        "app-server",
        `model_catalog_json=${JSON.stringify(catalog)}`,
      ];
      const wrapped = [
        bash,
        "-c",
        'exec 4<&0; "$@" <&4 & exec 3>&- 1>&-; wait "$!"',
        "wrapper",
        ...command,
      ];
      const appServer = Bun.spawn(shape === "direct" ? command : wrapped, {
        env: {},
        stdio: ["pipe", "pipe", "inherit", listener.fd],
      });
      try {
        const [servingPid, childPid] = (await new Response(appServer.stdout).text())
          .trim()
          .split(/\s+/)
          .map(Number);
        const parent = `/proc/${servingPid}`;
        const child = `/proc/${childPid}`;
        expect(servingPid).toBeGreaterThan(1);
        expect(childPid).toBeGreaterThan(1);
        expect(childPid).not.toBe(servingPid);
        if (shape === "direct") expect(servingPid).toBe(appServer.pid);
        else {
          expect(servingPid).not.toBe(appServer.pid);
          expect(readFileSync(`/proc/${appServer.pid}/comm`, "utf8").trim()).toBe("bash");
        }
        expect(
          readFileSync(`${parent}/task/${servingPid}/children`, "utf8").trim().split(/\s+/)
        ).toContain(String(childPid));
        expect(readFileSync(`${parent}/comm`, "utf8").trim()).toBe("codex");
        expect(readFileSync(`${child}/comm`, "utf8").trim()).toBe("codex");
        expect(readlinkSync(`${child}/exe`)).toBe(readlinkSync(`${parent}/exe`));
        expect(readFileSync(`${child}/cmdline`, "utf8")).toBe(
          readFileSync(`${parent}/cmdline`, "utf8")
        );
        expect(readlinkSync(`${parent}/fd/3`)).toBe(descriptor);
        expect(existsSync(`${child}/fd/3`)).toBe(false);
        expect(findCodexAppServer(appServer.pid, catalog, socket)).toBe(servingPid);
        expect(
          findCodexAppServer(appServer.pid, catalog, join(directory, "missing"))
        ).toBeUndefined();
      } finally {
        appServer.stdin.end();
        await appServer.exited;
      }
    } finally {
      listener.stop(true);
      rmSync(directory, { recursive: true, force: true });
    }
  }
);

test("a Codex shim records the native app server it launches", async () => {
  const answer = await runFixture(["codex"], {
    ...signedIn,
    env: { CODEX_TEST_SCENARIO: "system", CODEX_TEST_WRAPPED: "1" },
  });
  expect(answer.code, answer.output).toBe(0);
  const probe = eventsFrom(answer.calls).find((event) => event.initial);
  expect(probe.initial).toMatchObject({
    code: 0,
    text: expect.stringContaining("Usage: dispatch"),
  });
}, 15_000);

test("dispatch codex recognises a native-style listener published through a symlink", async () => {
  const answer = await runFixture(["codex"], {
    ...signedIn,
    env: { CODEX_TEST_SOCKET_SYMLINK: "1", CODEX_TEST_SCENARIO: "system" },
  });
  const events = eventsFrom(answer.calls);
  expect(events).toContain("backend connection");
  const socket = events.find((event) => event.symlinkTarget);
  const appArgs = events.find((event) => event.appArgs).appArgs;
  expect(`unix://${socket.advertised}`).toBe(appArgs[appArgs.indexOf("--listen") + 1]);
  expect(socket.symlinkTarget).toMatch(/\/physical\.sock$/);
  expect(answer.code, answer.output).toBe(0);
  expect(answer.createdLaunchDirectory).toBe(true);
  expect(events.find((event) => event.initial)?.initial).toMatchObject({
    code: 0,
    text: expect.stringContaining("Usage: dispatch"),
  });
}, 15_000);

test("dispatch codex refuses a listening socket with no eligible owner and creates no launch record", async () => {
  const answer = await runFixture(["codex"], {
    ...signedIn,
    env: { CODEX_TEST_WRAPPED: "non-codex" },
  });
  expect(eventsFrom(answer.calls)).toContain("backend connection");
  expect(answer.code).toBe(1);
  expect(answer.output).toContain("the Codex app server's process could not be identified");
  expect(answer.createdLaunchDirectory).toBe(false);
}, 15_000);

test.each(["direct", "symlink"] as const)(
  "dispatch codex refuses the listen path when it is owned outside the launched process tree (%s)",
  async (shape) => {
    const directory = mkdtempSync(join(tmpdir(), "dispatch-codex-owner-"));
    const control = join(directory, "control.sock");
    const physical = join(directory, "physical.sock");
    let address: string | undefined;
    let symlinkTarget: string | undefined;
    let connections = 0;
    let listener: Bun.Server<undefined> | undefined;
    const bind = Bun.serve({
      unix: control,
      async fetch(request) {
        address = await request.text();
        if (!address.startsWith("unix://") || listener !== undefined) {
          return new Response(null, { status: 400 });
        }
        const advertised = address.slice("unix://".length);
        listener = Bun.serve({
          unix: shape === "symlink" ? physical : advertised,
          fetch(req, server) {
            return server.upgrade(req) ? undefined : new Response(null, { status: 400 });
          },
          websocket: {
            open() {
              connections += 1;
              if (shape === "symlink") symlinkTarget = readlinkSync(advertised);
            },
            message() {},
          },
        });
        return shape === "symlink" ? new Response(physical) : new Response(null, { status: 204 });
      },
    });
    try {
      const answer = await runFixture(["codex"], {
        ...signedIn,
        env: { CODEX_TEST_EXTERNAL_SOCKET: control },
      });
      expect(address).toMatch(/^unix:\/\/.+\/sock$/);
      expect(connections).toBe(1);
      if (shape === "symlink") expect(symlinkTarget).toBe(physical);
      expect(answer.code).toBe(1);
      expect(answer.output).toContain("the Codex app server's process could not be identified");
      expect(answer.createdLaunchDirectory).toBe(false);
    } finally {
      listener?.stop(true);
      bind.stop(true);
      rmSync(directory, { recursive: true, force: true });
    }
  },
  15_000
);

test("the relay queues a version-seven submission and takes it back before a refused cold resume", async () => {
  const answer = await runFixture(["codex"], {
    ...signedIn,
    env: { CODEX_TEST_SCENARIO: "queue" },
  });
  expect(answer.code, answer.output).toBe(0);
  const events = eventsFrom(answer.calls);
  expect(events.find((event) => event.inbox)).toMatchObject({
    inbox: 204,
    stored: 204,
    refused: 409,
    stagedWaiting: false,
    stagedHeld: true,
  });
  const adds = events.filter((event) => event.method === "thread/queue/add");
  expect(adds.map((event) => event.params)).toEqual([
    {
      threadId: ORIGINAL_THREAD,
      clientUserMessageId: QUEUED_MESSAGE_ID,
      input: [{ type: "text", text: "- item\n- two", text_elements: [] }],
    },
  ]);
  const idle = events.findIndex((event) => event.method === "fixture/idle");
  expect(events.indexOf(adds[0])).toBeGreaterThan(idle);
  const deletion = events.findIndex((event) => event.method === "thread/queue/delete");
  const resume =
    events.length -
    1 -
    [...events].reverse().findIndex((event) => event.method === "thread/resume");
  expect(deletion).toBeGreaterThan(idle);
  expect(resume).toBeGreaterThan(deletion);
  expect(events[deletion].params).toEqual({
    threadId: ORIGINAL_THREAD,
    queuedSubmissionId: "submission",
  });
}, 15_000);
