import { afterAll, describe, expect, test } from "bun:test";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { dispatchEntry } from "../../test/dispatch-entry";
import { keyedLayer } from "../../test/keyed-layer";
import { pageOf } from "../../test/page-answer";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

const ENTRY = dispatchEntry();
const PROJECTS = 4000;

const PICTURE_VERSION = "/api/v1/artifacts/01234567-0000-4000-8000-000000000003/versions/1";
const PNG = Uint8Array.of(0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0xff, 0xfe);
const DATA_VERSION = "/api/v1/artifacts/01234567-0000-4000-8000-000000000004/versions/1";
const DATA_JSON = new TextEncoder().encode('{"id":12345678901234567890,"ratio":1.10,"name":"x"}');

const FILES: Readonly<
  Record<string, { readonly bytes: Uint8Array<ArrayBuffer>; readonly type: string }>
> = {
  [PICTURE_VERSION]: { bytes: PNG, type: "image/png" },
  [DATA_VERSION]: { bytes: DATA_JSON, type: "application/json;charset=utf-8" },
};

const makeDirectory = temporaryDirectories("dispatch-bin");

const TOKEN = fixtureSecret("dsp");

const CREATED = {
  key: "DSP-42",
  title: "Bills are sent twice",
  project: "DSP",
  created: true,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  advice: {
    decision_blocks: 0,
    decision_blocks_added: 0,
    issue_status: "triage",
    session_writes_since_human: 0,
    your_open_asks: [],
    suggestions: {
      outcome: "none",
      search: "keywords_only",
      search_note: "meaning search did not answer within the write's 200ms search budget",
      related: [],
    },
  },
};
const CREATED_LINE = "Created DSP-42: Bills are sent twice → ";
const CREATE = ["issue", "--project", "DSP", "--title", CREATED.title];

let related: () => Promise<Response>;
let title = CREATED.title;

const writes = keyedLayer(async (input: RequestInfo | URL, init?: RequestInit) => {
  const { pathname } = new URL(new Request(input, init).url);
  if (pathname === "/api/v1/issues") return Response.json({ ...CREATED, title }, { status: 201 });
  if (pathname === "/api/v1/projects/DSP/related") return related();
  return Response.json({ error: `unexpected POST ${pathname}` }, { status: 500 });
});

const server = Bun.serve({
  port: 0,
  fetch(request) {
    const url = new URL(request.url);
    if (request.method === "POST") return writes(request);
    if (url.pathname === "/api/v1/projects/DSP/architecture-sources") return Response.json([]);
    if (request.method !== "GET") return Response.json({ error: "unexpected" }, { status: 500 });
    if (asksWhoami(url.pathname)) return Response.json(WHOAMI_NO_CUT);
    if (url.pathname === "/api/v2/projects") {
      return Response.json(
        pageOf(
          Array.from({ length: PROJECTS }, (_, index) => ({
            key: `P${index}`,
            name: `Project number ${index}`,
            gated_steps: [],
            created_at: "2026-09-01T00:00:00Z",
          })),
          url
        )
      );
    }
    const file = FILES[url.pathname];
    if (file !== undefined) {
      return new Response(file.bytes, {
        headers: {
          "Content-Type": file.type,
          "Content-Disposition": `attachment; filename="file"; filename*=UTF-8''file`,
        },
      });
    }
    return Response.json(
      { error: `unexpected ${request.method} ${url.pathname}` },
      { status: 500 }
    );
  },
});

afterAll(() => server.stop(true));

const OMP = { DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: "ses-bin" };

function entryEnvironment(host: Readonly<Record<string, string>>): Record<string, string> {
  const state = makeDirectory();
  return {
    ...bunCacheOff,
    PATH: process.env.PATH ?? "",
    HOME: state,
    DISPATCH_STATE_DIR: state,
    ...host,
    DISPATCH_URL: `http://127.0.0.1:${server.port}`,
    DISPATCH_TOKEN: TOKEN,
  };
}

async function runEntry(
  args: readonly string[],
  host: Readonly<Record<string, string>>
): Promise<{ code: number; stdout: Uint8Array; stderr: string }> {
  const child = Bun.spawn(
    [
      "bash",
      "-c",
      'set -o pipefail; runtime="$1"; shift; "$runtime" "$0" "$@" | cat',
      ENTRY,
      process.execPath,
      ...args,
    ],
    {
      env: entryEnvironment(host),
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  const [stdout, stderr, code] = await settled(
    "the entry's exit and its whole output",
    Promise.all([
      new Response(child.stdout).arrayBuffer().then((buffer) => new Uint8Array(buffer)),
      new Response(child.stderr).text(),
      child.exited,
    ])
  );
  return { code, stdout, stderr };
}

describe("the dispatch entry", () => {
  // If this test fails because it is brittle, delete it.
  test("writes all of its output to a pipe, however long", async () => {
    const { code, stdout, stderr } = await runEntry(["projects"], OMP);
    expect(stderr).toBe("");
    expect(code).toBe(0);
    const text = new TextDecoder().decode(stdout);
    expect(stdout.length).toBeGreaterThan(64 * 1024);
    expect(text).toContain(`P${PROJECTS - 1}`);
    expect(text.endsWith("\n")).toBe(true);
  });

  test.each([
    ["a picture, with a host", PICTURE_VERSION, OMP],
    ["a picture, with no host", PICTURE_VERSION, {}],
    ["a file stored as JSON, with a host", DATA_VERSION, OMP],
    ["a file stored as JSON, with no host", DATA_VERSION, {}],
  ] as const)(
    "writes stored content to a pipe as its bytes, unchanged: %s",
    async (_, path, host) => {
      const { code, stdout, stderr } = await runEntry(["api", "--path", path], host);
      expect(stderr).toBe("");
      expect(code).toBe(0);
      expect(stdout).toEqual(FILES[path]?.bytes);
    }
  );

  test("prints the new issue's line once, and the list compared by meaning under it", async () => {
    related = async () =>
      Response.json({
        outcome: "found",
        search: "meaning_and_keywords",
        related: [
          {
            kind: "issue",
            owner: { kind: "issue", key: "DSP-7", title: "Invoices go out again", status: "todo" },
            id: "DSP-7",
            snippet: "Invoices go out again",
            href: "/issues/DSP-7",
          },
        ],
      });
    const { code, stdout, stderr } = await runEntry(CREATE, OMP);
    const text = new TextDecoder().decode(stdout);
    const lines = text.split("\n");

    expect(stderr).toBe("");
    expect(code).toBe(0);
    expect(lines[0]).toStartWith(CREATED_LINE);
    expect(lines[1]).toBe("Related items (searched by meaning and keywords):");
    expect(lines[2]).toStartWith("- DSP-7 [todo] Invoices go out again → ");
    expect(text.split(CREATED_LINE)).toHaveLength(2);
  });

  test.each([24_900, 30_000])(
    "a first line of over %d characters is printed once where the host's output is cut",
    async (length) => {
      related = async () => new Response(null, { status: 503 });
      title = "x".repeat(length);
      try {
        const { code, stdout, stderr } = await runEntry(CREATE, {
          DISPATCH_HOST: "claude",
          CLAUDE_CODE_SESSION_ID: "ses-bin-long",
        });
        const text = new TextDecoder().decode(stdout);

        expect(stderr).toBe("");
        expect(code).toBe(0);
        expect(text.split("Created DSP-42: ")).toHaveLength(2);
        expect(text).toContain("(the full result, ");
        expect(text.length).toBeLessThanOrEqual(25_001);
      } finally {
        title = CREATED.title;
      }
    }
  );

  test("a command killed while it compares by meaning has printed the new issue's line", async () => {
    const asked = Promise.withResolvers<void>();
    const answer = Promise.withResolvers<Response>();
    related = () => {
      asked.resolve();
      return answer.promise;
    };
    const child = Bun.spawn([process.execPath, ENTRY, ...CREATE], {
      env: entryEnvironment(OMP),
      stdout: "pipe",
      stderr: "ignore",
    });
    try {
      await settled("the second question", asked.promise);
    } finally {
      child.kill("SIGKILL");
      answer.resolve(new Response(null, { status: 503 }));
    }
    const stdout = await settled("the killed command's output", new Response(child.stdout).text());
    await settled("the killed command's exit", child.exited);

    expect(child.signalCode).toBe("SIGKILL");
    expect(stdout).toStartWith(CREATED_LINE);
    expect(stdout.split("\n")).toEqual([expect.any(String), ""]);
  });
});

const repo = "github.com/example/fixture";
const hash = "a".repeat(64);
const generation = "e264ab63-9a6f-4371-a0d5-890ba4d316f8";
const probeResult = { cluster: "fixture-worker", buckets: { "us-west1": { outcome: "ok" } } };

function codegraphOperatorFixture() {
  const home = makeDirectory();
  const requests: { method: string; path: string; key: string | null; body: unknown }[] = [];
  let probeReads = 0;
  let probeWorker: string | undefined;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      const text = await request.text();
      requests.push({
        method: request.method,
        path: url.pathname + url.search,
        key: request.headers.get("Idempotency-Key"),
        body: text ? JSON.parse(text) : null,
      });
      if (request.headers.get("Authorization") !== `Bearer ${TOKEN}`) {
        return Response.json(
          { code: "ADMIN_REQUIRED", error: "operator sign-in required" },
          { status: 403 }
        );
      }
      if (url.pathname.endsWith("-faults")) {
        return Response.json({ code: "NOT_FOUND", error: "no test source" }, { status: 404 });
      }
      if (url.pathname.endsWith("-probes")) {
        probeWorker = JSON.parse(text).worker;
        return Response.json({ job: "cgb-fixture" }, { status: 202 });
      }
      if (url.pathname.endsWith("-probes/cgb-fixture")) {
        if (probeWorker !== "fixture-worker") {
          return Response.json({ job: "cgb-fixture", state: "failed", outcome: "refused" });
        }
        if (++probeReads === 1) return Response.json({ job: "cgb-fixture", state: "open" });
        return Response.json({
          job: "cgb-fixture",
          state: "done",
          outcome: "ok",
          result: probeResult,
        });
      }
      if (request.method === "GET") {
        return Response.json(
          url.pathname.endsWith("-sources") ? { revision: 8, sources: [] } : { engines: [] }
        );
      }
      return new Response(null, { status: 204 });
    },
  });
  const run = async (...args: string[]) => {
    const child = Bun.spawn([process.execPath, ENTRY, ...args], {
      cwd: home,
      env: {
        ...bunCacheOff,
        HOME: home,
        PATH: process.env.PATH ?? "",
        DISPATCH_TOKEN: TOKEN,
        DISPATCH_URL: server.url.origin,
      },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [status, out, err] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    return { status, out, err };
  };
  return { run, requests, stop: () => server.stop(true) };
}

test("codegraph operator CLI preserves scope and keys writes", async () => {
  const { run, requests, stop } = codegraphOperatorFixture();
  try {
    const cases = [
      {
        args: ["codegraph-source", "add", "--test", repo, "--branch", "test/pin"],
        method: "POST",
        path: "codegraph-sources",
        body: { repo, branch: "test/pin", test: true },
      },
      {
        args: ["codegraph-source", "list", "--test"],
        method: "GET",
        path: "codegraph-sources?test=true",
        body: null,
      },
      {
        args: ["codegraph-source", "remove", "--test", repo],
        method: "POST",
        path: "codegraph-source-removals",
        body: { repo, test: true },
      },
      {
        args: ["codegraph-source", "withdraw", "--test", "--generation", generation],
        method: "POST",
        path: "codegraph-withdrawals",
        body: { generation, test: true },
      },
      { args: ["codegraph-engine", "list"], method: "GET", path: "codegraph-engines", body: null },
      {
        args: ["codegraph-engine", "activate", "--test", "--hash", hash],
        method: "POST",
        path: "codegraph-engine-activations",
        body: { hash, test: true },
      },
      {
        args: ["codegraph-engine", "retry", "--test", "--hash", hash],
        method: "POST",
        path: "codegraph-engine-retries",
        body: { hash, test: true },
      },
      {
        args: ["codegraph-engine", "retire", "--test", "--hash", hash],
        method: "POST",
        path: "codegraph-engine-retirements",
        body: { hash, test: true },
      },
    ];
    for (const { args, method, path, body } of cases) {
      const result = await run(...args);
      expect({ args, status: result.status, err: result.err }).toEqual({
        args,
        status: 0,
        err: "",
      });
      const request = requests.shift();
      expect(request).toEqual({
        method,
        path: `/api/v2/${path}`,
        key: method === "POST" ? expect.any(String) : null,
        body,
      });
      if (method === "POST") expect(request?.key).toMatch(/^[a-f0-9-]{36}$/);
    }
    expect(requests).toEqual([]);
    const replay = await run(
      "codegraph-source",
      "withdraw",
      "--test",
      "--generation",
      generation,
      "--request-key",
      "fixture:retry-2"
    );
    expect(replay.status).toBe(0);
    expect(requests[0]?.key).toBe("fixture:retry-2");
  } finally {
    stop();
  }
});

test("codegraph source add sends an exact numeric ID for guarded authorization-only enrollment", async () => {
  const { run, requests, stop } = codegraphOperatorFixture();
  try {
    for (const flags of [
      ["--authorization-only", "--repository-id", "471006"],
      ["--test", "--authorization-only"],
      ["--test", "--authorization-only", "--repository-id", "0"],
      ["--test", "--authorization-only", "--repository-id", "9007199254740993"],
    ]) {
      const refused = await run("codegraph-source", "add", repo, ...flags);
      expect(refused.status).not.toBe(0);
    }
    expect(requests).toEqual([]);

    const accepted = await run(
      "codegraph-source",
      "add",
      repo,
      "--test",
      "--authorization-only",
      "--repository-id",
      "471006"
    );
    expect(accepted.status).toBe(0);
    expect(requests.map(({ method, path, body }) => ({ method, path, body }))).toEqual([
      {
        method: "POST",
        path: "/api/v2/codegraph-sources",
        body: { repo, test: true, authorization_only: true, repositoryId: 471006 },
      },
    ]);
  } finally {
    stop();
  }
});

test("codegraph operator CLI surfaces fault refusal and requires probe test scope", async () => {
  const { run, requests, stop } = codegraphOperatorFixture();
  try {
    const result = await run(
      "codegraph-source",
      "fault",
      "--repo",
      repo,
      "--kind",
      "hold-publish-until",
      "--seconds",
      "7200"
    );
    expect(result.status).not.toBe(0);
    expect(result.out + result.err).toContain("no test source");
    expect(requests).toHaveLength(1);
    expect(requests[0]?.body).toEqual({ repo, kind: "hold-publish-until", seconds: 7200 });
    const probe = await run(
      "codegraph-source",
      "probe",
      "--repo",
      repo,
      "--worker",
      "fixture-worker"
    );
    expect(probe.status).not.toBe(0);
    expect(probe.out + probe.err).toContain("--test");
    expect(requests).toHaveLength(1);
  } finally {
    stop();
  }
});

test("codegraph operator CLI waits for a probe result and exits nonzero on a worker refusal", async () => {
  const { run, requests, stop } = codegraphOperatorFixture();
  try {
    const probe = await run(
      "codegraph-source",
      "probe",
      "--test",
      "--repo",
      repo,
      "--worker",
      "fixture-worker"
    );
    expect({ status: probe.status, err: probe.err }).toEqual({ status: 0, err: "" });
    expect(JSON.parse(probe.out)).toEqual({
      job: "cgb-fixture",
      state: "done",
      outcome: "ok",
      result: probeResult,
    });
    expect(requests.splice(0)).toEqual([
      {
        method: "POST",
        path: "/api/v2/codegraph-fetch-probes",
        key: expect.any(String),
        body: { repo, worker: "fixture-worker", test: true },
      },
      { method: "GET", path: "/api/v2/codegraph-fetch-probes/cgb-fixture", key: null, body: null },
      { method: "GET", path: "/api/v2/codegraph-fetch-probes/cgb-fixture", key: null, body: null },
    ]);
    const refused = await run(
      "codegraph-source",
      "probe",
      "--test",
      "--repo",
      repo,
      "--worker",
      "unknown"
    );
    expect(refused.status).not.toBe(0);
    expect(JSON.parse(refused.out)).toEqual({
      job: "cgb-fixture",
      state: "failed",
      outcome: "refused",
    });
  } finally {
    stop();
  }
});
