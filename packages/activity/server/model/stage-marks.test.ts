import { expect, spyOn, test } from "bun:test";
import {
  StoreIncompleteError,
  StoreResponseError,
  StoreUnavailableError,
  UnreadIssuesError,
} from "../sources/store";
import type { MarkerRecord, Sources } from "../sources/types";
import {
  openModel,
  readFailureCause,
  stageMarksMissingDetail,
  stageRetryMs,
  type TimeRange,
} from "./index";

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
/**
 * What a stage source does when the store refused these issues for memory at `at`: it tells its
 * caller of each refusal, then ends the read as the reader does.
 */
const refuseIssues = (
  keys: readonly string[],
  at: number,
  onRefused?: (issueKey: string, at: number) => void
) => {
  for (const key of keys) onRefused?.(key, at);
  return new UnreadIssuesError(keys, memoryLimit());
};
const willowMemoryNote =
  "Stage marks of WILLOW are missing since 1 Jan, 01:00 UTC: " +
  "the store refused the read because it ran out of memory (ClickHouse 241).";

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
      yield { key: "WILLOW-1", project: "WILLOW", title: null, status: null, ancestors: [] };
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
    async *stageMarkers(_cut, project, _signal, _onRefused) {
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

const willowIssues = (issues: number): Sources => ({
  ...source(new Set()),
  async *issues() {
    yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    for (let number = 1; number <= issues; number++)
      yield {
        key: `WILLOW-${number}`,
        project: "WILLOW",
        title: null,
        status: null,
        ancestors: [],
      };
  },
});

const twoIssues = willowIssues(2);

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
// The details of the issue-snapshot receipt when it is not complete; a complete one has none.
const issuesWithoutSnapshot = (model: ReturnType<typeof openModel>) =>
  model.db
    .query<{ detail: string }, []>(
      "SELECT detail FROM coverage WHERE source = 'issue snapshots' AND state <> 'complete'"
    )
    .all()
    .map(({ detail }) => detail);

/** Each stored mark's ID with the issue it names. */
const markIssues = (model: ReturnType<typeof openModel>) =>
  model.db
    .query<{ id: string; issue_key: string }, []>("SELECT id, issue_key FROM markers ORDER BY id")
    .all()
    .map(({ id, issue_key }) => [id, issue_key]);

test("a project whose stage marks read fails publishes without them, says since when, and gets them back when the read works", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  try {
    // WILLOW's stage marks fail twice; the note keeps the time of the first failure.
    const first = await model.refresh(source(new Set(["WILLOW"])), firstCut, signal());
    expect(model.current()?.id).toBe(first.id);
    expect(marks(model)).toEqual(["dispatch-1", "stage-DEMO"]);
    expect(notes(model)).toEqual([willowMemoryNote]);
    await model.refresh(source(new Set(["WILLOW"])), secondCut, signal());
    expect(notes(model)).toEqual([willowMemoryNote]);
    // The read works again: the next generation has the marks and no note.
    await model.refresh(source(new Set()), thirdCut, signal());
    expect(marks(model)).toEqual(["dispatch-1", "stage-DEMO", "stage-WILLOW"]);
    expect(issuesWithoutSnapshot(model)).toEqual([]);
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

test("a failed refresh logs the failed read's statement and query ID, and none of its text, parameters or store error", async () => {
  const model = openModel(":memory:");
  const said: string[] = [];
  const errors = spyOn(console, "error").mockImplementation((...parts: unknown[]) => {
    said.push(parts.join(" "));
  });
  try {
    await model.refresh(source(new Set()), firstCut, signal());
    const failing = source(new Set());
    failing.activity = async function* () {
      yield* [];
      throw new StoreResponseError(
        500,
        241,
        "Code: 241. DB::Exception: Query memory limit exceeded: While executing ReplacingSorted",
        undefined,
        "7c0e2f0a-q1",
        "cutSessions"
      );
    } as never;
    await expect(model.refresh(failing, secondCut, signal())).rejects.toThrow(
      "Activity refresh failed while reading activity."
    );
    expect(said).toEqual([
      "Activity refresh failed while reading activity: StoreResponseError (ClickHouse 241, statement cutSessions, query id 7c0e2f0a-q1).",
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
    async *stageMarkers(_cut, project, _signal, _onRefused) {
      yield stageMark(project);
      if (failing && project === "WILLOW") throw memoryLimit();
    },
  });
  try {
    await model.refresh(midway(true), firstCut, signal(), undefined, {
      now: () => firstCut.observedAt ?? 0,
    });
    expect(marks(model)).toEqual(["dispatch-1", "stage-DEMO"]);
    expect(notes(model)).toEqual([willowMemoryNote]);
    expect(notes(model)[0]).not.toContain("in this refresh");
    expect(errors.mock.calls.flat().join(" ")).toContain(
      "Activity could not read the stage marks of WILLOW."
    );
    await model.refresh(midway(false), secondCut, signal(), undefined, {
      now: () => secondCut.observedAt ?? 0,
    });
    expect(notes(model)).toEqual([]);
    await model.refresh(midway(true), thirdCut, signal(), undefined, {
      now: () => thirdCut.observedAt ?? 0,
    });
    expect(notes(model)).toEqual([
      "Stage marks of WILLOW are missing since 1 Jan, 03:00 UTC: " +
        "the store refused the read because it ran out of memory (ClickHouse 241).",
    ]);
  } finally {
    errors.mockRestore();
    model.close();
  }
});

const labIssue = "LAB-1";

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
            issueKey: labIssue,
            title: null,
            role: null,
            startedAt: 10,
            endedAt: 90,
            evidence: ["title"],
          };
        },
        async *stageMarkers(_cut, project, _signal, _onRefused) {
          read.push(project);
          yield stageMark(project);
        },
      },
      firstCut,
      signal()
    );
    expect(read).toEqual(["DEMO", "LAB", "WILLOW"]);
    expect(markIssues(model)).toContainEqual(["stage-LAB", labIssue]);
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
            issueKey: labIssue,
            title: null,
            role: null,
            startedAt: 10,
            endedAt: 90,
            evidence: ["title"],
          };
        },
        async *stageMarkers(cut, project, _signal, _onRefused) {
          read.set(project, cut.issueKeys ?? []);
          yield stageMark(project);
        },
      },
      firstCut,
      signal()
    );
    expect([...read]).toEqual([
      ["DEMO", ["DEMO-1"]],
      ["LAB", [labIssue]],
      ["WILLOW", ["WILLOW-1"]],
    ]);
    expect(markIssues(model)).toContainEqual(["stage-LAB", labIssue]);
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
        async *stageMarkers(cut, project, _signal, onRefused) {
          yield stageMark(project);
          if (project === "WILLOW")
            throw refuseIssues(["WILLOW-2"], cut.observedAt ?? 0, onRefused);
        },
      },
      firstCut,
      signal()
    );
    expect(marks(model)).toEqual(["dispatch-1", "stage-DEMO", "stage-WILLOW"]);
    expect(issuesWithoutSnapshot(model)).toEqual([]);
    expect(notes(model)).toEqual([
      `${willowMemoryNote} 1 of 2 issues of WILLOW had no answer in this refresh; the other issues' marks are from it.`,
    ]);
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
      async *stageMarkers(cut, project, _signal, onRefused) {
        yield stageMark(project);
        if (project === "WILLOW") throw refuseIssues(["WILLOW-2"], cut.observedAt ?? 0, onRefused);
      },
    };
    await model.refresh(partly, firstCut, signal(), undefined, {
      now: () => firstCut.observedAt ?? 0,
    });
    await model.refresh(partly, secondCut, signal(), undefined, {
      now: () => secondCut.observedAt ?? 0,
    });
    expect(notes(model)).toEqual([
      "Stage marks of WILLOW are missing since 1 Jan, 01:00 UTC: " +
        "the store refused the read because it ran out of memory (ClickHouse 241). " +
        "1 of 2 issues of WILLOW had no answer in this refresh; the other issues' marks are from it.",
    ]);
    expect(errors.mock.calls.flat().join(" ")).not.toContain("WILLOW");
    expect(issuesWithoutSnapshot(model)).toEqual([]);
    expect(warnings).toEqual([
      "Activity stored the stage marks of WILLOW of every issue but 1 of 2. " +
        "Unread issues (1 to 1): WILLOW-2.",
      "Activity stored the stage marks of WILLOW of every issue but 1 of 2. " +
        "Unread issues (1 to 1): WILLOW-2.",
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
        async *stageMarkers(cut, project, _signal, onRefused) {
          if (project === "WILLOW")
            throw refuseIssues(["WILLOW-1"], cut.observedAt ?? 0, onRefused);
          yield stageMark(project);
        },
      },
      firstCut,
      signal()
    );
    expect(notes(model)).toEqual([
      "Stage marks of WILLOW are missing since 1 Jan, 01:00 UTC: " +
        "the store refused the read because it ran out of memory (ClickHouse 241). " +
        "1 of 1 issue of WILLOW had no answer in this refresh.",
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
      async *stageMarkers(_cut, project, _signal, _onRefused) {
        yield stageMark(project);
        if (project !== "WILLOW") return;
        if (!keys.includes("WILLOW-2"))
          yield { ...stageMark(project, "stage-WILLOW-2"), issueKey: "WILLOW-2" };
        if (keys.length > 0) throw new UnreadIssuesError(keys, memoryLimit());
      },
    });
    await model.refresh(refused(["WILLOW-2"]), firstCut, signal(), undefined, {
      now: () => firstCut.observedAt ?? 0,
    });
    expect(notes(model)).toEqual([
      `${willowMemoryNote} 1 of 2 issues of WILLOW had no answer in this refresh; the other issues' marks are from it.`,
    ]);
    expect(marks(model)).not.toContain("stage-WILLOW-2");
    await model.refresh(refused([]), secondCut, signal(), undefined, {
      now: () => secondCut.observedAt ?? 0,
    });
    expect(notes(model)).toEqual([]);
    expect(marks(model)).toContain("stage-WILLOW-2");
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
    ...willowIssues(3),
    async *stageMarkers(_cut, project, _signal, _onRefused) {
      yield stageMark(project);
      if (project === "WILLOW" && keys.length > 0) throw new UnreadIssuesError(keys, memoryLimit());
    },
  });
  try {
    await model.refresh(refusing(["WILLOW-2", "WILLOW-3"]), firstCut, signal(), undefined, {
      now: () => firstCut.observedAt ?? 0,
    });
    expect(notes(model)).toEqual([
      "Stage marks of WILLOW are missing since 1 Jan, 01:00 UTC: " +
        "the store refused the read because it ran out of memory (ClickHouse 241). " +
        "2 of 3 issues of WILLOW had no answer in this refresh; the other issues' marks are from it.",
    ]);
    await model.refresh(refusing(["WILLOW-3"]), secondCut, signal(), undefined, {
      now: () => secondCut.observedAt ?? 0,
    });
    expect(notes(model)).toEqual([
      "Stage marks of WILLOW are missing since 1 Jan, 01:00 UTC: " +
        "the store refused the read because it ran out of memory (ClickHouse 241). " +
        "1 of 3 issues of WILLOW had no answer in this refresh; the other issues' marks are from it.",
    ]);
    expect(warnings).toEqual([
      "Activity stored the stage marks of WILLOW of every issue but 2 of 3. " +
        "Unread issues (1 to 2): WILLOW-2, WILLOW-3.",
      "Activity stored the stage marks of WILLOW of every issue but 1 of 3. " +
        "Unread issues (1 to 1): WILLOW-3.",
    ]);
    await model.refresh(refusing([]), thirdCut, signal(), undefined, {
      now: () => thirdCut.observedAt ?? 0,
    });
    expect(notes(model)).toEqual([]);
  } finally {
    warn.mockRestore();
    errors.mockRestore();
    model.close();
  }
});

test("an issue the store refused for memory is not asked for again at once, and is asked for after the wait", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const warn = spyOn(console, "warn").mockImplementation(() => undefined);
  const asked: (readonly string[])[] = [];
  const refusing = (keys: readonly string[]): Sources => ({
    ...willowIssues(3),
    async *stageMarkers(cut, project, _signal, onRefused) {
      if (project === "WILLOW") asked.push(cut.issueKeys ?? []);
      yield stageMark(project);
      const refused = (cut.issueKeys ?? []).filter((key) => keys.includes(key));
      if (refused.length > 0) throw refuseIssues(refused, cut.observedAt ?? 0, onRefused);
    },
  });
  try {
    await model.refresh(refusing(["WILLOW-3"]), firstCut, signal(), undefined, {
      now: () => firstCut.observedAt ?? 0,
    });
    expect(asked.at(-1)).toEqual(["WILLOW-1", "WILLOW-2", "WILLOW-3"]);
    const beforeTheWait = { from: 0, to: 100, observedAt: hour + stageRetryMs / 2 };
    await model.refresh(refusing(["WILLOW-3"]), beforeTheWait, signal(), undefined, {
      now: () => beforeTheWait.observedAt ?? 0,
    });
    expect(asked.at(-1)).toEqual(["WILLOW-1", "WILLOW-2"]);
    expect(notes(model)).toEqual([
      `${willowMemoryNote} 1 of 3 issues of WILLOW had no answer in this refresh; the other issues' marks are from it.`,
    ]);
    const stillWaiting = { from: 0, to: 100, observedAt: hour + stageRetryMs / 2 + 1 };
    await model.refresh(refusing(["WILLOW-3"]), stillWaiting, signal(), undefined, {
      now: () => stillWaiting.observedAt ?? 0,
    });
    expect(asked.at(-1)).toEqual(["WILLOW-1", "WILLOW-2"]);
    const afterTheWait = { from: 0, to: 100, observedAt: hour + stageRetryMs + 1 };
    await model.refresh(refusing([]), afterTheWait, signal(), undefined, {
      now: () => afterTheWait.observedAt ?? 0,
    });
    expect(asked.at(-1)).toEqual(["WILLOW-1", "WILLOW-2", "WILLOW-3"]);
    expect(notes(model)).toEqual([]);
  } finally {
    warn.mockRestore();
    errors.mockRestore();
    model.close();
  }
});

test("the note counts a skipped issue beside the issues the read named", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const warn = spyOn(console, "warn").mockImplementation(() => undefined);
  const refusing = (keys: readonly string[]): Sources => ({
    ...willowIssues(3),
    async *stageMarkers(cut, project, _signal, onRefused) {
      yield stageMark(project);
      const refused = (cut.issueKeys ?? []).filter((key) => keys.includes(key));
      if (refused.length > 0) throw refuseIssues(refused, cut.observedAt ?? 0, onRefused);
    },
  });
  try {
    await model.refresh(refusing(["WILLOW-3"]), firstCut, signal(), undefined, {
      now: () => firstCut.observedAt ?? 0,
    });
    expect(notes(model)).toEqual([
      `${willowMemoryNote} 1 of 3 issues of WILLOW had no answer in this refresh; the other issues' marks are from it.`,
    ]);
    const soonAfter = { from: 0, to: 100, observedAt: hour + stageRetryMs / 2 };
    await model.refresh(refusing(["WILLOW-2"]), soonAfter, signal(), undefined, {
      now: () => soonAfter.observedAt ?? 0,
    });
    expect(notes(model)).toEqual([
      `${willowMemoryNote} 2 of 3 issues of WILLOW had no answer in this refresh; the other issues' marks are from it.`,
    ]);
  } finally {
    warn.mockRestore();
    errors.mockRestore();
    model.close();
  }
});

test("an issue that only timed out is asked for again at once, unlike one the store refused", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const warn = spyOn(console, "warn").mockImplementation(() => undefined);
  const asked: (readonly string[])[] = [];
  const mixed: Sources = {
    ...willowIssues(3),
    async *stageMarkers(cut, project, _signal, onRefused) {
      if (project !== "WILLOW") {
        yield stageMark(project);
        return;
      }
      asked.push(cut.issueKeys ?? []);
      yield stageMark(project);
      const keys = (cut.issueKeys ?? []).filter((key) => key !== "WILLOW-1");
      if (keys.length === 0) return;
      // The store refused WILLOW-2 for memory. WILLOW-3's batch timed out without a memory refusal for that issue.
      for (const key of keys) if (key === "WILLOW-2") onRefused?.(key, cut.observedAt ?? 0);
      throw new UnreadIssuesError(keys, new StoreResponseError(500, 241));
    },
  };
  try {
    await model.refresh(mixed, firstCut, signal(), undefined, {
      now: () => firstCut.observedAt ?? 0,
    });
    expect(notes(model)).toEqual([
      `${willowMemoryNote} 2 of 3 issues of WILLOW had no answer in this refresh; the other issues' marks are from it.`,
    ]);
    const insideTheWait = { from: 0, to: 100, observedAt: hour + stageRetryMs / 2 };
    await model.refresh(mixed, insideTheWait, signal(), undefined, {
      now: () => insideTheWait.observedAt ?? 0,
    });
    expect(asked.at(-1)).toEqual(["WILLOW-1", "WILLOW-3"]);
  } finally {
    warn.mockRestore();
    errors.mockRestore();
    model.close();
  }
});

test("an issue the store refused is remembered although the read then failed for another reason", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const warn = spyOn(console, "warn").mockImplementation(() => undefined);
  const asked: (readonly string[])[] = [];
  const failing = (refuse: boolean): Sources => ({
    ...willowIssues(3),
    async *stageMarkers(cut, project, _signal, onRefused) {
      if (project !== "WILLOW") {
        yield stageMark(project);
        return;
      }
      asked.push(cut.issueKeys ?? []);
      yield stageMark(project);
      if (!refuse) return;
      // The store refused WILLOW-2 for memory, and a later part of the same project failed for
      // another reason, which ends the read.
      onRefused?.("WILLOW-2", cut.observedAt ?? 0);
      throw new StoreResponseError(500, 62);
    },
  });
  try {
    await model.refresh(failing(true), firstCut, signal(), undefined, {
      now: () => firstCut.observedAt ?? 0,
    });
    const insideTheWait = { from: 0, to: 100, observedAt: hour + stageRetryMs / 2 };
    await model.refresh(failing(false), insideTheWait, signal(), undefined, {
      now: () => insideTheWait.observedAt ?? 0,
    });
    expect(asked.at(-1)).toEqual(["WILLOW-1", "WILLOW-3"]);
  } finally {
    warn.mockRestore();
    errors.mockRestore();
    model.close();
  }
});

test("a refused issue waits under the project it was read for, not the project of its key", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const warn = spyOn(console, "warn").mockImplementation(() => undefined);
  const asked: (readonly string[])[] = [];
  // DEMO holds an issue whose key names another project, which the store's issues do.
  const crossed = (refuse: boolean): Sources => ({
    ...source(new Set()),
    async *issues() {
      yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
      yield { key: "LAB-9", project: "DEMO", title: null, status: null, ancestors: [] };
      yield { key: "WILLOW-1", project: "WILLOW", title: null, status: null, ancestors: [] };
    },
    async *stageMarkers(cut, project, _signal, onRefused) {
      if (project === "DEMO") asked.push(cut.issueKeys ?? []);
      yield stageMark(project);
      const refused = (cut.issueKeys ?? []).filter((key) => refuse && key === "LAB-9");
      if (refused.length > 0) throw refuseIssues(refused, cut.observedAt ?? 0, onRefused);
    },
  });
  try {
    await model.refresh(crossed(true), firstCut, signal(), undefined, {
      now: () => firstCut.observedAt ?? 0,
    });
    expect(asked.at(-1)).toEqual(["DEMO-1", "LAB-9"]);
    const insideTheWait = { from: 0, to: 100, observedAt: hour + stageRetryMs / 2 };
    await model.refresh(crossed(true), insideTheWait, signal(), undefined, {
      now: () => insideTheWait.observedAt ?? 0,
    });
    expect(asked.at(-1)).toEqual(["DEMO-1"]);
  } finally {
    warn.mockRestore();
    errors.mockRestore();
    model.close();
  }
});

test("each project's wait is measured when its own read is built", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const warn = spyOn(console, "warn").mockImplementation(() => undefined);
  const asked = new Map<string, readonly string[]>();
  const refusing = (keys: readonly string[]): Sources => ({
    ...willowIssues(2),
    async *stageMarkers(cut, project, _signal, onRefused) {
      asked.set(project, cut.issueKeys ?? []);
      yield stageMark(project);
      const refused = (cut.issueKeys ?? []).filter((key) => keys.includes(key));
      if (refused.length > 0) throw refuseIssues(refused, cut.observedAt ?? 0, onRefused);
    },
  });
  try {
    await model.refresh(refusing(["WILLOW-2"]), firstCut, signal(), undefined, {
      now: () => firstCut.observedAt ?? 0,
    });
    // DEMO is read inside the wait and WILLOW after it, in one refresh.
    const times = [hour + stageRetryMs - 1, hour + stageRetryMs + 1];
    await model.refresh(refusing([]), secondCut, signal(), undefined, {
      now: () => times.shift() ?? hour + stageRetryMs + 1,
    });
    expect(asked.get("WILLOW")).toEqual(["WILLOW-1", "WILLOW-2"]);
  } finally {
    warn.mockRestore();
    errors.mockRestore();
    model.close();
  }
});

test("the wait ends by the clock of the read, not by the time the refresh started", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const warn = spyOn(console, "warn").mockImplementation(() => undefined);
  const asked: (readonly string[])[] = [];
  const refusing = (keys: readonly string[]): Sources => ({
    ...willowIssues(2),
    async *stageMarkers(cut, project, _signal, onRefused) {
      if (project === "WILLOW") asked.push(cut.issueKeys ?? []);
      yield stageMark(project);
      const refused = (cut.issueKeys ?? []).filter((key) => keys.includes(key));
      if (refused.length > 0) throw refuseIssues(refused, cut.observedAt ?? 0, onRefused);
    },
  });
  try {
    await model.refresh(refusing(["WILLOW-2"]), firstCut, signal(), undefined, {
      now: () => firstCut.observedAt ?? 0,
    });
    // The refresh starts inside the wait and reaches the stage read after it: a long refresh must
    // not hold the issue back for another one.
    const longRefresh = { from: 0, to: 100, observedAt: hour + stageRetryMs / 2 };
    await model.refresh(refusing([]), longRefresh, signal(), undefined, {
      now: () => hour + stageRetryMs + 1,
    });
    expect(asked.at(-1)).toEqual(["WILLOW-1", "WILLOW-2"]);
    expect(notes(model)).toEqual([]);
  } finally {
    warn.mockRestore();
    errors.mockRestore();
    model.close();
  }
});

test("a project whose every issue waits is not read at all, and keeps its whole count", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const warn = spyOn(console, "warn").mockImplementation(() => undefined);
  const asked: (readonly string[])[] = [];
  const refusing = (keys: readonly string[]): Sources => ({
    ...willowIssues(2),
    async *stageMarkers(cut, project, _signal, onRefused) {
      if (project === "WILLOW") asked.push(cut.issueKeys ?? []);
      yield stageMark(project);
      const refused = (cut.issueKeys ?? []).filter((key) => keys.includes(key));
      if (refused.length > 0) throw refuseIssues(refused, cut.observedAt ?? 0, onRefused);
    },
  });
  try {
    await model.refresh(refusing(["WILLOW-1", "WILLOW-2"]), firstCut, signal(), undefined, {
      now: () => firstCut.observedAt ?? 0,
    });
    expect(asked.at(-1)).toEqual(["WILLOW-1", "WILLOW-2"]);
    const insideTheWait = { from: 0, to: 100, observedAt: hour + stageRetryMs / 2 };
    await model.refresh(refusing(["WILLOW-1", "WILLOW-2"]), insideTheWait, signal(), undefined, {
      now: () => insideTheWait.observedAt ?? 0,
    });
    // The store is asked nothing for WILLOW: an empty list would read the whole project.
    expect(asked).toHaveLength(1);
    expect(notes(model)).toEqual([
      `${willowMemoryNote} 2 of 2 issues of WILLOW had no answer in this refresh.`,
    ]);
  } finally {
    warn.mockRestore();
    errors.mockRestore();
    model.close();
  }
});

test("an issue the store refused is asked for again on the first refresh of a new release", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const warn = spyOn(console, "warn").mockImplementation(() => undefined);
  const asked: (readonly string[])[] = [];
  const refusing = (keys: readonly string[]): Sources => ({
    ...willowIssues(2),
    async *stageMarkers(cut, project, _signal, onRefused) {
      if (project === "WILLOW") asked.push(cut.issueKeys ?? []);
      yield stageMark(project);
      const refused = (cut.issueKeys ?? []).filter((key) => keys.includes(key));
      if (refused.length > 0) throw refuseIssues(refused, cut.observedAt ?? 0, onRefused);
    },
  });
  try {
    await model.refresh(refusing(["WILLOW-2"]), firstCut, signal(), undefined, {
      revision: "one",
      now: () => firstCut.observedAt ?? 0,
    });
    const soonAfter = { from: 0, to: 100, observedAt: hour + stageRetryMs / 2 };
    await model.refresh(refusing(["WILLOW-2"]), soonAfter, signal(), undefined, {
      revision: "one",
      now: () => soonAfter.observedAt ?? 0,
    });
    expect(asked.at(-1)).toEqual(["WILLOW-1"]);
    const newRelease = { from: 0, to: 100, observedAt: hour + stageRetryMs / 2 + 1 };
    await model.refresh(refusing([]), newRelease, signal(), undefined, {
      revision: "two",
      now: () => newRelease.observedAt ?? 0,
    });
    expect(asked.at(-1)).toEqual(["WILLOW-1", "WILLOW-2"]);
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
  expect(
    stageMarksMissingDetail(
      "WILLOW",
      Date.parse("2026-12-25T07:22:00Z"),
      "the store refused the read because it ran out of memory (ClickHouse 241)"
    )
  ).toBe(
    "Stage marks of WILLOW are missing since 25 Dec, 07:22 UTC: the store refused the read because it ran out of memory (ClickHouse 241)."
  );
  expect(readFailureCause(memoryLimit())).toBe(
    "the store refused the read because it ran out of memory (ClickHouse 241)"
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

test("the stage read uses the reason for each refused row count", () => {
  const cases = [
    [null, 0, "missing"],
    [2, 1, "short"],
    [0, 2, "surplus"],
  ] as const;
  const reasons = cases.map(([expected, received, cause]) => {
    const error = new StoreIncompleteError(expected, received);
    expect(error.rowCountFailure).toBe(cause);
    return readFailureCause(error);
  });
  expect(new Set(reasons).size).toBe(cases.length);
  expect(reasons).not.toContain(readFailureCause(new Error("synthetic failure")));
});

test("after the store stops answering, the other projects are marked missing without a read", async () => {
  const model = openModel(":memory:");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const read: string[] = [];
  try {
    await model.refresh(
      {
        ...source(new Set()),
        async *stageMarkers(_cut, project, _signal, _onRefused) {
          read.push(project);
          yield* [];
          throw new StoreUnavailableError(new Error("connection reset"));
        },
      },
      firstCut,
      signal()
    );
    expect(read).toEqual(["DEMO"]);
    expect(notes(model).sort()).toEqual([
      "Stage marks of DEMO are missing since 1 Jan, 01:00 UTC: the store did not answer.",
      "Stage marks of WILLOW are missing since 1 Jan, 01:00 UTC: the store did not answer.",
    ]);
  } finally {
    errors.mockRestore();
    model.close();
  }
});
