import { expect, spyOn, test } from "bun:test";
import { HttpError } from "../http";
import type { MarkerRecord, Sources } from "../sources/types";
import { openModel, stageMarksMissingDetail, type TimeRange } from "./index";

const signal = () => new AbortController().signal;
// Observations an hour apart, so the note's minute shows which one it names.
const hour = 3_600_000;
const [firstCut, secondCut, thirdCut] = [hour, 2 * hour, 3 * hour].map((observedAt) => ({
  from: 0,
  to: 100,
  observedAt,
})) as [TimeRange, TimeRange, TimeRange];
// The store's answer to a read past its per-query memory limit.
const memoryLimit = () =>
  new HttpError(503, "unavailable", "The activity store read failed (ClickHouse 241).");

/** Two projects; `failing` lists the projects whose stage marks read fails. */
function source(failing: ReadonlySet<string>): Sources {
  return {
    async *issues() {
      yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
      yield { key: "OPS-1", project: "OPS", title: null, status: null, ancestors: [] };
    },
    async *memberships() {},
    async *activity() {},
    async *intervals() {},
    async *markers() {
      yield {
        issueKey: "DEMO-1",
        id: "dispatch-1",
        at: 10,
        kind: "comment.created",
        label: "Hello",
        href: null,
      };
    },
    async *stageMarkers(_cut, project) {
      if (failing.has(project)) throw memoryLimit();
      const record: MarkerRecord = {
        issueKey: `${project}-1`,
        id: `stage-${project}`,
        at: 20,
        kind: "stage.review",
        label: "done",
        href: null,
      };
      yield record;
    },
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
  };
}

const marks = (model: ReturnType<typeof openModel>) =>
  model.db
    .query<{ id: string }, []>("SELECT id FROM markers ORDER BY id")
    .all()
    .map(({ id }) => id);
const notes = (model: ReturnType<typeof openModel>) =>
  model.db
    .query<{ detail: string }, []>("SELECT detail FROM coverage WHERE source = 'stage marks'")
    .all()
    .map(({ detail }) => detail);

test("a project whose stage marks read fails publishes without them, says since when, and gets them back when the read works", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  try {
    // OPS's stage marks fail twice; the note keeps the time of the first failure.
    const first = await model.refresh(source(new Set(["OPS"])), firstCut, signal());
    expect(model.current()?.id).toBe(first.id);
    expect(marks(model)).toEqual(["dispatch-1", "stage-DEMO"]);
    expect(notes(model)).toEqual([stageMarksMissingDetail("OPS", hour)]);
    await model.refresh(source(new Set(["OPS"])), secondCut, signal());
    expect(notes(model)).toEqual([stageMarksMissingDetail("OPS", hour)]);
    // The read works again: the next generation has the marks and no note.
    await model.refresh(source(new Set()), thirdCut, signal());
    expect(marks(model)).toEqual(["dispatch-1", "stage-DEMO", "stage-OPS"]);
    expect(notes(model)).toEqual([]);
  } finally {
    errors.mockRestore();
    model.close();
  }
});

test("any other source that fails keeps the last whole generation", async () => {
  const model = openModel(":memory:");
  try {
    const kept = await model.refresh(source(new Set()), firstCut, signal());
    for (const read of ["markers", "activity", "memberships"] as const) {
      const failing = source(new Set());
      failing[read] = async function* () {
        yield* [];
        throw memoryLimit();
      } as never;
      await expect(model.refresh(failing, secondCut, signal())).rejects.toThrow(
        "Activity refresh failed"
      );
      expect(model.current()?.id).toBe(kept.id);
    }
  } finally {
    model.close();
  }
});

test("the note says since when the stage marks of a project are missing", () => {
  expect(stageMarksMissingDetail("OPS", Date.parse("2026-12-25T07:22:00Z"))).toBe(
    "Stage marks of OPS are missing: the store did not answer (since 25 Dec, 07:22 UTC)."
  );
});
