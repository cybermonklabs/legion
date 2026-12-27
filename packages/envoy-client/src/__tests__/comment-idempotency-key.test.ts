import { describe, expect, jest, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  IDEMPOTENCY_KEY_HEADER,
  IDEMPOTENCY_KEY_REUSED,
  IDEMPOTENCY_REPLAYED_HEADER,
} from "@legion/contracts";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { type FakeDispatchCall, fakeDispatchFetch } from "../../test/fake-dispatch";
import { keyedLayer } from "../../test/keyed-layer";
import { commandHelp, parseCommand } from "../dispatch-command";
import { runDispatchCli } from "../dispatch-cli";
import { OK, REFUSED, USAGE } from "../dispatch-commands/exit-codes";
import { resetAdviceMemory } from "../dispatch-execute";

const makeDirectory = temporaryDirectories("comment-idempotency-key");
const TOKEN = fixtureSecret("dsp");
const KEY = "linux-2713.recovery:DSP-1.comment-1";
const COMMENT_PATH = "/api/v1/issues/DSP-1/comments";
const COMMENT = ["comment", "--issue", "DSP-1", "--body", "Over to you."] as const;
const PNG = Buffer.from("89504e470d0a1a0a0000000d49484452", "hex");
const noFiles = {
  readText(): string {
    throw new Error("no file is read");
  },
};

interface Ran {
  readonly code: number;
  readonly stdout: string;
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
  const code = await runDispatchCli(
    argv,
    {
      HOME: stateDir,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "ses-1",
      DISPATCH_URL: "http://127.0.0.1:9",
      DISPATCH_TOKEN: TOKEN,
      DISPATCH_STATE_DIR: stateDir,
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: () => {},
      readText: (path) => readFileSync(path, "utf-8"),
      cwd: stateDir,
      fetchImpl,
    }
  );
  return { code, stdout };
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
    expect(parseCommand([...COMMENT, "--idempotency-key", KEY], noFiles)).toEqual({
      kind: "call",
      tool: "dispatch_comment",
      args: { issue: "DSP-1", body: "Over to you." },
      dryRun: false,
      idempotencyKey: KEY,
    });
    expect(
      parseCommand(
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
    expect(parseCommand([...COMMENT, `--idempotency-key=${key}`], noFiles)).toEqual({
      kind: "refused",
      tool: "dispatch_comment",
      problems: [
        `--idempotency-key takes 1 to 128 of the characters A-Z a-z 0-9 . _ : -, not ${JSON.stringify(key)}`,
      ],
    });
  });

  test("a key of 128 characters is taken", () => {
    const key = "k".repeat(128);
    expect(parseCommand([...COMMENT, "--idempotency-key", key], noFiles)).toMatchObject({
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
    expect(ran.stdout).toContain("--idempotency-key does not go with --image");
    expect(dispatch.posts()).toEqual([]);
  });
});
