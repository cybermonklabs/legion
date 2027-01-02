import { afterEach, expect, spyOn, test } from "bun:test";

import { tick } from "../../__tests__/fake-clock";
import { linesOfPaste, pastedRows } from "./paste-rows";
import { IDS, KEY } from "./tree-fixtures";
import { resetTreeLineStores } from "./tree-line-store";
import { newLineKey } from "./tree-lines";
import {
  crash,
  onIssue,
  onLaggingStorage,
  readAll,
  type Server,
  seeStorage,
  settleAll,
  storedText,
  type Tab,
} from "./tree-tab-fixtures";
import { TREE_WORDS } from "./tree-words";

const WORDS = ["First.", "Second.", "Third.", "Fourth.", "Fifth."];

afterEach(() => {
  resetTreeLineStores();
  window.localStorage.clear();
});

const HEADED = `# ${WORDS[0]}\n\n${WORDS.slice(1).join("\n\n")}`;

const pasteIn = ({ store }: Tab, text = WORDS.join("\n\n")) =>
  store.paste(
    linesOfPaste(
      pastedRows(text, ["post"]) ?? [],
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

const commentOf = (server: Server, words: string | undefined) =>
  `dispatch://${KEY}/comment/${[...server.rows].find(([, { text }]) => text === words)?.[0]}`;

const placesOf = (server: Server, under: string, rows: readonly string[]) => ({
  meant: rows.map((_, at) => ({
    after: at === 0 ? under : commentOf(server, rows[at - 1]),
    under,
  })),
  sent: rows.map((words) => {
    const body = server.sent.find((each) => each.words === words)?.request.body;
    const sent = (body ?? {}) as { readonly after?: string; readonly under?: string };
    return { after: sent.after, under: sent.under };
  }),
});

async function readsWhenAsked(tab: Tab): Promise<ReadonlySet<string>> {
  let reads = tab.asked.reads;
  const notes = new Set<string>();
  for (let turn = 0; turn < 60; turn += 1) {
    await tick(1_000);
    tab.hear();
    for (const { failed } of tab.store.snapshot().lines) if (failed) notes.add(failed);
    if (tab.asked.reads === reads) continue;
    reads = tab.asked.reads;
    tab.read();
  }
  return notes;
}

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

test("a tab whose read of the tree is older than the paste's first stored rows takes the paste over, waits for a read that holds them, and stores each row once in its place, none marked as not to be saved here", () =>
  onIssue(async (server, tab) => {
    server.state.network = "hold";
    const first = tab();
    const second = tab();
    pasteIn(first, HEADED);
    await tick(5);
    second.hear();
    server.held.shift()?.land();
    await tick(5);
    readAll([first]);
    second.hear();
    crash(first);
    second.hear();
    server.state.network = "up";
    const notes = await readsWhenAsked(second);
    expect([...notes]).not.toContain(TREE_WORDS.notes.nowhere);
    expect(storedText(server)).toEqual(WORDS);
    expect(keysOf(server)).toEqual(WORDS.map(() => 1));
    const { meant, sent } = placesOf(server, commentOf(server, WORDS[0]), WORDS.slice(1));
    expect(sent).toEqual(meant);
  }));

test("a tab that goes to another page in the middle of a paste lets the paste go and sends no more of it, and a tab open on the issue stores the rest in order and in place, each row once", () =>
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
    first.close();
    const left = server.sent.length;
    server.held.shift()?.land();
    await tick(5);
    second.hear();
    server.state.network = "up";
    await readsWhenAsked(second);
    expect(server.sent.slice(left).filter(({ by }) => by === first.name)).toEqual([]);
    expect(storedText(server)).toEqual(WORDS);
    expect(keysOf(server)).toEqual(WORDS.map(() => 1));
    const { meant, sent } = placesOf(server, `dispatch://requirement/${IDS.r1}`, WORDS);
    expect(sent).toEqual(meant);
  }));

test("a tab that comes back to the issue after it went to another page in the middle of a paste stores the rest in order and in place, each row once", () =>
  onIssue(async (server, tab) => {
    server.state.network = "hold";
    const only = tab();
    pasteIn(only);
    await tick(5);
    server.held.shift()?.land();
    await tick(5);
    only.close();
    server.held.shift()?.land();
    await tick(5);
    server.state.network = "up";
    const back = only.store.attach(only.page);
    try {
      await readsWhenAsked(only);
      expect(storedText(server)).toEqual(WORDS);
      expect(keysOf(server)).toEqual(WORDS.map(() => 1));
      const { meant, sent } = placesOf(server, `dispatch://requirement/${IDS.r1}`, WORDS);
      expect(sent).toEqual(meant);
    } finally {
      back();
    }
  }));
