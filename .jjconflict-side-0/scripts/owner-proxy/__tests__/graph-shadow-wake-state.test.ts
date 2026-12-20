import { beforeEach, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { GraphEntry } from "../graph/entry.ts";
import { main } from "../graph/shadow.ts";
import {
  A,
  B,
  byItem,
  CLOSE,
  fenced,
  harness,
  RECORD,
  REFUSED,
  RUNNER_SESSION_ID,
  readEntries,
  readWakes,
} from "./fixtures/shadow-harness.ts";

const scratch = temporaryDirectories("graph-shadow-wake-state");
let state: string;
beforeEach(() => {
  state = scratch();
});

function entries(): GraphEntry[] {
  return readEntries(state);
}

function wakes(): Record<string, unknown>[] {
  return readWakes(state);
}

test("a wake record of another shape stops the wake, never reads as no earlier read", async () => {
  const partial = { at: "2026-12-10T11:00:00.000Z", source: "graph_items", ok: true };
  writeFileSync(join(state, "wakes.jsonl"), `${JSON.stringify({ ...partial, waiting_on: [A] })}\n`);
  await expect(
    main(["wake", "--config", "c.yaml", "--state", state], harness().deps)
  ).rejects.toThrow("wakes.jsonl record 1: a readable wake without its paths and counts");
});

test("concurrent judges append complete lines to the same log, near the largest an entry may be", async () => {
  // The evidence is only in the entry's JSON, so the log's line is most of the entry's 16 KiB.
  const reasonA = "A".repeat(1_000);
  const reasonB = "B".repeat(1_000);
  const evidence = Array.from(
    { length: 13 },
    (_, i) => `https://example.org/${String.fromCharCode(97 + i).repeat(990)}`
  );
  const h = harness({
    answers: {
      [A]: [() => ({ text: fenced({ ...CLOSE, evidence, reason: reasonA }) })],
      [B]: [() => ({ text: fenced({ ...CLOSE, evidence, reason: reasonB }) })],
    },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  const finals = byItem(entries().filter((e) => e.state === "final"));
  expect(finals.map((e) => e.reason)).toEqual([reasonA, reasonB]);
  expect(finals.every((e) => e.evidence.length === 13)).toBe(true);
  const lines = readFileSync(join(state, "entries.jsonl"), "utf8").split("\n");
  expect(Math.max(...lines.map((line) => Buffer.byteLength(line, "utf8")))).toBeGreaterThan(14_000);
});

test("overlapping wakes cannot both reserve the same two judge slots", async () => {
  const first = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  const entered = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const ctx = first.deps.ctx;
  first.deps.ctx = (server) => async (args, options) => {
    entered.resolve();
    await release.promise;
    return ctx(server)(args, options);
  };
  const active = main(["wake", "--config", "c.yaml", "--state", state], first.deps);
  await entered.promise;
  try {
    const second = harness();
    expect(await main(["wake", "--config", "c.yaml", "--state", state], second.deps)).toBe(1);
    expect(second.judged).toEqual([]);
    expect(second.output.join("\n")).toContain("already running");
  } finally {
    release.resolve();
    await active;
  }
});

test("a wake reservation is exclusive across processes and released if its holder dies", async () => {
  const child = Bun.spawn({
    cmd: [
      process.execPath,
      "-e",
      'import { Database } from "bun:sqlite"; const db = new Database(process.argv[1]); db.exec("BEGIN EXCLUSIVE"); console.log("locked"); await Bun.stdin.text();',
      join(state, "wake.sqlite"),
    ],
    stdin: "pipe",
    stdout: "pipe",
    stderr: "pipe",
  });
  const reader = child.stdout.getReader();
  try {
    const started = await reader.read();
    expect(new TextDecoder().decode(started.value)).toContain("locked");
    const h = harness({ owner: [], waiting: [] });
    expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(1);
    child.kill("SIGKILL");
    await child.exited;
    expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(0);
  } finally {
    child.kill("SIGKILL");
    await child.exited;
    await reader.cancel();
  }
});

test("every wake reads the runner's Dispatch actor once, before reconciliation reads a document", async () => {
  const h = harness({
    answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
  });
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  h.calls.length = 0;
  await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
  expect(h.calls.filter((c) => c === "dispatch whoami")).toHaveLength(1);
  expect(h.calls[0]).toBe("dispatch whoami");
  expect(h.calls.some((c) => c.includes(`/artifacts/${RECORD}`))).toBe(true);
  expect(wakes().map((w) => w.dispatch_actor)).toEqual([
    { kind: "session", id: RUNNER_SESSION_ID },
    { kind: "session", id: RUNNER_SESSION_ID },
  ]);
});

test.each([
  [
    "a whoami that failed",
    { ok: false, text: "SIGN_IN_REQUIRED: run agent-secrets login\nmore" },
    "the runner's Dispatch actor is unknown: dispatch whoami failed: SIGN_IN_REQUIRED: run agent-secrets login",
  ],
  [
    "a whoami that names no session",
    { ok: true, text: "Dispatch answered no identity" },
    "the runner's Dispatch actor is unknown: dispatch whoami named no session: Dispatch answered no identity",
  ],
])(
  "%s stops the wake before it reconciles, with no actor in its record",
  async (_name, whoami, reason) => {
    const h = harness({
      answers: { [A]: [() => ({ text: fenced(CLOSE) })], [B]: [() => ({ text: fenced(CLOSE) })] },
    });
    // The first wake's entries are not in the day document, so a reconciliation would send them.
    const edit = h.deps.dispatchDocEdit;
    h.deps.dispatchDocEdit = async () => REFUSED;
    await main(["wake", "--config", "c.yaml", "--state", state], h.deps);
    h.deps.dispatchDocEdit = edit;
    h.deps.dispatchWhoami = async () => {
      h.calls.push("dispatch whoami");
      return whoami;
    };
    h.calls.length = 0;
    const sent = h.docs.calls.length;
    expect(await main(["wake", "--config", "c.yaml", "--state", state], h.deps)).toBe(1);
    expect(h.calls).toEqual(["dispatch whoami"]);
    expect(h.docs.calls.length).toBe(sent);
    expect(wakes().at(-1)).toEqual({
      at: "2026-12-10T12:00:00.000Z",
      source: "graph_items",
      ok: false,
      reason,
      dispatch_actor: null,
    });
  }
);

test("a wake record from before the actor field reads, and one whose actor is malformed stops the wake", async () => {
  const before = {
    at: "2026-12-10T11:00:00.000Z",
    source: "graph_items",
    ok: true,
    owner: [A],
    waiting_on: [A, B, "questions/c.md"],
    items: 3,
    listed: [],
    running: 0,
    waiting: 0,
  };
  writeFileSync(join(state, "wakes.jsonl"), `${JSON.stringify(before)}\n`);
  expect(await main(["wake", "--config", "c.yaml", "--state", state], harness().deps)).toBe(0);
  for (const actor of [{ kind: "session" }, { kind: "session", id: "" }, "session x"]) {
    writeFileSync(
      join(state, "wakes.jsonl"),
      `${JSON.stringify({ ...before, dispatch_actor: actor })}\n`
    );
    await expect(
      main(["wake", "--config", "c.yaml", "--state", state], harness().deps)
    ).rejects.toThrow("wakes.jsonl record 1: a dispatch_actor without its kind and id");
  }
});
