import { beforeAll, describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { cases } from "@legion/test-fixtures/contracts";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { Ajv2020 } from "ajv/dist/2020";
import { entryReportProblems, reportOf } from "../../../scripts/contracts/report";
import { runSteps } from "../../../scripts/contracts/steps";
import { componentRef, opened, readerAjv } from "./contracts-ajv";
import {
  type Entry,
  FIXTURE_REGISTER,
  fileId,
  loadRegister,
  parseRegisterFile,
} from "./contracts-register";

// The reader checks of docs/contracts.md, "Readers check what they read", with the command's Ajv
// setup (contracts-ajv.ts). The rows of the fixture contract read the reader module its
// register entry's steps write: this file's setup runs those steps, through the fixture register,
// as `bun run contracts` runs a step, into a directory of its own, and no command writes the
// fixture's module into the tree.

const root = resolve(import.meta.dir, "../../..");
const FIXTURE = "contracts-fixture";
const MODULE = `packages/contracts/generated/${FIXTURE}`;
const V2 = "packages/contracts/generated/dispatch-api-v2/openapi.json";

type Guard = (value: unknown) => boolean;
interface Document {
  components: { schemas: Record<string, Record<string, unknown>> };
}

let out: string;
let entry: Entry;
let document: Document;
let guards: Record<string, Guard>;

/** Each component of `document` the command's Ajv cannot compile from the resource `which` holds,
 * with what Ajv says. */
function uncompiled(id: string, compiled: object, which: "document" | "answers"): string[] {
  const { ajv, resources } = readerAjv(id, compiled);
  return Object.keys((compiled as Document).components.schemas).flatMap((name) => {
    try {
      return typeof ajv.getSchema(componentRef(resources[which], name)) === "function"
        ? []
        : [`${name}: no validator`];
    } catch (error) {
      return [`${name}: ${error instanceof Error ? error.message : String(error)}`];
    }
  });
}

// The setup takes a whole OpenAPI document as one resource and compiles each of its
// component schemas by pointer, as the document states it and opened.
describe("the command's Ajv setup", () => {
  test("compiles every component of the committed /api/v2 document", () => {
    const v2: Document = JSON.parse(readFileSync(join(root, V2), "utf8"));
    expect(Object.keys(v2.components.schemas).length).toBeGreaterThan(400);
    expect(uncompiled("dispatch-api-v2", v2, "document")).toEqual([]);
    expect(uncompiled("dispatch-api-v2", v2, "answers")).toEqual([]);
  }, 120_000);

  // The control: strict mode refuses the document's own keys unless they are vocabulary, at the
  // first compile of a schema of the resource.
  test("an Ajv without the OpenAPI vocabulary refuses the document on openapi", () => {
    const v2: Document = JSON.parse(readFileSync(join(root, V2), "utf8"));
    const bare = new Ajv2020({ strict: true, discriminator: true });
    bare.addSchema({ ...v2, $id: "urn:contracts:dispatch-api-v2" });
    const [first = ""] = Object.keys(v2.components.schemas);
    expect(() => bare.getSchema(componentRef("urn:contracts:dispatch-api-v2", first))).toThrow(
      'strict mode: unknown keyword: "openapi"'
    );
  });

  test("opens every closed object at every depth, and nothing else", () => {
    const closed = {
      additionalProperties: false,
      properties: {
        inner: { additionalProperties: false, type: "object" },
        list: { items: [{ additionalProperties: false }] },
        free: { additionalProperties: { type: "string" } },
      },
    };
    expect(opened(closed)).toEqual({
      properties: {
        inner: { type: "object" },
        list: { items: [{}] },
        free: { additionalProperties: { type: "string" } },
      },
    });
  });
});

const THING = { id: "first", count: 1, state: "new", label: { key: "colour" } };
const RECEIPT = { id: "receipt", label: { key: "colour" } };

// The rows of the fixture contract, whose reader module this scope's setup builds with the steps
// of the entry that write under it, leaving out its Go types step (contracts-gotypes.test.ts).
// The fixture's emitter step is Go, `go run` cold in a fresh Go cache, then gen-reader.ts: the
// hook's own guard is the 120 s the fixture register's emitter rows keep. The setup rows above
// build nothing, so a setup that breaks the build still fails them by their own names.
describe("the fixture contract", () => {
  out = temporaryDirectory("contracts-ajv");
  beforeAll(async () => {
    const found = loadRegister(root, FIXTURE_REGISTER).find((each) => fileId(each) === FIXTURE);
    if (found === undefined) throw new Error(`the fixture register holds no ${FIXTURE} entry`);
    entry = found;
    runSteps(
      entry.steps
        .filter((step) => step.outputs.every(({ path }) => path.startsWith(`${MODULE}/`)))
        .map((step) => ({ ...step, entries: [entry.file] })),
      root,
      out,
      { overlay: false }
    );
    document = JSON.parse(readFileSync(join(out, MODULE, "openapi.json"), "utf8"));
    // The module exists only once the steps above wrote it, under this scope's own directory.
    guards = await import(join(out, MODULE, "check.js"));
  }, 120_000);

  // The fixture's answer checks, from its check.js. Receipt is closed in the document and
  // Thing is open; Thing's state is an open set, `type: string` with `x-extensible-enum`.
  describe("the fixture's answer checks", () => {
    const rows: [string, string, unknown, boolean][] = [
      ["an answer as the document states it", "isThing", THING, true],
      ["an open answer with a member it does not name", "isThing", { ...THING, later: true }, true],
      [
        "a closed answer with a member it does not name",
        "isReceipt",
        { ...RECEIPT, later: 1 },
        true,
      ],
      [
        "a closed component of an answer with a member it does not name",
        "isReceipt",
        { ...RECEIPT, label: { key: "colour", later: 1 } },
        true,
      ],
      [
        "an open set's value its list does not name",
        "isThing",
        { ...THING, state: "archived" },
        true,
      ],
      ["an answer without a required member", "isThing", { count: 1, state: "new" }, false],
      ["an answer with a member of another type", "isThing", { ...THING, count: "1" }, false],
      ["an open set's value of another type", "isThing", { ...THING, state: 3 }, false],
      [
        "a closed answer whose closed component lacks a required member",
        "isReceipt",
        { ...RECEIPT, label: { value: "green" } },
        false,
      ],
    ];
    for (const [name, guard, value, want] of rows) {
      test(`${want ? "takes" : "refuses"} ${name} (${guard})`, () => {
        expect(guards[guard]?.(value)).toBe(want);
      });
    }

    // The controls: the same value refused by a check compiled from the document as the writer
    // emits it, and by one whose open set is an `enum`.
    test("a check compiled from the closed document refuses the member the answer check takes", () => {
      const { ajv, resources } = readerAjv(FIXTURE, document);
      const closed = ajv.getSchema(componentRef(resources.document, "Receipt"));
      expect(closed?.({ ...RECEIPT, later: 1 })).toBe(false);
      expect(closed?.(RECEIPT)).toBe(true);
    });

    test("an enum in place of x-extensible-enum refuses the value the open set takes", () => {
      const thing = document.components.schemas.Thing as {
        properties: { state: Record<string, unknown> };
      };
      const { "x-extensible-enum": values, ...state } = thing.properties.state;
      const enumerated = structuredClone(document);
      (enumerated.components.schemas.Thing as typeof thing).properties.state = {
        ...state,
        enum: values,
      };
      const { ajv, resources } = readerAjv(FIXTURE, enumerated);
      const check = ajv.getSchema(componentRef(resources.answers, "Thing"));
      expect(check?.(THING)).toBe(true);
      expect(check?.({ ...THING, state: "archived" })).toBe(false);
    });

    test("check.js holds the entry's checks alone", () => {
      expect(Object.keys(guards).sort()).toEqual(["isReceipt", "isRequestNewThing", "isThing"]);
    });
  });

  // Label is a component the request NewThing and the answer Receipt share, closed in the
  // document. A request stays as the writer emits it.
  describe("a request check", () => {
    test("a shared component is open as an answer and strict as a request", () => {
      const label = { key: "colour", later: 1 };
      expect(guards.isReceipt?.({ ...RECEIPT, label })).toBe(true);
      expect(guards.isRequestNewThing?.({ label })).toBe(false);
      expect(guards.isRequestNewThing?.({ label: { key: "colour" } })).toBe(true);
      expect(guards.isRequestNewThing?.({ label: { key: "colour" }, later: 1 })).toBe(false);
    });
  });

  /** The fixture's entry with its report parts `off`, each with a reason. */
  function withOff(...off: string[]): Entry {
    return {
      ...entry,
      report_off: Object.fromEntries(off.map((part) => [part, `${part} is off in this row`])),
    };
  }

  /** The fixture's document with an int64 member that has no maximum, and a closed set, planted in
   * its open answer. */
  function planted(): Document {
    const changed = structuredClone(document);
    const thing = changed.components.schemas.Thing as { properties: Record<string, unknown> };
    thing.properties.total = { type: "integer", format: "int64" };
    thing.properties.kind = { type: "string", enum: ["a", "b"] };
    return changed;
  }

  // The report's three parts, each on unless the entry turns it off with its own reason.
  describe("the report of the fixture contract", () => {
    test("finds the closed answer and its closed component, and no request", () => {
      expect(reportOf(document)).toEqual([
        {
          part: "closed-objects",
          schema: "#/components/schemas/Receipt",
          at: ["#/components/schemas/Receipt"],
        },
        {
          part: "closed-objects",
          schema: "#/components/schemas/Label",
          at: ["#/components/schemas/Label"],
        },
      ]);
    });

    test("passes with closed-objects off with its reason, as the fixture entry keeps it", () => {
      expect(Object.keys(entry.report_off)).toEqual(["closed-objects"]);
      expect(entryReportProblems(entry, new Map([[MODULE, document]]))).toEqual([]);
    });

    test("an unbounded int64 still fails while closed-sets is off", () => {
      const problems = entryReportProblems(
        withOff("closed-objects", "closed-sets"),
        new Map([[MODULE, planted()]])
      );
      expect(problems).toEqual([
        expect.objectContaining({
          kind: "report",
          entry: FIXTURE,
          message: expect.stringContaining(
            "unbounded-integers: #/components/schemas/Thing of packages/contracts/generated/contracts-fixture"
          ),
        }),
      ]);
      expect(problems[0]?.message).toContain("#/components/schemas/Thing/properties/total");
    });

    test("names each part that is on, and none that is off", () => {
      const parts = (...off: string[]) =>
        entryReportProblems(withOff(...off), new Map([[MODULE, planted()]]))
          .map((problem) => problem.message.split(":")[1]?.trim())
          .sort();
      expect(parts()).toEqual([
        "closed-objects",
        "closed-objects",
        "closed-sets",
        "unbounded-integers",
      ]);
      expect(parts("unbounded-integers")).toEqual([
        "closed-objects",
        "closed-objects",
        "closed-sets",
      ]);
    });

    test("a part off with no reason is refused, naming the part", () => {
      const text = readFileSync(join(root, entry.file), "utf8").replace(
        /closed-objects: ".*"/,
        "closed-objects:"
      );
      expect(() => parseRegisterFile(entry.file, text)).toThrow(
        "a report part is off with no reason"
      );
    });
  });

  /** A case of the table of integer bounds and null lists: an answer to GET /things/{id}, and,
   * for these rows alone, the report to run on the fixture's document with Thing.count's maximum
   * as emitted, removed, or set to a number, with the places unbounded-integers then finds. */
  interface BoundsAndListsInput {
    body: unknown;
    typescriptReport?: {
      countMaximum: "as emitted" | "removed" | number;
      unboundedIntegers: string[];
    };
  }

  // The rules of docs/contracts.md, "Integer bounds and null lists", held by one table that
  // TestIntegerBoundsAndNullListsAsSharedCases in packages/envoy/contracttest reads too. Each
  // case's input body is an answer to the fixture's open Thing, whose list is never null, whose
  // nullable_list may be, and whose count has a maximum. Its want is whether the reader module's
  // isThing takes the answer and, where it does, the value the reader
  // holds after the check. Where the input names a typescriptReport, the row also runs the
  // report on a copy of the fixture's document with count's maximum as it names.
  describe("integer bounds and null lists", () => {
    cases("packages/test-fixtures/testdata/cases/integer-bounds-and-null-lists.json", (input) => {
      const { body, typescriptReport } = input as BoundsAndListsInput;
      if (typescriptReport !== undefined) {
        const changed = structuredClone(document);
        const thing = changed.components.schemas.Thing as {
          properties: { count: { maximum?: number } };
        };
        const { countMaximum, unboundedIntegers } = typescriptReport;
        if (countMaximum === "removed") delete thing.properties.count.maximum;
        else if (typeof countMaximum === "number") thing.properties.count.maximum = countMaximum;
        expect(
          reportOf(changed)
            .filter(({ part }) => part === "unbounded-integers")
            .flatMap(({ at }) => at)
        ).toEqual(unboundedIntegers);
      }
      return guards.isThing?.(body) === true ? { accepted: true, body } : { accepted: false };
    });
  });

  // The data of the fixture's values output, which the index exports typed.
  describe("the fixture's reader module", () => {
    test("exports the types, a guard of each check, and the values of its values output", async () => {
      const index = await import(join(out, MODULE, "index.ts"));
      const values = JSON.parse(readFileSync(join(out, MODULE, "values.json"), "utf8"));
      expect(index.values).toEqual(values);
      expect(index.isThing(index.values)).toBe(true);
      expect(Object.keys(index).sort()).toEqual([
        "isReceipt",
        "isRequestNewThing",
        "isThing",
        "values",
      ]);
    });
  });
});
