import { FRAGMENT_NAME } from "@legion/proof-editor/roots";
import { Y } from "@legion/proof-editor/sync-wire";
import {
  type Control,
  type ExportFence,
  fenceColumn,
  type Marker,
  type Scenario,
  type ScenarioDocument,
  type UpdateBounds,
  type UpdateRange,
} from "./production-read-evidence";

export const page = "a0000000-0000-4000-8000-000000000001";
export const cli = "b0000000-0000-4000-8000-000000000002";

const checks = [
  "A stored before delete",
  "B saved offline at count 0",
  "CLI read at count 0",
  "delete surface accepted",
  "deleted text read is 410",
  "restore surface accepted",
  "restored count is 1",
  "second page socket closes with 4410",
  "B is kept",
  "raw socket gets 409 EARLIER_PAGE_REFUSED",
  "CLI edit gets 409 DOCUMENT_DELETED_SINCE_READ",
  "settled text has A and C only",
  "newest version has A and C only",
];

function document(path: "page" | "cli", artifactId: string, issueKey: string): ScenarioDocument {
  return {
    path,
    artifactId,
    issueKey,
    texts: {
      A: `A-${path}-original`,
      B: `B-${path}-offline`,
      C: `C-${path}-restored`,
      D: `D-${path}-socket`,
      E: `E-${path}-cli`,
    },
    checks: checks.map((name) => ({ name, passed: true, observed: "observed result" })),
    rawSocket: { status: 409, sent: false, code: "EARLIER_PAGE_REFUSED" },
    writeReceipts: ["1", "2"],
    storage: "PENDING",
  };
}

export function run(control: Control = "none"): Scenario {
  return {
    runId: "2ec1e6fd-e4e7-49cf-acbd-46a33fcd3c2d",
    startedAt: "2000-01-01T00:00:00.000Z",
    endedAt: "2000-01-01T00:00:01.000Z",
    origin: "http://127.0.0.1:8777",
    project: "TEST",
    mode: "test",
    control,
    deployment: {},
    documents: [document("page", page, "TEST-1"), document("cli", cli, "TEST-2")],
  };
}

export function append(doc: Y.Doc, value: string) {
  const paragraph = new Y.XmlElement("paragraph");
  const leaf = new Y.XmlText();
  const middle = Math.ceil(value.length / 2);
  leaf.insert(0, value.slice(0, middle), { strong: {} });
  leaf.insert(middle, value.slice(middle), { emphasis: {} });
  paragraph.insert(0, [leaf]);
  const quote = new Y.XmlElement("blockquote");
  quote.insert(0, [paragraph]);
  const fragment = doc.getXmlFragment(FRAGMENT_NAME);
  fragment.insert(fragment.length, [quote]);
}

export const fixtureRanges = new WeakMap<ScenarioDocument, UpdateRange>();

export function rows(doc: ScenarioDocument, markers: Marker[] = ["A", "C"], compact = false) {
  const latest = String(markers.length);
  fixtureRanges.set(doc, { first: compact ? latest : "1", last: latest });
  doc.writeReceipts = markers.map((_, index) => String(index + 1));
  const state = new Y.Doc();
  const updates: string[] = [];
  for (const [index, marker] of markers.entries()) {
    const before = Y.encodeStateVector(state);
    append(state, doc.texts[marker]);
    if (index === 0) state.getMap("non-document metadata").set("marker", doc.texts.D);
    updates.push(row(doc.artifactId, index + 1, Y.encodeStateAsUpdate(state, before)));
  }
  const result = compact
    ? [row(doc.artifactId, markers.length, Y.encodeStateAsUpdate(state))]
    : updates;
  state.destroy();
  return result;
}

export function row(id: string, version: number, bytes: Uint8Array) {
  return `update\t${id}\t${version}\t\\x${Buffer.from(bytes).toString("hex")}`;
}

export function output(...lines: string[]) {
  return `kind\tartifact_id\tversion\tbytes\n${lines.length ? `${lines.join("\n")}\n` : ""}(${lines.length} ${lines.length === 1 ? "row" : "rows"})\n`;
}

export function bound(range: UpdateRange): UpdateBounds {
  return {
    ...range,
    rows: Number(BigInt(range.last) - BigInt(range.first) + 1n),
    checkpoint: null,
  };
}

export function fixtureFence(scenario: Scenario): ExportFence {
  const before = Object.fromEntries(
    scenario.documents.map((doc) => [
      doc.artifactId,
      bound(fixtureRanges.get(doc) ?? { first: "1", last: "2" }),
    ])
  );
  return { before, after: structuredClone(before) };
}

export function framedExport(raw: string, fence: ExportFence) {
  return `${fenceColumn}\n${JSON.stringify(fence.before)}\n(1 row)\n${raw}${fenceColumn}\n${JSON.stringify(fence.after)}\n(1 row)\n`;
}
