import { expect, test } from "bun:test";
import { join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { createHandler } from "./http";
import { openModel } from "./model";
import { processRow } from "./process-row";
import { startReadPool } from "./read-pool";
import { createSources } from "./sources";
import { createReader } from "./sources/store";
import { storeAnswer, withReplicaFixture } from "./sources/store.fixture";
import { registerSurfaces } from "./surface-registry";
import * as timeline from "./surfaces/timeline";

// A busy shared disk must not set the time of a row that writes SQLite files.
const temp = temporaryDirectories("activity-store-retry", {
  root: memoryRoot({ need: 2 * 1024 * 1024 }),
});
const entries = temporaryDirectories("activity-store-retry-entry", { root: bunModuleRoot() });

// A store whose door refuses the refresh's first query, as during a replica restart, then answers
// every query with no rows.
function restartingStore() {
  let requests = 0;
  const healthy = withReplicaFixture(() => storeAnswer(""));
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      requests++;
      return requests === 1 ? new Response("", { status: 503 }) : healthy(request);
    },
  });
  return { server, requests: () => requests };
}

test("a refresh retries a store read the door refused at its start, and the generation still publishes", async () => {
  for (const retry of [true, false]) {
    const store = restartingStore();
    const env = { ACTIVITY_TRANSCRIPT_STORE_URL: store.server.url.href };
    const reader = createReader(env, retry ? { retry: { delaysMs: [1, 1, 1, 1] } } : {});
    const writer = registerSurfaces([timeline], reader).openWriter(":memory:");
    try {
      const to = Date.UTC(2026, 11, 24);
      const refresh = writer.refresh(
        createSources(env, reader),
        { from: to - 3_600_000, to, observedAt: to },
        new AbortController().signal
      );
      if (retry) {
        const generation = await refresh;
        expect(writer.current()?.id).toBe(generation.id);
        expect(writer.current()?.refreshError).toBeNull();
        expect(store.requests()).toBeGreaterThan(2);
      } else {
        // The control: without retry the same refusal fails the refresh and publishes nothing.
        const failure = await refresh.then(
          () => undefined,
          (error: Error) => error
        );
        expect(failure?.message).toBe(
          "The transcript store did not prove a replica at the cut, so the activity data refresh failed."
        );
        expect(store.requests()).toBe(1);
        expect(writer.current()).toBeNull();
      }
    } finally {
      writer.close();
      await store.server.stop(true);
    }
  }
});

// The first line of `stream` that matches one of `patterns`, or all the text if none matches.
async function firstMatch(stream: ReadableStream<Uint8Array>, patterns: readonly RegExp[]) {
  const lines = stream.getReader();
  const decoder = new TextDecoder();
  let text = "";
  try {
    for (;;) {
      for (const pattern of patterns) {
        const match = text.match(pattern);
        if (match) return match[0];
      }
      const chunk = await lines.read();
      if (chunk.done) return text;
      text += decoder.decode(chunk.value, { stream: true });
    }
  } finally {
    lines.releaseLock();
  }
}

processRow(
  "the writer process retries a store read the door refused, at the same cut",
  async () => {
    const store = restartingStore();
    const writer = Bun.spawn({
      cmd: [process.execPath, join(import.meta.dir, "index.ts"), "--refresh"],
      env: {
        ACTIVITY_DB_PATH: join(temp(), "model.sqlite"),
        ACTIVITY_TRANSCRIPT_STORE_URL: store.server.url.href,
        ACTIVITY_REFRESH_SECONDS: "3600",
      },
      stdout: "ignore",
      stderr: "pipe",
    });
    try {
      const logged = await settled(
        "the writer to log its first store failure",
        firstMatch(writer.stderr, [/Activity store read failed.*/, /Activity refresh failed.*/])
      );
      expect(logged).toEndWith("try 2 of 5 in 5 s at the same cut");
      expect(store.requests()).toBe(1);
    } finally {
      writer.kill("SIGKILL");
      await writer.exited;
      await store.server.stop(true);
    }
  }
);

// The texts of the first `count` matches of `pattern`'s first group in `stream`, or fewer if it ends.
async function matches(stream: ReadableStream<Uint8Array>, pattern: RegExp, count: number) {
  const lines = stream.getReader();
  const decoder = new TextDecoder();
  let text = "";
  try {
    for (;;) {
      const found = [...text.matchAll(pattern)].map((match) => match[1] ?? "");
      if (found.length >= count) return found.slice(0, count);
      const chunk = await lines.read();
      if (chunk.done) return found;
      text += decoder.decode(chunk.value, { stream: true });
    }
  } finally {
    lines.releaseLock();
  }
}

processRow(
  "a writer whose refresh fails logs the failed read by statement and query ID, prints its next try, reports that same time, and tries again",
  async () => {
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: withReplicaFixture(
        () =>
          new Response("Code: 241. DB::Exception: Query memory limit exceeded\n", {
            status: 500,
            headers: { "X-ClickHouse-Exception-Code": "241", "X-ClickHouse-Query-Id": "q-refused" },
          })
      ),
    });
    const failures: number[] = [];
    const failedTwice = Promise.withResolvers<void>();
    const writer = Bun.spawn({
      cmd: [process.execPath, join(import.meta.dir, "index.ts"), "--refresh"],
      env: {
        ACTIVITY_DB_PATH: join(temp(), "model.sqlite"),
        ACTIVITY_TRANSCRIPT_STORE_URL: server.url.href,
        ACTIVITY_REFRESH_SECONDS: "2",
      },
      stdout: "pipe",
      stderr: "pipe",
      ipc(message: { kind?: string; nextAt?: number }) {
        if (message.kind !== "refresh-failed" || message.nextAt === undefined) return;
        failures.push(message.nextAt);
        if (failures.length === 2) failedTwice.resolve();
      },
    });
    try {
      // The first line is the time of the first refresh; one more follows each failed refresh.
      const printed = await settled(
        "the writer to print its next try after two failed refreshes",
        matches(writer.stdout, /Activity next refresh at (\S+)\n/g, 3)
      );
      await settled("the writer to report two failed refreshes", failedTwice.promise);
      expect(printed.slice(1)).toEqual(failures.map((at) => new Date(at).toISOString()));
      const [first = 0, second = 0] = failures;
      expect(second - first).toBeGreaterThanOrEqual(2_000);
    } finally {
      writer.kill("SIGKILL");
      await writer.exited;
      await server.stop(true);
    }
    const logged = await new Response(writer.stderr).text();
    expect(logged).toMatch(
      /Activity refresh failed while [a-z ]+: StoreResponseError \(ClickHouse 241, statement [\w:.-]+, query id q-refused\)\./
    );
    expect(logged).not.toContain("DB::Exception");
  }
);

processRow(
  "a read worker process makes one store try, so a read the door refused answers 503 at once",
  async () => {
    let requests = 0;
    const store = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch() {
        requests++;
        return new Response("", { status: 503 });
      },
    });
    const database = join(temp(), "model.sqlite");
    openModel(database).close();
    // A surface whose route reads the store once, through the reader the read worker builds.
    const entry = join(entries(), "entry.ts");
    await Bun.write(
      entry,
      `import { z } from ${JSON.stringify(Bun.resolveSync("zod", import.meta.dir))};
import { defineRoute } from ${JSON.stringify(join(import.meta.dir, "http.ts"))};
import { runService } from ${JSON.stringify(join(import.meta.dir, "index.ts"))};
const storeProbe = {
  routes: ({ store }) => [
    defineRoute({
      path: "/api/store-probe",
      schema: z.int(),
      async handle({ signal }) {
        return (await Array.fromAsync(store("SELECT 1 AS value", {}, (row) => row, signal))).length;
      },
    }),
  ],
};
await runService(() => ({ path: import.meta.path, surfaces: [storeProbe] }));
`
    );
    const env = {
      ACTIVITY_DB_PATH: database,
      ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href,
    };
    const pool = await startReadPool({
      size: 1,
      spawn: (receive, lane) =>
        Bun.spawn({
          cmd: [process.execPath, entry, "--read", lane],
          env,
          serialization: "advanced",
          stdio: ["ignore", "inherit", "inherit"],
          ipc: (message) => receive(message),
        }),
    });
    try {
      // The deadline outlasts the writer's first retry delay of 5 s.
      const handle = createHandler(pool, { deadlineMs: 8_000 });
      const response = await handle(
        new Request("http://localhost/api/store-probe", {
          headers: { "Tailscale-User-Login": "operator@example.com" },
        })
      );
      expect([response.status, response.headers.get("Retry-After"), requests]).toEqual([
        503,
        "2",
        1,
      ]);
    } finally {
      await pool.close();
      await store.stop(true);
    }
  }
);
