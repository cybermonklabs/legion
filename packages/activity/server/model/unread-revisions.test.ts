import { expect, spyOn, test } from "bun:test";
import { UnreadSessionsError } from "../sources/store";
import type { SessionKey, Sources } from "../sources/types";
import { type Model, openModel } from "./index";

const signal = () => new AbortController().signal;
const cut = (n: number) => ({ from: 20 * n, to: 100 + 20 * n, observedAt: 200 + 100 * n });
const host = "trials";
const sessions = ["first", "second"];

/**
 * A store with two issue members on one host. The revisions read of a session in `unread` fails
 * after the other sessions were read, as a part that the store stopped after its tries.
 */
function store(state: { unread: Set<string>; revision: string }): Sources {
  const wanted = (readCut: { sessions?: readonly SessionKey[] }, sessionId: string) =>
    !readCut.sessions || readCut.sessions.some((key) => key.sessionId === sessionId);
  return {
    async *issues() {
      yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    },
    async *memberships() {
      for (const sessionId of sessions)
        yield {
          issueKey: "DEMO-1",
          host,
          sessionId,
          title: null,
          role: "worker",
          startedAt: 10,
          endedAt: 90,
          evidence: ["title"],
        };
    },
    async *intervalRevisions(readCut) {
      for (const sessionId of sessions)
        if (wanted(readCut, sessionId) && !state.unread.has(sessionId))
          yield { host, sessionId, revision: state.revision, certified: true };
      const unread = sessions
        .filter((sessionId) => wanted(readCut, sessionId) && state.unread.has(sessionId))
        .map((sessionId) => ({ host, sessionId }));
      if (unread.length > 0) throw new UnreadSessionsError(unread, 159);
    },
    async *activity(readCut) {
      for (const sessionId of sessions)
        if (wanted(readCut, sessionId))
          for (const at of [30, 60, 90, 110, 130])
            if (at >= readCut.from && at < readCut.to) yield { host, sessionId, at, count: 1 };
    },
    async *transcriptSpans(readCut) {
      for (const sessionId of sessions)
        if (wanted(readCut, sessionId)) yield { host, sessionId, from: 10, to: 90 };
    },
    async *intervals(readCut) {
      for (const sessionId of sessions)
        if (wanted(readCut, sessionId))
          yield {
            host,
            sessionId,
            classified: { from: 20, to: 80 },
            intervals: [
              { from: 20, to: 80, state: "model", classifier: "v1", revision: state.revision },
            ],
          };
    },
    async *changedSessions() {},
    async *markers() {},
    async coverage(readCut) {
      return [
        { source: "transcripts", host, through: readCut.to, state: "complete", detail: null },
      ];
    },
    async transcript() {
      return [];
    },
  };
}

function work(model: Model, sessionId: string) {
  const get = (sql: string) => model.db.query(sql).get(sessionId) as Record<string, unknown> | null;
  return {
    coverage: get("SELECT complete_through FROM session_work_coverage WHERE session_id = ?"),
    activity: (get("SELECT count(*) AS n FROM activity WHERE session_id = ?") as { n: number }).n,
    revision: get("SELECT revision FROM interval_revisions WHERE session_id = ?"),
  };
}

test("a refresh whose revisions read failed for some sessions publishes, and they keep their certified work", async () => {
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  const model = openModel(":memory:");
  const state = { unread: new Set<string>(), revision: "1" };
  const data = store(state);
  try {
    await model.refresh(data, cut(0), signal());
    const before = work(model, "first");
    expect(before.coverage).not.toBeNull();
    expect(before.activity).toBeGreaterThan(0);
    // The store stops the part that holds `first`, after its tries.
    state.unread = new Set(["first"]);
    const published = await model.refresh(data, cut(1), signal());
    expect(published.refreshError).toBeNull();
    const after = work(model, "first");
    // Its certified work stays, its activity is not read again, and its revision is kept.
    expect(after.coverage).toEqual(before.coverage);
    expect(after.activity).toBe(before.activity);
    expect(after.revision).toEqual({ revision: "1" });
    // The other session is read and certified as usual.
    expect(work(model, "second").coverage).not.toBeNull();
    expect(String(errors.mock.calls.at(-1)?.[0])).toContain(
      "could not read the classifier revisions of 1 sessions (ClickHouse 159)"
    );
    // The next refresh reads it again.
    state.unread = new Set();
    await model.refresh(data, cut(2), signal());
    expect(work(model, "first").coverage).not.toBeNull();
  } finally {
    errors.mockRestore();
    model.close();
  }
});
