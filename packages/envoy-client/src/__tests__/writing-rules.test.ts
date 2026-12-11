import { afterEach, describe, expect, setSystemTime, spyOn, test } from "bun:test";
import * as fs from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import {
  RULES_COMMENT,
  RULES_MARKER,
  RULES_SESSION,
  rulesCliChild,
  writingRulesEnvironment,
  writingRulesStandin,
} from "../../test/writing-rules";
import { rulesCli } from "../../test/writing-rules-cli";
import { bearerCredential } from "../bearer";
import { DispatchClient, DispatchWriteHeld } from "../dispatch-http";
import {
  noteCompaction,
  readWritingRulesSettings,
  saveWritingRulesSettings,
  writingRulesCompactions,
} from "../dispatch-session-state";
import { writingRulesRefusal } from "../writing-rules";

const makeRoot = temporaryDirectories("written-rules-state");
afterEach(() => setSystemTime());

function scenario() {
  const root = makeRoot();
  const dispatch = writingRulesStandin();
  const dir = join(root, "state", "sessions", RULES_SESSION);
  return {
    root,
    dir,
    dispatch,
    run: (env?: Record<string, string>) =>
      rulesCli(root, "http://dispatch.test", {
        fetchImpl: dispatch.fetch,
        ...(env === undefined ? {} : { env }),
      }),
  };
}

describe("the written-rules state table", () => {
  test("row 1: the first qualifying write shows rules, sends no mutation and claims count zero", async () => {
    const { dir, dispatch, run } = scenario();
    const first = await run();
    expect(first.code).toBe(1);
    expect(first.stdout).toContain(RULES_MARKER);
    expect(dispatch.posted()).toHaveLength(0);
    expect(fs.existsSync(join(dir, "writing-rules-shown-0"))).toBe(true);
  });

  test("row 2: a write after the count's shown claim posts", async () => {
    const { dispatch, run } = scenario();
    expect((await run()).code).toBe(1);
    expect((await run()).code).toBe(0);
    expect(dispatch.posted()).toHaveLength(1);
    expect(dispatch.asked("/api/v1/writing-rules")).toHaveLength(1);
  });

  test("row 3: a completed compaction makes the next write claim the new count and refuse", async () => {
    const { dir, dispatch, run } = scenario();
    expect((await run()).code).toBe(1);
    expect((await run()).code).toBe(0);
    noteCompaction(dir);
    expect((await run()).code).toBe(1);
    expect(fs.existsSync(join(dir, "writing-rules-shown-1"))).toBe(true);
    expect(dispatch.posted()).toHaveLength(1);
  });

  test("row 4: the write after the new count's claim posts", async () => {
    const { dir, dispatch, run } = scenario();
    expect((await run()).code).toBe(1);
    noteCompaction(dir);
    expect((await run()).code).toBe(1);
    expect((await run()).code).toBe(0);
    expect(dispatch.posted()).toHaveLength(1);
  });

  test("row 5: refusal off posts every write and asks for no rules", async () => {
    const { dir, dispatch, run } = scenario();
    dispatch.state.refusal = "off";
    expect((await run()).code).toBe(0);
    noteCompaction(dir);
    expect((await run()).code).toBe(0);
    expect(dispatch.posted()).toHaveLength(2);
    expect(dispatch.asked("/api/v1/writing-rules")).toHaveLength(0);
  });

  for (const age of [599_999, 600_000, 600_001]) {
    test(`rows 6-7: a cached off answer ${age} milliseconds old decides only below ten minutes`, async () => {
      const { dir, dispatch, run } = scenario();
      const now = Date.now();
      setSystemTime(new Date(now));
      saveWritingRulesSettings(dir, { readAt: new Date(now - age).toISOString(), refusal: false });
      expect((await run()).code).toBe(age < 600_000 ? 0 : 1);
      expect(dispatch.asked("/api/v1/settings/writing-rules")).toHaveLength(age < 600_000 ? 0 : 1);
    });
  }

  for (const readAt of ["not-a-date", "2999-01-01T00:00:00Z"]) {
    test(`an invalid or future settings timestamp ${readAt} does not decide a write`, async () => {
      const { dir, dispatch, run } = scenario();
      saveWritingRulesSettings(dir, { readAt, refusal: false });
      expect((await run()).code).toBe(1);
      expect(dispatch.asked("/api/v1/settings/writing-rules")).toHaveLength(1);
    });
  }

  for (const args of [
    ["ask", "--issue", "DSP-1", "--question", "Which window?", "--option", "Morning"],
    ["issue", "--project", "DSP", "--title", "Deployment window"],
    ["message", "--issue", "DSP-1", "--body", "The deploy finished."],
  ]) {
    test(`${args[0]} captures its actual prose write and sends none of it before showing rules`, async () => {
      const { root, dispatch } = scenario();
      const result = await rulesCli(root, "http://dispatch.test", {
        args,
        fetchImpl: dispatch.fetch,
      });
      expect(result.code).toBe(1);
      expect(result.stdout).toContain(RULES_MARKER);
      expect(
        dispatch.requests
          .filter((request) => request.method !== "GET")
          .map((request) => request.path)
      ).toEqual(["/api/v1/writing-rules"]);
    });
  }

  test("a first call with a picture captures its prose route, and only the resend uploads and posts", async () => {
    const { root, dispatch } = scenario();
    const image = join(root, "shot.png");
    fs.writeFileSync(image, Buffer.from("89504e470d0a1a0a0000000d49484452", "hex"));
    const args = [
      "comment",
      "--issue",
      "DSP-1",
      "--body",
      "The deploy finished.",
      "--image",
      image,
    ];
    const first = await rulesCli(root, "http://dispatch.test", { args, fetchImpl: dispatch.fetch });
    expect(first.code).toBe(1);
    expect(first.stdout).toContain(RULES_MARKER);
    expect(dispatch.asked("/api/v1/issues/DSP-1/artifacts")).toHaveLength(0);
    expect(dispatch.asked("/api/v1/writing-rules")[0]?.body).toMatchObject({
      route: `POST ${RULES_COMMENT}`,
    });
    const retry = await rulesCli(root, "http://dispatch.test", { args, fetchImpl: dispatch.fetch });
    expect(retry.code, retry.stdout).toBe(0);
    expect(
      dispatch
        .asked("/api/v1/issues/DSP-1/artifacts")
        .filter((request) => request.method === "POST")
    ).toHaveLength(1);
    expect(dispatch.posted()).toHaveLength(1);
  });

  test("row 8: an old server's missing settings route is cached as off", async () => {
    const { dir, dispatch, run } = scenario();
    dispatch.state.settingsStatus = 404;
    expect((await run()).code).toBe(0);
    expect((await run()).code).toBe(0);
    expect(dispatch.asked("/api/v1/settings/writing-rules")).toHaveLength(1);
    expect(readWritingRulesSettings(dir)?.refusal).toBe(false);
  });

  test("row 9: failed settings are not cached and the next write asks again", async () => {
    const { dir, dispatch, run } = scenario();
    dispatch.state.settingsStatus = 500;
    expect((await run()).code).toBe(0);
    expect(readWritingRulesSettings(dir)).toBeUndefined();
    dispatch.state.settingsStatus = 200;
    expect((await run()).code).toBe(1);
    expect(dispatch.asked("/api/v1/settings/writing-rules")).toHaveLength(2);
    expect(dispatch.posted()).toHaveLength(1);
  });

  test("row 9: a failed network settings read is retried by the next call", async () => {
    const { root, dispatch } = scenario();
    let failures = 1;
    const fetchImpl = (async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input).endsWith("/settings/writing-rules") && failures-- > 0)
        throw new TypeError("network failed");
      return dispatch.fetch(input, init);
    }) as typeof fetch;
    expect((await rulesCli(root, "http://dispatch.test", { fetchImpl })).code).toBe(0);
    expect((await rulesCli(root, "http://dispatch.test", { fetchImpl })).code).toBe(1);
    expect(dispatch.posted()).toHaveLength(1);
  });

  test("row 10: failed rules remove only the owning claim and let this write post", async () => {
    const { dir, dispatch, run } = scenario();
    dispatch.state.rulesStatus = 400;
    expect((await run()).code).toBe(0);
    expect(fs.existsSync(join(dir, "writing-rules-shown-0"))).toBe(false);
    dispatch.state.rulesStatus = 200;
    expect((await run()).code).toBe(1);
    expect(dispatch.posted()).toHaveLength(1);
    expect(dispatch.asked("/api/v1/writing-rules")).toHaveLength(2);
  });

  for (const args of [
    ["projects"],
    ["artifact", "--issue", "DSP-1", "--name", "brief.md", "--content", "# Brief"],
    ["doc-edit", "--issue", "DSP-1", "--ops-json", '[{"op":"append","markdown":"A note."}]'],
  ]) {
    test(`row 11: ${args.join(" ")} asks nothing about written rules`, async () => {
      const { root, dispatch } = scenario();
      await rulesCli(root, "http://dispatch.test", { args, fetchImpl: dispatch.fetch });
      expect(dispatch.asked("/api/v1/settings/writing-rules")).toHaveLength(0);
    });
  }

  test("row 12: a person's typed call keeps the agent's first-show interval untouched", async () => {
    const { dir, dispatch, run } = scenario();
    expect((await run({ DISPATCH_PERSON_TYPED: "1" })).code).toBe(0);
    expect(dispatch.asked("/api/v1/settings/writing-rules")).toHaveLength(0);
    expect(fs.existsSync(join(dir, "writing-rules-shown-0"))).toBe(false);
    expect((await run()).code).toBe(1);
    expect(dispatch.posted()).toHaveLength(1);
  });

  test("row 13: invalid arguments use the existing usage refusal and claim nothing", async () => {
    const { root, dir, dispatch } = scenario();
    const result = await rulesCli(root, "http://dispatch.test", {
      args: ["comment", "--issue", "DSP-1"],
      fetchImpl: dispatch.fetch,
    });
    expect(result.code).toBe(2);
    expect(dispatch.requests).toHaveLength(0);
    expect(fs.existsSync(join(dir, "writing-rules-shown-0"))).toBe(false);
  });

  test("row 14: a claim's filesystem failure permits the write and prints one stderr line", async () => {
    const { dir, dispatch, run } = scenario();
    saveWritingRulesSettings(dir, { readAt: new Date().toISOString(), refusal: true });
    const open = fs.openSync;
    const failure = spyOn(fs, "openSync").mockImplementation(
      (...args: Parameters<typeof fs.openSync>) => {
        if (String(args[0]) === join(dir, "writing-rules-shown-0"))
          throw Object.assign(new Error("claim denied"), { code: "EACCES" });
        return open(...args);
      }
    );
    try {
      const result = await run();
      expect(result.code).toBe(0);
      expect(result.stderr.trim().split("\n")).toHaveLength(1);
      expect(result.stderr).toContain("claim denied");
      expect(dispatch.posted()).toHaveLength(1);
    } finally {
      failure.mockRestore();
    }
  });

  test("row 15: malformed state.json fails naming the file before any write", async () => {
    const { dir, dispatch, run } = scenario();
    fs.mkdirSync(dir, { recursive: true });
    fs.writeFileSync(join(dir, "state.json"), "{broken");
    const result = await run();
    expect(result.code).toBe(2);
    expect(result.stdout).toContain(join(dir, "state.json"));
    expect(dispatch.requests).toHaveLength(0);
  });

  test("row 16: two actual first-write processes refuse exactly one and post the other", async () => {
    const { root, dispatch } = scenario();
    const server = dispatch.serve();
    let arrived = 0;
    const simultaneous = Promise.withResolvers<void>();
    dispatch.state.beforeSettings = async () => {
      if (++arrived === 2) simultaneous.resolve();
      await simultaneous.promise;
    };
    try {
      const outcomes = await Promise.all([
        rulesCliChild(root, server.url),
        rulesCliChild(root, server.url),
      ]);
      expect(outcomes.map((outcome) => outcome.code).sort()).toEqual([0, 1]);
      expect(dispatch.asked("/api/v1/writing-rules")).toHaveLength(1);
      expect(dispatch.posted()).toHaveLength(1);
    } finally {
      simultaneous.resolve();
      server.stop();
    }
  });

  test("row 17: compaction between a refusal and its retry refuses that retry once more", async () => {
    const { dir, dispatch, run } = scenario();
    expect((await run()).code).toBe(1);
    noteCompaction(dir);
    expect((await run()).code).toBe(1);
    expect(dispatch.posted()).toHaveLength(0);
    expect((await run()).code).toBe(0);
  });

  test("row 18: another process appends a compaction while the CLI rewrites state.json", async () => {
    const { root, dir, dispatch, run } = scenario();
    expect((await run()).code).toBe(1);
    dispatch.state.beforeComment = async () => {
      const source = fileURLToPath(new URL("../dispatch-session-state.ts", import.meta.url));
      const child = Bun.spawn(
        [
          process.execPath,
          "--eval",
          `import { noteCompaction } from ${JSON.stringify(source)}; noteCompaction(${JSON.stringify(dir)});`,
        ],
        {
          cwd: root,
          env: writingRulesEnvironment(root, "http://dispatch.test"),
          stdin: "ignore",
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      const outcome = Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      try {
        const [code, , stderr] = await settled("the separate compaction writer to append", outcome);
        expect(code, stderr).toBe(0);
      } finally {
        if (child.exitCode === null) child.kill("SIGKILL");
        await child.exited;
      }
    };
    expect((await run()).code).toBe(0);
    dispatch.state.beforeComment = undefined;
    expect(writingRulesCompactions(dir)).toBe(1);
    expect((await run()).code).toBe(1);
    expect(dispatch.posted()).toHaveLength(1);
  });
});

test("capture stops keyed, unkeyed and proxy-bound writes before credential presentation or fetch", async () => {
  let credentials = 0,
    fetches = 0;
  const noFetch: typeof fetch = Object.assign(
    async (_input: RequestInfo | URL, _init?: RequestInit): Promise<Response> => {
      fetches++;
      throw new Error("must not fetch");
    },
    { preconnect: fetch.preconnect }
  );
  const client = new DispatchClient(
    "https://dispatch.test",
    {
      ...bearerCredential(fixtureSecret("dsp")),
      headers: async () => {
        credentials++;
        return {};
      },
      approveRoute: async () => {
        credentials++;
        throw new Error("must not resolve a proxy credential");
      },
    },
    noFetch,
    { holdWrites: true }
  );
  for (const call of [
    () =>
      client.message("DSP-1", { body: "A note.", actor: { kind: "session", id: RULES_SESSION } }),
    () => client.sendRoute("DELETE", "/api/v1/comments/comment-1"),
    () => client.reviewArtifact("artifact-1", 1, { state: "approved" }),
  ]) {
    await expect(call()).rejects.toBeInstanceOf(DispatchWriteHeld);
  }
  expect(credentials).toBe(0);
  expect(fetches).toBe(0);
});

test("a failed rules computation releases its own claim after another call found it", async () => {
  const root = makeRoot(),
    dir = join(root, "session");
  const dispatch = writingRulesStandin();
  dispatch.state.rulesStatus = 400;
  const settings = new DispatchClient(
    "http://dispatch.test",
    bearerCredential(fixtureSecret("dsp")),
    dispatch.fetch,
    { retryNoRoute: false }
  );
  const call = {
    tool: "dispatch_comment",
    dir,
    now: Date.now(),
    client: settings,
    settingsClient: settings,
    passesCheck: async () => true,
    heldRun: async () => {
      throw new DispatchWriteHeld("POST", `http://dispatch.test${RULES_COMMENT}`, "{}");
    },
    warn: () => undefined,
  };
  const firstEntered = Promise.withResolvers<void>(),
    finish = Promise.withResolvers<void>();
  dispatch.state.beforeRules = async () => {
    firstEntered.resolve();
    await finish.promise;
  };
  const first = writingRulesRefusal(call);
  try {
    await settled("the claim owner to request its rules", firstEntered.promise);
    expect(await writingRulesRefusal(call)).toBeUndefined();
    expect(fs.existsSync(join(dir, "writing-rules-shown-0"))).toBe(true);
  } finally {
    finish.resolve();
  }
  expect(await settled("the failed rules request to release its claim", first)).toBeUndefined();
  expect(fs.existsSync(join(dir, "writing-rules-shown-0"))).toBe(false);
});
