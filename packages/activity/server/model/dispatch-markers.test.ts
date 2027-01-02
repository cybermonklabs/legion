import { expect, test } from "bun:test";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { MarkerRecord, ReadCut, Sources } from "../sources/types";
import { type Model, openModel } from "./index";

const first = { from: 0, to: 100, observedAt: 200 };
const second = { from: 20, to: 120, observedAt: 300 };
const signal = () => new AbortController().signal;
const mark = (id: string, at: number, label = id): MarkerRecord => ({
  issueKey: "DEMO-1",
  id,
  at,
  kind: "comment.created",
  label,
  href: null,
});
const modelFiles = temporaryDirectories("activity-marker-authors", {
  root: memoryRoot({ need: 1024 * 1024 }),
});

test("a refresh after a full one keeps the Dispatch marks it did not read again", async () => {
  const model = openModel(":memory:");
  const cuts: ReadCut[] = [];
  const data: Sources = {
    async *issues() {},
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *markers(cut) {
      cuts.push(cut);
      if (cut.previousTo === undefined) {
        yield mark("dispatch-1", 30, "before");
        yield mark("dispatch-2", 10);
        yield mark("dispatch-4", 50);
        yield mark("pull-a", 40);
      } else {
        yield mark("dispatch-1", 30, "rewritten");
        yield mark("dispatch-3", 110);
        yield mark("pull-b", 60);
      }
    },
    async *changedSessions() {},
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
  };
  try {
    await model.refresh(data, first, signal());
    await model.refresh(data, second, signal());
    expect(cuts.map(({ previous, previousTo }) => [previous, previousTo])).toEqual([
      [null, undefined],
      [first.observedAt, first.to],
    ]);
    expect(model.db.query("SELECT id, at, label FROM markers ORDER BY id").all()).toEqual([
      { id: "dispatch-1", at: 30, label: "rewritten" },
      { id: "dispatch-3", at: 110, label: "dispatch-3" },
      { id: "dispatch-4", at: 50, label: "dispatch-4" },
      { id: "pull-b", at: 60, label: "pull-b" },
    ]);
  } finally {
    model.close();
  }
});

function authoredSources(cuts: ReadCut[]): Sources {
  return {
    async *issues() {},
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *markers(cut) {
      cuts.push(cut);
      if (cut.previous) return;
      yield { ...mark("dispatch-1", 30), actor: { kind: "user", id: "person@example.com" } };
      yield { ...mark("dispatch-2", 40), actor: { kind: "session", id: "ses-1" } };
      yield mark("dispatch-3", 50);
      yield { ...mark("pull-a", 60), kind: "pull.opened" };
      if (cut.sessions === undefined)
        yield { ...mark("compaction-a", 70), kind: "compaction", host: "h", sessionId: "ses-1" };
    },
    async *changedSessions() {},
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
  };
}

type ActorRow = [id: string, kind: string | null, actorId: string | null];
const actors = (model: Model) =>
  model.db
    .query<{ id: string; actor_kind: string | null; actor_id: string | null }, []>(
      "SELECT id, actor_kind, actor_id FROM markers ORDER BY id"
    )
    .all()
    .map(({ id, actor_kind, actor_id }): ActorRow => [id, actor_kind, actor_id]);
const authored: ActorRow[] = [
  ["compaction-a", null, null],
  ["dispatch-1", "user", "person@example.com"],
  ["dispatch-2", "session", "ses-1"],
  ["dispatch-3", null, null],
  ["pull-a", null, null],
];

test("a Dispatch mark keeps the actor its event records, also when a later refresh keeps the mark", async () => {
  const model = openModel(":memory:");
  const cuts: ReadCut[] = [];
  const data = authoredSources(cuts);
  try {
    await model.refresh(data, first, signal());
    expect(actors(model)).toEqual(authored);
    await model.refresh(data, second, signal());
    expect(cuts.map(({ previous }) => previous)).toEqual([null, first.observedAt]);
    expect(actors(model)).toEqual(authored.filter(([id]) => id !== "pull-a"));
  } finally {
    model.close();
  }
});

test("a generation whose writer kept no marker authors makes the next refresh read every Dispatch mark", async () => {
  const model = openModel(":memory:");
  const cuts: ReadCut[] = [];
  const data = authoredSources(cuts);
  try {
    await model.refresh(data, first, signal());
    model.db.run("UPDATE generation SET marker_authors_generation_id = NULL");
    await model.refresh(data, second, signal());
    expect(cuts.map(({ previous }) => previous)).toEqual([null, null]);
    expect(actors(model)).toEqual(authored);
  } finally {
    model.close();
  }
});

test("a read model from before marker authors opens with marks that name no actor, and its next refresh reads every Dispatch mark", async () => {
  const path = join(modelFiles(), "model.sqlite");
  const cuts: ReadCut[] = [];
  const data = authoredSources(cuts);
  const earlier = openModel(path);
  try {
    await earlier.refresh(data, first, signal());
    earlier.db.exec(`ALTER TABLE markers DROP COLUMN actor_kind;
    ALTER TABLE markers DROP COLUMN actor_id;
    ALTER TABLE generation DROP COLUMN marker_authors_generation_id;
    DELETE FROM schema_migrations WHERE id = 'core.marker-authors.001';`);
    expect(
      earlier.db.query("SELECT count(*) AS n FROM visible_markers WHERE id GLOB 'dispatch-*'").get()
    ).toEqual({ n: 3 });
  } finally {
    earlier.close();
  }
  const upgraded = openModel(path);
  try {
    expect(actors(upgraded)).toEqual(authored.map(([id]) => [id, null, null]));
    expect(
      upgraded.db.query("SELECT actor_kind FROM visible_markers WHERE id = 'dispatch-1'").get()
    ).toEqual({ actor_kind: null });
  } finally {
    upgraded.close();
  }
  const model = openModel(path);
  try {
    await model.refresh(data, second, signal());
    expect(cuts.map(({ previous }) => previous)).toEqual([null, null]);
    expect(actors(model)).toEqual(authored);
  } finally {
    model.close();
  }
});
