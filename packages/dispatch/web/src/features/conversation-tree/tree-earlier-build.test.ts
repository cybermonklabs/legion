import { afterEach, expect, test } from "bun:test";

import { tick } from "../../__tests__/fake-clock";
import { keptLinesEntry } from "./kept-lines";
import { KEY, nodeId } from "./tree-fixtures";
import { NEW_POST_PAUSE_MS, resetTreeLineStores } from "./tree-line-store";
import { rowLine, storedRowId } from "./tree-lines";
import {
  beginOf,
  crash,
  KINDS,
  NEW,
  OLD,
  onIssue,
  openSaved,
  SAVED,
  type Server,
  settleAll,
  type Tab,
  withFullStorage,
} from "./tree-tab-fixtures";

afterEach(() => {
  resetTreeLineStores();
  window.localStorage.clear();
});

interface EarlierLine {
  readonly key: string;
  readonly savedText?: string;
  readonly text: string;
  readonly typedAt?: number;
}

const keptNow = (): readonly EarlierLine[] =>
  JSON.parse(window.localStorage.getItem(keptLinesEntry("alice", KEY)) ?? "[]");

const earlierTabOpens = (server: Server) => {
  for (const { savedText, text, typedAt } of keptNow()) {
    const row = server.rows.get(SAVED);
    if (row === undefined || typedAt !== undefined || text === savedText) continue;
    Object.assign(row, { revision: row.revision + 1, text });
  }
};

for (const kind of KINDS) {
  test(`a tab of the earlier build that opens the issue while a saved ${kind} is typed over sends nothing of it, so the words stored since stay`, () =>
    onIssue(async (server, tab) => {
      const own = tab();
      const key = openSaved(own);
      own.type(key, "Half a tho");
      await tick(25);
      const row = server.rows.get(SAVED);
      if (row !== undefined) Object.assign(row, { revision: row.revision + 1, text: "Theirs." });
      expect(keptNow().map(({ text }) => text)).toEqual(["Half a tho"]);
      earlierTabOpens(server);
      expect(server.rows.get(SAVED)?.text).toBe("Theirs.");
      own.leave(key);
      await settleAll(server, [own]);
      expect(server.rows.get(SAVED)?.text).toBe("Theirs.");
    }, kind));
}

test("the mark that the earlier build reads goes with the typing: a line its writer left carries none", () =>
  onIssue(async (server, tab) => {
    const own = tab();
    const key = openSaved(own);
    server.state.network = "cut";
    own.type(key, "Typed.");
    expect(typeof keptNow()[0]?.typedAt).toBe("number");
    own.leave(key);
    await tick(25);
    expect(keptNow().map(({ text, typedAt }) => [text, typedAt])).toEqual([["Typed.", undefined]]);
  }, "question"));

const earlierTabCrashes = (reader: Tab, text: string) => {
  const draft = [{ ...reader.savedLine(), text, typedAt: Date.now() }];
  window.localStorage.setItem(keptLinesEntry("alice", KEY), JSON.stringify(draft));
};

const ALL_WAITS_MS = NEW_POST_PAUSE_MS + 10_000;

const SECOND_DRAFT =
  "The second draft, which is so long that the name of its own tab finds no room either.";

for (const kind of KINDS) {
  for (const opens of ["after the crash", "before the crash"] as const) {
    test(`the words typed over a saved ${kind} in a tab of the earlier build that crashed are saved by a tab that opened ${opens}, once the pause of a tab that still types is over`, () =>
      onIssue(async (server, tab) => {
        const early = tab();
        early.read();
        earlierTabCrashes(early, "Typed before the crash.");
        if (opens === "after the crash") early.close();
        const reader = opens === "after the crash" ? tab() : early;
        reader.hear();
        reader.read();
        await tick(NEW_POST_PAUSE_MS - 1_000);
        expect(server.rows.get(SAVED)?.text).toBe(OLD);
        await tick(ALL_WAITS_MS - NEW_POST_PAUSE_MS + 1_000);
        expect(server.rows.get(SAVED)?.text).toBe("Typed before the crash.");
        expect(server.sent).toHaveLength(1);
      }, kind));
  }

  test(`the words typed in a saved ${kind} stay in a storage with room for little more, and neither a tab of the earlier build nor another tab sends them while they are typed`, () =>
    withFullStorage((fill) =>
      onIssue(async (server, tab) => {
        const own = tab();
        const other = tab();
        const key = openSaved(own);
        own.type(key, "Half.");
        fill(5);
        own.type(key, "Half a thought.");
        expect(keptNow().map(({ text }) => text)).toEqual(["Half a thought."]);
        other.hear();
        other.read();
        const row = server.rows.get(SAVED);
        if (row !== undefined) Object.assign(row, { revision: row.revision + 1, text: "Theirs." });
        earlierTabOpens(server);
        await tick(5_000);
        expect(server.rows.get(SAVED)?.text).toBe("Theirs.");
        expect(server.sent).toEqual([]);
      }, kind)
    ));

  test(`the words typed in a saved ${kind} without room for the name of the tab are sent by no other tab while that tab is open, and once by another tab after it crashed`, () =>
    withFullStorage((fill) =>
      onIssue(async (server, tab) => {
        const own = tab();
        const other = tab();
        const key = openSaved(own);
        own.type(key, "Half.");
        fill(5);
        own.type(key, "Half a thought.");
        other.hear();
        other.read();
        await tick(ALL_WAITS_MS);
        expect(server.sent.filter(({ by }) => by !== own.name)).toEqual([]);
        expect(own.page.current.live).toBe(key);
        own.type(key, "Half a thought..");
        other.hear();
        await tick(1_000);
        const before = server.sent.length;
        crash(own);
        await tick(ALL_WAITS_MS);
        expect(server.sent.slice(before).map(({ by }) => by)).toEqual([other.name]);
        expect(server.rows.get(SAVED)?.text).toBe("Half a thought..");
      }, kind)
    ));
}

test("words kept without room for the name of their tab are saved after that tab crashed, though another open tab typed in another row in the same moment", () =>
  withFullStorage((fill) =>
    onIssue(async (server, tab) => {
      const other = nodeId(100);
      server.rows.set(other, { kind: "ask", negative: "", revision: 1, text: OLD, was: [OLD] });
      const [first, second, watcher] = [tab(), tab(), tab()];
      const key = openSaved(first);
      const row = server.tree().rows.get(storedRowId({ id: other, kind: "ask" }));
      const line = row === undefined ? undefined : rowLine(row);
      if (line === undefined) throw new Error("the tree holds no second question");
      second.store.open(line);
      first.type(key, "One.");
      second.type(line.key, "Two.");
      fill(5);
      first.type(key, "The first draft.");
      second.type(line.key, SECOND_DRAFT);
      const kept = keptNow();
      expect(kept.map(({ text }) => text).sort()).toEqual(["The first draft.", SECOND_DRAFT]);
      expect(new Set(kept.map(({ typedAt }) => typedAt)).size).toBe(1);
      expect(kept.filter((each) => "typed" in each)).toEqual([]);
      watcher.hear();
      watcher.read();
      crash(first);
      await tick(ALL_WAITS_MS);
      expect(server.rows.get(SAVED)?.text).toBe("The first draft.");
      expect(server.rows.get(other)?.text).toBe(OLD);
      expect(second.page.current.live).toBe(line.key);
    }, "question")
  ));

test("a post begun in a tab of the earlier build that crashed stays as a draft", () =>
  onIssue(async (server, tab) => {
    const draft = { ...beginOf("post"), key: NEW, text: "Begun.", typedAt: Date.now() };
    window.localStorage.setItem(keptLinesEntry("alice", KEY), JSON.stringify([draft]));
    const reader = tab();
    reader.read();
    await tick(ALL_WAITS_MS);
    expect(server.sent).toEqual([]);
    expect(reader.line(NEW)?.text).toBe("Begun.");
    expect(keptNow().map(({ text }) => text)).toEqual(["Begun."]);
  }));
