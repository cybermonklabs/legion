import { describe, expect, jest, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  IDEMPOTENCY_KEY_HEADER,
  IDEMPOTENCY_KEY_REUSED,
  IDEMPOTENCY_REPLAYED_HEADER,
} from "@legion/contracts";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { type FakeDispatchCall, fakeDispatchFetch } from "../../test/fake-dispatch";
import { hang, keyedLayer, keyInFlight } from "../../test/keyed-layer";
import { commandHelp } from "../dispatch-command";
import { runDispatchCli } from "../dispatch-cli";
import { OK, REFUSED, USAGE } from "../dispatch-commands/exit-codes";
import { resetAdviceMemory } from "../dispatch-execute";
import { parseAndRead } from "./parse-and-read";

const makeDirectory = temporaryDirectories("comment-idempotency-key");
const TOKEN = fixtureSecret("dsp");
const KEY = "linux-2713.recovery:DSP-1.comment-1";
const COMMENT_PATH = "/api/v1/issues/DSP-1/comments";
const COMMENT = ["comment", "--issue", "DSP-1", "--body", "Over to you."] as const;
const PNG = Buffer.from("89504e470d0a1a0a0000000d49484452", "hex");
const PROJECT_SPEC = {
  id: "artifact-42",
  issue_key: null,
  project: "DSP",
  ref_key: "DSP/spec",
  slug: "spec",
  name: "spec.md",
  kind: "doc",
  primary: true,
  created_by: { kind: "session", id: "session-1" },
  created_at: "2026-09-20T00:00:00Z",
  versions: [],
};
const CALLER_KEY_NEXT = `the same request sent again under --idempotency-key ${KEY}, with a new --deadline-at where the first one passed, from the same login, directory, machine, session, session title and, where TMUX_PANE is set, tmux pane`;
const IMAGE_REFUSAL = "--idempotency-key does not go with --image";
const PROJECT_REFUSAL =
  "a comment on a project's document goes through another write, which takes no key of the caller's";
const PROJECT_COMMENT = [
  "comment",
  "--project",
  "DSP",
  "--artifact",
  "spec",
  "--body",
  "Over to you.",
] as const;
const PROJECT_REF_COMMENT = [
  "comment",
  "--ref",
  "dispatch://DSP/artifact/spec",
  "--body",
  "Over to you.",
] as const;
const noFiles = {
  readText(): string {
    throw new Error("no file is read");
  },
};

interface Ran {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
}

function posted(id: string) {
  return {
    id,
    issue_key: "DSP-1",
    ask_id: null,
    reply_to: null,
    advice: { issue_status: "in_progress", session_writes_since_human: 0, your_open_asks: [] },
  };
}

function notFound(call: FakeDispatchCall): Response {
  return Response.json({ code: "NOT_FOUND", error: call.url.pathname }, { status: 404 });
}

async function run(
  argv: readonly string[],
  stateDir: string,
  fetchImpl: typeof fetch
): Promise<Ran> {
  resetAdviceMemory();
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: stateDir,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "ses-1",
      DISPATCH_URL: "http://dispatch.test",
      DISPATCH_TOKEN: TOKEN,
      DISPATCH_STATE_DIR: stateDir,
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      readText: (path) => readFileSync(path, "utf-8"),
      cwd: stateDir,
      fetchImpl,
    }
  );
  return { code, stdout, stderr };
}

function keyedDispatch() {
  const firsts = new Map<string, { readonly body: string; readonly id: string }>();
  const dispatch = fakeDispatchFetch({
    handler: (call) => {
      if (call.method !== "POST" || call.url.pathname !== COMMENT_PATH) return notFound(call);
      const key = call.headers.get(IDEMPOTENCY_KEY_HEADER) ?? "";
      const echo = { [IDEMPOTENCY_KEY_HEADER]: key };
      const first = firsts.get(key);
      if (first === undefined) {
        const id = `comment-${firsts.size + 1}`;
        firsts.set(key, { body: call.body, id });
        return Response.json(posted(id), { status: 201, headers: echo });
      }
      if (first.body !== call.body) {
        return Response.json(
          {
            code: IDEMPOTENCY_KEY_REUSED,
            error: `Idempotency-Key "${key}" was already used with different content`,
          },
          { status: 422, headers: echo }
        );
      }
      return Response.json(posted(first.id), {
        status: 201,
        headers: { ...echo, [IDEMPOTENCY_REPLAYED_HEADER]: "?1" },
      });
    },
  });
  const posts = (): FakeDispatchCall[] => dispatch.calls.filter((call) => call.method === "POST");
  return { firsts, posts, fetchImpl: dispatch.fetchImpl };
}

describe("dispatch comment --idempotency-key <key>", () => {
  test("a comment takes it, and the parse carries it; a command that is no comment does not", () => {
    expect(parseAndRead([...COMMENT, "--idempotency-key", KEY], noFiles)).toEqual({
      kind: "call",
      tool: "dispatch_comment",
      args: { issue: "DSP-1", body: "Over to you." },
      dryRun: false,
      idempotencyKey: KEY,
    });
    expect(
      parseAndRead(
        ["message", "--issue", "DSP-1", "--body", "Over to you.", "--idempotency-key", KEY],
        noFiles
      )
    ).toMatchObject({ kind: "refused", problems: ["unknown flag --idempotency-key"] });
    const help = commandHelp("dispatch_comment");
    expect(help.split("\n")).toContain("  --idempotency-key <key>");
    expect(help).toContain("(24 h)");
    expect(help).toContain(`(${IDEMPOTENCY_KEY_REUSED})`);
  });

  test.each([
    "",
    "has space",
    "slash/in/it",
    "ключ",
    "k".repeat(129),
  ])("refuses the key %j before anything is sent", (key) => {
    expect(parseAndRead([...COMMENT, `--idempotency-key=${key}`], noFiles)).toEqual({
      kind: "refused",
      tool: "dispatch_comment",
      problems: [
        `--idempotency-key takes 1 to 128 of the characters A-Z a-z 0-9 . _ : -, not ${JSON.stringify(key)}`,
      ],
    });
  });

  test("a key of 128 characters is taken", () => {
    const key = "k".repeat(128);
    expect(parseAndRead([...COMMENT, "--idempotency-key", key], noFiles)).toMatchObject({
      kind: "call",
      idempotencyKey: key,
    });
  });

  test("a refused key exits as a usage error with no request", async () => {
    const stateDir = makeDirectory();
    const dispatch = keyedDispatch();
    const ran = await run(
      [...COMMENT, "--idempotency-key", "has space"],
      stateDir,
      dispatch.fetchImpl
    );
    expect(ran.code, ran.stdout).toBe(USAGE);
    expect(ran.stdout).toContain("--idempotency-key takes 1 to 128 of the characters");
    expect(dispatch.posts()).toEqual([]);
  });

  test("the command sends that exact Idempotency-Key on every attempt of the write", async () => {
    const stateDir = makeDirectory();
    const keys: string[] = [];
    const dispatch = fakeDispatchFetch({
      handler: (call) => {
        if (call.method !== "POST" || call.url.pathname !== COMMENT_PATH) return notFound(call);
        keys.push(call.headers.get(IDEMPOTENCY_KEY_HEADER) ?? "");
        return keys.length === 1
          ? Response.json({ code: "INTERNAL", error: "the database restarted" }, { status: 500 })
          : Response.json(posted("comment-1"), { status: 201 });
      },
    });
    let ended: Ran | undefined;
    jest.useFakeTimers();
    try {
      const call = run(
        [...COMMENT, "--idempotency-key", KEY],
        stateDir,
        keyedLayer(dispatch.fetchImpl) as typeof fetch
      ).then((result) => {
        ended = result;
      });
      await turnsUntil("the first attempt to go out", () => keys.length === 1);
      await turnsUntil("the command to end", () => ended !== undefined, {
        each: () => jest.advanceTimersByTime(100),
      });
      await call;
    } finally {
      jest.useRealTimers();
    }
    expect(ended?.code, ended?.stdout).toBe(OK);
    expect(ended?.stdout).toStartWith("Posted comment comment-1");
    expect(keys).toEqual([KEY, KEY]);
  });

  test("the same command sent again under the key posts nothing new and prints the first comment", async () => {
    const stateDir = makeDirectory();
    const dispatch = keyedDispatch();
    const argv = [...COMMENT, "--idempotency-key", KEY];

    const first = await run(argv, stateDir, keyedLayer(dispatch.fetchImpl) as typeof fetch);
    const again = await run(argv, stateDir, keyedLayer(dispatch.fetchImpl) as typeof fetch);

    expect(first.code, first.stdout).toBe(OK);
    expect(again.code, again.stdout).toBe(OK);
    expect(first.stdout).toStartWith("Posted comment comment-1");
    expect(again.stdout).toStartWith("Posted comment comment-1");
    expect(dispatch.posts().map((call) => call.headers.get(IDEMPOTENCY_KEY_HEADER))).toEqual([
      KEY,
      KEY,
    ]);
    expect(dispatch.posts()[1]?.body).toBe(dispatch.posts()[0]?.body);
    expect(dispatch.firsts.size).toBe(1);
  });

  test("another comment under the key stays Dispatch's refusal, sent once, inside a live deadline", async () => {
    const stateDir = makeDirectory();
    const dispatch = keyedDispatch();
    const first = await run(
      [...COMMENT, "--idempotency-key", KEY],
      stateDir,
      keyedLayer(dispatch.fetchImpl) as typeof fetch
    );
    expect(first.code, first.stdout).toBe(OK);

    const changed = await run(
      [
        "comment",
        "--issue",
        "DSP-1",
        "--body",
        "Changed my mind.",
        "--idempotency-key",
        KEY,
        "--deadline-at",
        String(Date.now() + 60_000),
      ],
      stateDir,
      keyedLayer(dispatch.fetchImpl) as typeof fetch
    );

    expect(changed.code, changed.stdout).toBe(REFUSED);
    expect(changed.stdout).toStartWith(`${IDEMPOTENCY_KEY_REUSED}: `);
    expect(changed.stdout).not.toContain("Posted comment");
    expect(changed.stdout).not.toContain("may or may not have taken effect");
    expect(dispatch.posts()).toHaveLength(2);
    expect(dispatch.firsts.size).toBe(1);
  });

  test("a key with --image is a usage error before any picture is uploaded or comment posted", async () => {
    const stateDir = makeDirectory();
    writeFileSync(join(stateDir, "picture.png"), PNG);
    const dispatch = keyedDispatch();
    const ran = await run(
      [...COMMENT, "--image", "picture.png", "--idempotency-key", KEY],
      stateDir,
      keyedLayer(dispatch.fetchImpl) as typeof fetch
    );
    expect(ran.code, ran.stdout).toBe(USAGE);
    expect(ran.stdout).toContain(IMAGE_REFUSAL);
    expect(dispatch.posts()).toEqual([]);
  });

  test.each([
    ["--project and --artifact", PROJECT_COMMENT],
    ["--ref", PROJECT_REF_COMMENT],
  ] as const)(
    "a key on a comment of a project's document named by %s is a usage error before any request",
    async (_label, argv) => {
      const stateDir = makeDirectory();
      const dispatch = fakeDispatchFetch({
        handler: (call) =>
          call.method === "GET" && call.url.pathname === "/api/v1/projects/DSP/artifacts/spec"
            ? Response.json(PROJECT_SPEC)
            : notFound(call),
      });
      const ran = await run(
        [...argv, "--idempotency-key", KEY],
        stateDir,
        keyedLayer(dispatch.fetchImpl) as typeof fetch
      );
      expect(ran.code, ran.stdout).toBe(USAGE);
      expect(ran.stdout).toContain(PROJECT_REFUSAL);
      expect(dispatch.calls).toEqual([]);
    }
  );

  test.each([
    ["--image", [...COMMENT, "--image", "picture.png"], IMAGE_REFUSAL],
    ["a project's document", [...PROJECT_COMMENT], PROJECT_REFUSAL],
    ["a project's document named by --ref", [...PROJECT_REF_COMMENT], PROJECT_REFUSAL],
  ] as const)(
    "a dry run with a key and %s refuses what the call refuses, and sends nothing",
    async (_label, argv, refusal) => {
      const stateDir = makeDirectory();
      writeFileSync(join(stateDir, "picture.png"), PNG);
      const dispatch = keyedDispatch();
      const ran = await run(
        [...argv, "--idempotency-key", KEY, "--dry-run"],
        stateDir,
        keyedLayer(dispatch.fetchImpl) as typeof fetch
      );
      expect(ran.code, ran.stdout).toBe(USAGE);
      expect(ran.stdout).toContain(refusal);
      expect(ran.stdout).not.toContain('"body": "Over to you."');
      expect(dispatch.posts()).toEqual([]);
    }
  );

  test("a caller-key timeout asks for the same request with a new deadline, not a read-back", async () => {
    const stateDir = makeDirectory();
    const dispatch = fakeDispatchFetch({
      handler: (call) =>
        call.method === "POST" && call.url.pathname === COMMENT_PATH
          ? hang(call.signal)
          : notFound(call),
    });
    const posts = (): FakeDispatchCall[] =>
      dispatch.calls.filter((call) => call.method === "POST");
    let ended: Ran | undefined;
    jest.useFakeTimers();
    try {
      const deadlineAt = Date.now() + 1_000;
      const call = run(
        [...COMMENT, "--idempotency-key", KEY, "--deadline-at", String(deadlineAt)],
        stateDir,
        keyedLayer(dispatch.fetchImpl) as typeof fetch
      ).then((result) => {
        ended = result;
      });
      await turnsUntil("the comment's POST to go out", () => posts().length === 1);
      jest.advanceTimersByTime(1_000);
      await turnsUntil("the command to end at its deadline", () => ended !== undefined);
      await call;
    } finally {
      jest.useRealTimers();
    }
    expect(ended?.code, ended?.stdout).toBe(REFUSED);
    expect(ended?.stdout).toContain("may or may not have taken effect");
    expect(ended?.stdout).toContain(
      `${CALLER_KEY_NEXT} returns the first attempt's outcome while Dispatch keeps the key.`
    );
    expect(ended?.stdout).not.toContain("a new command sends it under a new key");
    expect(posts().map((call) => call.headers.get(IDEMPOTENCY_KEY_HEADER))).toEqual([KEY]);
  });

  test.each([
    ["the caller's key", ["--idempotency-key", KEY], CALLER_KEY_NEXT],
    ["a key the command makes", [], "Do not stop it: Dispatch finishes "],
  ] as const)(
    "the wait for a write Dispatch still runs, under %s, says what a stopped command can do",
    async (_label, flags, words) => {
      const stateDir = makeDirectory();
      let attempts = 0;
      const dispatch = fakeDispatchFetch({
        handler: (call) => {
          if (call.method !== "POST" || call.url.pathname !== COMMENT_PATH) return notFound(call);
          attempts += 1;
          return attempts === 1
            ? keyInFlight()
            : Response.json(posted("comment-1"), { status: 201 });
        },
      });
      let ended: Ran | undefined;
      jest.useFakeTimers();
      try {
        const call = run(
          [...COMMENT, ...flags],
          stateDir,
          keyedLayer(dispatch.fetchImpl) as typeof fetch
        ).then((result) => {
          ended = result;
        });
        await turnsUntil("the first attempt to go out", () => attempts === 1);
        await turn();
        await turnsUntil("the command to end", () => ended !== undefined, {
          each: () => jest.advanceTimersByTime(100),
        });
        await call;
      } finally {
        jest.useRealTimers();
      }
      expect(ended?.code, ended?.stdout).toBe(OK);
      expect(ended?.stderr).toContain(words);
      expect(attempts).toBe(2);
    }
  );
});
