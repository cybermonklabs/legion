import { afterEach, expect, test } from "bun:test";

import { tick } from "../../__tests__/fake-clock";
import { keptLinesEntry } from "./kept-lines";
import { KEY } from "./tree-fixtures";
import { resetTreeLineStores } from "./tree-line-store";
import { KINDS, onIssue, openSaved, SAVED, type Server, settleAll } from "./tree-tab-fixtures";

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
