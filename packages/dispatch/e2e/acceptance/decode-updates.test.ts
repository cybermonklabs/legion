import { expect, test } from "bun:test";
import { spawnSync } from "node:child_process";
import { existsSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { FRAGMENT_NAME } from "@legion/proof-editor/roots";
import { Y } from "@legion/proof-editor/sync-wire";
import { decodeEvidence } from "./decode-updates";
import {
  type Control,
  checkedOutput,
  digest,
  type Marker,
  namesFor,
  readReceipt,
  readScenario,
  requestFor,
  type Scenario,
  type ScenarioDocument,
} from "./production-read-evidence";

const page = "a0000000-0000-4000-8000-000000000001";
const cli = "b0000000-0000-4000-8000-000000000002";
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

function rows(doc: ScenarioDocument, markers: Marker[] = ["A", "C"], compact = false) {
  const state = new Y.Doc();
  const updates: string[] = [];
  for (const [index, marker] of markers.entries()) {
    const before = Y.encodeStateVector(state);
    append(state, doc.texts[marker]);
    state.getMap("non-document metadata").set("marker", doc.texts.D);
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

function verdict(scenario: Scenario, raw: string) {
  return decodeEvidence(readScenario(scenario), raw);
}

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
    }
  );
}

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
      if (marker === "D") doc.rawSocket = { status: 101, scope: "read-write", sent: true };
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
        if (marker === "D") doc.rawSocket = { status: 101, scope: "read-write", sent: true };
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

test("a Yjs edit parked behind a missing predecessor is UNKNOWN", () => {
  const scenario = run();
  const [first, second] = scenario.documents;
  const independent = new Y.Doc();
  append(independent, "not present in the read");
  const before = Y.encodeStateVector(independent);
  append(independent, first.texts.B);
  const parked = row(page, 3, Y.encodeStateAsUpdate(independent, before));
  const result = verdict(scenario, output(...rows(first), parked, ...rows(second)));
  expect(result.verdict).toBe("UNKNOWN");
  expect(result.documents[0]?.texts).toBeNull();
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
    ([first, second]: ReadRows) => output(...first, `update\t${page}\t3\t\\x80`, ...second),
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

test("uses the deployment record's ready pod roster to accept a staging read", () => {
  const scenario = run();
  const commit = "b".repeat(40);
  const image = `sha256:${"2".repeat(64)}`;
  const pods = [
    { name: "dispatch-0", phase: "Running", digest: image, ready: true },
    { name: "dispatch-1", phase: "Running", digest: image, ready: true },
  ];
  const fleet = pods.map(({ name }) => ({
    pod: name,
    commit,
    document_delete: "project:TEST",
  }));
  const deployment = {
    releases: {
      s1: { tag: "legion-envoy-v1.0.0", digest: `sha256:${"1".repeat(64)}` },
      s2: { tag: "legion-envoy-v2.0.0", digest: image },
    },
    health: { commit, fleet_commit: commit, fleet_pods: fleet },
    kubernetes: { replicas: 2, pods },
  };
  const staging: Scenario = {
    ...scenario,
    origin: "https://dispatch.staging.example",
    mode: "deployment",
    deployment,
  };
  expect(verdict(staging, output(...scenario.documents.flatMap((doc) => rows(doc)))).verdict).toBe(
    "PASS"
  );
  fleet.pop();
  expect(() => readScenario(staging)).toThrow();
});

test("reads authentic stdout but refuses a different query, origin, output or psql result", () => {
  const scenario = run();
  const request = requestFor(scenario, digest(JSON.stringify(scenario)), null);
  const raw = Buffer.from(output(...scenario.documents.flatMap((doc) => rows(doc))));
  const names = namesFor(request, 1);
  const metadata = {
    schema: 1,
    runId: request.runId,
    readOrigin: request.readOrigin,
    sqlSha256: request.sqlSha256,
    requestRef: names.requestRef,
    outputRef: names.outputRef,
    psqlStatus: 0,
    stdoutBytes: raw.length,
    stdoutSha256: digest(raw),
    retry: null,
  };
  const complete = readReceipt(metadata, request, 1);
  expect(verdict(scenario, checkedOutput(complete, raw)).verdict).toBe("PASS");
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
  expect(() => checkedOutput(failed, raw)).toThrow();
  const changed = Buffer.from(raw);
  changed[0] = 120;
  expect(() => checkedOutput(complete, changed)).toThrow();
  expect(() => checkedOutput(complete, raw.subarray(0, raw.length - 1))).toThrow();
});

test("the local wait never executes a substituted SQL file or leaves the test database", () => {
  const directory = mkdtempSync(join(tmpdir(), "safe-delete-read-"));
  const tripwire = join(directory, "psql-launched");
  const psql = join(directory, "psql");
  const scenario = run();
  const entry = fileURLToPath(new URL("./production-read.ts", import.meta.url));
  const env = {
    ...process.env,
    DISPATCH_CHECK_DIR: directory,
    DISPATCH_CHECK_MODE: "test",
    DISPATCH_CHECK_DATABASE_URL: "postgres://127.0.0.1:5432/test",
    DISPATCH_URL: scenario.origin,
    PATH: directory,
    TRIPWIRE: tripwire,
  };
  try {
    writeFileSync(psql, '#!/bin/sh\nprintf "launched\\n" > "$TRIPWIRE"\nexit 7\n', { mode: 0o700 });
    expect(spawnSync(psql, [], { env }).status).toBe(7);
    expect(existsSync(tripwire)).toBe(true);
    rmSync(tripwire);
    writeFileSync(join(directory, "scenario.json"), JSON.stringify(scenario), { mode: 0o600 });
    const request = spawnSync(process.execPath, [entry, "request"], { env, encoding: "utf8" });
    expect(request.status, request.stderr).toBe(0);
    const slug = request.stdout.trim();
    expect(slug).not.toBe("");
    const wait = [entry, "wait", slug];
    const wrongOrigin = spawnSync(process.execPath, wait, {
      env: { ...env, DISPATCH_URL: "http://127.0.0.1:8778" },
    });
    expect(wrongOrigin.status).toBe(3);
    expect(existsSync(tripwire)).toBe(false);
    const remoteDb = spawnSync(process.execPath, wait, {
      env: {
        ...env,
        DISPATCH_CHECK_DATABASE_URL: "postgres://127.0.0.1:5432/test?hostaddr=192.0.2.1",
      },
    });
    expect(remoteDb.status).toBe(3);
    expect(existsSync(tripwire)).toBe(false);
    writeFileSync(join(directory, "doc-updates-read.sql"), "select 9999;\n");
    const substituted = spawnSync(process.execPath, wait, { env });
    expect(substituted.status).toBe(3);
    expect(existsSync(tripwire)).toBe(false);
  } finally {
    rmSync(directory, { recursive: true });
  }
});
