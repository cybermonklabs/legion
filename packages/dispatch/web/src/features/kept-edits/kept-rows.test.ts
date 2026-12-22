/**
 * The groups the panel and the Inbox's list draw of a document's kept rows (`kept-rows.ts`), for
 * the rows a refusal kept because creation of the document's first list was held: each keeps
 * what held it, so it is drawn under the words of that hold, never with the rows that no longer
 * fit the document, after a reload as before it.
 */

import { afterEach, expect, test } from "bun:test";
import type { CreationHoldShown } from "@legion/contracts/dispatch-api-limits";
import {
  discardPendingEdits,
  type KeptRow,
  listKeptDocuments,
  newFormKey,
  openPendingEdits,
} from "@legion/proof-editor/pending-store";
import { serverWith, typeInto, Y } from "@legion/proof-editor/testing";

import { heldEditWords } from "../doc/creation-hold-words";
import { KEPT_HEADINGS, keptGroups } from "./kept-rows";

type Held = Extract<CreationHoldShown, { readonly state: "held" }>;

const ROLL: Held = { daemons: [], hidden: false, roll: true, state: "held" };
const DAEMON: Held = {
  daemons: [{ cause: "none", project: "legion" }],
  hidden: false,
  roll: false,
  state: "held",
};
const LIVE = { deleteCount: 0, kind: "live" } as const;

/** A kept row of client `clientId` at `seq`, parked, naming `held` where it is given. */
function keptRow(clientId: number, seq: number, held?: CreationHoldShown): KeptRow {
  return {
    at: seq,
    clientId,
    deletes: 0,
    document: undefined,
    key: newFormKey("kept-rows-test", clientId, seq),
    login: "alice",
    parked: true,
    seq,
    update: Uint8Array.of(0, 0),
    ...(held === undefined ? {} : { held }),
  };
}

test("a row a hold refusal kept is drawn under the words of what held it, never with the rows that no longer fit", () => {
  const groups = keptGroups(
    [keptRow(1, 1, ROLL), keptRow(1, 2), keptRow(2, 1, DAEMON), keptRow(1, 3, ROLL)],
    LIVE,
    false
  );
  expect(groups.map(({ heading, reason, rows }) => [reason, heading, rows.length])).toEqual([
    ["parked", KEPT_HEADINGS.parked, 1],
    ["held", heldEditWords(ROLL), 2],
    ["held", heldEditWords(DAEMON), 1],
  ]);
  // A gone document's rows are its own, whatever held them.
  expect(
    keptGroups([keptRow(1, 1, ROLL)], { kind: "removed" }, false).map((group) => group.heading)
  ).toEqual([KEPT_HEADINGS.removed]);
});

const written: string[] = [];
afterEach(async () => {
  const { documents } = await listKeptDocuments("alice");
  await discardPendingEdits(
    documents
      .filter((document) => written.includes(document.artifactId))
      .flatMap((document) => document.rows.map((row) => row.key))
  );
  written.splice(0);
});

// The Inbox lists a document while its kept rows draw a group (`useKeptDocuments`). A row a hold
// refusal parked keeps its hold in the browser's store, so a page loaded later lists the document
// and draws the row under the hold's words.
test("the Inbox lists a document whose only kept rows a hold refusal kept, with the hold's words after a reload", async () => {
  const artifactId = `kept-rows-held-${Math.random().toString(36).slice(2)}`;
  written.push(artifactId);
  const browser = new Y.Doc();
  browser.clientID = 4101;
  Y.applyUpdate(browser, Y.encodeStateAsUpdate(serverWith("shared", 100)));
  let update: Uint8Array | undefined;
  browser.on("update", (emitted: Uint8Array) => {
    update = emitted;
  });
  typeInto(browser, " a list");
  const store = await openPendingEdits(artifactId, 4101, 0, {
    document: undefined,
    login: "alice",
  });
  if (store === undefined || update === undefined) {
    throw new Error("fake-indexeddb refused to open, or the edit emitted no update");
  }
  try {
    const { seq, written: stored } = store.record(update);
    await stored;
    await store.replace({
      add: [],
      park: [{ held: DAEMON, key: newFormKey(artifactId, 4101, seq) }],
    });
  } finally {
    store.close();
  }

  const listed = (await listKeptDocuments("alice")).documents.find(
    (document) => document.artifactId === artifactId
  );
  const groups = keptGroups(listed?.rows ?? [], LIVE, false);
  expect(groups.map((group) => [group.reason, group.heading])).toEqual([
    ["held", heldEditWords(DAEMON)],
  ]);
});
