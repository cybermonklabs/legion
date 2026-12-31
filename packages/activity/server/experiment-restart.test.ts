import { Database } from "bun:sqlite";
import { expect } from "bun:test";
import { copyFileSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { processRow } from "./process-row";
import { createSources } from "./sources";
import { createReader } from "./sources/store";
import { storeAnswer, withReplicaFixture } from "./sources/store.fixture";
import { registerSurfaces } from "./surface-registry";
import * as timeline from "./surfaces/timeline";

// A busy shared disk must not set the time of a row that writes SQLite files.
const temp = temporaryDirectories("activity-experiment-restart", {
  root: memoryRoot({ need: 8 * 1024 * 1024 }),
});

const {
  TRANSCRIPT_STORE_URL: _deploymentStore,
  TRANSCRIPT_STORE_TOKEN_FILE: _deploymentToken,
  TRANSCRIPT_STORE_IDENTITY_URL: _deploymentIdentity,
  ...inherited
} = process.env;

const generationOf = (path: string) => {
  const db = new Database(path, { readonly: true });
  try {
    return db.query<{ id: string | null }, []>("SELECT id FROM generation").get()?.id ?? null;
  } finally {
    db.close();
  }
};

async function firstRefreshAt(stream: ReadableStream<Uint8Array>) {
  const lines = stream.getReader();
  const decoder = new TextDecoder();
  let text = "";
  try {
    for (;;) {
      const logged = /Activity next refresh at (\S+)\n/.exec(text)?.[1];
      if (logged !== undefined) return Date.parse(logged);
      const chunk = await lines.read();
      if (chunk.done) throw new Error("A writer exited before it logged its first refresh.");
      text += decoder.decode(chunk.value, { stream: true });
    }
  } finally {
    lines.releaseLock();
  }
}

processRow(
  "a writer that restarts with another legacy trial root refreshes at once, and one with the same root waits",
  async () => {
    const store = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch: withReplicaFixture(() => storeAnswer("")),
    });
    const legacy = (root: string) => ({
      ACTIVITY_TRANSCRIPT_STORE_URL: store.url.href,
      ACTIVITY_LEGACY_EXPERIMENT_HOST: "legacy-host",
      ACTIVITY_LEGACY_EXPERIMENT_ROOT: root,
    });
    const directory = temp();
    const saved = join(directory, "saved.sqlite");
    const reader = createReader(legacy("/trials/old"));
    const writer = registerSurfaces([timeline], reader).openWriter(saved);
    const to = Date.now();
    const generation = await writer
      .refresh(
        createSources(legacy("/trials/old"), reader),
        { from: to - 3_600_000, to },
        new AbortController().signal
      )
      .finally(() => writer.close());
    const paths = {
      changed: join(directory, "changed.sqlite"),
      same: join(directory, "same.sqlite"),
    };
    for (const path of Object.values(paths)) copyFileSync(saved, path);
    const refreshSeconds = 3600;
    const start = (path: string, root: string) =>
      Bun.spawn({
        cmd: [process.execPath, join(import.meta.dir, "index.ts"), "--refresh"],
        env: {
          ...inherited,
          ...legacy(root),
          ACTIVITY_DB_PATH: path,
          ACTIVITY_REFRESH_HOURS: "1",
          ACTIVITY_REFRESH_SECONDS: String(refreshSeconds),
        },
        stdout: "pipe",
        stderr: "ignore",
      });
    const restarted = Date.now();
    const writers = [start(paths.changed, "/trials/new"), start(paths.same, "/trials/old")];
    try {
      const [changed, same] = await settled(
        "each writer to log its first refresh",
        Promise.all(writers.map((child) => firstRefreshAt(child.stdout)))
      );
      expect(changed).toBeGreaterThanOrEqual(restarted);
      expect(changed).toBeLessThanOrEqual(Date.now());
      expect(same).toBe(generation.publishedAt + refreshSeconds * 1000);
      await until(
        "the writer with another root to publish",
        () => generationOf(paths.changed) !== generation.id
      );
      expect(generationOf(paths.same)).toBe(generation.id);
    } finally {
      for (const child of writers) child.kill("SIGKILL");
      await Promise.all(writers.map((child) => child.exited));
      await store.stop(true);
    }
  }
);
