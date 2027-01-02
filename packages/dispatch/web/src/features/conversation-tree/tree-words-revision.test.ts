import { afterEach, expect, test } from "bun:test";

import { tick } from "../../__tests__/fake-clock";
import { keptLinesEntry } from "./kept-lines";
import { KEY } from "./tree-fixtures";
import { resetTreeLineStores } from "./tree-line-store";
import { editRequest, type LineKind, noteOf, rowLine, storedRowId } from "./tree-lines";
import {
  beginNew,
  KINDS,
  OLD,
  onIssue,
  onLaggingStorage,
  openSaved,
  SAVED,
  type SentBody,
  type Server,
  STORED,
  settleAll,
  shownIn,
  storedText,
} from "./tree-tab-fixtures";
import { TREE_WORDS } from "./tree-words";

const OLDER = "Older words.";
const NEWER = "Newer words.";
const OTHER = "Another writer's words.";
const MINE = "The person's words.";

const WORDED: readonly LineKind[] = ["post", "question"];

afterEach(() => {
  resetTreeLineStores();
  window.localStorage.clear();
});

function savedRow(server: Server) {
  const row = server.rows.get(SAVED);
  if (row === undefined) throw new Error("the server holds the saved row");
  return row;
}

const bodyOf = (server: Server, at: number) => server.sent[at]?.request.body as SentBody;

const revisionOf = (server: Server, at: number) => {
  const body = bodyOf(server, at);
  return body.words_revision ?? body.ops?.[0]?.revision;
};

for (const kind of KINDS) {
  test(`newer words that another writer stored in a saved ${kind} after the tab read it stay when the person's edit reaches the server; the person's words stay in the row with the note, and nothing is sent again`, () =>
    onIssue(async (server, tab) => {
      const only = tab();
      const key = openSaved(only);
      const row = savedRow(server);
      Object.assign(row, { revision: row.revision + 1, text: OTHER });
      only.write(key, MINE);
      await settleAll(server, [only]);
      expect(storedText(server)).toEqual([OTHER]);
      expect(shownIn([only], key)).toEqual([{ failed: TREE_WORDS.notes.textChanged, text: MINE }]);
      const sends = server.sent.length;
      await settleAll(server, [only]);
      expect(server.sent).toHaveLength(sends);
    }, kind));

  test(`newer words that a person writes in a saved ${kind} in a tab that has not heard of another tab's hanging save stay when that save arrives 4 s later, and no tab shows a note`, () =>
    onIssue(
      (server, tab) =>
        onLaggingStorage(async () => {
          const slow = tab();
          const next = tab();
          const key = openSaved(slow);
          openSaved(next);
          server.state.network = "hold";
          slow.write(key, OLDER);
          const late = server.held.shift();
          expect(late).toBeDefined();
          server.state.network = "up";
          await tick(1_500);
          next.write(key, NEWER);
          await tick(4_000);
          expect(storedText(server)).toEqual([NEWER]);
          slow.hear();
          const bySlow = () => server.sent.filter(({ by }) => by === slow.name).length;
          const sends = bySlow();
          late?.land();
          await tick(5);
          expect(shownIn([slow], key)[0]?.failed).toBeUndefined();
          await settleAll(server, [slow, next]);
          expect(storedText(server)).toEqual([NEWER]);
          expect(shownIn([slow, next], key)).toEqual([
            { failed: undefined, text: NEWER },
            { failed: undefined, text: NEWER },
          ]);
          expect(bySlow()).toBe(sends);
        }),
      kind
    ));

  test(`an edit of a saved ${kind} refused only because the number of its words rose without a change of words is sent again once at the new number and stored, with no note`, () =>
    onIssue(async (server, tab) => {
      const only = tab();
      const key = openSaved(only);
      const row = savedRow(server);
      row.revision += 1;
      only.write(key, MINE);
      await settleAll(server, [only]);
      expect(storedText(server)).toEqual([MINE]);
      expect(shownIn([only], key)).toEqual([{ failed: undefined, text: MINE }]);
      expect(server.sent.map((_, at) => revisionOf(server, at))).toEqual(["1", "2"]);
    }, kind));

  test(`an edit of a saved ${kind} whose number rises again before its second try keeps the person's words with the note and is not sent a third time`, () =>
    onIssue(async (server, tab) => {
      const only = tab();
      const key = openSaved(only);
      const row = savedRow(server);
      row.revision += 1;
      server.state.watch = () => {
        row.revision += 1;
      };
      only.write(key, MINE);
      await settleAll(server, [only]);
      expect(storedText(server)).toEqual([OLD]);
      expect(shownIn([only], key)).toEqual([{ failed: TREE_WORDS.notes.textChanged, text: MINE }]);
      expect(server.sent).toHaveLength(2);
    }, kind));
}

for (const kind of WORDED) {
  test(`an edit of a saved ${kind} read from a server that gives no words revision names none and is stored`, () =>
    onIssue(async (server, tab) => {
      server.state.words = false;
      const only = tab();
      const key = openSaved(only);
      only.write(key, MINE);
      await settleAll(server, [only]);
      expect(storedText(server)).toEqual([MINE]);
      expect(Object.keys(bodyOf(server, 0))).toEqual([kind === "post" ? "body" : "question"]);
    }, kind));

  test(`an edit of a saved ${kind} kept from an earlier build, which names no revision and whose key tells no age, is not sent over other words, also when the server gives no words revision: its words stay with the note`, () =>
    onIssue(async (server, tab) => {
      server.state.words = false;
      const stored = { id: SAVED, kind: STORED[kind] } as const;
      const row = server.tree().rows.get(storedRowId(stored));
      const line = row === undefined ? undefined : rowLine(row);
      const request = editRequest(stored, MINE);
      if (line === undefined || request === undefined) throw new Error("the saved row is drawn");
      const before = "Words from before the row changed.";
      const edit = { key: "edit-from-before", over: [{ text: before }], request, text: MINE };
      const kept = [{ ...line, edit, savedText: before, text: MINE }];
      window.localStorage.setItem(keptLinesEntry("alice", KEY), JSON.stringify(kept));
      const only = tab();
      only.read();
      await settleAll(server, [only]);
      expect(server.sent).toHaveLength(0);
      expect(storedText(server)).toEqual([OLD]);
      const shown = only.line(line.key);
      expect(shown === undefined ? undefined : [shown.text, noteOf(shown)]).toEqual([
        MINE,
        TREE_WORDS.notes.changeMaybeSaved,
      ]);
    }, kind));

  test(`a second edit of a saved ${kind} names the number of its words that the answer to the first gave, before any read`, () =>
    onIssue(async (server, tab) => {
      const only = tab();
      const key = openSaved(only);
      only.write(key, OLDER);
      await tick(5);
      only.write(key, NEWER);
      await tick(5);
      expect(server.sent.map((_, at) => revisionOf(server, at))).toEqual(["1", "2"]);
      expect(storedText(server)).toEqual([NEWER]);
    }, kind));

  for (const read of ["the words it was made over", "other words"] as const) {
    test(`an edit of a new ${kind}, whose revision no answer gave and no read has shown, waits for the next read; when that read shows ${read}, ${read === "other words" ? "nothing is sent and the row keeps the person's words with the note" : "the edit goes out at the revision of that read and is stored"}`, () =>
      onIssue(async (server, tab) => {
        const only = tab();
        const key = beginNew(only, kind);
        only.write(key, OLDER);
        await tick(5);
        only.write(key, MINE);
        await tick(5);
        expect(server.sent).toHaveLength(1);
        expect(only.line(key)).toMatchObject({ failed: TREE_WORDS.notes.unsaved, text: MINE });
        const made = [...server.rows.values()][0];
        if (made === undefined) throw new Error("the server holds the new row");
        if (read === "other words")
          Object.assign(made, { revision: made.revision + 1, text: OTHER });
        only.read();
        await tick(5);
        if (read === "other words") {
          expect(server.sent).toHaveLength(1);
          expect(storedText(server)).toEqual([OTHER]);
          expect(only.line(key)).toMatchObject({
            failed: TREE_WORDS.notes.textChanged,
            text: MINE,
          });
        } else {
          expect(server.sent.map((_, at) => revisionOf(server, at))).toEqual([undefined, "1"]);
          expect(storedText(server)).toEqual([MINE]);
          expect(only.line(key)?.failed).toBeUndefined();
        }
      }));
  }

  test(`an edit of a new ${kind} whose row no read shows asks for one read, not one more at each read, and keeps the person's words with the note`, () =>
    onIssue(async (server, tab) => {
      const only = tab();
      const key = beginNew(only, kind);
      only.write(key, OLDER);
      await tick(5);
      server.rows.clear();
      only.write(key, MINE);
      await tick(5);
      const asked = only.asked.reads;
      for (let each = 0; each < 3; each += 1) {
        only.read();
        await tick(5);
      }
      expect(only.asked.reads).toBe(asked);
      expect(server.sent).toHaveLength(1);
      expect(only.line(key)).toMatchObject({ failed: TREE_WORDS.notes.unsaved, text: MINE });
    }));
}
