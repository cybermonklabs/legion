import { expect, spyOn, test } from "bun:test";
import { StoreResponseError, StoreUnavailableError, UnreadIssuesError } from "../sources/store";
import type { MarkerRecord, Sources } from "../sources/types";
import { openModel, readFailureCause, stageMarksMissingDetail, type TimeRange } from "./index";

const signal = () => new AbortController().signal;
// Observations an hour apart, so the note's minute shows which one it names.
const hour = 3_600_000;
const [firstCut, secondCut, thirdCut] = [hour, 2 * hour, 3 * hour].map((observedAt) => ({
  from: 0,
  to: 100,
  observedAt,
})) as [TimeRange, TimeRange, TimeRange];
// The store's answer to a read past its per-query memory limit.
const memoryLimit = () => new StoreResponseError(500, 241);
const outOfMemory = readFailureCause(memoryLimit());
const note = (project: string, since: number, unread?: { issues: number; of: number }) =>
  stageMarksMissingDetail(project, since, outOfMemory, unread);

const stageMark = (project: string, id = `stage-${project}`): MarkerRecord => ({
  issueKey: `${project}-1`,
  id,
  at: 20,
  kind: "stage.review",
  label: "done",
  href: null,
});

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
      yield stageMark(project);
    },
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
  };
}

const opsIssues = (issues: number): Sources => ({
  ...source(new Set()),
  async *issues() {
    yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    for (let number = 1; number <= issues; number++)
      yield { key: `OPS-${number}`, project: "OPS", title: null, status: null, ancestors: [] };
  },
});

/** The two projects of `source`, with a second issue in OPS, so a count of 2 has a meaning. */
const twoIssues: Sources = {
  ...source(new Set()),
  async *issues() {
    yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    yield { key: "OPS-1", project: "OPS", title: null, status: null, ancestors: [] };
    yield { key: "OPS-2", project: "OPS", title: null, status: null, ancestors: [] };
  },
};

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
    expect(notes(model)).toEqual([note("OPS", hour)]);
    await model.refresh(source(new Set(["OPS"])), secondCut, signal());
    expect(notes(model)).toEqual([note("OPS", hour)]);
    // The read works again: the next generation has the marks and no note.
    await model.refresh(source(new Set()), thirdCut, signal());
    expect(marks(model)).toEqual(["dispatch-1", "stage-DEMO", "stage-OPS"]);
    expect(notes(model)).toEqual([]);
  } finally {
    errors.mockRestore();
    model.close();
  }
});

test("a failure whose cause cannot be read is still recorded", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  try {
    await model.refresh(source(new Set()), firstCut, signal());
    const unreadable = new Error("unreadable");
    Object.defineProperty(unreadable, "code", {
      get() {
        throw new Error("this error does not answer for itself");
      },
    });
    const failing = source(new Set());
    failing.markers = async function* () {
      yield* [];
      throw unreadable;
    } as never;
    await expect(model.refresh(failing, secondCut, signal())).rejects.toThrow();
    expect(model.failure()).toBe("The activity data refresh failed.");
  } finally {
    errors.mockRestore();
    model.close();
  }
});

test("any other source that fails keeps the last whole generation, and its cause is logged once", async () => {
  const model = openModel(":memory:");
  const said: string[] = [];
  const errors = spyOn(console, "error").mockImplementation((...parts: unknown[]) => {
    said.push(parts.join(" "));
  });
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
    // The page's sentence names the stage; the log also names the cause, and no store text.
    expect(said).toEqual([
      "Activity refresh failed while reading markers: StoreResponseError (ClickHouse 241).",
      "Activity refresh failed while reading activity: StoreResponseError (ClickHouse 241).",
      "Activity refresh failed while reading memberships: StoreResponseError (ClickHouse 241).",
    ]);
  } finally {
    errors.mockRestore();
    model.close();
  }
});

test("a read that fails after some rows publishes none of them, says nothing of other issues, and a failure after a recovery starts a new since time", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const midway = (failing: boolean): Sources => ({
    ...source(new Set()),
    async *stageMarkers(_cut, project) {
      yield stageMark(project);
      if (failing && project === "OPS") throw memoryLimit();
    },
  });
  try {
    await model.refresh(midway(true), firstCut, signal());
    expect(marks(model)).toEqual(["dispatch-1", "stage-DEMO"]);
    expect(notes(model)).toEqual([note("OPS", hour)]);
    expect(notes(model)[0]).not.toContain("in this refresh");
    expect(errors.mock.calls.flat().join(" ")).toContain(
      "Activity could not read the stage marks of OPS."
    );
    await model.refresh(midway(false), secondCut, signal());
    expect(notes(model)).toEqual([]);
    await model.refresh(midway(true), thirdCut, signal());
    expect(notes(model)).toEqual([note("OPS", 3 * hour)]);
  } finally {
    errors.mockRestore();
    model.close();
  }
});

test("the writer reads the projects of issues known only through memberships", async () => {
  const model = openModel(":memory:");
  const read: string[] = [];
  try {
    await model.refresh(
      {
        ...source(new Set()),
        async *memberships() {
          yield {
            host: "h",
            sessionId: "s",
            issueKey: "LAB-2",
            title: null,
            role: null,
            startedAt: 10,
            endedAt: 90,
            evidence: ["title"],
          };
        },
        async *stageMarkers(_cut, project) {
          read.push(project);
          yield stageMark(project);
        },
      },
      firstCut,
      signal()
    );
    expect(read).toEqual(["DEMO", "LAB", "OPS"]);
    expect(marks(model)).toContain("stage-LAB");
  } finally {
    model.close();
  }
});

test("each project read gets that project's issues, so the store takes them in parts", async () => {
  const model = openModel(":memory:");
  const read = new Map<string, readonly string[]>();
  try {
    await model.refresh(
      {
        ...source(new Set()),
        async *memberships() {
          yield {
            host: "h",
            sessionId: "s",
            issueKey: "LAB-2",
            title: null,
            role: null,
            startedAt: 10,
            endedAt: 90,
            evidence: ["title"],
          };
        },
        async *stageMarkers(cut, project) {
          read.set(project, cut.issueKeys ?? []);
          yield stageMark(project);
        },
      },
      firstCut,
      signal()
    );
    expect([...read]).toEqual([
      ["DEMO", ["DEMO-1"]],
      ["LAB", ["LAB-2"]],
      ["OPS", ["OPS-1"]],
    ]);
  } finally {
    model.close();
  }
});

test("a project read that names the issues it has no marks for publishes the marks it read", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  try {
    await model.refresh(
      {
        ...twoIssues,
        async *stageMarkers(_cut, project) {
          yield stageMark(project);
          if (project === "OPS") throw new UnreadIssuesError(["OPS-2"], memoryLimit());
        },
      },
      firstCut,
      signal()
    );
    expect(marks(model)).toEqual(["dispatch-1", "stage-DEMO", "stage-OPS"]);
    expect(notes(model)).toEqual([note("OPS", hour, { issues: 1, of: 2 })]);
  } finally {
    errors.mockRestore();
    model.close();
  }
});

test("the note of a partly read project gives the count and says the rest is current", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const warnings: string[] = [];
  const warn = spyOn(console, "warn").mockImplementation((...parts: unknown[]) => {
    warnings.push(parts.join(" "));
  });
  try {
    const partly: Sources = {
      ...twoIssues,
      async *stageMarkers(_cut, project) {
        yield stageMark(project);
        if (project === "OPS") throw new UnreadIssuesError(["OPS-2"], memoryLimit());
      },
    };
    await model.refresh(partly, firstCut, signal());
    await model.refresh(partly, secondCut, signal());
    expect(notes(model)).toEqual([
      "Stage marks of OPS are missing since 1 Jan, 01:00 UTC: " +
        "the store refused the read because it ran out of memory (ClickHouse 241). " +
        "1 of 2 issues of OPS had no answer in this refresh; the other issues' marks are from it.",
    ]);
    expect(errors.mock.calls.flat().join(" ")).not.toContain("OPS");
    expect(warnings).toEqual([
      "Activity stored the stage marks of OPS of every issue but 1 of 2. " +
        "Unread issues (1 to 1): OPS-2.",
      "Activity stored the stage marks of OPS of every issue but 1 of 2. " +
        "Unread issues (1 to 1): OPS-2.",
    ]);
  } finally {
    warn.mockRestore();
    errors.mockRestore();
    model.close();
  }
});

test("the note of a project whose issues were all unread does not call the rest current", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const warn = spyOn(console, "warn").mockImplementation(() => undefined);
  try {
    await model.refresh(
      {
        ...source(new Set()),
        async *stageMarkers(_cut, project) {
          if (project === "OPS") throw new UnreadIssuesError(["OPS-1"], memoryLimit());
          yield stageMark(project);
        },
      },
      firstCut,
      signal()
    );
    expect(notes(model)).toEqual([
      "Stage marks of OPS are missing since 1 Jan, 01:00 UTC: " +
        "the store refused the read because it ran out of memory (ClickHouse 241). " +
        "1 of 1 issue of OPS had no answer in this refresh.",
    ]);
    expect(marks(model)).toEqual(["dispatch-1", "stage-DEMO"]);
  } finally {
    warn.mockRestore();
    errors.mockRestore();
    model.close();
  }
});

test("the count falls when an issue the store refused fits again, and its marks arrive", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const warn = spyOn(console, "warn").mockImplementation(() => undefined);
  try {
    const refused = (keys: readonly string[]): Sources => ({
      ...twoIssues,
      async *stageMarkers(_cut, project) {
        yield stageMark(project);
        if (project !== "OPS") return;
        if (!keys.includes("OPS-2"))
          yield { ...stageMark(project, "stage-OPS-2"), issueKey: "OPS-2" };
        if (keys.length > 0) throw new UnreadIssuesError(keys, memoryLimit());
      },
    });
    await model.refresh(refused(["OPS-2"]), firstCut, signal());
    expect(notes(model)).toEqual([note("OPS", hour, { issues: 1, of: 2 })]);
    expect(marks(model)).not.toContain("stage-OPS-2");
    await model.refresh(refused([]), secondCut, signal());
    expect(notes(model)).toEqual([]);
    expect(marks(model)).toContain("stage-OPS-2");
  } finally {
    warn.mockRestore();
    errors.mockRestore();
    model.close();
  }
});

test("the note counts the unread issues, not just that some are unread", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const warnings: string[] = [];
  const warn = spyOn(console, "warn").mockImplementation((...parts: unknown[]) => {
    warnings.push(parts.join(" "));
  });
  const refusing = (keys: readonly string[]): Sources => ({
    ...opsIssues(3),
    async *stageMarkers(_cut, project) {
      yield stageMark(project);
      if (project === "OPS" && keys.length > 0) throw new UnreadIssuesError(keys, memoryLimit());
    },
  });
  try {
    await model.refresh(refusing(["OPS-2", "OPS-3"]), firstCut, signal());
    expect(notes(model)).toEqual([
      "Stage marks of OPS are missing since 1 Jan, 01:00 UTC: " +
        "the store refused the read because it ran out of memory (ClickHouse 241). " +
        "2 of 3 issues of OPS had no answer in this refresh; the other issues' marks are from it.",
    ]);
    await model.refresh(refusing(["OPS-3"]), secondCut, signal());
    expect(notes(model)).toEqual([
      "Stage marks of OPS are missing since 1 Jan, 01:00 UTC: " +
        "the store refused the read because it ran out of memory (ClickHouse 241). " +
        "1 of 3 issues of OPS had no answer in this refresh; the other issues' marks are from it.",
    ]);
    expect(warnings).toEqual([
      "Activity stored the stage marks of OPS of every issue but 2 of 3. " +
        "Unread issues (1 to 2): OPS-2, OPS-3.",
      "Activity stored the stage marks of OPS of every issue but 1 of 3. " +
        "Unread issues (1 to 1): OPS-3.",
    ]);
    await model.refresh(refusing([]), thirdCut, signal());
    expect(notes(model)).toEqual([]);
  } finally {
    warn.mockRestore();
    errors.mockRestore();
    model.close();
  }
});

test("a visit that two project reads both return is stored once", async () => {
  const model = openModel(":memory:");
  try {
    await model.refresh(
      {
        ...source(new Set()),
        async *stageMarkers() {
          yield stageMark("DEMO", "stage-shared");
        },
      },
      firstCut,
      signal()
    );
    expect(marks(model)).toEqual(["dispatch-1", "stage-shared"]);
  } finally {
    model.close();
  }
});

test("an abort during the stage marks read fails the refresh, not the project", async () => {
  const model = openModel(":memory:");
  try {
    const kept = await model.refresh(source(new Set()), firstCut, signal());
    const controller = new AbortController();
    let readAfterAbort = false;
    const aborting: Sources = {
      ...source(new Set()),
      async *stageMarkers(_cut, _project, readSignal) {
        controller.abort();
        readSignal.throwIfAborted();
        yield* [];
      },
      async coverage() {
        readAfterAbort = true;
        return [];
      },
    };
    await expect(model.refresh(aborting, secondCut, controller.signal)).rejects.toThrow();
    // The refresh stops at the aborted read; it does not go on to the next source.
    expect(readAfterAbort).toBe(false);
    expect(model.current()?.id).toBe(kept.id);
    expect(notes(model)).toEqual([]);
  } finally {
    model.close();
  }
});

test("the note says since when and why the stage marks of a project are missing", () => {
  expect(note("OPS", Date.parse("2026-12-25T07:22:00Z"))).toBe(
    "Stage marks of OPS are missing since 25 Dec, 07:22 UTC: the store refused the read because it ran out of memory (ClickHouse 241)."
  );
  expect(readFailureCause(new StoreUnavailableError(new Error("reset")))).toBe(
    "the store did not answer"
  );
  expect(readFailureCause(new StoreResponseError(500, 159))).toBe(
    "the store refused the read (ClickHouse 159)"
  );
  expect(readFailureCause(new StoreResponseError(403))).toBe(
    "the store refused the read (HTTP 403)"
  );
  expect(readFailureCause(new Error("The activity store returned an invalid marker row."))).toBe(
    "the store's answer could not be read"
  );
  expect(readFailureCause(new Error("The activity store identity request failed."))).toBe(
    "the read failed"
  );
});

test("after the store stops answering, the other projects are marked missing without a read", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const read: string[] = [];
  try {
    await model.refresh(
      {
        ...source(new Set()),
        async *stageMarkers(_cut, project) {
          read.push(project);
          yield* [];
          throw new StoreUnavailableError(new Error("connection reset"));
        },
      },
      firstCut,
      signal()
    );
    expect(read).toEqual(["DEMO"]);
    const unanswered = (project: string) =>
      stageMarksMissingDetail(project, hour, "the store did not answer");
    expect(notes(model).sort()).toEqual([unanswered("DEMO"), unanswered("OPS")]);
  } finally {
    errors.mockRestore();
    model.close();
  }
});
