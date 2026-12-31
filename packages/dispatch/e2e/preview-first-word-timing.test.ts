import { expect, test } from "bun:test";
import { join } from "node:path";
import { setImmediate as flush } from "node:timers/promises";
import { sessionCookieName } from "./api";
import { runPreviewFirstWordTiming, stats, type TimingRow } from "./preview-first-word-timing";

test("computes the median and nearest-rank 90th percentile", () => {
  expect(stats([])).toEqual({ median: null, p90: null });
  expect(stats([90, 3, 20, 12, 7])).toEqual({ median: 12, p90: 90 });
  expect(stats([80, 3, 900, 20, 7, 40, 10, 60, 2, 120])).toEqual({ median: 30, p90: 120 });
});

const issue = "PREVIEW-32";
const login = "preview-reader";
const cookie = `${sessionCookieName}=test-session`;
const timingScript = join(import.meta.dir, "preview-first-word-timing.ts");
const operations = {
  "/api/v2/definitions": "define",
  rewrites: "rewrite",
  "instructed-rewrites": "instructed-rewrite",
} as const;
type Operation = (typeof operations)[keyof typeof operations];
type Fault = "closed" | "blank" | "refused" | "unfinished";
type Press = { kind: Operation; id: string; definition?: string; fault?: Fault };
const definitionFaults: readonly Fault[] = ["closed", "blank", "unfinished"];

function stream(press: Press, ended: Set<string>, endOnly: boolean) {
  const encoder = new TextEncoder();
  const blank = press.definition ? { definitions: [{ meaning: "  " }] } : { body: "  " };
  const visible = press.definition
    ? { definitions: [{ meaning: "Visible — definition" }] }
    : { body: "Visible — rewrite" };
  const draft = encoder.encode(`event: draft\r\ndata: ${JSON.stringify(visible)}\r\n\r\n`);
  const split = draft.indexOf(0xe2) + 1;
  return new Response(
    new ReadableStream<Uint8Array>({
      async start(controller) {
        if (!endOnly) {
          controller.enqueue(
            encoder.encode(
              `: keepalive\n\nevent: draft\ndata: null\n\nevent: draft\ndata: ${JSON.stringify(blank)}\n\n`
            )
          );
          if (press.fault !== "blank") {
            controller.enqueue(draft.slice(0, split));
            await flush();
            controller.enqueue(draft.slice(split));
          }
        }
        if (press.fault !== "closed") {
          ended.add(press.id);
          controller.enqueue(encoder.encode("event: end\ndata: {}\n\n"));
        }
        controller.close();
      },
    }),
    { headers: { "content-type": "text/event-stream" } }
  );
}

function timingServer({
  injectFaults = false,
  endOnly = false,
  hold,
}: {
  injectFaults?: boolean;
  endOnly?: boolean;
  hold?: { path: string; arrived: (request: Request) => void; release: Promise<void> };
} = {}) {
  const asks: string[] = [];
  const presses = new Map<string, Press>();
  const definitions = new Map<string, Press>();
  const ended = new Set<string>();
  const read = new Set<string>();
  const rejected: unknown[] = [];
  let project = "";
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request): Promise<Response> {
      try {
        const url = new URL(request.url);
        const path = url.pathname;
        if (hold?.path === path) {
          hold.arrived(request);
          await hold.release;
          return new Response(null, { status: 503 });
        }
        if (path === "/auth/_dev/signin") {
          expect(url.searchParams.get("login")).toBe(login);
          return new Response(null, {
            status: 302,
            headers: { "set-cookie": `${cookie}; Path=/`, location: "/" },
          });
        }
        if (path === `/api/v2/issues/${issue}/asks` && request.method === "POST") {
          expect(request.headers.get("authorization")).toBe("Bearer e2e-token");
          expect(request.headers.has("cookie")).toBe(false);
          const body = await request.json();
          expect(body.actor.kind).toBe("session");
          expect(body.question.trim()).not.toBe("");
          const id = crypto.randomUUID();
          asks.push(id);
          return Response.json({ id }, { status: 201 });
        }
        expect(request.headers.get("cookie")).toBe(cookie);
        if (request.method === "POST")
          expect(request.headers.get("origin")).toBe(server.url.origin);
        if (path === "/api/v1/projects" && request.method === "POST") {
          const body = await request.json();
          project = body.key;
          return Response.json({ key: project }, { status: 201 });
        }
        if (path === "/api/v1/issues" && request.method === "POST") {
          const body = await request.json();
          expect(body.project).toBe(project);
          return Response.json({ key: issue }, { status: 201 });
        }
        if (path === "/api/v2/definitions" && request.method === "POST") {
          const body = await request.json();
          expect(body.words.length).toBeGreaterThan(0);
          expect(body.words.every((word: string) => word.trim() !== "")).toBe(true);
          const id: string = body.ask_id;
          expect(asks).toContain(id);
          expect(presses.has(id)).toBe(false);
          const definition = crypto.randomUUID();
          const fault = injectFaults ? definitionFaults[definitions.size] : undefined;
          const press: Press = { kind: operations[path], id, definition, fault };
          presses.set(id, press);
          definitions.set(definition, press);
          return Response.json({ id: definition, ask_id: id, state: "defining" }, { status: 201 });
        }
        const [, , , resource, id = "", action, tail] = path.split("/");
        if (
          request.method === "POST" &&
          resource === "asks" &&
          (action === "rewrites" || action === "instructed-rewrites")
        ) {
          expect(asks).toContain(id);
          expect(presses.has(id)).toBe(false);
          if (action === "rewrites") expect(await request.text()).toBe("");
          else expect((await request.json()).instructions.trim()).not.toBe("");
          const kind = operations[action];
          const fault =
            injectFaults && ![...presses.values()].some((press) => press.kind === kind)
              ? action === "rewrites"
                ? "blank"
                : "refused"
              : undefined;
          presses.set(id, { kind, id, fault });
          return fault === "refused"
            ? Response.json({ code: "FIXTURE_REFUSED" }, { status: 429 })
            : Response.json({ ask_id: id, started: true }, { status: 202 });
        }
        expect(request.method).toBe("GET");
        expect(["definitions", "asks"]).toContain(resource);
        const press = resource === "definitions" ? definitions.get(id) : presses.get(id);
        if (!press) throw new Error(`No matching press for ${path}`);
        expect(press.fault).not.toBe("refused");
        expect(resource).toBe(press.definition ? "definitions" : "asks");
        if (action) {
          if (press.definition) {
            expect(action).toBe("stream");
            expect(tail).toBeUndefined();
          } else {
            expect(action).toBe("rewrites");
            expect(tail).toBe("stream");
          }
          expect(request.headers.get("accept")).toBe("text/event-stream");
          return stream(press, ended, endOnly);
        }
        expect(
          press.fault === undefined || press.fault === "unfinished" || press.fault === "blank"
        ).toBe(true);
        expect(ended.has(press.id)).toBe(true);
        expect(read.has(press.id)).toBe(false);
        read.add(press.id);
        const wording = press.fault === "blank" ? "  " : "Visible — final answer";
        return Response.json(
          press.definition
            ? {
                id,
                ask_id: press.id,
                state: press.fault === "unfinished" ? "failed" : "defined",
                definitions: [{ words: "revision log", meaning: wording }],
              }
            : { id, question: wording, rewrite: { state: "rewritten" }, thread: {} }
        );
      } catch (error) {
        rejected.push(error);
        return new Response("fixture rejected request", { status: 500 });
      }
    },
  });
  return { server, asks, presses, read, rejected };
}

for (const injectFaults of [false, true]) {
  test(`joins each ${injectFaults ? "failed or completed" : "completed"} press to the request that produced it`, async () => {
    const { server, asks, presses, read, rejected } = timingServer({ injectFaults });
    const rows: TimingRow[] = [];
    const pacedAfter: number[] = [];
    try {
      const status = await runPreviewFirstWordTiming(
        server.url.origin,
        login,
        (row) => rows.push(row),
        AbortSignal.timeout(15_000),
        async (ms) => {
          expect(Number.isFinite(ms) && ms > 0).toBe(true);
          pacedAfter.push(asks.length);
        }
      );
      expect(rejected).toEqual([]);
      expect(status).toBe(injectFaults ? 1 : 0);
      expect(asks).toHaveLength(30);
      expect(new Set([...presses.values()].map((press) => press.kind))).toEqual(
        new Set(Object.values(operations))
      );
      expect([...presses.keys()]).toEqual(asks);
      expect(pacedAfter).toEqual(asks.slice(1).map((_, index) => index + 1));
      const samples = rows.filter((row) => row.type === "press");
      expect(samples.map((row) => row.ask_id)).toEqual(asks);
      const failed = [...presses.values()].filter((press) => press.fault);
      expect(failed).toHaveLength(injectFaults ? 5 : 0);
      expect(samples.filter((row) => row.error).map((row) => row.ask_id)).toEqual(
        failed.map((press) => press.id)
      );
      for (const sample of samples) {
        const press = presses.get(sample.ask_id ?? "");
        if (!press) throw new Error(`No matching request for timing row ${sample.ask_id}`);
        expect(sample.kind).toBe(press.kind);
        expect(sample.definition_id).toBe(press.definition);
        if (sample.error === undefined) {
          expect(read.has(sample.ask_id ?? "")).toBe(true);
          expect(sample.first_text_ms).toBeGreaterThanOrEqual(0);
          expect(sample.end_ms).toBeGreaterThanOrEqual(sample.first_text_ms ?? Infinity);
        }
      }
      const summaries = rows.filter((row) => row.type === "summary");
      expect(summaries.map((row) => row.kind)).toEqual([
        ...new Set([...presses.values()].map((press) => press.kind)),
      ]);
      for (const summary of summaries) {
        expect(
          samples.filter((sample) => sample.kind === summary.kind).map((sample) => sample.index)
        ).toEqual([1, 2, 3, 4, 5, 6, 7, 8, 9, 10]);
        expect(summary.samples).toBe(
          [...read].filter((id) => {
            const press = presses.get(id);
            return press?.kind === summary.kind && press.fault === undefined;
          }).length
        );
        expect(summary.failures).toBe(failed.filter((press) => press.kind === summary.kind).length);
      }
    } finally {
      server.stop(true);
    }
  });
}

test("counts final text when the model stream sends only its end event", async () => {
  const { server, presses, read, rejected } = timingServer({ endOnly: true });
  const rows: TimingRow[] = [];
  try {
    const status = await runPreviewFirstWordTiming(
      server.url.origin,
      login,
      (row) => rows.push(row),
      AbortSignal.timeout(5_000),
      async () => {}
    );
    expect(rejected).toEqual([]);
    expect(status).toBe(0);
    expect([...read]).toEqual([...presses.keys()]);
    const samples = rows.filter((row) => row.type === "press");
    expect(samples).toHaveLength(30);
    for (const row of samples) {
      expect(row.first_text_ms).toBeGreaterThanOrEqual(0);
      expect(row.end_ms).toBe(row.first_text_ms);
    }
    expect(
      rows
        .filter((row) => row.type === "summary")
        .map(({ kind, samples, failures }) => ({
          kind,
          samples,
          failures,
        }))
    ).toEqual([
      { kind: "define", samples: 10, failures: 0 },
      { kind: "rewrite", samples: 10, failures: 0 },
      { kind: "instructed-rewrite", samples: 10, failures: 0 },
    ]);
  } finally {
    server.stop(true);
  }
});

test("refuses an origin off 127.0.0.1 before it signs in", async () => {
  const rows: TimingRow[] = [];
  const status = await runPreviewFirstWordTiming(
    "http://preview.invalid",
    login,
    (row) => rows.push(row),
    AbortSignal.timeout(5_000)
  );
  expect(status).toBe(1);
  expect(rows).toEqual([{ type: "setup", error: expect.stringContaining("127.0.0.1") }]);
});

test("follows no redirect with the session", async () => {
  const elsewhere: string[] = [];
  const other = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      elsewhere.push(new URL(request.url).pathname);
      return Response.json({}, { status: 201 });
    },
  });
  const preview = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      return new URL(request.url).pathname === "/auth/_dev/signin"
        ? new Response(null, {
            status: 302,
            headers: { "set-cookie": `${cookie}; Path=/`, location: "/" },
          })
        : Response.redirect(new URL("/taken", other.url).href, 307);
    },
  });
  try {
    const rows: TimingRow[] = [];
    const status = await runPreviewFirstWordTiming(
      preview.url.origin,
      login,
      (row) => rows.push(row),
      AbortSignal.timeout(5_000)
    );
    expect(status).toBe(1);
    expect(rows.map((row) => row.type)).toEqual(["setup"]);
    expect(elsewhere).toEqual([]);
  } finally {
    preview.stop(true);
    other.stop(true);
  }
});

test("uses the preview agent token when a deployment token is set", async () => {
  const arrived = Promise.withResolvers<string | null>();
  const release = Promise.withResolvers<void>();
  const { server } = timingServer({
    hold: {
      path: `/api/v2/issues/${issue}/asks`,
      arrived: (request) => arrived.resolve(request.headers.get("authorization")),
      release: release.promise,
    },
  });
  const child = Bun.spawn([process.execPath, timingScript, server.url.origin, login], {
    env: {
      ...process.env,
      PLAYWRIGHT_BASE_URL: server.url.origin,
      E2E_AGENT_TOKEN: "deployment-token-fixture",
    },
    stdout: "ignore",
    stderr: "inherit",
    timeout: 5_000,
  });
  try {
    const authorization = await Promise.race([
      arrived.promise,
      child.exited.then((exit) => {
        throw new Error(`Process exited before opening the preview ask: ${exit}`);
      }),
    ]);
    expect(authorization).toBe("Bearer e2e-token");
  } finally {
    child.kill("SIGTERM");
    release.resolve();
    await child.exited;
    server.stop(true);
  }
});

test("interruption keeps the Define batch that already finished", async () => {
  const { server, presses, read, rejected } = timingServer();
  const stop = new AbortController();
  const rows: TimingRow[] = [];
  let defineFinished = false;
  try {
    const status = await runPreviewFirstWordTiming(
      server.url.origin,
      login,
      (row) => {
        rows.push(row);
        if (row.type === "summary" && row.kind === "define") defineFinished = true;
      },
      AbortSignal.any([stop.signal, AbortSignal.timeout(5_000)]),
      async () => {
        if (defineFinished) stop.abort();
      }
    );
    expect(rejected).toEqual([]);
    expect(status).toBe(1);
    expect(presses.size).toBe(10);
    expect(read.size).toBe(10);
    expect(rows.filter((row) => row.type === "summary")).toEqual([
      expect.objectContaining({ kind: "define", samples: 10, failures: 0 }),
    ]);
    expect(rows.at(-1)).toEqual({
      type: "interrupted",
      complete: false,
      finished: ["define"],
      unfinished: ["rewrite", "instructed-rewrite"],
    });
  } finally {
    server.stop(true);
  }
});

test.each([
  ["during development sign-in", "/auth/_dev/signin"],
  ["during the first Define request", "/api/v2/definitions"],
] as const)("the command reports SIGTERM %s", async (_stage, path) => {
  const arrived = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const { server } = timingServer({
    hold: { path, arrived: () => arrived.resolve(), release: release.promise },
  });
  const child = Bun.spawn([process.execPath, timingScript, server.url.origin, login], {
    stdout: "pipe",
    stderr: "inherit",
    timeout: 5_000,
  });
  try {
    const stdout = new Response(child.stdout).text();
    await Promise.race([
      arrived.promise,
      child.exited.then((exit) => {
        throw new Error(`Process exited before ${path}: ${exit}`);
      }),
    ]);
    child.kill("SIGTERM");
    expect(await child.exited).toBe(1);
    const lines = (await stdout).trim().split("\n");
    expect(lines).toHaveLength(1);
    expect(lines[0]).toStartWith("PREVIEW-TIMING ");
    expect(JSON.parse(lines[0]?.slice("PREVIEW-TIMING ".length) ?? "")).toMatchObject({
      type: "interrupted",
      complete: false,
      finished: [],
    });
  } finally {
    release.resolve();
    server.stop(true);
  }
});
