import { Database } from "bun:sqlite";
import { expect } from "bun:test";
import { copyFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { span, until } from "@legion/test-fixtures/wait";
import { processRow } from "./process-row";
import { createSources } from "./sources";
import { createReader } from "./sources/store";
import { registerSurfaces } from "./surface-registry";
import * as timeline from "./surfaces/timeline";

const temp = temporaryDirectories("activity-experiment-restart");

// The environment of a child process, without a deployment's store, which takes precedence over
// `ACTIVITY_TRANSCRIPT_STORE_URL`.
const {
  TRANSCRIPT_STORE_URL: _deploymentStore,
  TRANSCRIPT_STORE_TOKEN_FILE: _deploymentToken,
  ...inherited
} = process.env;

// The published generation of the model at `path`, read as a read worker does, beside its writer.
const generationOf = (path: string) => {
  const db = new Database(path, { readonly: true });
  try {
    return db.query<{ id: string | null }, []>("SELECT id FROM generation").get()?.id ?? null;
  } finally {
    db.close();
  }
};

// A writer that restarts with the legacy trial host it ran with and another legacy root would
// serve the old root's experiment members until its next refresh, an hour later here; so it
// refreshes at once. The control restarts a copy of the same model with the same root, and waits.
// Fails if the writer's restart check compares the legacy host alone.
processRow(
  "a writer that restarts with another legacy trial root refreshes at once, and one with the same root waits",
  async () => {
    const store = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => new Response("") });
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
    const start = (path: string, root: string) =>
      Bun.spawn({
        cmd: [process.execPath, join(import.meta.dir, "index.ts"), "--refresh"],
        env: {
          ...inherited,
          ...legacy(root),
          ACTIVITY_DB_PATH: path,
          ACTIVITY_REFRESH_HOURS: "1",
          ACTIVITY_REFRESH_SECONDS: "3600",
        },
        stdout: "ignore",
        stderr: "ignore",
      });
    const writers = [start(paths.changed, "/trials/new"), start(paths.same, "/trials/old")];
    try {
      const restarted = performance.now();
      await until(
        "the writer with another root to publish",
        () => generationOf(paths.changed) !== generation.id
      );
      // The control's refresh is a child's decision on its own clock, which no fake timer reaches,
      // so it has as long as the other writer took to publish, and as long again.
      await span(
        Math.ceil(performance.now() - restarted),
        "the same-root writer to publish if it refreshed at once"
      );
      expect(generationOf(paths.same)).toBe(generation.id);
    } finally {
      for (const child of writers) child.kill("SIGKILL");
      await Promise.all(writers.map((child) => child.exited));
      await store.stop(true);
    }
  }
);
