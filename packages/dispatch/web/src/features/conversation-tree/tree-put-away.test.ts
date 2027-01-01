import { afterEach, expect, spyOn, test } from "bun:test";

import { onBrowserLocks } from "../../__tests__/browser-locks";
import { tick } from "../../__tests__/fake-clock";
import { ApiError } from "../../api/client";
import { keptLinesEntry, keptLinesSignedOut } from "./kept-lines";
import { KEY } from "./tree-fixtures";
import { NEW_POST_PAUSE_MS, POST_PAUSE_MS, RETRY_MS, resetTreeLineStores } from "./tree-line-store";
import { type Line, rowLine, storedRowId } from "./tree-lines";
import {
  beginNew,
  beginOf,
  heard,
  hide,
  KINDS,
  MADE,
  NEW,
  OLD,
  onIssue,
  onLaggingStorage,
  openSaved,
  SAVED,
  type Sent,
  type SentBody,
  STORED,
  type Tab,
} from "./tree-tab-fixtures";
import { WATCHER_MARGIN_MS, WATCHER_SETTLE_MS, WATCHER_SPREAD_MS } from "./tree-tab-life";
import { TREE_WORDS } from "./tree-words";

const FIRST = "Not for others.";
const LAST = "The last words.";

const MADE_ENTRY = `${keptLinesEntry("alice", KEY)}:made`;

afterEach(() => {
  resetTreeLineStores();
  window.localStorage.clear();
});

const RETRIES_MS = 60_000;

const WATCHING_MS = WATCHER_MARGIN_MS + WATCHER_SPREAD_MS + WATCHER_SETTLE_MS;

const crash = (tab: Tab) => (tab.store as unknown as { end: () => void }).end();

async function resting(ms: number, tabs: readonly Tab[]): Promise<void> {
  for (let left = ms; left > 0; left -= 5_000) {
    await tick(5_000);
    heard();
    for (const each of tabs) each.read();
  }
}

for (const kind of KINDS) {
  for (const row of ["new", "saved"] as const) {
    test(`words that a second tab wrote in a ${row} ${kind} and left, while the save of the first tab was out, are saved once both saves are answered`, () =>
      onIssue(
        async (server, tab) => {
          const [first, second] = [tab(), tab()];
          const key = row === "new" ? beginNew(first, kind) : openSaved(first);
          server.state.network = "hold";
          first.write(key, "First.");
          heard();
          second.write(key, "First and second.");
          heard();
          server.state.network = "up";
          for (const { land } of [...server.held]) {
            land();
            await tick(5);
          }
          for (const each of [first, second]) each.read();
          await tick(RETRIES_MS);
          expect([...server.rows.values()].map(({ text }) => text)).toEqual(["First and second."]);
          for (const each of [first, second]) expect(each.line(key)?.failed).toBeUndefined();
        },
        row === "saved" ? kind : undefined
      ));

    test(`words that a second tab wrote in a ${row} ${kind} and left are saved at the answer to the first tab, while the second one still waits for its own`, () =>
      onIssue(
        async (server, tab) => {
          const [first, second] = [tab(), tab()];
          const key = row === "new" ? beginNew(first, kind) : openSaved(first);
          server.state.network = "hold";
          first.write(key, "First.");
          heard();
          second.write(key, "First and second.");
          heard();
          server.state.network = "up";
          server.held[0]?.land();
          await tick(5);
          first.read();
          await tick(5_000 + WATCHING_MS);
          expect([...server.rows.values()].map(({ text }) => text)).toEqual(["First and second."]);
        },
        row === "saved" ? kind : undefined
      ));

    for (const going of ["closed", "left for another page of Dispatch"] as const) {
      test(`words that a second tab wrote in a ${row} ${kind}, and whose page was ${going} without leaving the row, are saved once the save of the first tab is answered`, () =>
        onIssue(
          async (server, tab) => {
            const first = tab();
            const key = row === "new" ? beginNew(first, kind) : openSaved(first);
            const second = tab();
            server.state.network = "hold";
            first.write(key, "First.");
            heard();
            second.type(key, "First and second.");
            heard();
            if (going === "closed") window.dispatchEvent(new Event("pagehide"));
            else second.close();
            server.state.network = "up";
            server.held[0]?.land();
            await tick(5);
            first.read();
            await tick(RETRIES_MS);
            expect([...server.rows.values()].map(({ text }) => text)).toEqual([
              "First and second.",
            ]);
          },
          row === "saved" ? kind : undefined
        ));
    }
  }

  for (const order of [
    "in a row opened once",
    "in a row opened again before the answer to its first words",
    "in a row that a tab loaded later reads",
  ] as const) {
    test(`words that a second tab types in a saved ${kind}, ${order}, are sent by no other tab while that tab stays open with the row, however long it rests`, () =>
      onIssue(async (server, tab) => {
        const typing = tab();
        const others = order === "in a row that a tab loaded later reads" ? [] : [tab()];
        const key = openSaved(typing);
        if (order === "in a row opened again before the answer to its first words") {
          server.state.network = "hold";
          typing.write(key, "First.");
          heard();
          await tick(10);
          typing.type(key, "First. Second.");
          heard();
          server.state.network = "up";
          for (const held of server.held.splice(0)) held.land();
          await tick(5);
        } else {
          typing.type(key, "First. Second.");
          heard();
        }
        if (others.length === 0) others.push(tab());
        await resting(5 * 60_000, [typing, ...others]);
        expect(
          server.sent.filter(({ by }) => by !== typing.name).map(({ words }) => words)
        ).toEqual([]);
        expect(typing.line(key)?.text).toBe("First. Second.");
      }, kind));
  }

  test(`words typed again in a saved ${kind} in a second tab are saved when a late read of them, as they were saved before, reaches the first tab before it hears of them`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "Together.");
      heard();
      second.show(key);
      second.leave(key);
      await tick(5);
      heard();
      const late = server.tree();
      second.read();
      second.write(key, "Newer.");
      await tick(5);
      second.read();
      expect(server.rows.get(SAVED)?.text).toBe("Newer.");
      heard();
      second.type(key, "Together.");
      first.read(late);
      second.leave(key);
      await tick(5);
      for (const each of [first, second]) each.read();
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe("Together.");
    }, kind));

  for (const going of ["before it saved them", "while their save is out"] as const) {
    test(`words of a saved ${kind} from a second tab that was answered first and closed ${going} are saved by the first tab at its own answer`, () =>
      onIssue(async (server, tab) => {
        const first = tab();
        const key = openSaved(first);
        server.state.network = "hold";
        first.write(key, "First.");
        const second = tab();
        second.read();
        await tick(5);
        expect(server.held).toHaveLength(2);
        server.held[1]?.land();
        await tick(5);
        second.read();
        if (going === "while their save is out") second.write(key, "First and second.");
        else second.type(key, "First and second.");
        await tick(5);
        expect(server.held).toHaveLength(going === "while their save is out" ? 3 : 2);
        second.close();
        heard();
        server.state.network = "up";
        server.held[0]?.land();
        await tick(5);
        first.read();
        await tick(5_000 + WATCHING_MS);
        expect(server.rows.get(SAVED)?.text).toBe("First and second.");
        expect(first.line(key)?.failed).toBeUndefined();
      }, kind));
  }

  test(`half of an edit typed in a saved ${kind} while its save is out is not sent by a tab that is loaded meanwhile and gets its answer later`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      const key = openSaved(first);
      server.state.network = "hold";
      first.write(key, "First.");
      first.type(key, "First. Hal");
      const loaded = tab();
      loaded.read();
      await tick(5);
      expect(server.held).toHaveLength(2);
      server.state.network = "up";
      server.held[0]?.land();
      await tick(5);
      heard();
      server.held[1]?.land();
      await tick(5);
      for (const each of [first, loaded]) each.read();
      await tick(POST_PAUSE_MS - 1_000);
      expect(server.rows.get(SAVED)?.text).toBe("First.");
      first.write(key, "First. Half.");
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe("First. Half.");
      expect(first.line(key)?.failed).toBeUndefined();
    }, kind));

  test(`half of an edit typed in a saved ${kind} is not sent by a tab that is loaded meanwhile and has another row to send`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      first.store.open({ ...(beginOf(kind) as Line), key: "line:beside" });
      server.state.network = "hold";
      first.write("line:beside", "Beside it.");
      const key = openSaved(first);
      first.type(key, "Hal");
      server.state.network = "up";
      const loaded = tab();
      loaded.read();
      await tick(POST_PAUSE_MS - 1_000);
      expect(server.rows.get(SAVED)?.text).toBe(OLD);
      expect([...server.rows.values()].map(({ text }) => text)).toContain("Beside it.");
      first.write(key, "Half.");
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe("Half.");
    }, kind));

  for (const row of ["new", "saved"] as const) {
    test(`a letter typed after an older and a newer read of a ${row} ${kind}, which a second tab saved unchanged, gets no note that somebody changed it`, () =>
      onIssue(
        async (server, tab) => {
          const [first, second] = [tab(), tab()];
          const key = row === "new" ? beginNew(first, kind) : openSaved(first);
          first.type(key, "New words.");
          const older = server.tree();
          heard();
          second.show(key);
          second.leave(key);
          await tick(5);
          second.read();
          heard();
          first.read(older);
          await tick(5);
          first.read();
          await tick(5);
          first.write(key, "New words. More.");
          await tick(RETRIES_MS);
          first.read();
          await tick(RETRIES_MS);
          expect(first.line(key)?.failed).toBeUndefined();
          expect([...server.rows.values()].map(({ text }) => text)).toEqual(["New words. More."]);
        },
        row === "saved" ? kind : undefined
      ));
  }

  test(`words typed over the earlier ones of a saved ${kind} do not go over the newer ones of a second tab that types in another row meanwhile, and get a note`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "Temporary");
      heard();
      second.type(key, "Newer.");
      second.leave(key);
      await tick(5);
      first.type(key, "Temporary+");
      heard();
      second.store.open({ ...(beginOf(kind) as Line), key: "line:beside" });
      second.type("line:beside", "B");
      heard();
      first.read();
      first.leave(key);
      await tick(RETRIES_MS);
      first.read();
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe("Newer.");
      expect(first.line(key)).toMatchObject({
        failed: TREE_WORDS.notes.textChanged,
        text: "Temporary+",
      });
    }, kind));

  test(`words typed in a new ${kind} that a second tab saved go to that row without a note, also when the page is loaded again before it read the row`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = beginNew(first, kind);
      first.type(key, "New words.");
      heard();
      second.show(key);
      second.leave(key);
      await tick(5);
      heard();
      const older = first.page.current.treeNow.current;
      first.type(key, "New words. More.");
      first.close();
      const loaded = tab();
      loaded.show(key);
      loaded.read(older);
      await tick(5);
      loaded.leave(key);
      loaded.read();
      await tick(RETRIES_MS);
      loaded.read();
      await tick(RETRIES_MS);
      expect([...server.rows.values()].map(({ text }) => text)).toEqual(["New words. More."]);
      expect(loaded.line(key)?.failed).toBeUndefined();
    }));

  test(`a saved ${kind} opened again after a second tab saved its words, and its row ended here, takes the next words without a note`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "New words.");
      heard();
      second.show(key);
      second.leave(key);
      await tick(5);
      heard();
      first.leave(key);
      first.read();
      first.store.drop([key]);
      await tick(5);
      first.store.open(first.savedLine());
      first.write(key, "New words. More.");
      await tick(RETRIES_MS);
      first.read();
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe("New words. More.");
      expect(first.line(key)?.failed).toBeUndefined();
    }, kind));

  for (const ending of ["is answered", "is lost", "was lost before"] as const) {
    for (const asleep of [false, true]) {
      test(`a new ${kind} open in one tab, whose create ${ending} after a second tab stored the row, keeps its field and its place${asleep ? ", also when the first tab slept meanwhile" : ""}; the next letters go over the stored row, and no second row is made`, () =>
        onIssue(async (server, tab) => {
          const first = tab();
          const key = beginNew(first, kind);
          first.store.open({ ...(first.line(key) as Line), key: "line:beside", text: "" });
          first.store.type("line:beside", "Beside it.");
          server.state.network = "hold";
          first.write(key, "Begun.");
          const early = ending === "is answered" ? tab() : undefined;
          first.type(key, "Begun. M");
          if (ending === "was lost before") {
            server.held[0]?.lose();
            await tick(5);
          }
          const order = () => first.store.snapshot().lines.map((each) => each.key);
          expect(order()).toEqual([key, "line:beside"]);

          server.state.network = "up";
          server.held[1]?.land();
          const second = early ?? tab();
          await tick(5);
          second.show(key);
          second.leave(key);
          await tick(5);
          second.read();
          expect([...server.rows.values()].map(({ text }) => text)).toEqual(["Begun. M"]);
          if (!asleep) heard();
          if (ending === "is lost") server.held[0]?.lose();
          else if (ending !== "was lost before") server.held[0]?.land();
          await tick(5);
          heard();
          await tick(5);
          expect(order(), "the open field was closed or moved").toEqual([key, "line:beside"]);
          expect(first.line(key)).toMatchObject({
            guess: { text: "Begun. M" },
            stored: { id: MADE, kind: STORED[kind] },
            text: "Begun. M",
          });
          expect(first.line(key)?.failed).toBeUndefined();
          expect(first.created).toEqual(ending === "is answered" ? [MADE] : []);

          first.read();
          first.write(key, "Begun. More.");
          await tick(RETRIES_MS);
          expect([...server.rows.values()].map(({ text }) => text)).toEqual(["Begun. More."]);
          expect(first.line(key)?.failed).toBeUndefined();
        }));
    }
  }

  test(`a new ${kind} that a second tab stores while it is closed in the first leaves the first`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      const key = beginNew(first, kind);
      server.state.network = "hold";
      first.write(key, "Begun.");
      tab();
      await tick(5);
      server.held[1]?.land();
      await tick(5);
      heard();
      server.held[0]?.lose();
      await tick(RETRIES_MS);
      expect(first.line(key)).toBeUndefined();
      expect([...server.rows.values()].map(({ text }) => text)).toEqual(["Begun."]);
    }));

  for (const record of ["with", "without"] as const) {
    test(`a new ${kind} whose save got no answer and that a second tab stored, ${record} a record of the row it made: the letters typed since go to that row`, () =>
      onIssue(async (server, tab) => {
        const first = tab();
        const key = beginNew(first, kind);
        server.state.network = "cut";
        first.write(key, "Begun.");
        first.show(key);
        await tick(5);
        server.state.network = "up";
        const second = tab();
        await tick(5);
        second.read();
        if (record === "without") window.localStorage.removeItem(MADE_ENTRY);
        heard();
        await tick(RETRIES_MS);
        first.write(key, "Begun. More.");
        await tick(5);
        first.read();
        await tick(RETRIES_MS);
        expect([...server.rows.values()].map(({ was }) => was)).toEqual([
          ["Begun.", "Begun. More."],
        ]);
        expect(first.line(key)?.failed).toBeUndefined();
      }));
  }

  test(`a new ${kind} whose create lands after a second tab took its line away, while more words are typed in the open row of the first tab, stores those words once the first tab leaves the row`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      const key = beginNew(first, kind);
      server.state.network = "hold";
      first.type(key, "Begun.");
      first.leave(key);
      await tick(5);
      first.type(key, "Begun. More.");
      const second = tab();
      heard();
      second.store.remove(key);
      heard();
      await tick(5);
      server.state.network = "up";
      server.held[0]?.land();
      await tick(5);
      first.read();
      first.leave(key);
      await tick(RETRIES_MS);
      first.read();
      await tick(RETRIES_MS);
      const made = [...server.rows.values()].filter(({ was }) => was[0] === "Begun.");
      expect(made.map(({ text }) => text)).toEqual(["Begun. More."]);
      expect(server.sent.filter(({ words }) => words === "Begun. More.")).toHaveLength(1);
      expect(first.line(key)?.failed).toBeUndefined();
    }));

  test(`a new ${kind} that was never sent from its own tab and that a second tab stored takes the letters typed since, and no second row is made`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = beginNew(first, kind);
      first.type(key, "Begun.");
      heard();
      second.show(key);
      second.leave(key);
      await tick(5);
      heard();
      await tick(2 * NEW_POST_PAUSE_MS);
      expect(server.sent.map(({ words }) => words)).toEqual(["Begun."]);
      first.write(key, "Begun. More.");
      first.read();
      await tick(5);
      expect([...server.rows.values()].map(({ was }) => was)).toEqual([["Begun.", "Begun. More."]]);
    }));

  test(`a new ${kind} whose save is refused for good after a second tab deleted the row goes out once more with the words written since, never with the refused ones`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = beginNew(first, kind);
      server.state.network = "hold";
      first.write(key, "Begun.");
      first.show(key);
      heard();
      second.store.type(key, "");
      second.store.remove(key);
      heard();
      server.state.refuse = new ApiError(400, { code: "INVALID", error: "It says no." });
      server.held[0]?.land();
      await tick(5);
      server.state.refuse = undefined;
      server.state.network = "up";
      first.write(key, "Begun again.");
      await tick(RETRIES_MS);
      expect(server.sent.map(({ words }) => words)).toEqual(["Begun.", "Begun again."]);
      expect(new Set(server.sent.map((each) => each.key)).size).toBe(2);
    }));

  test(`the letters typed in a new ${kind} that a second tab stored, and left before its own create is answered, go to that row`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      const key = beginNew(first, kind);
      server.state.network = "hold";
      first.write(key, "Begun.");
      const second = tab();
      await tick(5);
      first.show(key);
      server.held[1]?.land();
      await tick(5);
      heard();
      first.write(key, "Begun. And more.");
      first.read();
      await tick(5);
      expect(server.sent.map(({ words }) => words)).toEqual(["Begun.", "Begun."]);
      server.state.network = "up";
      server.held[0]?.land();
      await tick(5);
      expect([...server.rows.values()].map(({ text }) => text)).toEqual(["Begun. And more."]);
      second.close();
    }));

  test(`an open new ${kind} deleted in a second tab asks for a new read once its create is answered`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      const key = beginNew(first, kind);
      server.state.network = "hold";
      first.write(key, "Begun.");
      first.type(key, "Begun. And more.");
      const second = tab();
      second.store.type(key, "");
      second.store.remove(key);
      heard();
      const before = first.asked.reads;
      server.held[0]?.land();
      await tick(5);
      expect(first.asked.reads).toBe(before + 1);
      expect(first.line(key)?.stored).toBeDefined();
    }));

  test(`the words of a new ${kind}, typed again in a second tab before it read them, are not sent again by the first tab`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = beginNew(first, kind);
      first.type(key, "Begun.");
      heard();
      second.show(key);
      first.leave(key);
      await tick(5);
      first.show(key);
      heard();
      second.type(key, "");
      second.type(key, "Begun.");
      heard();
      first.leave(key);
      second.leave(key);
      await tick(5);
      for (const each of [first, second]) each.read();
      await tick(RETRIES_MS);
      expect(server.sent.map(({ words }) => words)).toEqual(["Begun."]);
      expect(second.line(key)?.failed).toBeUndefined();
    }));

  test(`a new ${kind} whose save got no answer and that a second tab stored sends no half words when its own next try is due`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      const key = beginNew(first, kind);
      server.state.network = "hold";
      first.write(key, "Begun.");
      const second = tab();
      await tick(5);
      server.held[0]?.lose();
      await tick(5);
      first.type(key, "Begun. Half");
      server.state.network = "up";
      server.held[1]?.land();
      await tick(RETRIES_MS);
      expect(server.sent.map(({ words }) => words)).toEqual(["Begun.", "Begun."]);
      first.write(key, "Begun. Half and whole.");
      first.read();
      await tick(5);
      expect([...server.rows.values()].map(({ text }) => text)).toEqual(["Begun. Half and whole."]);
      second.close();
    }));

  test(`a new ${kind} deleted in a second tab while a try of its own tab is out, which is answered that its key was used, is kept nowhere and sent by no tab loaded later`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = beginNew(first, kind);
      server.state.network = "cut";
      first.write(key, "Begun.");
      first.show(key);
      await tick(5);
      server.state.network = "hold";
      await tick(RETRY_MS[0]);
      expect(server.held).toHaveLength(1);
      heard();
      second.store.type(key, "");
      second.store.remove(key);
      heard();
      server.state.refuse = new ApiError(409, { code: "KEY_COMMITTED", error: "It was used." });
      server.held[0]?.land();
      await tick(5);
      heard();
      expect(window.localStorage.getItem(keptLinesEntry("alice", KEY))).toBeNull();
      const loaded = tab();
      loaded.read();
      await tick(RETRIES_MS);
      expect(server.sent).toHaveLength(2);
    }));

  for (const others of ["Newer.", OLD]) {
    test(`the edit of a saved ${kind} that got no answer and that a second tab wrote over with ${others === OLD ? "the words from before" : "newer words"} is not sent again, also when that tab is loaded again after a letter was typed${others === OLD ? "" : "; the server refuses the next words once and keeps the newer ones"}`, () =>
      onIssue(async (server, tab) => {
        const [first, second] = [tab(), tab()];
        const key = openSaved(first);
        server.state.network = "cut";
        first.write(key, "Outdated.");
        first.show(key);
        await tick(5);
        heard();
        server.state.network = "up";
        second.write(key, others);
        await tick(5);
        second.read();
        await tick(5);
        expect(server.rows.get(SAVED)?.text).toBe(others);
        const before = server.sent.length;
        heard();
        first.type(key, "Newest");
        second.close();
        const loaded = tab();
        loaded.read();
        await tick(5);
        first.read();
        heard();
        first.write(key, "Newest.");
        await tick(5);
        first.read();
        await tick(RETRIES_MS);
        const since = () => server.sent.slice(before).map(({ words }) => words);
        if (others !== OLD) {
          expect(since()).toEqual(["Newest."]);
          expect(server.rows.get(SAVED)?.text).toBe(others);
          expect(first.line(key)).toMatchObject({
            failed: TREE_WORDS.notes.textChanged,
            text: "Newest.",
          });
          first.write(key, "Newest of all.");
          await tick(RETRIES_MS);
        }
        expect(since()).toEqual(others === OLD ? ["Newest."] : ["Newest.", "Newest of all."]);
        expect(server.rows.get(SAVED)?.text).toBe(others === OLD ? "Newest." : "Newest of all.");
        expect(first.line(key)?.failed).toBeUndefined();
      }, kind));
  }

  test(`the words from before, typed again in the open field of a saved ${kind} after a second tab saved others, stay in the field with a note, and the next words go over the others`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "Temporary.");
      second.write(key, "Newer.");
      await tick(5);
      second.read();
      heard();
      first.write(key, OLD);
      first.read();
      await tick(5);
      expect(first.line(key)).toMatchObject({ failed: TREE_WORDS.notes.textChanged, text: OLD });
      expect(server.rows.get(SAVED)?.text).toBe("Newer.");
      first.write(key, `${OLD} And more.`);
      await tick(RETRIES_MS);
      first.read();
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe(`${OLD} And more.`);
    }, kind));

  for (const typist of ["a second tab", "the same tab"] as const) {
    test(`a saved ${kind} left without a change, while the read after a second tab's save is on its way, sends nothing of what ${typist} types in it since`, () =>
      onIssue(async (server, tab) => {
        const [first, second] = [tab(), tab()];
        const key = openSaved(first);
        first.show(key);
        first.type(key, "New");
        heard();
        second.write(key, "Newer.");
        await tick(5);
        second.read();
        heard();
        first.leave(key);
        const before = server.sent.length;
        const typing = typist === "a second tab" ? second : first;
        typing.store.open(typing.savedLine());
        typing.type(key, "Half");
        heard();
        first.read();
        await tick(5);
        expect(server.sent.slice(before).map(({ words }) => words)).toEqual([]);
        typing.write(key, "Half and whole.");
        await tick(RETRIES_MS);
        for (const each of [first, second]) each.read();
        await tick(RETRIES_MS);
        const isOverUnseenWords = typist === "the same tab";
        expect(typing.line(key)?.failed).toBe(
          isOverUnseenWords ? TREE_WORDS.notes.textChanged : undefined
        );
        expect(server.rows.get(SAVED)?.text).toBe(isOverUnseenWords ? "Newer." : "Half and whole.");
        typing.write(key, "All of it.");
        await tick(RETRIES_MS);
        expect(server.rows.get(SAVED)?.text).toBe("All of it.");
      }, kind));
  }

  test(`words written over a saved ${kind} that a second tab replaced go out also after a read that is older than its save`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "Temporary.");
      const older = server.tree();
      second.write(key, "Newer.");
      await tick(5);
      second.read();
      expect(first.asked.reads).toBe(0);
      heard();
      expect(first.asked.reads).toBe(1);
      first.write(key, "Newer. And more.");
      first.read(older);
      await tick(5);
      expect(server.sent.at(-1)?.words).toBe("Newer. And more.");
      first.read();
      await tick(RETRIES_MS);
      expect(first.line(key)?.failed).toBe(TREE_WORDS.notes.textChanged);
    }, kind));

  test(`a save of a saved ${kind} that got no answer is tried again, with its own words, while a second tab types on in the row`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      server.state.network = "hold";
      first.write(key, "First.");
      first.write(key, "First. Then.");
      heard();
      second.type(key, "First. Then. Half");
      heard();
      server.held[0]?.lose();
      await tick(RETRY_MS[0] + 500);
      expect(server.sent.map(({ words }) => words)).toEqual(["First.", "First."]);
      expect(server.sent[1]?.key).toBe(server.sent[0]?.key as string);
    }, kind));

  test(`the field of a saved ${kind} that a second tab emptied to write anew stays empty when the first tab reads the tree`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "New");
      heard();
      second.write(key, "Newer.");
      await tick(5);
      second.read();
      heard();
      first.leave(key);
      second.store.open(second.savedLine());
      second.type(key, "Newer. Half");
      heard();
      second.type(key, "");
      heard();
      first.read();
      await tick(5);
      heard();
      expect(second.line(key)?.text).toBe("");
      second.write(key, "Written anew.");
      await tick(5);
      expect(server.rows.get(SAVED)?.text).toBe("Written anew.");
    }, kind));

  test(`the first tab writes on in a saved ${kind} that a second tab saved and opened again, and no note says that somebody changed it`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "Temporary.");
      second.write(key, "Newer.");
      await tick(5);
      second.read();
      heard();
      first.read();
      second.store.open(second.savedLine());
      second.type(key, "Newer. Half");
      heard();
      first.write(key, "Newer. Half and whole.");
      await tick(5);
      first.read();
      await tick(RETRIES_MS);
      expect(first.line(key)?.failed).toBeUndefined();
      expect(server.rows.get(SAVED)?.text).toBe("Newer. Half and whole.");
    }, kind));

  test(`a late answer to the save of a saved ${kind} sends nothing of what a second tab types in it since`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      server.state.network = "hold";
      first.write(key, "First.");
      first.write(key, "First. Then.");
      heard();
      second.type(key, "First. Then. Half");
      heard();
      server.state.network = "up";
      server.held[0]?.land();
      await tick(5);
      expect(server.sent.map(({ words }) => words)).toEqual(["First."]);
      second.write(key, "First. Then. Half and whole.");
      await tick(RETRIES_MS);
      for (const each of [first, second]) each.read();
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe("First. Then. Half and whole.");
    }, kind));

  for (const when of ["before", "after"] as const) {
    test(`the words of a saved ${kind} that a second tab replaced, typed again ${when} the replaced words were read, stay in the field with a note`, () =>
      onIssue(async (server, tab) => {
        const [first, second] = [tab(), tab()];
        const key = openSaved(first);
        first.type(key, "Temporary.");
        second.write(key, "Newer.");
        await tick(5);
        second.read();
        heard();
        if (when === "after") first.read();
        first.type(key, "");
        first.write(key, "Temporary.");
        first.read();
        await tick(5);
        first.read();
        await tick(RETRIES_MS);
        expect(server.rows.get(SAVED)?.text).toBe("Newer.");
        expect(first.line(key)).toMatchObject({
          failed: TREE_WORDS.notes.textChanged,
          text: "Temporary.",
        });
        first.write(key, "Temporary. And more.");
        await tick(RETRIES_MS);
        first.read();
        await tick(RETRIES_MS);
        expect(server.rows.get(SAVED)?.text).toBe("Temporary. And more.");
      }, kind));
  }

  test(`the words of a saved ${kind} that a second tab saved, typed again in the first, send nothing and leave no note`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "Temporary.");
      heard();
      second.show(key);
      second.leave(key);
      await tick(5);
      second.read();
      heard();
      first.type(key, "");
      first.write(key, "Temporary.");
      first.read();
      await tick(RETRIES_MS);
      expect(server.sent.map(({ words }) => words)).toEqual(["Temporary."]);
      expect(first.line(key)?.failed).toBeUndefined();
    }, kind));
}

const placesOf = (sent: readonly Sent[], words: string) =>
  sent
    .filter((each) => each.words === words)
    .map(({ request }) => {
      const { ops, under } = request.body as SentBody;
      return under ?? ops?.[0]?.under;
    });

async function withFullStorage(body: (fill: () => void) => Promise<void>): Promise<void> {
  let room = Number.POSITIVE_INFINITY;
  const own = window.localStorage;
  const used = () =>
    Array.from(
      { length: own.length },
      (_, at) => own.getItem(own.key(at) ?? "")?.length ?? 0
    ).reduce((sum, length) => sum + length, 0);
  const full = {
    clear: () => own.clear(),
    getItem: (name: string) => own.getItem(name),
    key: (index: number) => own.key(index),
    get length() {
      return own.length;
    },
    removeItem: (name: string) => own.removeItem(name),
    setItem: (name: string, value: string) => {
      const held = own.getItem(name)?.length ?? 0;
      if (used() - held + value.length > room) {
        throw new DOMException("It is full.", "QuotaExceededError");
      }
      own.setItem(name, value);
    },
  };
  Object.defineProperty(window, "localStorage", { configurable: true, value: full });
  try {
    await body(() => {
      room = used();
    });
  } finally {
    Object.defineProperty(window, "localStorage", { configurable: true, value: own });
  }
}

for (const kind of KINDS) {
  const beside = { ...(beginOf("requirement") as Line), key: "line:draft" };

  test(`a new ${kind} that the full storage of the browser did not take, and that got no answer, is still sent, once, after another tab made room`, () =>
    withFullStorage((fill) =>
      onIssue(async (server, tab) => {
        const [first, second] = [tab(), tab()];
        second.store.open(beside);
        second.type("line:draft", "A long draft. ".repeat(190));
        heard();
        fill();
        const kept = window.localStorage.getItem(keptLinesEntry("alice", KEY));
        const key = beginNew(first, kind);
        server.state.network = "cut";
        first.write(key, `${FIRST} ${"It is long. ".repeat(30)}`);
        await tick(5);
        expect(window.localStorage.getItem(keptLinesEntry("alice", KEY))).toBe(kept);
        second.type("line:draft", "A short draft.");
        heard();
        expect(first.line(key), "the row was dropped").toBeDefined();
        server.state.network = "up";
        await tick(RETRIES_MS);
        first.read();
        await tick(RETRIES_MS);
        expect([...server.rows.values()].map(({ was }) => was)).toEqual([
          [`${FIRST} ${"It is long. ".repeat(30)}`.trim()],
        ]);
      })
    ));

  test(`the newest words of a saved ${kind}, which the full storage of the browser did not take, stand and are sent after another tab made room`, () =>
    withFullStorage((fill) =>
      onIssue(async (server, tab) => {
        const [first, second] = [tab(), tab()];
        const key = openSaved(first);
        server.state.network = "cut";
        first.write(key, FIRST);
        await tick(5);
        second.store.open(beside);
        second.type("line:draft", "A long draft. ".repeat(140));
        heard();
        fill();
        const newest = `${LAST} ${"It is long. ".repeat(80)}`;
        first.type(key, newest);
        second.type("line:draft", "A short draft.");
        heard();
        expect(first.line(key)?.text, "the newest words were dropped").toBe(newest);
        server.state.network = "up";
        first.leave(key);
        await tick(RETRIES_MS);
        for (const each of [first, second]) each.read();
        await tick(RETRIES_MS);
        expect(server.rows.get(SAVED)?.text).toBe(newest.trim());
      }, kind)
    ));

  test(`the letters of a saved ${kind} that the full storage did not take stay with a note after a second tab saved other words`, () =>
    withFullStorage((fill) =>
      onIssue(async (server, tab) => {
        const [first, second] = [tab(), tab()];
        const key = openSaved(first);
        first.type(key, "Temporary.");
        fill();
        const newest = `Temporary. ${"It is long. ".repeat(80)}`;
        first.type(key, newest);
        second.write(key, "Newer.");
        await tick(5);
        second.read();
        heard();
        first.leave(key);
        first.read();
        await tick(RETRIES_MS);
        expect(first.line(key)).toMatchObject({
          failed: TREE_WORDS.notes.textChanged,
          text: newest,
        });
        expect(server.rows.get(SAVED)?.text).toBe("Newer.");
      }, kind)
    ));

  test(`the letters of a saved ${kind} that the full storage did not take are sent after a second tab saved the earlier ones`, () =>
    withFullStorage((fill) =>
      onIssue(async (server, tab) => {
        const [first, second] = [tab(), tab()];
        const key = openSaved(first);
        first.type(key, FIRST);
        heard();
        fill();
        const newest = `${FIRST} ${"It is long. ".repeat(80)}`;
        first.type(key, newest);
        second.show(key);
        second.leave(key);
        await tick(5);
        second.read();
        heard();
        expect(first.line(key)?.text).toBe(newest);
        first.leave(key);
        await tick(5);
        first.read();
        await tick(RETRIES_MS);
        expect(server.rows.get(SAVED)?.text).toBe(newest.trim());
      }, kind)
    ));

  for (const ending of ["is answered", "is lost"] as const) {
    test(`a reply written under a new ${kind} that a second tab stored goes under that row when the first tab's own create ${ending}`, () =>
      onIssue(async (server, tab) => {
        const first = tab();
        const key = beginNew(first, kind);
        server.state.network = "hold";
        first.write(key, "Begun.");
        const second = tab();
        await tick(5);
        const reply = () => {
          first.store.open({ ...(beginOf("post") as Line), key: "line:reply", parent: key });
          first.type("line:reply", "A reply.");
        };
        server.held[1]?.land();
        await tick(5);
        heard();
        reply();
        first.leave("line:reply");
        server.state.network = "up";
        if (ending === "is answered") server.held[0]?.land();
        else server.held[0]?.lose();
        await tick(5);
        for (const each of [first, second]) each.read();
        await tick(RETRIES_MS);
        const isNode = kind === "requirement" || kind === "check";
        const row = isNode
          ? `dispatch://${kind}/${MADE}`
          : `dispatch://${KEY}/${STORED[kind]}/${MADE}`;
        expect(placesOf(server.sent, "A reply.")).toEqual([row]);
        expect([...server.rows.values()].map(({ text }) => text)).toEqual(["Begun.", "A reply."]);
      }));
  }
}

for (const kind of KINDS) {
  test(`the end of a pause in one tab sends nothing of what a second tab types in the same saved ${kind}, and the finished words stand`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "One");
      heard();
      await tick(POST_PAUSE_MS - 1_000);
      second.type(key, "One t");
      heard();
      await tick(2_000);
      expect(server.sent.map(({ words }) => words)).toEqual([]);
      second.write(key, "One two.");
      heard();
      await tick(RETRIES_MS);
      expect(server.sent.map(({ words }) => words)).toEqual(["One two."]);
      expect(server.rows.get(SAVED)?.text).toBe("One two.");
    }, kind));

  test(`half of what a second tab types in a saved ${kind} is not sent by a tab that is loaded after the first one, which had not heard of it, left the page`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "One");
      heard();
      second.type(key, "One t");
      first.close();
      const loaded = tab();
      loaded.read();
      await tick(POST_PAUSE_MS - 1_000);
      expect(server.rows.get(SAVED)?.text).toBe(OLD);
      second.write(key, "One two.");
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe("One two.");
    }, kind));

  test(`half of what a second tab types in a saved ${kind} that the first tab put away is not sent by a tab that is loaded then`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "One");
      heard();
      second.type(key, "One t");
      first.store.remove(key);
      heard();
      second.read();
      const loaded = tab();
      loaded.read();
      await tick(POST_PAUSE_MS - 1_000);
      expect(server.rows.get(SAVED)?.text).toBe(OLD);
      second.write(key, "One two.");
      await tick(RETRIES_MS);
      second.read();
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe("One two.");
      expect(second.line(key)?.failed).toBeUndefined();
    }, kind));

  test(`an edit of a saved ${kind} over words that another tab typed and never saved is sent by a tab that is loaded later, without a note`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "Temporary.");
      heard();
      second.show(key);
      first.store.remove(key);
      heard();
      second.type(key, "Temporary. And more.");
      expect(second.line(key)?.guess?.text).toBe("Temporary.");
      second.close();
      const loaded = tab();
      loaded.read();
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe("Temporary. And more.");
      expect(loaded.line(key)?.failed).toBeUndefined();
    }, kind));

  test(`a second tab that is loaded while a save of a saved ${kind} is out sends nothing of what the first tab types since`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      const key = openSaved(first);
      server.state.network = "hold";
      first.write(key, "One.");
      first.type(key, "One. Half");
      server.held[0]?.land();
      server.state.network = "up";
      const second = tab();
      second.read();
      await tick(5);
      second.read();
      await tick(2_000);
      expect(server.sent.map(({ words }) => words)).not.toContain("One. Half");
      first.write(key, "One. Half and whole.");
      heard();
      for (const each of [first, second]) each.read();
      await tick(RETRIES_MS);
      for (const each of [first, second]) each.read();
      await tick(NEW_POST_PAUSE_MS);
      expect(server.sent.map(({ words }) => words)).not.toContain("One. Half");
      expect(server.rows.get(SAVED)?.text).toBe("One. Half and whole.");
    }, kind));

  test(`words typed in a saved ${kind} while its save was out, in a tab that crashed since, are sent by the next tab once it finds that tab gone`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      const key = openSaved(first);
      server.state.network = "hold";
      first.write(key, "One.");
      first.type(key, "One. And two.");
      crash(first);
      server.state.network = "up";
      const second = tab();
      second.read();
      await tick(5);
      second.read();
      await tick(WATCHING_MS + 3_000);
      second.read();
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe("One. And two.");
    }, kind));

  test(`in a browser without Web Locks, words that a tab typed in a saved ${kind} before it crashed are sent by no other tab and stay in the row until it is left`, () =>
    onIssue(
      (server, tab) =>
        onBrowserLocks(async () => {
          const first = tab();
          const key = openSaved(first);
          first.type(key, "Half");
          crash(first);
          const loaded = tab();
          await resting(5 * 60_000, [loaded]);
          expect(server.sent).toEqual([]);
          expect(loaded.line(key)?.text).toBe("Half");
          loaded.leave(key);
          await resting(RETRIES_MS, [loaded]);
          expect(server.rows.get(SAVED)?.text).toBe("Half");
        }, null),
      kind
    ));
}

for (const ending of ["gets no answer", "is refused"] as const) {
  test(`words typed after a pause ended while the save of a saved post was out wait for a pause of their own when that save ${ending}`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      const key = openSaved(first);
      server.state.network = "hold";
      first.type(key, "One");
      await tick(POST_PAUSE_MS);
      first.type(key, "One two");
      await tick(POST_PAUSE_MS);
      first.type(key, "One two thr");
      expect(server.sent.map(({ words }) => words)).toEqual(["One"]);
      server.state.network = "up";
      if (ending === "is refused") {
        server.state.refuse = new ApiError(400, { code: "REFUSED", error: "Not so." });
        server.held[0]?.land();
        await tick(5);
        delete server.state.refuse;
      } else server.held[0]?.lose();
      await tick(5);
      expect(server.sent.map(({ words }) => words)).toEqual(["One"]);
      first.type(key, "One two three.");
      await tick(RETRIES_MS);
      expect(server.sent.map(({ words }) => words)).not.toContain("One two thr");
      expect(server.rows.get(SAVED)?.text).toBe("One two three.");
    }, "post"));
}

for (const when of ["before", "after"] as const) {
  test(`a "Fails when" of a saved check that a second tab replaced, typed again ${when} the replaced one was read, stays in the field with a note`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.show(key);
      first.store.setNegative(key, "Temporary.");
      heard();
      second.show(key);
      second.store.setNegative(key, "Newer.");
      second.leave(key);
      await tick(5);
      second.read();
      heard();
      if (when === "after") first.read();
      first.store.setNegative(key, "");
      first.store.setNegative(key, "Temporary.");
      first.leave(key);
      first.read();
      await tick(5);
      first.read();
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.negative).toBe("Newer.");
      expect(first.line(key)).toMatchObject({
        failed: TREE_WORDS.notes.textChanged,
        negative: "Temporary.",
      });
    }, "check"));
}

test("more words of a new post that a second tab saved, whose save is lost before the server had it, are sent again without a note once the row is read", () =>
  onIssue(async (server, tab) => {
    const [first, second] = [tab(), tab()];
    const key = beginNew(first, "post");
    first.type(key, "New words.");
    const older = server.tree();
    heard();
    second.show(key);
    second.leave(key);
    await tick(5);
    second.read();
    heard();
    server.state.network = "cut";
    first.write(key, "New words. More.");
    first.read(older);
    await tick(5);
    first.read(older);
    await tick(5);
    expect([...server.rows.values()].map(({ text }) => text)).toEqual(["New words."]);
    server.state.network = "up";
    first.read();
    await tick(RETRIES_MS);
    expect([...server.rows.values()].map(({ text }) => text)).toEqual(["New words. More."]);
    expect(first.line(key)?.failed).toBeUndefined();
  }));

test("a letter typed and taken back in a new requirement that a second tab saved leaves no note once the row is read, and nothing is sent", () =>
  onIssue(async (server, tab) => {
    const [first, second] = [tab(), tab()];
    const key = beginNew(first, "requirement");
    first.type(key, "It holds.");
    const older = server.tree();
    heard();
    second.show(key);
    second.leave(key);
    await tick(5);
    second.read();
    heard();
    first.type(key, "It holds.x");
    first.write(key, "It holds.");
    first.read(older);
    await tick(5);
    first.read(older);
    await tick(5);
    expect(first.line(key)?.failed).toBeDefined();
    const before = server.sent.length;
    first.read();
    await tick(RETRIES_MS);
    expect(first.line(key)?.failed).toBeUndefined();
    expect(server.sent).toHaveLength(before);
    expect([...server.rows.values()].map(({ text }) => text)).toEqual(["It holds."]);
  }));

for (const hears of ["both changes", "the last change only"] as const) {
  test(`a changed "Fails when" of a new check that a second tab saved with another one is saved or has a note, when the first tab emptied the main field and hears ${hears}`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = beginNew(first, "check");
      first.type(key, "It holds.");
      heard();
      second.show(key);
      second.store.setNegative(key, "N1");
      if (hears === "both changes") heard();
      second.leave(key);
      await tick(5);
      heard();
      first.type(key, "");
      first.store.setNegative(key, "N2");
      first.leave(key);
      await tick(5);
      first.read();
      await tick(RETRIES_MS);
      first.read();
      await tick(RETRIES_MS);
      const isSaved = [...server.rows.values()][0]?.negative === "N2";
      const isNoted = first.line(key)?.failed === TREE_WORDS.notes.textChanged;
      expect({ isNoted, isSaved }).toEqual({
        isNoted: hears === "the last change only",
        isSaved: hears === "both changes",
      });
      if (isNoted) expect(first.line(key)?.negative).toBe("N2");
    }));
}

test("the record of the rows made gives way to the words of a row when the storage of the browser is full", () =>
  withFullStorage((fill) =>
    onIssue(async (_, tab) => {
      const first = tab();
      first.write(beginNew(first, "post"), "Begun.");
      first.store.open({ ...(beginOf("post") as Line), key: "line:too" });
      first.write("line:too", "Begun too.");
      await tick(5);
      expect(window.localStorage.getItem(MADE_ENTRY)).toContain(NEW);
      expect(window.localStorage.getItem(MADE_ENTRY)).toContain("line:too");
      const next = "line:next";
      first.store.open({ ...(beginOf("post") as Line), key: next });
      fill();
      first.type(next, "It is kept.");
      expect(window.localStorage.getItem(keptLinesEntry("alice", KEY))).toContain("It is kept.");
    })
  ));

test("the record of the rows made ends with the person's sign-out", () =>
  onIssue(async (_, tab) => {
    const first = tab();
    first.write(beginNew(first, "post"), "Begun.");
    await tick(5);
    expect(window.localStorage.getItem(MADE_ENTRY)).toContain(NEW);
    keptLinesSignedOut("alice");
    expect(window.localStorage.getItem(MADE_ENTRY)).toBeNull();
  }));

test("the records of the rows made in other issues give way to the words of a row when the storage of the browser is full", () =>
  withFullStorage((fill) =>
    onIssue(async (_, tab) => {
      const elsewhere = `${keptLinesEntry("alice", "OTHER-7")}:made`;
      window.localStorage.setItem(
        elsewhere,
        JSON.stringify([
          ["line:a", { id: "n", kind: "ask" }],
          ["line:b", { id: "m", kind: "ask" }],
        ])
      );
      const first = tab();
      first.store.open({ ...(beginOf("post") as Line), key: NEW });
      fill();
      first.type(NEW, "It is kept.");
      expect(window.localStorage.getItem(keptLinesEntry("alice", KEY))).toContain("It is kept.");
    })
  ));

for (const kind of KINDS) {
  test(`a save of a saved ${kind} that waits for a read that never came asks for the read again when the row is left once more, and its words go out with that read`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      const key = openSaved(first);
      server.state.network = "hold";
      first.write(key, "First.");
      crash(first);
      server.state.network = "up";
      const loaded = tab();
      expect(loaded.asked.reads).toBe(1);
      loaded.write(key, "Second.");
      await tick(5);
      expect(loaded.asked.reads).toBe(2);
      expect(server.sent.map(({ words }) => words)).toEqual(["First."]);
      loaded.read();
      await tick(RETRIES_MS);
      loaded.read();
      await tick(RETRIES_MS);
      expect(server.rows.get(SAVED)?.text).toBe("Second.");
    }, kind));

  test(`an edit of a saved ${kind} that the server refused is not sent again under a new key by a second tab that waits for a read`, () =>
    onIssue(async (server, tab) => {
      const first = tab();
      const key = openSaved(first);
      server.state.network = "hold";
      first.write(key, "Refused.");
      const loaded = tab();
      server.state.refuse = new ApiError(400, { code: "INVALID", error: "It says no." });
      server.held[0]?.land();
      await tick(5);
      heard();
      loaded.read();
      await tick(RETRIES_MS);
      expect(server.sent.map(({ words }) => words)).toEqual(["Refused."]);
      expect(loaded.line(key)?.failed).toBeDefined();
    }, kind));

  test(`the field of a saved ${kind} emptied over words that another tab never saved, and put back by a tab loaded after the page was left, sends nothing`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "Temporary.");
      heard();
      second.show(key);
      first.store.remove(key);
      heard();
      expect(second.line(key)?.guess?.text).toBe("Temporary.");
      second.type(key, "");
      second.close();
      const loaded = tab();
      loaded.read();
      await tick(RETRIES_MS);
      expect(server.sent.map(({ words }) => words)).toEqual([]);
      expect(server.rows.get(SAVED)?.text).toBe(OLD);
    }, kind));
}

test(`the field of a saved check emptied over words that another tab never saved, with a changed "Fails when", and put back by a tab loaded after the page was left, sends the "Fails when" only`, () =>
  onIssue(async (server, tab) => {
    const [first, second] = [tab(), tab()];
    const key = openSaved(first);
    first.type(key, "Temporary.");
    heard();
    second.show(key);
    first.store.remove(key);
    heard();
    second.type(key, "");
    second.store.setNegative(key, "N1");
    second.close();
    const loaded = tab();
    loaded.read();
    await tick(RETRIES_MS);
    loaded.read();
    await tick(RETRIES_MS);
    expect(server.rows.get(SAVED)).toMatchObject({ negative: "N1", text: OLD });
  }, "check"));

test(`a saved check whose main field a tab that crashed had emptied, with a changed "Fails when", is put back by the next tab once it finds that tab gone, and the "Fails when" is saved`, () =>
  onIssue(async (server, tab) => {
    const first = tab();
    const key = openSaved(first);
    first.type(key, "");
    first.store.setNegative(key, "N1");
    crash(first);
    const loaded = tab();
    loaded.read();
    await tick(WATCHING_MS + 3_000);
    loaded.read();
    await tick(RETRIES_MS);
    expect(server.sent).toHaveLength(1);
    expect(server.rows.get(SAVED)).toMatchObject({ negative: "N1", text: OLD });
  }, "check"));

test("the end of a pause in a tab that did not hear sends nothing of what a second tab still types in the same saved post, also when the words are the same", () =>
  onIssue(async (server, tab) => {
    const [first, second] = [tab(), tab()];
    const key = openSaved(first);
    first.type(key, "One");
    heard();
    await tick(POST_PAUSE_MS - 2_000);
    second.type(key, "One t");
    second.type(key, "One");
    await tick(POST_PAUSE_MS - 500);
    expect(server.sent.map(({ words }) => words)).toEqual([]);
    second.write(key, "One two.");
    heard();
    await tick(RETRIES_MS);
    expect(server.sent.map(({ words }) => words)).toEqual(["One two."]);
  }, "post"));

test("words of a saved post that a tab of the earlier build kept with the time of their last letter only are sent by no tab of this build, which cannot tell whether that tab is still open, and stay in the row until it is left", () =>
  onIssue(async (server, tab) => {
    const row = server.tree().rows.get(storedRowId({ id: SAVED, kind: "comment" }));
    const line = row === undefined ? undefined : rowLine(row);
    const typedAt = Date.now();
    window.localStorage.setItem(
      keptLinesEntry("alice", KEY),
      JSON.stringify([{ ...line, text: "Half", typedAt }])
    );
    const loaded = tab();
    await resting(5 * 60_000, [loaded]);
    expect(server.sent.map(({ words }) => words)).toEqual([]);
    expect(loaded.line(line?.key ?? "")?.text).toBe("Half");
    loaded.leave(line?.key ?? "");
    await resting(RETRIES_MS, [loaded]);
    expect(server.rows.get(SAVED)?.text).toBe("Half");
  }, "post"));

async function passHearing(ms: number, tabs: readonly Tab[]): Promise<void> {
  for (let left = ms; left > 0; left -= 500) {
    await tick(500);
    for (const each of tabs) each.hear();
  }
}

const storedKeys = ({ landed }: { readonly landed: readonly { key: string; text: string }[] }) =>
  landed.filter(({ text }) => text === "Begun. More.").map(({ key }) => key);

for (const watching of [1, 3]) {
  test(`the last words that a second, hidden tab typed in a new post, while the slow answer to the first tab's save was out, are sent by that tab only and stored once, under one key, with ${watching === 1 ? "one tab" : "three tabs"} watching`, () =>
    onIssue((server, tab) =>
      onLaggingStorage(async () => {
        const [first, typist] = [tab(), tab()];
        hide(typist);
        const key = beginNew(first, "post");
        server.state.network = "hold";
        first.write(key, "Begun.");
        const others = Array.from({ length: watching - 1 }, () => tab());
        const all = [first, typist, ...others];
        await passHearing(500, all);
        typist.type(key, "Begun. More.");
        await passHearing(10_000, all);
        server.state.network = "up";
        for (const each of [...server.held]) each.land();
        await passHearing(500, all);
        for (const each of all) each.read();
        await passHearing(3 * 60_000, all);
        expect(storedKeys(server)).toHaveLength(1);
        expect(
          server.sent.filter(({ words }) => words === "Begun. More.").map(({ by }) => by)
        ).toEqual([typist.name]);
        expect([...server.rows.values()].map(({ text }) => text)).toEqual(["Begun. More."]);
      })
    ));
}

test("the last words of a new post whose typing tab crashed are stored once, under one key, by three watching tabs that wake in the same moment", async () => {
  const sameMoment = spyOn(Math, "random").mockReturnValue(0.5);
  try {
    await onIssue((server, tab) =>
      onLaggingStorage(async () => {
        const [first, typist] = [tab(), tab()];
        const key = beginNew(first, "post");
        server.state.network = "hold";
        first.write(key, "Begun.");
        const others = [tab(), tab()];
        const all = [first, typist, ...others];
        await passHearing(500, all);
        typist.type(key, "Begun. More.");
        await passHearing(500, all);
        crash(typist);
        server.state.network = "up";
        for (const each of [...server.held]) each.land();
        for (const each of [first, ...others]) each.read();
        await passHearing(3 * 60_000, [first, ...others]);
        expect(storedKeys(server)).toHaveLength(1);
        expect([...server.rows.values()].map(({ text }) => text)).toEqual(["Begun. More."]);
      })
    );
  } finally {
    sameMoment.mockRestore();
  }
});

for (const kind of ["post", "question"] as const) {
  for (const watching of [2, 3]) {
    for (const order of ["still typing", "left"] as const) {
      test(`the last words of a new ${kind} that the person typed on in a tab loaded after its save was sent, and ${order === "left" ? "left" : "still types"}, are stored as one edit when the answers of all tabs come together, a question's only once its row is left, with ${watching} tabs watching`, () =>
        onIssue((server, tab) =>
          onLaggingStorage(async () => {
            const first = tab();
            const key = beginNew(first, kind);
            server.state.network = "hold";
            first.write(key, "Begun.");
            const watchers = [first, ...Array.from({ length: watching - 1 }, () => tab())];
            const typist = tab();
            const all = [...watchers, typist];
            await passHearing(500, all);
            expect(server.held).toHaveLength(all.length);
            if (order === "left") typist.write(key, "Begun. More.");
            else typist.type(key, "Begun. More.");
            await passHearing(1_500, all);
            server.state.network = "up";
            for (const each of [...server.held]) each.land();
            await passHearing(500, all);
            for (const each of all) each.read();
            await passHearing(3 * 60_000, all);
            if (order === "still typing") {
              expect(storedKeys(server)).toHaveLength(kind === "post" ? 1 : 0);
              typist.leave(key);
              await passHearing(60_000, all);
            }
            expect(storedKeys(server)).toHaveLength(1);
            expect([...server.rows.values()].map(({ text }) => text)).toEqual(["Begun. More."]);
          })
        ));
    }
  }
}

for (const kind of KINDS) {
  for (const going of [
    "closed",
    "left for another page of Dispatch",
    "ended without a word to the other tabs",
  ] as const) {
    test(`half an edit of a saved ${kind} in a tab that was ${going} while no tab had a save out is saved by the other open tab`, () =>
      onIssue(async (server, tab) => {
        const first = tab();
        const second = tab();
        const key = openSaved(second);
        second.type(key, "Half");
        first.hear();
        if (going === "closed") window.dispatchEvent(new Event("pagehide"));
        if (going === "left for another page of Dispatch") second.close();
        else crash(second);
        first.hear();
        await tick(WATCHING_MS + 1_000);
        expect(server.sent.map(({ by, words }) => [by, words])).toEqual([[first.name, "Half"]]);
        expect(server.rows.get(SAVED)?.text).toBe("Half");
      }, kind));
  }
}

test("words that a tab of an older release, which marks no typing, changes in a saved post are not sent by a new tab at the answer to its own save, nor later", () =>
  onIssue(async (server, tab) => {
    const first = tab();
    const key = openSaved(first);
    server.state.network = "hold";
    first.write(key, "First.");
    const entry = keptLinesEntry("alice", KEY);
    const kept = JSON.parse(window.localStorage.getItem(entry) ?? "[]") as Line[];
    const older = kept.map((line) => (line.key === key ? { ...line, text: "First and ha" } : line));
    window.localStorage.setItem(entry, JSON.stringify(older));
    heard();
    server.state.network = "up";
    server.held[0]?.land();
    await tick(5);
    await resting(5 * 60_000, [first]);
    expect(server.sent.map(({ words }) => words)).toEqual(["First."]);
    expect(first.line(key)?.text).toBe("First and ha");
  }, "post"));

for (const row of ["still open", "left"] as const) {
  test(`words typed in a saved post after another tab put the row away are saved by that other tab when the page of the first is left before it read the tree again, with the row ${row}`, () =>
    onIssue(async (server, tab) => {
      const [first, second] = [tab(), tab()];
      const key = openSaved(first);
      first.type(key, "First.");
      heard();
      second.write(key, "First.");
      await tick(5);
      heard();
      expect(first.line(key)?.guess).toBeDefined();
      first.type(key, "First. More.");
      if (row === "left") first.leave(key);
      heard();
      first.close();
      heard();
      await tick(WATCHING_MS);
      second.read();
      await tick(WATCHING_MS);
      expect(server.rows.get(SAVED)?.text).toBe("First. More.");
    }, "post"));
}

test("words that a tab left in a saved question while its save is slow are sent again by a watching tab, once its margin is over, under the key of the first, and stored once", () =>
  onIssue(
    (server, tab) =>
      onLaggingStorage(async () => {
        const [first, second] = [tab(), tab()];
        const key = openSaved(second);
        await passHearing(500, [first, second]);
        server.state.network = "hold";
        second.write(key, "Second.");
        await passHearing(WATCHING_MS + 500, [first, second]);
        const sent = server.sent.filter(({ words }) => words === "Second.");
        expect(sent.map(({ by }) => by)).toEqual([second.name, first.name]);
        expect(new Set(sent.map(({ key }) => key)).size).toBe(1);
        server.state.network = "up";
        for (const each of [...server.held]) each.land();
        await passHearing(500, [first, second]);
        expect(server.landed.filter(({ text }) => text === "Second.")).toHaveLength(1);
      }),
    "question"
  ));
