import { afterEach, expect, spyOn, test } from "bun:test";

import { tick } from "../../__tests__/fake-clock";
import { linesOfPaste, pastedRows } from "./paste-rows";
import { IDS } from "./tree-fixtures";
import { resetTreeLineStores } from "./tree-line-store";
import { newLineKey } from "./tree-lines";
import {
  crash,
  onIssue,
  onLaggingStorage,
  type Server,
  seeStorage,
  settleAll,
  storedText,
  type Tab,
} from "./tree-tab-fixtures";

const WORDS = ["First.", "Second.", "Third.", "Fourth.", "Fifth."];

afterEach(() => {
  resetTreeLineStores();
  window.localStorage.clear();
});

const pasteIn = ({ store }: Tab) =>
  store.paste(
    linesOfPaste(
      pastedRows(WORDS.join("\n\n"), ["post"]) ?? [],
      { after: null, parent: `requirement/${IDS.r1}` },
      newLineKey
    ),
    undefined
  );

const keysOf = (server: Server) =>
  WORDS.map(
    (words) =>
      new Set(server.sent.filter((each) => each.words === words).map(({ key }) => key)).size
  );

test("a second tab that opens while the first still saves a paste stores no row twice", () =>
  onIssue(async (server, tab) => {
    server.state.network = "hold";
    const first = tab();
    pasteIn(first);
    await tick(5);
    server.held.shift()?.land();
    await tick(5);
    const second = tab();
    await tick(10_000);
    while (server.held.length > 0) {
      server.held.shift()?.land();
      await tick(5);
    }
    await settleAll(server, [first, second]);
    expect(storedText(server)).toEqual(WORDS);
    expect(keysOf(server)).toEqual(WORDS.map(() => 1));
  }));

for (const answerMs of [100, 6_000]) {
  test(`when the tab of a paste is closed in the middle, two other tabs that see each other's storage late store the rest in order, each row once; an answer takes ${answerMs} ms`, () =>
    onIssue((server, tab) =>
      onLaggingStorage(async () => {
        server.state.network = "hold";
        const first = tab();
        pasteIn(first);
        await tick(5);
        server.held.shift()?.land();
        await tick(5);
        resetTreeLineStores();
        server.held.shift()?.landUnheard();
        seeStorage();
        const sameMoment = spyOn(Math, "random").mockReturnValue(0);
        const others = [tab(), tab()];
        sameMoment.mockRestore();
        for (let turn = 0; turn < 600; turn += 1) {
          if (turn % (answerMs / 100) === 0) for (const { land } of server.held.splice(0)) land();
          await tick(100);
          if (turn % 3 === 0) seeStorage();
        }
        await settleAll(server, others);
        expect(storedText(server)).toEqual(WORDS);
        expect(keysOf(server)).toEqual(WORDS.map(() => 1));
      })
    ));
}

test("a tab open before the paste takes it over when the tab of the paste closes in the middle, and with no read of the tree stores the rest in order, each row once", () =>
  onIssue(async (server, tab) => {
    server.state.network = "hold";
    const first = tab();
    const second = tab();
    pasteIn(first);
    await tick(5);
    second.hear();
    server.held.shift()?.land();
    await tick(5);
    second.hear();
    server.held.shift()?.landUnheard();
    await tick(5);
    crash(first);
    second.hear();
    server.state.network = "up";
    for (let turn = 0; turn < 60; turn += 1) {
      await tick(1_000);
      second.hear();
    }
    expect(storedText(server)).toEqual(WORDS);
    expect(keysOf(server)).toEqual(WORDS.map(() => 1));
  }));
