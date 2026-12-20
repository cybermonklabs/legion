import { expect, test } from "bun:test";
import { Y } from "@legion/proof-editor/sync-wire";

import { ISSUE_PATH } from "../../web/src/app-route-paths";
import { DELIBERATE_DELETE_MARK } from "../../web/src/lib/timing-contract";
import type { RumForward } from "../round-robin-proxy";
import { type ReportRun, reportRuns } from "../witness/cases";
import {
  type ActionsWanted,
  actionFailures,
  caseText,
  clientsOf,
  covers,
  deletesItem,
  type FlushRead,
  flushFailures,
  insertedElements,
  insertedTexts,
  pageBatches,
  type RumRead,
  structRanges,
} from "../witness/report-evidence";

const build = "/assets/index-tested.js";
const wanted: ActionsWanted = {
  build,
  clients: [],
  count: 1,
  fields: { case: "fresh-character" },
  forbidden: ["azb", "deleted-block-id"],
  login: "bob",
};
const action: RumRead = {
  action: { target: { name: DELIBERATE_DELETE_MARK }, type: "custom" },
  context: { web_build: build, case: "fresh-character" },
  date: 123,
  type: "action",
  usr: { id: "bob" },
  view: { name: ISSUE_PATH },
};
const contextOnly = [expect.stringContaining("holds the context")];

function runNamed(name: string): ReportRun {
  const run = reportRuns.find((each) => each.name === name);
  if (run === undefined) throw new Error(`no report run ${name}`);
  return run;
}

/** The deliberate-delete action the receiver kept in the end-of-text row of a witness Job, whole. */
const captured = {
  _dd: {
    configuration: {
      profiling_sample_rate: 0,
      session_replay_sample_rate: 0,
      session_sample_rate: 100,
      trace_sample_rate: 100,
    },
    drift: -1,
    format_version: 2,
    sdk_name: "rum-slim",
  },
  action: {
    frustration: { type: [] },
    id: "2455adc0-7bfe-48fa-ac65-52274bfbc607",
    target: { name: "dispatch.editor.deliberate-delete" },
    type: "custom",
  },
  application: { id: "27193656-bf5f-4945-aea9-8e25addddefe" },
  connectivity: { effective_type: "4g", status: "connected" },
  context: { case: "fresh-character", web_build: "/assets/index-WBDjetZW.js" },
  date: 1797578865881,
  ddtags:
    "sdk_version:7.19.0,env:rolling-release-e2e,service:27193656-bf5f-4945-aea9-8e25addddefe,version:/assets/index-wbdjetzw.js",
  display: { viewport: { height: 720, width: 1280 } },
  service: "27193656-bf5f-4945-aea9-8e25addddefe",
  session: { id: "8bc292d4-959c-45e7-9d40-5867091a1b4c", type: "user" },
  source: "browser",
  tab: { id: "c08fd607-6744-4f22-9fca-dec72d458aba" },
  type: "action",
  usr: { id: "bob" },
  version: "/assets/index-wbdjetzw.js",
  view: {
    id: "637d332f-6db7-41b7-a5af-29439e52db6f",
    in_foreground: true,
    name: "/issues/:key/*",
    referrer: "",
    url: "http://127.0.0.1:27514/issues/WIT-1/spec",
  },
};
/** What that row read of its run: the azb item's block id and the Yjs clients its frames named. */
const capturedBlockId = "643ee180-131d-4e74-b841-976a71185455";
const capturedClients = [318005627, 1196649490];
/** What the row wants of `captured`, with `fields` and the case of `run` in place of its own. */
function capturedWanted(run: ReportRun, fields: ActionsWanted["fields"]): ActionsWanted {
  const tree = { attrs: { blockId: capturedBlockId }, type: "list_item" };
  return {
    build: captured.context.web_build,
    clients: capturedClients,
    count: 1,
    fields,
    forbidden: caseText(run.case, [tree]),
    login: "bob",
  };
}

test("report evidence holds the context beside web_build to exactly the named fields, in any order, and web_build to the page's build", () => {
  expect(actionFailures([action], wanted)).toEqual([]);
  const extra = { ...action, context: { web_build: build, case: "fresh-character", extra: "x" } };
  expect(actionFailures([extra], wanted)).toEqual(contextOnly);
  const otherBuild = { ...action, context: { case: "fresh-character", web_build: "wrong" } };
  expect(actionFailures([otherBuild], wanted)).toEqual([
    expect.stringContaining("names the build wrong"),
  ]);
  const noBuild = { ...action, context: { case: "fresh-character" } };
  expect(actionFailures([noBuild], wanted)).toEqual([
    expect.stringContaining("names the build undefined"),
  ]);
  expect(actionFailures([{ ...action, context: undefined }], wanted)).toEqual([
    expect.stringContaining("holds no context"),
  ]);
  const leakedUser = { ...action, usr: { id: "deleted-block-id" } };
  expect(actionFailures([leakedUser], wanted)).toEqual([
    expect.stringContaining("names the user"),
    expect.stringContaining("holds the document's deleted-block-id"),
  ]);
});

test("report evidence counts only deliberate-delete actions, and rejects missing, repeated and off-consent actions", () => {
  const none = [expect.stringContaining("0 dispatch.editor")];
  const one = [expect.stringContaining("1 dispatch.editor")];
  const two = [expect.stringContaining("2 dispatch.editor")];
  expect(actionFailures([], wanted)).toEqual(none);
  expect(actionFailures([action, action], wanted)).toEqual(two);
  expect(actionFailures([action], { ...wanted, count: 0 })).toEqual(one);
  const others: RumRead[] = [
    { type: "view" },
    { action: { target: { name: "click" } }, type: "action" },
  ];
  expect(actionFailures([action, ...others], wanted)).toEqual([]);
  const click = { ...action, action: { ...action.action, type: "click" } };
  expect(actionFailures([click], wanted)).toEqual([expect.stringContaining("not a custom one")]);
});

test("fallback evidence requires the case and the whole element and target lengths beside web_build, not a delete's fields or an extra field", () => {
  const fields = { case: "alignment-fallback", element_length: 1_000, target_length: 2_001 };
  const fallback = { ...wanted, fields };
  const context = { ...fields, web_build: build };
  expect(actionFailures([{ ...action, context }], fallback)).toEqual([]);
  expect(actionFailures([action], fallback)).toEqual(contextOnly);
  const shorter = { ...action, context: { ...context, target_length: 1_000 } };
  expect(actionFailures([shorter], fallback)).toEqual(contextOnly);
  const extra = { ...action, context: { ...context, item: "one" } };
  expect(actionFailures([extra], fallback)).toEqual(contextOnly);
});

test("the case text no event may hold is every word, deleted character and typed text of the case, and its block ids, whatever their length", () => {
  const tree = { attrs: { blockId: "item-id" }, content: [{ type: "paragraph" }], type: "doc" };
  expect(caseText(runNamed("fresh-character-at-end").case, [tree, null])).toEqual(
    expect.arrayContaining(["item-id", "Intro", "RFIRST", "azb", "az", "b"])
  );
  expect(caseText(runNamed("no-report-fresh-inside").case, [tree, null])).toEqual(
    expect.arrayContaining(["item-id", "Intro", "RFIRST", "azb", "ab", "z"])
  );
  expect(caseText(runNamed("paste-row").case, [])).toEqual(
    expect.arrayContaining(["H1", "H2", "A1", "A2", "B1", "B2"])
  );
  expect(caseText(runNamed("alignment-fallback").case, [])).toEqual(
    expect.arrayContaining(["K", "a".repeat(999), "q".repeat(1_002)])
  );
  expect(caseText(runNamed("paste-list-item").case, [])).not.toContain("");
});

test("the no-content check passes on the end row's captured action and fails on a context holding the deleted b, or another short word of the case", () => {
  const end = capturedWanted(runNamed("fresh-character-at-end"), { case: "fresh-character" });
  expect(actionFailures([captured], end)).toEqual([]);
  for (const word of ["b", "az", "azb"]) {
    const leaked = { ...captured, context: { ...captured.context, text: word } };
    expect(actionFailures([leaked], end)).toEqual([
      ...contextOnly,
      `the action of ${captured.date} holds the document's ${word}`,
    ]);
  }
  const sentence = { ...captured, context: { ...captured.context, text: "deleted b" } };
  expect(actionFailures([sentence], end)).toContain(
    `the action of ${captured.date} holds the document's b`
  );
});

test("the no-content check holds the table's two-character words and the fallback's typed K, and finds none inside the event's own ids and names", () => {
  const table = capturedWanted(runNamed("paste-row"), { case: "paste" });
  const paste = { ...captured, context: { case: "paste", web_build: table.build } };
  expect(actionFailures([paste], table)).toEqual([]);
  const cell = { ...paste, context: { ...paste.context, cell: "B1" } };
  expect(actionFailures([cell], table)).toContain(
    `the action of ${captured.date} holds the document's B1`
  );
  const glued = { ...paste, context: { ...paste.context, id: "xB1y" } };
  expect(actionFailures([glued], table)).toEqual(contextOnly);

  const fields = { case: "alignment-fallback", element_length: 1_000, target_length: 2_001 };
  const fallback = capturedWanted(runNamed("alignment-fallback"), fields);
  const reported = { ...captured, context: { ...fields, web_build: fallback.build } };
  expect(actionFailures([reported], fallback)).toEqual([]);
  const typed = { ...reported, context: { ...reported.context, text: "K" } };
  expect(actionFailures([typed], fallback)).toContain(
    `the action of ${captured.date} holds the document's K`
  );
  const element = { ...reported, context: { ...reported.context, text: `K${"a".repeat(999)}` } };
  expect(actionFailures([element], fallback)).toContain(
    `the action of ${captured.date} holds the document's ${"a".repeat(999)}`
  );
});

test("the item-id check fails on an event holding a room client as client:clock, as {client, clock} or alone, and not on a number that only holds its digits", () => {
  const end = capturedWanted(runNamed("fresh-character-at-end"), { case: "fresh-character" });
  const [client] = capturedClients;
  for (const item of [`${client}:13`, { client, clock: 13 }, client]) {
    const leaked = { ...captured, context: { ...captured.context, item } };
    expect(actionFailures([leaked], end)).toEqual([
      ...contextOnly,
      `the action of ${captured.date} holds the Yjs client ${client} of the room's items`,
    ]);
  }
  const digits = {
    ...captured,
    context: { ...captured.context, count: Number(`1${client}`) },
  };
  expect(actionFailures([digits], end)).toEqual(contextOnly);
});

test("the room's clients are the client of every struct and every delete of the frames' updates", () => {
  const typist = new Y.Doc({ gc: false });
  const deleter = new Y.Doc({ gc: false });
  try {
    typist.getText("t").insert(0, "azb");
    const insert = Y.encodeStateAsUpdate(typist);
    Y.applyUpdate(deleter, insert);
    const before = Y.encodeStateVector(deleter);
    deleter.getText("t").delete(1, 1);
    const deletion = Y.encodeStateAsUpdate(deleter, before);
    expect(clientsOf([deletion])).toEqual([typist.clientID]);
    deleter.getText("t").insert(0, "K");
    const written = Y.encodeStateAsUpdate(deleter, before);
    expect(clientsOf([insert, written])).toEqual(
      [typist.clientID, deleter.clientID].sort((a, b) => a - b)
    );
    expect(clientsOf([])).toEqual([]);
  } finally {
    typist.destroy();
    deleter.destroy();
  }
});

test("a page flushed once the run reloaded it after the other writer's step, its tracked SDK posted a batch before that reload, and its reloaded SDK one Dispatch forwarded", () => {
  const flushed: FlushRead = {
    batches: [{ answer: 204, at: 5 }, { at: 19 }, { answer: 204, at: 21 }],
    delivered: 10,
    reloads: [1, 20],
    tracked: true,
    writer: "A",
  };
  expect(flushFailures(flushed)).toEqual([]);
  expect(flushFailures({ ...flushed, reloads: [1] })).toEqual([
    "the run did not reload page A after it took the other writer's step",
  ]);
  expect(flushFailures({ ...flushed, delivered: undefined })).toEqual([
    "page A never took the other writer's step",
  ]);
  const unsent = {
    ...flushed,
    batches: [
      { answer: 204, at: 5 },
      { answer: 204, at: 21 },
    ],
  };
  expect(flushFailures(unsent)).toEqual([
    "page A's SDK posted no batch from the other writer's step to the page's reload",
  ]);
  expect(flushFailures({ ...unsent, tracked: false })).toEqual([]);
  for (const after of [{ at: 21 }, { answer: 500, at: 21 }, { answer: 204, at: 15 }]) {
    expect(flushFailures({ ...flushed, batches: [{ at: 19 }, after] })).toEqual([
      "page A's SDK posted no batch Dispatch forwarded after its reload",
    ]);
  }
});

test("a tracked page whose only batch from the step to its reload is one the proxy forwarded with the page's own session flushed, and not with another page's session or with no such batch", () => {
  const exit: RumForward = { at: 19, sessions: ["session-b"] };
  const read = (forwards: readonly RumForward[]): FlushRead => ({
    batches: pageBatches(
      [
        { answer: 204, at: 5 },
        { answer: 204, at: 21 },
      ],
      "session-b",
      forwards
    ),
    delivered: 10,
    reloads: [1, 20],
    tracked: true,
    writer: "B",
  });
  expect(flushFailures(read([exit]))).toEqual([]);
  const unflushed = [
    "page B's SDK posted no batch from the other writer's step to the page's reload",
  ];
  expect({
    anotherPage: flushFailures(read([{ ...exit, sessions: ["session-a"] }])),
    noExitBatch: flushFailures(read([])),
  }).toEqual({ anotherPage: unflushed, noExitBatch: unflushed });
});

test("wire evidence reads a pasted element's fresh Yjs identity, kept logical id and later deletion", () => {
  const doc = new Y.Doc({ gc: false });
  try {
    const fragment = doc.getXmlFragment("prosemirror");
    const original = new Y.XmlElement("list_item");
    fragment.insert(0, [original]);
    original.setAttribute("blockId", "logical-item");
    const originalId = original._item?.id;
    if (originalId === undefined) throw new Error("the original element has no Yjs id");
    fragment.delete(0, 1);
    const before = Y.encodeStateVector(doc);
    const paste = new Y.XmlElement("list_item");
    fragment.insert(0, [paste]);
    paste.setAttribute("blockId", "logical-item");
    const pasteId = paste._item?.id;
    if (pasteId === undefined) throw new Error("the paste has no Yjs id");
    const pasted = Y.encodeStateAsUpdate(doc, before);
    const element = { blockId: "logical-item", client: pasteId.client, clock: pasteId.clock };
    expect(insertedElements(pasted)).toEqual([{ ...element, nodeName: "list_item" }]);
    expect(pasteId.clock).not.toBe(originalId.clock);
    expect(covers(structRanges(pasted), pasteId)).toBe(true);
    expect(covers(structRanges(pasted), originalId)).toBe(false);
    expect(deletesItem(pasted, pasteId)).toBe(false);
    const beforeDelete = Y.encodeStateVector(doc);
    fragment.delete(0, 1);
    const deletion = Y.encodeStateAsUpdate(doc, beforeDelete);
    const elsewhere = { client: pasteId.client + 1, clock: pasteId.clock };
    expect(insertedElements(deletion)).toEqual([]);
    expect(deletesItem(deletion, pasteId)).toBe(true);
    expect(deletesItem(deletion, elsewhere)).toBe(false);
  } finally {
    doc.destroy();
  }
});

test("wire evidence distinguishes a merged catch-up holding copy and fresh z from their separate frames", () => {
  const doc = new Y.Doc({ gc: false });
  try {
    const fragment = doc.getXmlFragment("prosemirror");
    const item = new Y.XmlElement("list_item");
    const text = new Y.XmlText();
    const frames: Uint8Array[] = [];
    doc.on("update", (update: Uint8Array) => {
      frames.push(update);
    });
    doc.transact(() => {
      fragment.insert(0, [item]);
      item.setAttribute("blockId", "copied-item");
      item.insert(0, [text]);
      text.insert(0, "ab");
    });
    text.insert(1, "z");
    const [copy, typed] = frames;
    if (copy === undefined || typed === undefined) throw new Error("no two updates");
    const [fresh] = insertedTexts(typed);
    const [element] = insertedElements(copy);
    if (fresh === undefined || element === undefined) throw new Error("no copy or fresh z");
    expect(fresh.text).toBe("z");
    expect(element.blockId).toBe("copied-item");
    expect(covers(structRanges(copy), fresh)).toBe(false);
    expect(covers(structRanges(typed), element)).toBe(false);
    const merged = Y.mergeUpdates([copy, typed]);
    expect(covers(structRanges(merged), fresh)).toBe(true);
    expect(covers(structRanges(merged), element)).toBe(true);
    expect(deletesItem(merged, fresh)).toBe(false);
    text.delete(1, 1);
    const deletion = frames.at(-1);
    if (deletion === undefined) throw new Error("the delete left no update");
    expect(deletesItem(deletion, fresh)).toBe(true);
  } finally {
    doc.destroy();
  }
});
