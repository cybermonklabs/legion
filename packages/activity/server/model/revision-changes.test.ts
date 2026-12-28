import { expect, test } from "bun:test";
import type { IntervalRevision, ReadCut, SessionKey, Sources } from "../sources/types";
import { type Model, openModel } from "./index";

const first = { from: 0, to: 100, observedAt: 200 };
const second = { from: 20, to: 120, observedAt: 300 };
const signal = () => new AbortController().signal;
const key = (sessionId: string): SessionKey => ({ host: "h", sessionId });

type Store = {
  members: string[];
  answers: Record<string, Omit<IntervalRevision, "host" | "sessionId">>;
  changed: string[];
  // The sessions the classifier change read names; null: a new classifier epoch.
  moved: string[] | null;
};

function sources(store: Store) {
  const reads: (string[] | "every member")[] = [];
  const since: string[] = [];
  const data: Sources = {
    async *issues() {},
    async *memberships() {
      for (const sessionId of store.members)
        yield {
          issueKey: "DEMO-1",
          ...key(sessionId),
          title: null,
          role: null,
          startedAt: 10,
          endedAt: null,
          evidence: ["title"],
        };
    },
    async *intervalRevisions(cut: ReadCut) {
      const keys = cut.sessions?.map(({ sessionId }) => sessionId) ?? store.members;
      reads.push(cut.sessions ? keys : "every member");
      for (const sessionId of keys) {
        const answer = store.answers[sessionId];
        if (answer) yield { ...key(sessionId), ...answer };
      }
    },
    async revisionChanges(_cut, run) {
      since.push(run);
      return store.moved?.map(key) ?? null;
    },
    async *changedSessions() {
      yield* store.changed.map(key);
    },
    async *activity() {},
    async *intervals() {},
    async *markers() {},
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
  };
  return { data, reads, since };
}

const answers = (model: Model) =>
  model.db
    .query(
      "SELECT session_id, revision, certified, refused FROM revision_answers ORDER BY session_id"
    )
    .all();

const before: Store = {
  members: ["stable", "loaded", "classified"],
  answers: {
    stable: { revision: "7", certified: true, refused: false },
    loaded: { revision: "5", certified: true, refused: false },
    classified: { revision: "6", certified: false, refused: false },
  },
  changed: [],
  moved: [],
};
const after: Store = {
  members: ["stable", "loaded", "classified", "new"],
  answers: {
    // A full read would give `stable` this answer too: nothing the store wrote moved it.
    stable: { revision: "7", certified: true, refused: false },
    loaded: { revision: "8", certified: false, refused: false },
    classified: { revision: "9", certified: true, refused: false },
    new: { revision: "9", certified: true, refused: false },
  },
  // A batch of `loaded` committed; the store wrote the link of `new`; the classifier wrote a
  // result for `classified`.
  changed: ["loaded", "new"],
  moved: ["classified"],
};

// After a generation whose writer kept its answers, a refresh reads the classifier revisions of the
// sessions a store write moved since: those with a new batch, load, reset or invalidation, those
// the classifier change read names, and new members. Every other member keeps its answer.
test("a refresh after a full one reads the revisions of the sessions the store moved", async () => {
  const model = openModel(":memory:");
  let store = before;
  const { data, reads, since } = sources(
    new Proxy({} as Store, { get: (_, field: keyof Store) => store[field] })
  );
  try {
    await model.refresh(data, first, signal());
    store = after;
    await model.refresh(data, second, signal());
    expect(reads).toEqual(["every member", ["classified", "loaded", "new"]]);
    expect(since).toEqual(["7"]);
    expect(answers(model)).toEqual([
      { session_id: "classified", revision: "9", certified: 1, refused: 0 },
      { session_id: "loaded", revision: "8", certified: 0, refused: 0 },
      { session_id: "new", revision: "9", certified: 1, refused: 0 },
      { session_id: "stable", revision: "7", certified: 1, refused: 0 },
    ]);
  } finally {
    model.close();
  }
});

test("a new classifier epoch, or a generation without kept answers, reads every member", async () => {
  for (const change of ["epoch", "rolled back"] as const) {
    const model = openModel(":memory:");
    let store = before;
    const { data, reads } = sources(
      new Proxy({} as Store, { get: (_, field: keyof Store) => store[field] })
    );
    try {
      await model.refresh(data, first, signal());
      store = { ...after, moved: change === "epoch" ? null : after.moved };
      // A writer from before the kept answers publishes without them.
      if (change === "rolled back")
        model.db.run("UPDATE generation SET revision_answers_generation_id = NULL");
      await model.refresh(data, second, signal());
      expect(reads).toEqual(["every member", "every member"]);
    } finally {
      model.close();
    }
  }
});

test("a session the classifier change read names for a run no newer than its kept answer keeps that answer", async () => {
  const model = openModel(":memory:");
  let store = before;
  const { data, reads } = sources(
    new Proxy({} as Store, { get: (_, field: keyof Store) => store[field] })
  );
  try {
    await model.refresh(data, first, signal());
    store = { ...after, changed: ["new"] };
    await model.refresh(
      {
        ...data,
        async revisionChanges() {
          return [
            { ...key("stable"), revision: "7" },
            { ...key("classified"), revision: "9" },
            key("loaded"),
          ];
        },
      },
      second,
      signal()
    );
    expect(reads).toEqual(["every member", ["classified", "loaded", "new"]]);
    expect(answers(model)).toEqual([
      { session_id: "classified", revision: "9", certified: 1, refused: 0 },
      { session_id: "loaded", revision: "8", certified: 0, refused: 0 },
      { session_id: "new", revision: "9", certified: 1, refused: 0 },
      { session_id: "stable", revision: "7", certified: 1, refused: 0 },
    ]);
  } finally {
    model.close();
  }
});
