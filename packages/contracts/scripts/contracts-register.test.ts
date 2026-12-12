import { describe, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  expandGlob,
  FIXTURE_REGISTER,
  FIXTURE_ROOTS,
  isGlob,
  loadRegister,
  REGISTER_DIR,
} from "./contracts-register";

const scratch = temporaryDirectories("contracts-register-");

/** A tree holding a directory and a file whose names hold `[`, beside a plain file. */
function bracketTree(): string {
  const root = scratch();
  mkdirSync(join(root, "doc[1]"));
  writeFileSync(join(root, "doc[1]/emitted.json"), "{}\n");
  writeFileSync(join(root, "a[b].json"), "{}\n");
  writeFileSync(join(root, "ab.json"), "{}\n");
  return root;
}

// A register path matches with `**`, `*` and `?` alone (expandGlob), so `[` is a character of a
// name, as globPattern reads it, and a path that holds one names that one file or directory.
describe("expandGlob", () => {
  test("a path holding [ names itself, a directory as well as a file", () => {
    const root = bracketTree();
    expect(isGlob("doc[1]")).toBe(false);
    expect(expandGlob(root, "doc[1]")).toEqual(["doc[1]"]);
    expect(expandGlob(root, "a[b].json")).toEqual(["a[b].json"]);
    expect(expandGlob(root, "a[c].json")).toEqual([]);
  });

  test("a glob of * or ? reads [ in a name as itself, never as a class", () => {
    const root = bracketTree();
    expect(expandGlob(root, "a[b]*")).toEqual(["a[b].json"]);
    expect(expandGlob(root, "doc[1]/*.json")).toEqual(["doc[1]/emitted.json"]);
    expect(expandGlob(root, "a?.json")).toEqual(["ab.json"]);
  });
});

/** A tree whose register files are `files`, by repository-relative path. */
function registerTree(files: Record<string, string>): string {
  const root = scratch();
  mkdirSync(join(root, REGISTER_DIR), { recursive: true });
  for (const [path, text] of Object.entries(files)) {
    mkdirSync(dirname(join(root, path)), { recursive: true });
    writeFileSync(join(root, path), text);
  }
  return root;
}

/** What loading the one register file `text` throws, or "" where it loads. */
function refusal(text: string): string {
  const root = registerTree({ [`${REGISTER_DIR}/fixture-fields.yaml`]: text });
  try {
    loadRegister(root);
    return "";
  } catch (error) {
    return error instanceof Error ? error.message : String(error);
  }
}

const COMMIT = "0123456789abcdef0123456789abcdef01234567";
const SHA256 = "0123456789abcdef".repeat(4);

// The fields the copy scan, the reader checks and the case tables read are one typed shape,
// parsed once: a row the reader cannot type is refused at load, naming the register file and the
// row, and never reaches a check.
describe("the register fields of the checkers, the case tables and the copy scan", () => {
  test("loads each field typed", () => {
    const root = registerTree({
      [`${REGISTER_DIR}/fixture-fields.yaml`]: `id: fixture-fields
root_name: ThingDocument
checks: {answers: [Thing], requests: [NewThing]}
report_off: {closed-objects: "the fixture's closed answer"}
cases:
  - {path: gomod/sign/testdata/cases/sign-rule.json, readers: [gomod/sign/sign_test.go, packages/x/sign.test.ts]}
copies:
  - {path: a.ts, symbol: Thing, schema: Thing, child: events}
  - {path: b.go, symbol: Thing, at: "type Thing struct {", schema: Thing, child: events}
kept_names:
  - {path: c.ts, symbol: Message, reason: "another concept"}
kept_matches:
  - {path: d.go, symbol: ReleasedName, schema: SearchOwner, reason: "another contract"}
  - path: e.go
    symbol: Frozen
    schema: Thing
    reason: "a former release's reader"
    frozen_reader: {release: legion-v1.0.0, provenance: {commit: ${COMMIT}}}
  - path: f.ts
    symbol: Frozen
    schema: Thing
    reason: "a former release's reader"
    frozen_reader: {release: legion-v1.0.0, provenance: {sha256: "${SHA256}"}}
`,
    });
    const [entry] = loadRegister(root);
    expect(entry?.root_name).toBe("ThingDocument");
    expect(entry?.checks).toEqual({ answers: ["Thing"], requests: ["NewThing"] });
    expect(entry?.report_off).toEqual({ "closed-objects": "the fixture's closed answer" });
    expect(entry?.cases).toEqual([
      {
        path: "gomod/sign/testdata/cases/sign-rule.json",
        readers: ["gomod/sign/sign_test.go", "packages/x/sign.test.ts"],
      },
    ]);
    expect(entry?.copies.map((row) => row.at)).toEqual([undefined, "type Thing struct {"]);
    expect(entry?.kept_names).toEqual([
      { path: "c.ts", symbol: "Message", reason: "another concept" },
    ]);
    expect(entry?.kept_matches.map((row) => row.frozen_reader?.provenance)).toEqual([
      undefined,
      { commit: COMMIT },
      { sha256: SHA256 },
    ]);
  });

  test("an entry that names none of them holds empty lists and no part off", () => {
    const [entry] = loadRegister(
      registerTree({ [`${REGISTER_DIR}/fixture-fields.yaml`]: "id: fixture-fields\n" })
    );
    expect(entry?.checks).toBeUndefined();
    expect(entry?.report_off).toEqual({});
    expect([entry?.cases, entry?.copies, entry?.kept_names, entry?.kept_matches]).toEqual([
      [],
      [],
      [],
      [],
    ]);
  });

  // A values output is JSON data a step emits, typed by the schema of the entry's document it
  // names; a generator's `with` names the other packages its script runs.
  test("loads a values output with its schema, and a generator's with list", () => {
    const [entry] = loadRegister(
      registerTree({
        [`${REGISTER_DIR}/fixture-fields.yaml`]: `id: fixture-fields
steps:
  - id: emit
    kind: emitter
    generator: {kind: npm, package: ajv, with: [ajv-formats], pin: package.json}
    run: "bun emit.ts --out {out}"
    inputs: {}
    outputs:
      - {path: doc.json}
      - {path: values.json, kind: values, schema: Thing}
`,
      })
    );
    expect(entry?.steps[0]?.generator.with).toEqual(["ajv-formats"]);
    expect(entry?.steps[0]?.outputs).toEqual([
      { path: "doc.json" },
      { path: "values.json", kind: "values", schema: "Thing" },
    ]);
  });

  const refused: [string, string, string[]][] = [
    [
      "a frozen_reader without provenance",
      "kept_matches:\n  - {path: d.go, symbol: Frozen, schema: Thing, reason: r, frozen_reader: {release: legion-v1.0.0}}\n",
      ["kept_matches[0].frozen_reader.provenance", "row d.go#Frozen", "provenance"],
    ],
    [
      "a frozen_reader whose commit is no 40-hex commit",
      "kept_matches:\n  - {path: d.go, symbol: Frozen, schema: Thing, reason: r, frozen_reader: {release: legion-v1.0.0, provenance: {commit: abc123}}}\n",
      ["kept_matches[0].frozen_reader.provenance", "row d.go#Frozen", "40 hex"],
    ],
    [
      "a frozen_reader whose sha256 is no 64-hex digest",
      `kept_matches:\n  - {path: d.go, symbol: Frozen, schema: Thing, reason: r, frozen_reader: {release: legion-v1.0.0, provenance: {sha256: "${SHA256.slice(1)}"}}}\n`,
      ["kept_matches[0].frozen_reader.provenance", "row d.go#Frozen", "64 hex"],
    ],
    [
      "a frozen_reader whose provenance names both a commit and a digest",
      `kept_matches:\n  - {path: d.go, symbol: Frozen, schema: Thing, reason: r, frozen_reader: {release: legion-v1.0.0, provenance: {commit: ${COMMIT}, sha256: "${SHA256}"}}}\n`,
      ["kept_matches[0].frozen_reader.provenance", "row d.go#Frozen"],
    ],
    [
      "a frozen_reader without its release",
      `kept_matches:\n  - {path: d.go, symbol: Frozen, schema: Thing, reason: r, frozen_reader: {provenance: {commit: ${COMMIT}}}}\n`,
      ["kept_matches[0].frozen_reader.release", "row d.go#Frozen"],
    ],
    [
      "a copies row without child",
      "copies:\n  - {path: a.ts, symbol: Thing, schema: Thing}\n",
      ["copies[0].child", "row a.ts#Thing"],
    ],
    [
      "a copies row without path",
      "copies:\n  - {path: a.ts, symbol: Thing, schema: Thing, child: events}\n  - {symbol: Other, schema: Thing, child: events}\n",
      ["copies[1].path", "row (no path)#Other"],
    ],
    [
      "a copies row without symbol",
      "copies:\n  - {path: a.ts, schema: Thing, child: events}\n",
      ["copies[0].symbol", "row a.ts#(no symbol)"],
    ],
    [
      "a copies row whose child is empty",
      'copies:\n  - {path: a.ts, symbol: Thing, schema: Thing, child: " "}\n',
      ["copies[0].child", "row a.ts#Thing"],
    ],
    [
      "a kept_names row without reason",
      "kept_names:\n  - {path: c.ts, symbol: Message}\n",
      ["kept_names[0].reason", "row c.ts#Message"],
    ],
    [
      "an empty report_off reason",
      'report_off: {closed-sets: ""}\n',
      ["report_off.closed-sets", "no reason"],
    ],
    [
      "a report_off part with no reason at all",
      "report_off:\n  closed-sets:\n",
      ["report_off.closed-sets", "no reason"],
    ],
    [
      "a report_off part that is no report part",
      'report_off: {closed-object: "a reason"}\n',
      ["report_off.closed-object", "closed-objects, closed-sets and unbounded-integers"],
    ],
    [
      "a cases row with no reader",
      "cases:\n  - {path: gomod/sign/testdata/cases/sign-rule.json, readers: []}\n",
      ["cases[0].readers", "row gomod/sign/testdata/cases/sign-rule.json"],
    ],
    [
      "a cases row whose reader is no Go or TypeScript test file",
      "cases:\n  - {path: gomod/sign/testdata/cases/sign-rule.json, readers: [gomod/sign/sign.go]}\n",
      ["cases[0].readers[0]", "_test.go"],
    ],
    [
      "a cases row whose table is not under testdata/cases",
      "cases:\n  - {path: gomod/sign/sign-rule.json, readers: [gomod/sign/sign_test.go]}\n",
      ["cases[0].path", "testdata/cases/<rule>.json"],
    ],
    [
      "a checks list that is no list of schema names",
      "checks: {answers: Thing}\n",
      ["checks.answers"],
    ],
    [
      "a values output that names no schema",
      `steps:\n  - {id: emit, kind: emitter, generator: {kind: npm, package: ajv, pin: package.json}, run: x, inputs: {}, outputs: [{path: values.json, kind: values}]}\n`,
      ["steps[0].outputs[0].schema", "names the schema"],
    ],
    [
      "an output that names a schema and is no values output",
      `steps:\n  - {id: emit, kind: emitter, generator: {kind: npm, package: ajv, pin: package.json}, run: x, inputs: {}, outputs: [{path: doc.json, schema: Thing}]}\n`,
      ["steps[0].outputs[0].schema", "kind: values"],
    ],
    [
      "an output of a kind that is not values",
      `steps:\n  - {id: emit, kind: emitter, generator: {kind: npm, package: ajv, pin: package.json}, run: x, inputs: {}, outputs: [{path: doc.json, kind: document, schema: Thing}]}\n`,
      ["steps[0].outputs[0].kind", "values"],
    ],
    [
      "a generator whose with is no list of packages",
      `steps:\n  - {id: emit, kind: emitter, generator: {kind: npm, package: ajv, with: ajv-formats, pin: package.json}, run: x, inputs: {}, outputs: [{path: doc.json}]}\n`,
      ["steps[0].generator.with"],
    ],
    ["an empty root_name", 'root_name: " "\n', ["root_name", "an empty value"]],
  ];
  for (const [name, fields, named] of refused) {
    test(`refuses ${name}, naming the entry and the row`, () => {
      const message = refusal(`id: fixture-fields\n${fields}`);
      expect(message).toContain(`${REGISTER_DIR}/fixture-fields.yaml is not a register entry`);
      for (const part of named) expect(message).toContain(part);
    });
  }
});

describe("the replay register fields", () => {
  test("loads pin and record only for replay, including a named pin beside its entry", () => {
    const pin = `${FIXTURE_ROOTS[1]}/fixture-replay.pin`;
    const root = registerTree({
      [`${FIXTURE_ROOTS[1]}/fixture-replay.yaml`]: `id: fixture-replay
compatibility: replay
pin: ${pin}
record: go run ./record
`,
      [pin]: "fixture:replay/test@2\n",
    });
    const [entry] = loadRegister(root, FIXTURE_REGISTER);
    expect(entry?.pin).toBe(pin);
    expect(entry?.record).toBe("go run ./record");
    expect(loadRegister(root)).toEqual([]);
  });

  test.each(["pin", "record"] as const)("refuses replay without %s, naming the field", (field) => {
    const fields = { pin: "fixture.pin", record: "go run ./record" };
    const message = refusal(
      `compatibility: replay\n${Object.entries(fields)
        .filter(([name]) => name !== field)
        .map(([name, value]) => `${name}: ${value}\n`)
        .join("")}`
    );
    expect(message).toContain(`at ${field}`);
    expect(message).toContain("replay");
  });

  test.each(["pin", "record"] as const)("refuses %s on every other compatibility", (field) => {
    for (const compatibility of ["oasdiff", "corpus", "cases", '{none: "one reader"}', undefined]) {
      const message = refusal(
        `${compatibility === undefined ? "" : `compatibility: ${compatibility}\n`}${field}: fixture\n`
      );
      expect(message).toContain(`at ${field}`);
      expect(message).toContain("only");
    }
  });

  test.each(["", "/absolute.pin", "../outside.pin", "pins/../outside.pin"])(
    "refuses a pin that is not a repository-relative file: %s",
    (pin) => {
      expect(
        refusal(`compatibility: replay\npin: ${JSON.stringify(pin)}\nrecord: go run ./record\n`)
      ).toContain("at pin");
    }
  );

  test("still refuses an unclaimed non-register file beside an entry", () => {
    const root = registerTree({
      [`${REGISTER_DIR}/fixture.yaml`]: "id: fixture\n",
      [`${REGISTER_DIR}/stray.pin`]: "unclaimed\n",
    });
    expect(() => loadRegister(root)).toThrow(`${REGISTER_DIR}/stray.pin is not a register file`);
  });
});

// The fixture register is the production register with each entry of the two fixture roots
// beside it, read by the same reader; the production register alone is what `bun run contracts`
// and `bun run contracts:check` read.
describe("the fixture register", () => {
  const entry = (id: string) => `id: ${id}\n`;

  test("reads the fixture roots beside the production register, which reads none of them", () => {
    const [first, second] = FIXTURE_ROOTS;
    const root = registerTree({
      [`${REGISTER_DIR}/production-entry.yaml`]: entry("production-entry"),
      [`${first}/first-fixture.yaml`]: entry("first-fixture"),
      [`${second}/second-fixture.yaml`]: entry("second-fixture"),
    });
    expect(loadRegister(root).map((found) => found.file)).toEqual([
      `${REGISTER_DIR}/production-entry.yaml`,
    ]);
    expect(loadRegister(root, FIXTURE_REGISTER).map((found) => found.file)).toEqual([
      `${REGISTER_DIR}/production-entry.yaml`,
      `${first}/first-fixture.yaml`,
      `${second}/second-fixture.yaml`,
    ]);
  });

  test("a fixture root the tree does not hold holds no entry", () => {
    const root = registerTree({
      [`${REGISTER_DIR}/production-entry.yaml`]: entry("production-entry"),
    });
    expect(loadRegister(root, FIXTURE_REGISTER).map((found) => found.id)).toEqual([
      "production-entry",
    ]);
  });

  test("refuses a fixture entry that takes a production entry's id, naming both files", () => {
    const [first] = FIXTURE_ROOTS;
    const root = registerTree({
      [`${REGISTER_DIR}/dispatch-api-v2.yaml`]: entry("dispatch-api-v2"),
      [`${first}/dispatch-api-v2.yaml`]: entry("dispatch-api-v2"),
    });
    expect(() => loadRegister(root, FIXTURE_REGISTER)).toThrow(
      `${first}/dispatch-api-v2.yaml takes the id dispatch-api-v2 of ${REGISTER_DIR}/dispatch-api-v2.yaml`
    );
  });

  test("a fixture root is read by the same reader, so a misspelled key there fails its load", () => {
    const [first] = FIXTURE_ROOTS;
    const root = registerTree({
      [`${REGISTER_DIR}/production-entry.yaml`]: entry("production-entry"),
      [`${first}/first-fixture.yaml`]: "id: first-fixture\nreport-off: {}\n",
    });
    expect(() => loadRegister(root, FIXTURE_REGISTER)).toThrow(
      `${first}/first-fixture.yaml is not a register entry`
    );
  });
});
