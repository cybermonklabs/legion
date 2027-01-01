import { afterEach, expect, test } from "bun:test";

import { tick } from "../../__tests__/fake-clock";
import {
  NEW_POST_PAUSE_MS,
  resetTreeLineStores,
  WATCHER_MARGIN_MS,
  WATCHER_SETTLE_MS,
  WATCHER_SPREAD_MS,
} from "./tree-line-store";
import { heard, KINDS, onIssue, openSaved, type Server, type Tab } from "./tree-tab-fixtures";

const OLDER = "Older words.";
const NEWER = "Newer words.";

const BEHIND_MS = 1_500;
const LATE_MS = 4_000;
const RETRIES_MS = 60_000;
const WATCHING_MS = WATCHER_MARGIN_MS + WATCHER_SPREAD_MS + WATCHER_SETTLE_MS;

afterEach(() => {
  resetTreeLineStores();
  window.localStorage.clear();
});

const storedText = ({ rows }: Server) => [...rows.values()].map(({ text }) => text);

function readAll(tabs: readonly Tab[]): void {
  for (const each of tabs) {
    each.hear();
    each.read();
    const { live } = each.page.current;
    const rested = each.store
      .snapshot()
      .lines.filter(({ key, stored }) => stored !== undefined && key !== live)
      .map(({ key }) => key);
    each.store.drop(rested);
  }
}

async function settleAll(server: Server, tabs: readonly Tab[]): Promise<void> {
  server.state.network = "up";
  await tick(5);
  readAll(tabs);
  await tick(NEW_POST_PAUSE_MS + WATCHING_MS + RETRIES_MS);
  readAll(tabs);
  await tick(RETRIES_MS);
  readAll(tabs);
}

function shownIn(tabs: readonly Tab[], key: string) {
  return tabs.map((each) => {
    const line = each.line(key);
    return { failed: line?.failed, text: line?.text ?? each.drawn()?.text };
  });
}

for (const kind of KINDS) {
  for (const count of [2, 3] as const) {
    test(`newer words that a person writes in a saved ${kind} in one of ${count} tabs, while the save of older words from another of them hangs, stay stored when that save arrives late, and no tab shows a note`, () =>
      onIssue(async (server, tab) => {
        const slow = tab();
        const next = tab();
        const tabs = [slow, next, ...(count === 3 ? [tab()] : [])];
        const key = openSaved(slow);
        for (const each of tabs.slice(1)) openSaved(each);
        server.state.network = "hold";
        slow.write(key, OLDER);
        heard();
        const late = server.held.shift();
        expect(late).toBeDefined();
        server.state.network = "up";
        await tick(BEHIND_MS);
        next.write(key, NEWER);
        heard();
        await tick(LATE_MS);
        expect(storedText(server)).toEqual([NEWER]);
        late?.land();
        await settleAll(server, tabs);
        expect(storedText(server)).toEqual([NEWER]);
        expect(shownIn(tabs, key)).toEqual(tabs.map(() => ({ failed: undefined, text: NEWER })));
      }, kind));
  }

  test(`newer words that a person writes in a saved ${kind} after an edit whose answer never came stay stored when that edit reaches the server late`, () =>
    onIssue(async (server, tab) => {
      const only = tab();
      const key = openSaved(only);
      server.state.network = "hold";
      only.write(key, OLDER);
      const late = server.held.shift();
      expect(late).toBeDefined();
      late?.lose();
      server.state.network = "up";
      await tick(1_000);
      only.write(key, NEWER);
      await tick(BEHIND_MS);
      late?.arrive();
      await settleAll(server, [only]);
      expect(storedText(server)).toEqual([NEWER]);
      expect(shownIn([only], key)).toEqual([{ failed: undefined, text: NEWER }]);
    }, kind));
}
