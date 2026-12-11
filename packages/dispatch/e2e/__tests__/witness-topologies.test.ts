import { expect, test } from "bun:test";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { Y } from "@legion/proof-editor/sync-wire";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import {
  type OrderId,
  ordersOf,
  type WitnessCase,
  witnessCases,
  witnessControls,
} from "../witness/cases";
import { DOCUMENT_CLOSE_CODES, summariseUpdate, type WireFrame } from "../witness/doc-wire";
import {
  mainResults,
  type RowExpectation,
  resultFailures,
  rowExpectation,
} from "../witness/expectations";
import { judge, netChange } from "../witness/judge";
import { placementOf } from "../witness/placement";
import { emptyRecord, recordName } from "../witness/record";
import { recordHeading, witnessDocuments } from "../witness/report";
import { rollbackFindings } from "../witness/rollback";
import { rollbackTopologyOf, topologiesOf, topologyOf } from "../witness/run-plan";

function named(id: string): WitnessCase {
  const entry = witnessCases.find((candidate) => candidate.id === id);
  if (entry === undefined) throw new Error(`no case ${id}`);
  return entry;
}

function typed(tree: DocumentJSON): DocumentJSON {
  return {
    ...tree,
    ...(tree.text === undefined ? {} : { text: tree.text.replace("KTARGET", "KTARGETKEPT") }),
    ...(tree.content === undefined ? {} : { content: tree.content.map(typed) }),
  };
}

function misplaced(tree: DocumentJSON, wanted: RowExpectation) {
  if (wanted.placement === undefined) throw new Error("no placement to test");
  return placementOf(tree, wanted.placement);
}

/** Promote the actual table fixture, once or with the A prefix #8471 measured. */
function promoted(twice = false): DocumentJSON {
  const tree = fixture("witness-T-header-delete-type").pm_json;
  const [intro, table] = tree.content ?? [];
  const [header, body, last] = table?.content ?? [];
  if (!intro || !table || !header || !body || !last) throw new Error("incomplete table fixture");
  const row: DocumentJSON = {
    ...header,
    content: body.content?.map((cell, index) => ({
      ...(header.content?.[index] ?? cell),
      content: cell.content?.map((paragraph) => ({
        ...paragraph,
        content: [
          ...(twice
            ? [
                {
                  type: "text",
                  text: "A",
                  ...(index === 0 ? { marks: [{ type: "strong" }] } : {}),
                },
              ]
            : []),
          ...(paragraph.content ?? []),
        ],
      })),
    })),
  };
  return { ...tree, content: [intro, { ...table, content: [row, last] }] };
}

function judged(witnessCase: WitnessCase, tree: DocumentJSON) {
  return judge({
    ...netChange([
      ...(witnessCase.before ?? []),
      ...witnessCase.steps,
      ...(witnessCase.after ?? []),
    ]),
    fixture: witnessCase.fixture,
    surfaces: ["stored", "reloaded:A", "live:b"].map((name) => ({ name, tree })),
  });
}

function plan(
  id: string,
  order: OrderId,
  variant: Parameters<typeof topologyOf>[2],
  crossBuild = true
) {
  const witnessCase = named(id);
  return {
    case: witnessCase,
    crossBuild,
    mergeBase: false,
    order,
    topology: topologyOf(witnessCase, 2, variant),
  };
}

test("default and each variant place page assets, sockets and API writes on their intended processes", () => {
  const pageCase = named("K-tab");
  expect(topologyOf(pageCase, 1)).toMatchObject({
    name: "default",
    pages: { A: "a", B: "a" },
    writers: { A: "a", B: "a" },
  });
  expect(topologyOf(pageCase, 2)).toMatchObject({
    pages: { A: "a", B: "b" },
    writers: { A: "a", B: "b" },
  });
  expect(topologyOf(pageCase, 2, "replacer-b")).toMatchObject({
    pages: { A: "b", B: "a" },
    writers: { A: "b", B: "a" },
  });
  expect(topologyOf(pageCase, 2, "old-page-new-server")).toMatchObject({
    pages: { A: "b", B: "a" },
    writers: { A: "a", B: "b" },
  });
  expect(topologyOf(named("K-markdown-replace"), 2, "api-b")).toMatchObject({
    pages: { B: "a" },
    writers: { api: "b", B: "a" },
  });
  // The socket process, not the assets' process, decides which room must see each held update.
  for (const variant of topologiesOf(pageCase, 2)) {
    const topology = topologyOf(pageCase, 2, variant);
    expect(topology.writers.A).not.toBe(topology.writers.B);
  }
  expect(() => topologyOf(pageCase, 1, "replacer-b")).toThrow("needs two processes");
  expect(() => topologyOf(pageCase, 2, "api-b")).toThrow("makes no API write");
  expect(topologiesOf(named("K-markdown-replace"), 2)).toEqual(["default", "api-b"]);
  expect(rollbackTopologyOf(pageCase)).toBe("replacer-b");
  const rollback = rollbackTopologyOf(named("K-markdown-replace"));
  expect(rollback).toBe("api-retype-on-a");
  expect(topologyOf(named("K-markdown-replace"), 2, rollback)).toMatchObject({
    pages: { B: "a" },
    writers: { api: "a", B: "a" },
  });
});

test("table line 1: this-release writers carry KEPT and a row refuses its loss", () => {
  const row = plan("K-tab", "a-first", "default", false);
  const wanted = rowExpectation(row);
  expect(wanted.class).toBe("preserved");
  const tree = typed(fixture("witness-K-nested").pm_json);
  expect(resultFailures(wanted, judged(row.case, tree))).toEqual([]);
  expect(misplaced(tree, wanted)).toEqual([]);
  const lost = judged(row.case, fixture("witness-K-nested").pm_json);
  expect(resultFailures(wanted, lost)).not.toEqual([]);
});

test("table line 2: the old replacing page on a new server keeps IDs and the new typist carries", () => {
  const row = plan("K-tab", "b-first", "old-page-new-server");
  const wanted = rowExpectation(row);
  expect(wanted.class).toBe("preserved");
  const tree = typed(fixture("witness-K-nested").pm_json);
  expect(resultFailures(wanted, judged(row.case, tree))).toEqual([]);
  expect(misplaced(tree, wanted)).toEqual([]);
  expect(misplaced(typed(fixture("witness-K-bullet").pm_json), wanted)).not.toEqual([]);
});

test("table line 3: an old process carries a move but R4's API retype loses exactly main's KEPT", () => {
  expect(rowExpectation(plan("K-tab", "a-first", "replacer-b")).class).toBe("preserved");
  expect(rowExpectation(plan("K-api-move", "api-while-held", "api-b")).class).toBe("preserved");
  const row = plan("K-markdown-replace", "api-while-held", "api-b");
  const wanted = rowExpectation(row);
  expect(wanted.class).toBe("lost as at main");
  const tree = fixture("witness-K-bullet").pm_json;
  expect(resultFailures(wanted, judged(row.case, tree))).toEqual([]);
  expect(resultFailures(wanted, judged(row.case, typed(tree)))).not.toEqual([]);
});

test("table line 4: the old typist loses recorded KEPT, not an arbitrary additional word", () => {
  const row = plan("K-tab", "a-first", "default");
  const wanted = rowExpectation(row);
  expect(wanted.class).toBe("lost as at main");
  const tree = fixture("witness-K-nested").pm_json;
  expect(resultFailures(wanted, judged(row.case, tree))).toEqual([]);
  expect(resultFailures(wanted, judged(row.case, { type: "doc", content: [] }))).not.toEqual([]);
  const variant = plan("K-tab-strong", "a-first", "default");
  const partial = rowExpectation(variant);
  expect(partial.class).toBe("typed-word loss asserted; rest recorded");
  const old = fixture("witness-K-strong-run-nested").pm_json;
  expect(resultFailures(partial, judged(variant.case, old))).toEqual([]);
  expect(resultFailures(partial, judged(variant.case, typed(old)))).not.toEqual([]);
});

test("table line 5: a new promoter dedupes matching runs beside the old page or the API", () => {
  const rows = [
    ["T-two-header-deletes", "a-first"],
    ["T-two-header-deletes-api", "api-while-held"],
  ] as const;
  for (const [id, order] of rows) {
    const row = plan(id, order, id.endsWith("-api") ? "api-b" : "default");
    const wanted = rowExpectation(row);
    expect(wanted.class).toBe("one copy");
    expect(resultFailures(wanted, judged(row.case, promoted()))).toEqual([]);
    expect(misplaced(promoted(), wanted)).toEqual([]);
    expect(misplaced(promoted(true), wanted)).not.toEqual([]);
  }
});

test("table line 6: only the API and an old page promote, so AA1 and AA2 stay", () => {
  const row = plan("T-two-header-deletes-api", "api-while-held", "default");
  const wanted = rowExpectation(row);
  expect(wanted.class).toBe("doubled header");
  expect(resultFailures(wanted, judged(row.case, promoted(true)))).toEqual([]);
  expect(misplaced(promoted(true), wanted)).toEqual([]);
  expect(misplaced(promoted(), wanted)).not.toEqual([]);
});

test("merge-base mode separates recorded loss, doubled headers, deliberate delete and recorded-only controls", () => {
  const classification = (id: string, order: OrderId) =>
    rowExpectation({ ...plan(id, order, "default"), mergeBase: true });
  expect(classification("K-tab", "a-first").class).toBe("lost as at main");
  expect(classification("T-two-header-deletes", "a-first").class).toBe("doubled header");
  const deletion = classification("K-markdown-replace", "page-before-api");
  expect(deletion.class).toBe("deletion control");
  const base = fixture("witness-K-bullet").pm_json;
  expect(resultFailures(deletion, judged(named("K-markdown-replace"), base))).toEqual([]);
  expect(resultFailures(deletion, judged(named("K-markdown-replace"), typed(base)))).not.toEqual(
    []
  );
  const control = classification("K-markdown-markers", "page-before-api");
  expect(control.class).toBe("preserved control");
  expect(resultFailures(control, judged(named("K-markdown-markers"), base))).not.toEqual([]);
  expect(resultFailures(control, judged(named("K-markdown-markers"), typed(base)))).toEqual([]);
  expect(misplaced(typed(base), control)).toEqual([]);
  const crossBuildControl = rowExpectation(
    plan("K-markdown-markers", "page-before-api", "default")
  );
  expect(crossBuildControl.class).toBe("preserved control");
  expect(classification("K-tab-strong", "a-first").class).toBe("recorded only");
  expect(mainResults.size).toBe(33);
  expect(mainResults.get("K-tab b-offline 2")).toBeUndefined();
});

test("variant reports and record files do not collide, and default names stay unchanged", () => {
  const witnessCase = named("K-tab");
  const records = topologiesOf(witnessCase, 2).map((name) => {
    const record = emptyRecord(witnessCase, "a-first", "", "");
    record.topology = { ...record.topology, ...topologyOf(witnessCase, 2, name) };
    return record;
  });
  const first = records[0];
  if (first === undefined) throw new Error("no default record");
  expect(recordName(first)).toBe("witness-K-tab-a-first.json");
  expect(new Set(records.map(recordName)).size).toBe(records.length);
  expect(new Set(records.map(recordHeading)).size).toBe(records.length);
  const docs = witnessDocuments(records, { command: "", job: "", linkBase: "", wholeRecords: "" });
  expect(docs.map(({ name }) => name)).toContain(
    "witness-list-kind-and-tab-two-processes-replacer-b.md"
  );
  expect(docs[0]?.text).toContain("two processes @old-page-new-server");
});

function frame(update: Uint8Array): WireFrame {
  return {
    at: 1,
    bytes: "",
    connection: "B#2",
    direction: "out",
    page: "B",
    phase: "reload",
    frame: { kind: "sync", document: "document", step: "update", payload: summariseUpdate(update) },
  };
}

function rollbackDoc() {
  const doc = new Y.Doc();
  doc.getText("text").insert(0, "KEPT");
  const state = Buffer.from(Y.encodeStateAsUpdate(doc)).toString("base64");
  return { doc, evidence: { before: state, after: state, frames: [], closes: [] } };
}

test("rollback observation 1: a schema close fails even when the stored state is unchanged", () => {
  const { doc, evidence } = rollbackDoc();
  try {
    expect(rollbackFindings(evidence)).toEqual([]);
    const code = Number(Object.keys(DOCUMENT_CLOSE_CODES)[0]);
    expect(
      rollbackFindings({
        ...evidence,
        closes: [{ at: 1, by: "server", code, connection: "B#2", page: "B", unsent: 0 }],
      })
    ).toHaveLength(1);
  } finally {
    doc.destroy();
  }
});

test("rollback observation 2: a deletion-only page update fails despite an unchanged state vector", () => {
  const { doc, evidence } = rollbackDoc();
  try {
    const vector = Y.encodeStateVector(doc);
    doc.getText("text").delete(0, 1);
    const update = Y.encodeStateAsUpdate(doc, vector);
    const after = Buffer.from(Y.encodeStateAsUpdate(doc)).toString("base64");
    expect(rollbackFindings({ ...evidence, after, frames: [frame(update)] })).toEqual([
      "B: outgoing update at 1 has non-empty deletes",
    ]);
  } finally {
    doc.destroy();
  }
});

test("rollback observation 3: a stored state-vector advance fails even without a delete frame", () => {
  const { doc, evidence } = rollbackDoc();
  try {
    doc.getText("text").insert(4, "!");
    const after = Buffer.from(Y.encodeStateAsUpdate(doc)).toString("base64");
    expect(rollbackFindings({ ...evidence, after })).toEqual([
      "the stored state vector changed across the rollback reload",
    ]);
  } finally {
    doc.destroy();
  }
});

test("the witness inventory runs every structural order in its applicable topologies", () => {
  const one = witnessCases.reduce((sum, entry) => sum + ordersOf(entry, 1).length, 0);
  const two = witnessCases.reduce((sum, entry) => sum + ordersOf(entry, 2).length, 0);
  const variants = witnessCases.reduce(
    (sum, entry) => sum + ordersOf(entry, 2).length * (topologiesOf(entry, 2).length - 1),
    0
  );
  const rollback = witnessCases
    .filter((entry) => entry.placement !== undefined)
    .reduce((sum, entry) => sum + ordersOf(entry, 2).length, 0);
  expect({ controls: witnessControls.length, one, two, variants, rollback }).toEqual({
    controls: 164,
    one: 217,
    two: 298,
    variants: 194,
    rollback: 108,
  });
});
