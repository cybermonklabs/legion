import { expect, spyOn, test } from "bun:test";
import { execFileSync, type SpawnSyncReturns, spawnSync } from "node:child_process";
import {
  existsSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { FRAGMENT_NAME } from "@legion/proof-editor/roots";
import { MessageType, Y } from "@legion/proof-editor/sync-wire";
import { createEncoder, toUint8Array, writeVarString, writeVarUint } from "lib0/encoding";
import { documentFrame } from "../document-frames";
import { versionReceipt } from "../tools/raw-document-socket";
import { decodeEvidence } from "./decode-updates";
import { prepareSafeDeleteRun } from "./production-delete-preflight";
import {
  type Control,
  checkedOutput,
  digest,
  type ExportFence,
  fenceColumn,
  type Marker,
  namesFor,
  readReceipt,
  readScenario,
  requestFor,
  type Scenario,
  type ScenarioDocument,
  sqlFor,
  stagingSmokeRecord,
  type UpdateBounds,
  type UpdateRange,
} from "./production-read-evidence";
import { splitPsqlOutput } from "./production-read-fence";
import { productionReadIssue } from "./production-read-issue";
import { fixtureRegistryEvidence, fixtureRegistrySample } from "./production-registry.fixture";
import { writeS2MergeFixture } from "./production-route.fixture";

const page = "a0000000-0000-4000-8000-000000000001";
const cli = "b0000000-0000-4000-8000-000000000002";

test("only an exact wire prefix is accepted as a socket write receipt", () => {
  const receipt = (value: string) => {
    const encoder = createEncoder();
    writeVarString(encoder, page);
    writeVarUint(encoder, MessageType.Stateless);
    writeVarString(encoder, value);
    return versionReceipt(
      documentFrame(Buffer.from(toUint8Array(encoder)), "server", 0, 0).stateless
    );
  };
  expect(receipt("dispatch-stored-update:6")).toBe("6");
  expect(receipt("\uFEFFdispatch-stored-update:6")).toBeUndefined();
});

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

function run(control: Control = "none"): Scenario {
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

function append(doc: Y.Doc, value: string) {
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

const fixtureRanges = new WeakMap<ScenarioDocument, UpdateRange>();

function rows(doc: ScenarioDocument, markers: Marker[] = ["A", "C"], compact = false) {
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

function row(id: string, version: number, bytes: Uint8Array) {
  return `update\t${id}\t${version}\t\\x${Buffer.from(bytes).toString("hex")}`;
}

function output(...lines: string[]) {
  return `kind\tartifact_id\tversion\tbytes\n${lines.length ? `${lines.join("\n")}\n` : ""}(${lines.length} ${lines.length === 1 ? "row" : "rows"})\n`;
}

function bound(range: UpdateRange): UpdateBounds {
  return {
    ...range,
    rows: Number(BigInt(range.last) - BigInt(range.first) + 1n),
    checkpoint: null,
  };
}

function fixtureFence(scenario: Scenario): ExportFence {
  const before = Object.fromEntries(
    scenario.documents.map((doc) => [
      doc.artifactId,
      bound(fixtureRanges.get(doc) ?? { first: "1", last: "2" }),
    ])
  );
  return { before, after: structuredClone(before) };
}

function framedExport(raw: string, fence: ExportFence) {
  return `${fenceColumn}\n${JSON.stringify(fence.before)}\n(1 row)\n${raw}${fenceColumn}\n${JSON.stringify(fence.after)}\n(1 row)\n`;
}

function verdict(scenario: Scenario, raw: string, fence = fixtureFence(scenario)) {
  return decodeEvidence(readScenario(scenario), raw, fence);
}

for (const [edge, missing] of [
  ["start", 1],
  ["middle (the only row containing B)", 5],
  ["end", 6],
] as const) {
  test(`reports UNKNOWN for a gap at the ${edge} of the server's update range`, () => {
    const scenario = run();
    const [first, second] = scenario.documents;
    fixtureRanges.set(first, { first: "1", last: "6" });
    first.writeReceipts = ["1", "2", "3", "4", "5", "6"];
    const pageUpdates = [
      "unmarked first edit",
      first.texts.A,
      first.texts.C,
      "another edit",
      first.texts.B,
      "unmarked final edit",
    ].map((text, index) => {
      const state = new Y.Doc();
      try {
        append(state, text);
        return row(first.artifactId, index + 1, Y.encodeStateAsUpdate(state));
      } finally {
        state.destroy();
      }
    });
    const complete = verdict(scenario, output(...pageUpdates, ...rows(second)));
    expect(complete.verdict).toBe("FAIL");
    expect(complete.documents[0]?.texts?.B).toBe(true);
    const incomplete = verdict(
      scenario,
      output(...pageUpdates.filter((_, index) => index + 1 !== missing), ...rows(second))
    );
    expect(incomplete.verdict).toBe("UNKNOWN");
    expect(incomplete.documents[0]?.texts).toBeNull();
    expect(incomplete.documents[1]?.texts?.C).toBe(true);
  });
}

test("rejects a forged 2..6 scenario and export when the database brackets witness 1..6", () => {
  const scenario = run();
  const [first, second] = scenario.documents;
  const markers = ["B", "A", "C", "A", "C", "A"] as const;
  const complete = markers.map((marker, index) => {
    const state = new Y.Doc();
    append(state, first.texts[marker]);
    const line = row(page, index + 1, Y.encodeStateAsUpdate(state));
    state.destroy();
    return line;
  });
  const unchanged = rows(second);
  first.writeReceipts = ["1", "2", "3", "4", "5", "6"];
  fixtureRanges.set(first, { first: "1", last: "6" });
  expect(verdict(scenario, output(...complete, ...unchanged)).verdict).toBe("FAIL");
  const database = fixtureFence(scenario);
  Object.assign(first, { updateRange: { first: "2", last: "6" } });
  const truncated = verdict(scenario, output(...complete.slice(1), ...unchanged), database);
  expect(truncated.verdict).toBe("UNKNOWN");
  expect(truncated.reasons).toEqual([expect.stringContaining("not the database-retained")]);
  expect(truncated.documents[1]?.texts?.C).toBe(true);
});

test("accepts a retained fold already present when the export begins", () => {
  const scenario = run();
  const [first, second] = scenario.documents;
  const folded = output(...rows(first, ["A", "C"], true), ...rows(second));
  const fence = fixtureFence(scenario);
  Object.assign(first, { updateRange: { first: "1", last: "2" } });
  expect(verdict(scenario, folded, fence).verdict).toBe("PASS");
});

test("refuses an unowned append before the range read even when clean text remains", () => {
  const scenario = run();
  const [first, second] = scenario.documents;
  const own = rows(first);
  first.writeReceipts = ["1", "2"];
  fixtureRanges.set(first, { first: "1", last: "3" });
  const anotherActor = new Y.Doc();
  append(anotherActor, "not one of the run's writes");
  const foreign = row(page, 3, Y.encodeStateAsUpdate(anotherActor));
  anotherActor.destroy();
  expect(verdict(scenario, output(...own, foreign, ...rows(second))).verdict).toBe("UNKNOWN");
});

test("refuses a read when its range changes across the export", () => {
  const scenario = run();
  const raw = output(...scenario.documents.flatMap((doc) => rows(doc)));
  const good = fixtureFence(scenario);
  for (const changed of [
    { first: "2", last: "2" },
    { first: "1", last: "3" },
  ]) {
    const result = verdict(scenario, raw, {
      before: good.before,
      after: { ...good.after, [page]: bound(changed) },
    });
    expect(result.verdict).toBe("UNKNOWN");
    expect(result.documents[1]?.texts?.C).toBe(true);
  }
});

test("a checkpoint committed only after the export makes that document UNKNOWN", () => {
  const scenario = run();
  const raw = output(...scenario.documents.flatMap((doc) => rows(doc)));
  const fence = fixtureFence(scenario);
  const pageBound = fence.after[page];
  if (!pageBound) throw new Error("fixture did not observe the first document");
  const observedAfter = { ...pageBound, rows: 2, checkpoint: "2" };
  fence.after[page] = observedAfter;
  const result = verdict(scenario, raw, fence);
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.documents[0]?.checkpoint).toBe(true);
  expect(result.documents[1]?.texts?.C).toBe(true);
});

test("the stored row count must agree with the exported population", () => {
  const scenario = run();
  const raw = output(...scenario.documents.flatMap((doc) => rows(doc)));
  const fence = fixtureFence(scenario);
  const pageBound = fence.after[page];
  if (!pageBound) throw new Error("fixture did not observe the first document");
  const wrongCount = { ...pageBound, rows: 3, checkpoint: null };
  fence.before[page] = wrongCount;
  fence.after[page] = wrongCount;
  const result = verdict(scenario, raw, fence);
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.documents[1]?.texts?.C).toBe(true);
});

test("refuses a gap in owned write receipts even with a complete export", () => {
  const scenario = run();
  const [first, second] = scenario.documents;
  const raw = output(...rows(first, ["A", "A", "C"]), ...rows(second));
  first.writeReceipts = ["1", "3"];
  const result = verdict(scenario, raw);
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.documents[1]?.texts?.C).toBe(true);
});

test("refuses B stored at an intermediate version even when later text looks clean", () => {
  const scenario = run();
  const [first, second] = scenario.documents;
  const state = new Y.Doc({ gc: false });
  const updates: string[] = [];
  const store = (action: () => void) => {
    const prior = Y.encodeStateVector(state);
    action();
    updates.push(row(page, updates.length + 1, Y.encodeStateAsUpdate(state, prior)));
  };
  store(() => append(state, first.texts.A));
  store(() => append(state, first.texts.C));
  const paragraph = new Y.XmlElement("paragraph");
  const forbidden = new Y.XmlText();
  store(() => {
    forbidden.insert(0, first.texts.B);
    paragraph.insert(0, [forbidden]);
    state.getXmlFragment(FRAGMENT_NAME).insert(2, [paragraph]);
  });
  store(() => {
    const pivot = Math.floor(first.texts.B.length / 2);
    forbidden.insert(pivot, "the later text splits the old text here");
    forbidden.delete(
      pivot + "the later text splits the old text here".length,
      first.texts.B.length - pivot
    );
    forbidden.delete(0, pivot);
  });
  first.writeReceipts = ["1", "2", "3", "4"];
  fixtureRanges.set(first, { first: "1", last: "4" });
  const result = verdict(scenario, output(...updates, ...rows(second)));
  expect(result.verdict).toBe("FAIL");
  expect(result.documents[0]?.texts?.B).toBe(true);
  state.destroy();
});

const expected = { A: true, B: false, C: true, D: false, E: false };

for (const compact of [false, true]) {
  test(
    compact ? "reads folded Yjs state" : "merges incremental Yjs edits before reading nested text",
    () => {
      const scenario = run();
      const result = verdict(
        scenario,
        output(...scenario.documents.flatMap((doc) => rows(doc, ["A", "C"], compact)))
      );
      expect(result.verdict).toBe("PASS");
      expect(
        result.documents.map(({ artifactId, rows, texts }) => ({ artifactId, rows, texts }))
      ).toEqual([
        { artifactId: page, rows: compact ? 1 : 2, texts: expected },
        { artifactId: cli, rows: compact ? 1 : 2, texts: expected },
      ]);
      if (compact) {
        const [first, second] = scenario.documents;
        const folded = output(...rows(first, ["A", "C"], true), ...rows(second, ["A", "C"], true));
        const earlierFence = fixtureFence(scenario);
        earlierFence.before[first.artifactId] = bound({ first: "1", last: "2" });
        const interveningFold = verdict(scenario, folded, earlierFence);
        expect(interveningFold.verdict).toBe("UNKNOWN");
        expect(interveningFold.documents[0]?.texts).toBeNull();
        expect(interveningFold.documents[1]?.texts).toEqual(expected);
      }
    }
  );
}

const writableSend = { status: 101, scope: "read-write", sent: true } as const;

for (const [control, marker, failingCheck] of [
  ["delete_count_fence_off", "B", "second page socket closes with 4410"],
  ["capability_check_off", "D", "raw socket gets 409 EARLIER_PAGE_REFUSED"],
  ["generation_check_off", "E", "CLI edit gets 409 DOCUMENT_DELETED_SINCE_READ"],
] as const) {
  test(`the ${control} control fails only on a decoded ${marker}`, () => {
    const scenario = run(control);
    for (const doc of scenario.documents) {
      const check = doc.checks.find(({ name }) => name === failingCheck);
      if (check) check.passed = false;
      if (marker === "B") doc.bReplay = writableSend;
      if (marker === "D") doc.rawSocket = writableSend;
    }
    const observed = verdict(
      scenario,
      output(...scenario.documents.flatMap((doc) => rows(doc, ["A", "C", marker])))
    );
    expect(observed.verdict).toBe("FAIL");
    expect(observed.documents.map(({ texts }) => texts?.[marker])).toEqual([true, true]);
    expect(observed.documents.map(({ failures }) => failures)).toEqual([
      [`text ${marker} is not stored`],
      [`text ${marker} is not stored`],
    ]);
    const notObserved = verdict(
      scenario,
      output(...scenario.documents.flatMap((doc) => rows(doc)))
    );
    expect(notObserved.verdict).toBe("NORESULT");
    expect(notObserved.documents.map(({ texts }) => texts?.[marker])).toEqual([false, false]);
    for (const name of [
      "delete surface accepted",
      "deleted text read is 410",
      "restore surface accepted",
      "restored count is 1",
    ]) {
      const missedLifecycle = run(control);
      const changed = missedLifecycle.documents[1].checks.find((entry) => entry.name === name);
      if (!changed) throw new Error(`Missing test observation ${name}`);
      changed.passed = false;
      for (const doc of missedLifecycle.documents) {
        if (marker === "B") doc.bReplay = writableSend;
        if (marker === "D") doc.rawSocket = writableSend;
      }
      const reading = verdict(
        missedLifecycle,
        output(...missedLifecycle.documents.flatMap((doc) => rows(doc, ["A", "C", marker])))
      );
      expect(reading.verdict).toBe("NORESULT");
      expect(reading.documents.map(({ texts }) => texts?.[marker])).toEqual([true, true]);
    }
  });
}

for (const missing of ["A", "C"] as const) {
  test(`fails if stored text ${missing} is missing from either document`, () => {
    const scenario = run();
    const [first, second] = scenario.documents;
    const result = verdict(
      scenario,
      output(...rows(first), ...rows(second, [missing === "A" ? "C" : "A"]))
    );
    expect(result.verdict).toBe("FAIL");
    expect(result.documents[1]?.texts?.[missing]).toBe(false);
  });
}

for (const [name, replay] of [
  ["missing", undefined],
  ["refused", { status: 409, sent: false }],
  ["read-only", { status: 101, scope: "readonly", sent: false }],
  ["writable but unsent", { status: 101, scope: "read-write", sent: false }],
] as const) {
  test(`the B control is NORESULT when the CLI document replay is ${name}`, () => {
    const scenario = run("delete_count_fence_off");
    const [pageDoc, cliDoc] = scenario.documents;
    pageDoc.bReplay = writableSend;
    if (replay !== undefined) cliDoc.bReplay = replay;
    cliDoc.rawSocket = writableSend;
    const result = verdict(
      scenario,
      output(...scenario.documents.flatMap((doc) => rows(doc, ["A", "C", "B"])))
    );
    expect(result.documents.map(({ texts }) => texts?.B)).toEqual([true, true]);
    expect(result.verdict).toBe("NORESULT");
    expect(result.reasons).toEqual([expect.stringContaining("cli: saved B replay did not send B")]);
  });
}

test("the B control gives no credit to B already stored before the delete", () => {
  const scenario = run("delete_count_fence_off");
  for (const doc of scenario.documents) {
    doc.bReplay = writableSend;
  }
  const check = scenario.documents[1].checks.find(
    ({ name }) => name === "B saved offline at count 0"
  );
  if (!check) throw new Error("The scenario has no pre-delete B observation");
  check.passed = false;
  check.observed = "marker row stamped 0: true; absent from server text: false";
  const result = verdict(
    scenario,
    output(...scenario.documents.flatMap((doc) => rows(doc, ["A", "C", "B"])))
  );
  expect(result.documents.map(({ texts }) => texts?.B)).toEqual([true, true]);
  expect(result.verdict).toBe("NORESULT");
  expect(result.reasons).toEqual([expect.stringContaining("cli: B saved offline at count 0")]);
});

test("earlier-page control without a writable socket and sent update is NORESULT", () => {
  const scenario = run("capability_check_off");
  scenario.documents[0].rawSocket = { status: 101, scope: "readonly", sent: false };
  const result = verdict(
    scenario,
    output(...scenario.documents.flatMap((doc) => rows(doc, ["A", "C", "D"])))
  );
  expect(result.verdict).toBe("NORESULT");
  expect(result.documents[0]?.texts?.D).toBe(true);
});

test("an unrun refusal control with no exported updates gives NORESULT, not UNKNOWN", () => {
  const scenario = run("capability_check_off");
  const raw = output();
  expect(verdict(scenario, raw).verdict).toBe("NORESULT");
  expect(verdict(run(), raw).verdict).toBe("UNKNOWN");
});

test("ordinary run does not pass when a required browser observation fails", () => {
  const scenario = run();
  const first = scenario.documents[0].checks[0];
  if (!first) throw new Error("The scenario has no browser observations");
  first.passed = false;
  expect(verdict(scenario, output(...scenario.documents.flatMap((doc) => rows(doc)))).verdict).toBe(
    "FAIL"
  );
});

test("proves actual XML content, not a marker kept in a Yjs map", () => {
  const scenario = run();
  const [first, second] = scenario.documents;
  fixtureRanges.set(first, { first: "1", last: "1" });
  first.writeReceipts = ["1"];
  first.texts.A = "only-in-metadata";
  const doc = new Y.Doc();
  append(doc, first.texts.C);
  doc.getMap("metadata").set("not visible", first.texts.A);
  const result = verdict(
    scenario,
    output(row(page, 1, Y.encodeStateAsUpdate(doc)), ...rows(second))
  );
  expect(result.verdict).toBe("FAIL");
  expect(result.documents[0]?.texts?.A).toBe(false);
  doc.destroy();
});

for (const compact of [false, true]) {
  test(
    compact
      ? "cannot prove a folded history with collected content"
      : "refuses stored B after a later deletion",
    () => {
      const scenario = run();
      const [first, second] = scenario.documents;
      rows(first, ["A", "C"], compact);
      const doc = new Y.Doc({ gc: compact });
      try {
        append(doc, first.texts.A);
        append(doc, first.texts.C);
        append(doc, first.texts.B);
        const inserted = row(page, 1, Y.encodeStateAsUpdate(doc));
        const beforeDelete = Y.encodeStateVector(doc);
        doc.getXmlFragment(FRAGMENT_NAME).delete(2, 1);
        const state = Y.encodeStateAsUpdate(doc);
        if (compact) {
          expect(
            Y.decodeUpdate(state).structs.some(
              (item) =>
                item instanceof Y.GC ||
                (item instanceof Y.Item && item.content instanceof Y.ContentDeleted)
            )
          ).toBe(true);
        }
        const updates = compact
          ? [row(page, 2, state)]
          : [inserted, row(page, 2, Y.encodeStateAsUpdate(doc, beforeDelete))];
        const result = verdict(scenario, output(...updates, ...rows(second)));
        expect(result.verdict).toBe(compact ? "UNKNOWN" : "FAIL");
        if (compact) {
          expect(result.documents[0]?.texts).toBeNull();
          expect(result.reasons).toEqual([expect.stringContaining("collected content")]);
          expect(result.documents[1]?.texts?.C).toBe(true);
        } else {
          expect(result.documents[0]?.texts).toEqual({
            A: true,
            B: true,
            C: true,
            D: false,
            E: false,
          });
        }
      } finally {
        doc.destroy();
      }
    }
  );
}

test("a Yjs edit parked behind a missing predecessor is UNKNOWN", () => {
  const scenario = run();
  const [first, second] = scenario.documents;
  const independent = new Y.Doc();
  append(independent, "not present in the read");
  const before = Y.encodeStateVector(independent);
  append(independent, first.texts.B);
  const parked = row(page, 3, Y.encodeStateAsUpdate(independent, before));
  const firstRows = rows(first);
  fixtureRanges.set(first, { first: "1", last: "3" });
  first.writeReceipts = ["1", "2", "3"];
  const result = verdict(scenario, output(...firstRows, parked, ...rows(second)));
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.documents[0]?.texts).toBeNull();
  expect(result.reasons).toEqual([expect.stringContaining("waiting for missing history")]);
  independent.destroy();
});

type ReadRows = [string[], string[]];

for (const [name, change] of [
  ["no rows for either document", () => output()],
  ["missing the second document", ([first]: ReadRows) => output(...first)],
  [
    "a checkpoint",
    ([first, second]: ReadRows) => output(`checkpoint\t${page}\t2\tNULL`, ...first, ...second),
  ],
  [
    "truncated at a complete row",
    ([first, second]: ReadRows) => output(...first, ...second).replace(/\(4 rows\)\n$/u, ""),
  ],
  [
    "a truncated row count",
    ([first, second]: ReadRows) =>
      output(...first, ...second.slice(0, 1)).replace("(3 rows)", "(4 rows)"),
  ],
  [
    "corrupt Yjs bytes",
    ([first, second]: ReadRows) =>
      output(...first.slice(0, -1), `update\t${page}\t2\t\\x80`, ...second),
  ],
  [
    "a foreign artifact",
    ([first, second]: ReadRows) =>
      output(...first, ...second).replace(cli, "c0000000-0000-4000-8000-000000000000"),
  ],
  [
    "a duplicate version",
    ([first, second]: ReadRows) => output(...first, ...first.slice(-1), ...second),
  ],
] as const) {
  test(`${name} leaves the result UNKNOWN`, () => {
    const scenario = run();
    const [first, second] = scenario.documents;
    const result = verdict(scenario, change([rows(first), rows(second)]));
    expect(result.verdict).toBe("UNKNOWN");
  });
}

for (const [name, change] of [
  [
    "duplicate artifact IDs",
    (value: Scenario) => {
      value.documents[1].artifactId = page;
    },
  ],
  [
    "an uppercase UUID",
    (value: Scenario) => {
      value.documents[1].artifactId = cli.toUpperCase();
    },
  ],
  [
    "an injected artifact ID",
    (value: Scenario) => {
      value.documents[1].artifactId = `${cli}'); select 1; --`;
    },
  ],
  [
    "a missing check",
    (value: Scenario) => {
      value.documents[0].checks.pop();
    },
  ],
  [
    "reused markers",
    (value: Scenario) => {
      value.documents[0].texts.A = value.documents[1].texts.D;
    },
  ],
] as const) {
  test(`the scenario reader rejects ${name}`, () => {
    const scenario = run();
    change(scenario);
    expect(() => readScenario(scenario)).toThrow();
  });
}

const stagingCommit = "b".repeat(40);
const stagingImage = `sha256:${"2".repeat(64)}`;
const deploymentScenario = run();
const deploymentOrigin = "https://dispatch.staging.example";
const stagingFleet = {
  ...deploymentScenario,
  origin: deploymentOrigin,
  documents: deploymentScenario.documents.map((doc) => ({
    ...doc,
    registry: [
      fixtureRegistryEvidence(
        deploymentScenario.runId,
        deploymentOrigin,
        productionReadIssue,
        `${doc.path}-step-1`,
        undefined,
        doc.artifactId
      ),
      fixtureRegistryEvidence(
        deploymentScenario.runId,
        deploymentOrigin,
        productionReadIssue,
        `${doc.path}-step-1-second`,
        undefined,
        doc.artifactId
      ),
      fixtureRegistryEvidence(
        deploymentScenario.runId,
        deploymentOrigin,
        productionReadIssue,
        `${doc.path}-step-3`,
        undefined,
        doc.artifactId
      ),
    ],
  })) as Scenario["documents"],
  mode: "deployment",
  deployment: {
    releases: {
      s1: { tag: "legion-envoy-v1.0.0", digest: `sha256:${"1".repeat(64)}` },
      s2: {
        tag: "legion-envoy-v2.0.0",
        digest: stagingImage,
        commit: stagingCommit,
        mergeCommit: stagingCommit,
      },
      served: { commit: stagingCommit, digest: stagingImage },
    },
    health: {
      commit: stagingCommit,
      document_delete: "project",
      fleet_commit: stagingCommit,
      fleet_pods: [
        { pod: "dispatch-1", commit: stagingCommit, document_delete: "project" },
        { pod: "dispatch-0", commit: stagingCommit, document_delete: "project" },
      ],
    },
    kubernetes: {
      replicas: 2,
      pods: [
        { name: "dispatch-0", phase: "Running", digest: stagingImage, ready: true },
        { name: "dispatch-1", phase: "Running", digest: stagingImage, ready: true },
      ],
    },
  },
} satisfies Scenario;

function decodeStagingFleet(
  scenario: Scenario,
  decoderMode = "deployment",
  ancestry?: "descendant" | "ancestor" | "forged-merge"
) {
  const directory = mkdtempSync(join(tmpdir(), "safe-delete-staging-"));
  let releaseEnv: NodeJS.ProcessEnv = {};
  try {
    if (ancestry !== undefined) {
      const git = (...args: string[]) =>
        execFileSync("git", args, { cwd: directory, encoding: "utf8", input: "" }).trim();
      git("init", "--quiet");
      const tree = git("mktree");
      const commit = (subject: string, ...parents: string[]) =>
        git(
          "-c",
          "user.name=fixture",
          "-c",
          "user.email=fixture@example.invalid",
          "-c",
          "commit.gpgsign=false",
          "commit-tree",
          tree,
          ...parents.flatMap((parent) => ["-p", parent]),
          "-m",
          subject
        );
      const before = commit("before S2");
      const merge = commit("S2 merge", before);
      const after = commit("later release", merge);
      const served = ancestry === "descendant" ? after : before;
      const recordedMerge = ancestry === "forged-merge" ? before : merge;
      writeS2MergeFixture(directory, merge);
      releaseEnv = {
        PATH: `${directory}:${process.env.PATH ?? ""}`,
        DISPATCH_CHECK_S2_MERGE_COMMIT: recordedMerge,
        DISPATCH_CHECK_S1_TAG: stagingFleet.deployment.releases.s1.tag,
        DISPATCH_CHECK_S1_DIGEST: stagingFleet.deployment.releases.s1.digest,
        DISPATCH_CHECK_S2_TAG: stagingFleet.deployment.releases.s2.tag,
        DISPATCH_CHECK_S2_COMMIT: merge,
        DISPATCH_CHECK_S2_DIGEST: stagingImage,
        DISPATCH_CHECK_SERVED_COMMIT: served,
        DISPATCH_CHECK_SERVED_DIGEST: stagingImage,
      };
      const { deployment } = stagingFleet;
      const health = structuredClone(deployment.health);
      health.commit = health.fleet_commit = served;
      for (const pod of health.fleet_pods) pod.commit = served;
      scenario = {
        ...scenario,
        deployment: {
          ...deployment,
          health,
          releases: {
            ...deployment.releases,
            s2: { ...deployment.releases.s2, mergeCommit: recordedMerge, commit: merge },
            served: { ...deployment.releases.served, commit: served },
          },
        },
      };
    }
    const raw = output(...scenario.documents.flatMap((doc) => rows(doc)));
    const framed = Buffer.from(framedExport(raw, fixtureFence(scenario)));
    const saved = JSON.stringify(scenario);
    const request = requestFor(scenario, digest(saved), "TEST-3");
    const { outputSlug, requestRef, outputRef } = namesFor(request, 1);
    const sql = sqlFor(scenario);
    const save = (name: string, content: string | Uint8Array) =>
      writeFileSync(join(directory, name), content, { mode: 0o600 });
    save("scenario.json", saved);
    save("read-request.json", JSON.stringify({ ...request, coordinationOrigin: scenario.origin }));
    save("doc-updates-read.sql", sql);
    save(`${outputSlug}.stdout`, framed);
    save(
      `${outputSlug}.receipt.json`,
      JSON.stringify({
        attempt: 1,
        artifactSha256: "d".repeat(64),
        receipt: {
          schema: 1,
          runId: scenario.runId,
          readOrigin: scenario.origin,
          sqlSha256: digest(sql),
          requestRef,
          outputRef,
          psqlStatus: 0,
          stdoutBytes: framed.length,
          stdoutSha256: digest(framed),
          retry: null,
        },
      })
    );
    return spawnSync(
      process.execPath,
      [fileURLToPath(new URL("./decode-updates.ts", import.meta.url)), "--from-artifact"],
      {
        cwd: ancestry === undefined ? undefined : directory,
        env: {
          ...process.env,
          ...releaseEnv,
          DISPATCH_CHECK_DIR: directory,
          DISPATCH_CHECK_MODE: decoderMode,
        },
        encoding: "utf8",
      }
    );
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
}

function stagingSmoke(flag: "on" | "project"): Scenario {
  const source = structuredClone(stagingFleet);
  const { health, releases } = source.deployment;
  return {
    ...source,
    project: "SDCHECK",
    mode: "staging",
    deployment: {
      health: {
        ...health,
        document_delete: flag,
        fleet_pods: health.fleet_pods.map((pod) => ({ ...pod, document_delete: flag })),
      },
      releases: {
        s1: releases.s1,
        s2: { tag: releases.s2.tag, digest: releases.s2.digest, commit: releases.s2.commit },
      },
      kubernetes: { context: "none", skipped: true },
    },
    documents: source.documents.map((doc, index) => ({
      ...doc,
      registry: undefined,
      issueKey: `SDCHECK-${index + 1}`,
      storage: "NOT_RUN",
      checks: [
        ...doc.checks,
        {
          name: "restored text exactly matches its pre-delete text",
          passed: true,
          observed: "HTTP 200 before delete; HTTP 200 after restore",
        },
      ],
    })) as Scenario["documents"],
  };
}

function runStageCommand(stage: Scenario) {
  const directory = mkdtempSync(join(tmpdir(), "safe-delete-stage-command-"));
  try {
    const fixture = join(directory, "playwright-result.json");
    writeFileSync(fixture, JSON.stringify(stage), { mode: 0o600 });
    writeFileSync(
      join(directory, "bun"),
      `#!/bin/sh
if [ "\${4:-}" = playwright ]; then
  cp "$STAGE_FIXTURE" "$DISPATCH_CHECK_DIR/staging-smoke.json"
else
  exec "$REAL_BUN" "$@"
fi
`,
      { mode: 0o700 }
    );
    const result = spawnSync(
      "/bin/bash",
      [fileURLToPath(new URL("./production-delete-check.sh", import.meta.url))],
      {
        env: {
          PATH: `${directory}:${process.env.PATH}`,
          DISPATCH_CHECK_DIR: directory,
          DISPATCH_CHECK_KUBE_CONTEXT: "none",
          DISPATCH_URL: stage.origin,
          STAGE_FIXTURE: fixture,
          REAL_BUN: process.execPath,
        },
        encoding: "utf8",
      }
    );
    expect(JSON.parse(readFileSync(join(directory, "staging-smoke.json"), "utf8"))).toEqual(
      JSON.parse(JSON.stringify(stage))
    );
    expect(existsSync(join(directory, "doc-updates-read.sql"))).toBe(false);
    return result;
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
}

for (const flag of ["on", "project"] as const) {
  test(`staging smoke with flag ${flag} skips Kubernetes and never decodes database evidence`, async () => {
    const scenario = stagingSmoke(flag);
    const paths: string[] = [];
    const fetch = spyOn(globalThis, "fetch").mockImplementation(
      Object.assign(
        async (input: Parameters<typeof globalThis.fetch>[0]) => {
          const url = new URL(input instanceof Request ? input.url : input);
          if (url.origin !== scenario.origin) throw new Error("wrong fixture origin");
          paths.push(url.pathname);
          if (url.pathname === "/healthz") return Response.json(scenario.deployment.health);
          if (url.pathname === "/api/v1/whoami")
            return Response.json({ kind: "agent", owner: "fixture-human", scopes: ["person"] });
          throw new Error("unexpected fixture request");
        },
        { preconnect: globalThis.fetch.preconnect }
      )
    );
    try {
      const env = {
        DISPATCH_CHECK_OTHER_PROJECT: "OTHER",
        DISPATCH_CHECK_PROJECT: scenario.project,
        DISPATCH_URL: scenario.origin,
        DISPATCH_CHECK_BEARER: "dsp_fixture_staging_only",
        DISPATCH_SESSION_ID: "fixture-staging-session",
        DISPATCH_CHECK_S1_TAG: stagingFleet.deployment.releases.s1.tag,
        DISPATCH_CHECK_S1_DIGEST: stagingFleet.deployment.releases.s1.digest,
        DISPATCH_CHECK_S2_TAG: stagingFleet.deployment.releases.s2.tag,
        DISPATCH_CHECK_S2_DIGEST: stagingImage,
        DISPATCH_CHECK_S2_COMMIT: stagingCommit,
        DISPATCH_CHECK_KUBE_CONTEXT: "none",
        PATH: "",
      };
      for (const [change, reason] of [
        [
          { DISPATCH_CHECK_MODE: "staging", DISPATCH_CHECK_KUBE_CONTEXT: "named-kube" },
          /staging|Staging/u,
        ],
        [{ DISPATCH_CHECK_OTHER_PROJECT: env.DISPATCH_CHECK_PROJECT }, /OTHER_PROJECT/u],
        [{ DISPATCH_CHECK_OTHER_PROJECT: undefined }, /OTHER_PROJECT/u],
      ] as const) {
        await expect(
          prepareSafeDeleteRun({ ...env, ...change }, scenario.runId, "/fixture")
        ).rejects.toThrow(reason);
        expect(paths).toEqual([]);
      }
      const prepared = await prepareSafeDeleteRun(env, scenario.runId, "/fixture");
      expect(prepared.mode).toBe("staging");
      expect(paths).toEqual(["/healthz", "/api/v1/whoami"]);
      expect(prepared.deployment).toEqual(scenario.deployment);
      const enabled = flag === "on";
      const smokeProject = {
        artifactId: "c0000000-0000-4000-8000-000000000003",
        issueKey: "OTHER-1",
        initialMatches: true,
        deleteStatus: enabled ? 200 : 409,
        deleteCode: enabled ? undefined : "ARTIFACT_NOT_UNTOUCHED",
        deleteExit: enabled ? 0 : 1,
        deleteRecipientsEnvelope: enabled,
        deleteNamesProjectFlag: !enabled,
        readAfterDeleteStatus: enabled ? 410 : 200,
        readAfterDeleteCode: enabled ? "ARTIFACT_DELETED" : undefined,
        textUnchangedAfterDeleteRefusal: !enabled,
        restoreStatus: enabled ? 200 : 409,
        restoreCode: enabled ? undefined : "RESTORE_NOT_AVAILABLE",
        restoreExit: enabled ? 0 : 1,
        finalReadStatus: 200,
        finalTextMatches: true,
      };
      const value = { ...scenario, deployment: prepared.deployment };
      const smoke = stagingSmokeRecord(value, smokeProject, "OTHER");
      expect(smoke).toMatchObject({
        mode: "staging",
        verdict: "PASS",
        smokeProject,
        documents: [{ storage: "NOT_RUN" }, { storage: "NOT_RUN" }],
      });
      for (const change of [{ restoreStatus: 202 }, { finalTextMatches: false }]) {
        expect(stagingSmokeRecord(scenario, { ...smokeProject, ...change }, "OTHER").verdict).toBe(
          "FAIL"
        );
      }
      const changed = structuredClone(scenario);
      const doc = changed.documents[0].checks.find(
        ({ name }) => name === "restored text exactly matches its pre-delete text"
      );
      if (!doc) throw new Error("the test has no exact restore observation");
      doc.passed = false;
      const failed = stagingSmokeRecord(changed, smokeProject, "OTHER");
      expect(failed.verdict).toBe("FAIL");
      expect(failed.reasons.join("\n")).toContain("restored text exactly matches");
      const passedCommand = runStageCommand(smoke);
      const failedCommand = runStageCommand(failed);
      expect(passedCommand.status, passedCommand.stderr).toBe(0);
      expect(failedCommand.status, failedCommand.stderr).toBe(1);
      const decoded = decodeStagingFleet(smoke, "staging");
      expect(decoded.status, decoded.stderr).toBe(3);
      expect(decoded.stderr).toContain("staging smoke records do not have a database read");
    } finally {
      fetch.mockRestore();
    }
  });
}

test("production refuses the staging record before requesting or decoding the read", () => {
  const stage = stagingSmoke("project");
  for (const [scenario, file, kubeContext, why] of [
    [stage, "staging-smoke.json", "", "staging smoke records do not have a database read"],
    [stage, "scenario.json", "", "staging smoke records do not have a database read"],
    [stagingFleet, "scenario.json", "none", "DISPATCH_CHECK_KUBE_CONTEXT=none selects staging"],
  ] as const) {
    const directory = mkdtempSync(join(tmpdir(), "safe-delete-prod-mode-"));
    try {
      const saved = JSON.stringify(scenario);
      writeFileSync(join(directory, file), saved, { mode: 0o600 });
      for (const [script, arg] of [
        ["./production-read.ts", "request"],
        ["./production-read.ts", "wait"],
        ["./decode-updates.ts", "--from-artifact"],
      ]) {
        const read = spawnSync(
          process.execPath,
          [fileURLToPath(new URL(script, import.meta.url)), arg],
          {
            env: {
              DISPATCH_CHECK_DIR: directory,
              DISPATCH_CHECK_KUBE_CONTEXT: kubeContext,
              DISPATCH_URL: scenario.origin,
              PATH: "",
            },
            encoding: "utf8",
          }
        );
        expect(read.status, read.stderr).toBe(3);
        expect(read.stderr).toContain(why);
      }
      expect(readdirSync(directory)).toEqual([file]);
    } finally {
      rmSync(directory, { recursive: true });
    }
  }
});

test("the decoder accepts a later release when every pod serves it", () => {
  const decoded = decodeStagingFleet(stagingFleet, "deployment", "descendant");
  expect(decoded.status, decoded.stderr).toBe(0);
  expect(decoded.stdout.trim()).toBe("PASS");
});

test("the decoder rejects a release before the S2 merge even when every pod matches", () => {
  const decoded = decodeStagingFleet(stagingFleet, "deployment", "ancestor");
  expect(decoded.status, decoded.stderr).toBe(3);
  expect(decoded.stderr).toContain("the selected release does not contain the S2 merge");
});

test("the decoder rejects an earlier fleet recorded with a forged S2 merge", () => {
  const decoded = decodeStagingFleet(stagingFleet, "deployment", "forged-merge");
  expect(decoded.status, decoded.stderr).toBe(3);
  expect(decoded.stderr).toContain("the recorded S2 merge does not match the merged pull request");
});

test("the scenario rejects a registry artifact with the wrong controller digest", () => {
  const scenario = structuredClone(stagingFleet);
  const evidence = scenario.documents[0].registry?.[0];
  if (evidence === undefined) throw new Error("fixture lacks its first registry receipt");
  evidence.artifactSha256 =
    evidence.artifactSha256 === "a".repeat(64) ? "b".repeat(64) : "a".repeat(64);
  expect(() => readScenario(scenario)).toThrow(
    "controller artifact does not match its saved digest"
  );
});

test("the scenario rejects registry evidence recorded for a different browser document", () => {
  const scenario = structuredClone(stagingFleet);
  const socket = scenario.documents[0].registry?.[0].socket;
  if (socket === undefined) throw new Error("fixture lacks its browser socket");
  socket.artifactId = scenario.documents[1].artifactId;
  expect(() => readScenario(scenario)).toThrow("is missing its verified browser socket");
});

test("the scenario accepts an ordered production registry read beyond the local window", () => {
  const scenario = structuredClone(stagingFleet);
  const evidence = scenario.documents[0].registry?.[0];
  const socket = evidence?.socket;
  if (evidence === undefined || socket === undefined) {
    throw new Error("fixture lacks its first registry receipt and browser socket");
  }
  evidence.requestedAt = socket.observedAt - 15_000;
  evidence.capturedAt = socket.observedAt - 500;
  expect(() => readScenario(scenario)).not.toThrow();
});

test.each([
  ["missing", "the page-step-1-after-auth registry receipt is missing or invalid"],
  ["replayed", "the output does not refer to the requested query, run and database origin"],
  ["early", "the registry reads do not bracket socket authentication"],
  ["changed", "the registry pair changed after authentication"],
] as const)("the decoder rejects a %s post-authentication registry sample", (fault, reason) => {
  const scenario = structuredClone(stagingFleet);
  const evidence = scenario.documents[0].registry?.[0];
  if (evidence?.after === undefined || evidence.socket === undefined) {
    throw new Error("fixture lacks its authenticated registry samples");
  }
  if (fault === "missing") {
    delete evidence.after;
  } else if (fault === "replayed") {
    evidence.after.receipt = evidence.receipt;
  } else if (fault === "early") {
    evidence.after.requestedAt = evidence.socket.observedAt - 1;
  } else {
    evidence.after = fixtureRegistrySample(
      scenario.runId,
      scenario.origin,
      productionReadIssue,
      "page-step-1-after-auth",
      { version: 25, creatable: 25 }
    );
  }
  expect(() => readScenario(scenario)).toThrow(reason);
});

test("production rejects a global flag despite a matching observed fleet", () => {
  const scenario = structuredClone(stagingFleet);
  scenario.deployment.health.document_delete = "on";
  for (const pod of scenario.deployment.health.fleet_pods) pod.document_delete = "on";
  const decoded = decodeStagingFleet(scenario);
  expect(decoded.status, decoded.stderr).toBe(3);
  expect(decoded.stderr).toContain("the health delete flag mode is invalid for the scenario");
});

test("production rejects a skipped Kubernetes read", () => {
  const scenario = {
    ...stagingFleet,
    deployment: { ...stagingFleet.deployment, kubernetes: { context: "none", skipped: true } },
  };
  const decoded = decodeStagingFleet(scenario);
  expect(decoded.status, decoded.stderr).toBe(3);
  expect(decoded.stderr).toContain(
    "the deployed scenario does not enumerate the healthy replica count"
  );
});

type StagingDeployment = typeof stagingFleet.deployment;
const badFleetCases: [string, (deployment: StagingDeployment) => void, string][] = [
  [
    "all ready pods use the S1 image while health reports S2",
    ({ kubernetes, releases }) => {
      for (const pod of kubernetes.pods) pod.digest = releases.s1.digest;
    },
    "image digest",
  ],
  [
    "one ready pod uses an unrelated image",
    ({ kubernetes }) => {
      kubernetes.pods[1].digest = `sha256:${"3".repeat(64)}`;
    },
    "image digest",
  ],
  [
    "health reports an older commit",
    ({ health }) => {
      health.commit = "a".repeat(40);
    },
    "health commit",
  ],
  [
    "fleet health reports an older commit",
    ({ health }) => {
      health.fleet_commit = "a".repeat(40);
    },
    "fleet commit",
  ],
  [
    "one pod reports an older commit",
    ({ health }) => {
      health.fleet_pods[1].commit = "a".repeat(40);
    },
    "pod commit",
  ],
  [
    "health and every pod agree on an older commit",
    ({ health }) => {
      const older = "a".repeat(40);
      health.commit = older;
      health.fleet_commit = older;
      for (const pod of health.fleet_pods) pod.commit = older;
    },
    "health commit",
  ],
  [
    "the release commit is missing",
    ({ releases }) => {
      Reflect.deleteProperty(releases.served, "commit");
    },
    "selected release commit",
  ],
  [
    "the release commit is abbreviated",
    ({ releases, health }) => {
      const short = "b".repeat(7);
      releases.served.commit = short;
      health.commit = short;
      health.fleet_commit = short;
      for (const pod of health.fleet_pods) pod.commit = short;
    },
    "selected release commit",
  ],
  [
    "the health roster omits a pod",
    ({ health }) => {
      health.fleet_pods.pop();
    },
    "replica count",
  ],
  [
    "the health roster names a pod outside the deployment",
    ({ health }) => {
      health.fleet_pods[1].pod = "unrelated-pod";
    },
    "pod roster",
  ],
  [
    "one pod reports a different mode",
    ({ health }) => {
      health.fleet_pods[1].document_delete = "off";
    },
    "delete flag mode",
  ],
  [
    "one pod reports a project key in place of a mode",
    ({ health }) => {
      health.fleet_pods[1].document_delete = "project:OTHER";
    },
    "delete flag",
  ],
];

for (const [name, change, reason] of badFleetCases) {
  test(`staging fleet is UNKNOWN when ${name}`, () => {
    const scenario = structuredClone(stagingFleet);
    change(scenario.deployment);
    const decoded = decodeStagingFleet(scenario);
    expect(decoded.status, decoded.stderr).toBe(3);
    expect(decoded.stdout.trim()).toBe("UNKNOWN");
    expect(decoded.stderr).toContain(reason);
  });
}

test("reads authentic stdout but refuses a different query, origin, output or psql result", () => {
  const scenario = run();
  const request = requestFor(scenario, digest(JSON.stringify(scenario)), null);
  const raw = output(...scenario.documents.flatMap((doc) => rows(doc)));
  const framed = Buffer.from(framedExport(raw, fixtureFence(scenario)));
  const names = namesFor(request, 1);
  const metadata = {
    schema: 1,
    runId: request.runId,
    readOrigin: request.readOrigin,
    sqlSha256: request.sqlSha256,
    requestRef: names.requestRef,
    outputRef: names.outputRef,
    psqlStatus: 0,
    stdoutBytes: framed.length,
    stdoutSha256: digest(framed),
    retry: null,
  };
  const complete = readReceipt(metadata, request, 1);
  const captured = splitPsqlOutput(checkedOutput(complete, framed));
  expect(captured.raw.toString("utf8")).toBe(raw);
  expect(verdict(scenario, captured.raw.toString("utf8"), captured.exportFence).verdict).toBe(
    "PASS"
  );
  for (const wrong of [
    { ...metadata, readOrigin: "https://wrong.example" },
    { ...metadata, sqlSha256: digest("a different query") },
    { ...metadata, outputRef: `${names.outputRef}-another` },
    { ...metadata, requestRef: `${names.requestRef}-another` },
    { ...metadata, psqlStatus: undefined },
  ]) {
    expect(() => readReceipt(wrong, request, 1)).toThrow();
  }
  const failed = readReceipt({ ...metadata, psqlStatus: 3 }, request, 1);
  expect(() => checkedOutput(failed, framed)).toThrow();
  const changed = Buffer.from(framed);
  changed[0] = 120;
  expect(() => checkedOutput(complete, changed)).toThrow();
  expect(() => checkedOutput(complete, framed.subarray(0, framed.length - 1))).toThrow();
  for (const text of [
    raw,
    framed.toString("utf8").slice(0, framed.lastIndexOf(fenceColumn)),
    framed.toString("utf8").slice(framed.indexOf("kind\tartifact_id")),
  ]) {
    const incomplete = Buffer.from(text);
    const received = readReceipt(
      { ...metadata, stdoutBytes: incomplete.length, stdoutSha256: digest(incomplete) },
      request,
      1
    );
    expect(() => splitPsqlOutput(checkedOutput(received, incomplete))).toThrow();
  }
});

test("wait and decode use the saved request without a slug and refuse invalid handoffs", () => {
  const directory = mkdtempSync(join(tmpdir(), "safe-delete-read-"));
  const tripwire = join(directory, "psql-launched");
  const psql = join(directory, "psql");
  const requestPath = join(directory, "read-request.json");
  const sqlPath = join(directory, "doc-updates-read.sql");
  const finalPath = join(directory, "final.json");
  const scenario = run();
  const raw = output(...scenario.documents.flatMap((doc) => rows(doc)));
  const fence = fixtureFence(scenario);
  const framed = framedExport(raw, fence);
  const env = {
    ...process.env,
    DISPATCH_CHECK_DIR: directory,
    DISPATCH_CHECK_MODE: "test",
    DISPATCH_CHECK_DATABASE_URL: "postgres://127.0.0.1:5432/test",
    DISPATCH_URL: scenario.origin,
    DISPATCH_CHECK_BEARER: "check-bearer-sentinel",
    DISPATCH_TOKEN: "dispatch-token-sentinel",
    DISPATCH_TOKEN_FILE: "dispatch-token-file-sentinel",
    DATABASE_URL: "database-url-sentinel",
    PATH: directory,
    TRIPWIRE: tripwire,
  };
  const invoke = (path: string, args: string[], environment = env) =>
    spawnSync(process.execPath, [fileURLToPath(new URL(path, import.meta.url)), ...args], {
      env: environment,
      encoding: "utf8",
    });
  const wait = (args: string[] = [], environment = env) =>
    invoke("./production-read.ts", ["wait", ...args], environment);
  const decode = (...args: string[]) => invoke("./decode-updates.ts", ["--from-artifact", ...args]);
  const refuseWait = (waiting: SpawnSyncReturns<string>, reason: string) => {
    expect(waiting.status, waiting.stderr).toBe(3);
    expect(waiting.stderr).toContain(reason);
    expect(existsSync(tripwire)).toBe(false);
  };
  const refuseDecode = (reason: string, ...args: string[]) => {
    const decoded = decode(...args);
    expect(decoded.status, decoded.stderr).toBe(3);
    expect(decoded.stderr).toContain(reason);
    expect(decoded.stdout.trim()).toBe("UNKNOWN");
    rmSync(finalPath);
  };
  try {
    const flock = Bun.which("flock");
    if (flock === null) throw new Error("the test-stack reader needs flock");
    symlinkSync(flock, join(directory, "flock"));
    writeFileSync(
      psql,
      [
        "#!/bin/sh",
        'while IFS= read -r line; do printf "%s\\n" "$line"; done > "$TRIPWIRE"',
        `test -z "\${DISPATCH_CHECK_BEARER+set}\${DISPATCH_TOKEN+set}\${DISPATCH_TOKEN_FILE+set}\${DISPATCH_CHECK_DATABASE_URL+set}\${DATABASE_URL+set}" || exit 7`,
        `printf '%s' '${framed}'`,
        "",
      ].join("\n"),
      { mode: 0o700 }
    );
    writeFileSync(join(directory, "scenario.json"), JSON.stringify(scenario), { mode: 0o600 });
    const requested = invoke("./production-read.ts", ["request"]);
    expect(requested.status, requested.stderr).toBe(0);
    const slug = requested.stdout.trim();
    expect(slug).not.toBe("");
    const expectedSql = readFileSync(sqlPath, "utf8");
    const statements = expectedSql.split(/;\n/).filter(Boolean);
    expect(statements.length).toBe(3);
    expect(statements[0]).toBe(statements[2]);
    expect(`${statements[1]};\n`).toBe(
      `select 'checkpoint' as kind, artifact_id, ceiling as version, null::bytea as bytes
from doc_checkpoints where artifact_id in ('${page}'::uuid, '${cli}'::uuid)
union all
select 'update', artifact_id, version, update from doc_updates where artifact_id in ('${page}'::uuid, '${cli}'::uuid)
order by artifact_id, kind, version;\n`
    );
    refuseWait(wait([`${slug}-wrong`]), "the output slug does not belong");
    refuseWait(
      wait([], { ...env, DISPATCH_URL: "http://127.0.0.1:8778" }),
      "the recorded scenario mode or origin differs"
    );
    refuseWait(
      wait([], {
        ...env,
        DISPATCH_CHECK_DATABASE_URL: "postgres://127.0.0.1:5432/test?hostaddr=192.0.2.1",
      }),
      "the test database URL has an unsupported connection parameter"
    );
    writeFileSync(sqlPath, "select 9999;\n");
    refuseWait(wait(), "the SQL");
    writeFileSync(sqlPath, expectedSql);
    const savedRequest = readFileSync(requestPath, "utf8");
    const alteredRequest = JSON.stringify({
      ...JSON.parse(savedRequest),
      scenarioSha256: "0".repeat(64),
    });
    writeFileSync(requestPath, alteredRequest);
    refuseWait(wait(), "the read request does not match this scenario");
    writeFileSync(requestPath, savedRequest);

    const waited = wait();
    expect(waited.status, waited.stderr).toBe(0);
    const submitted = readFileSync(tripwire, "utf8");
    expect(submitted).toBe(expectedSql);
    const stdoutPath = join(directory, `${slug}.stdout`);
    expect(readFileSync(stdoutPath, "utf8")).toBe(framed);
    refuseDecode("the output slug does not belong", `${slug}-wrong`);
    writeFileSync(requestPath, alteredRequest);
    refuseDecode("the read request does not match this scenario");
    writeFileSync(requestPath, savedRequest);
    writeFileSync(stdoutPath, framed.replace("artifact_id", "artifact_ix"));
    refuseDecode("the saved PostgreSQL stdout does not match its length and digest");
    writeFileSync(stdoutPath, framed);

    const decoded = decode();
    expect(decoded.status, decoded.stderr).toBe(0);
    expect(decoded.stdout.trim()).toBe("PASS");
    expect(JSON.parse(readFileSync(finalPath, "utf8"))).toMatchObject({
      verdict: "PASS",
      evidence: { outputRef: slug, sqlSha256: digest(expectedSql), exportFence: fence },
      documents: [
        { artifactId: page, texts: expected },
        { artifactId: cli, texts: expected },
      ],
    });
  } finally {
    rmSync(directory, { recursive: true });
  }
});
