import { expect, test } from "bun:test";
import { z } from "zod";
import {
  experimentIdSchema,
  experimentScopeOf,
  receiptSchema,
  type Scope,
  SelectionError,
  scopeSchema,
  selectionFrom,
  selectionParams,
} from "./contract";

const window = { from: "2025-02-13T11:41:00.000Z", to: "2025-02-14T11:41:00.000Z" };
const experimentIds = ["sample-run-7", "Trial_A", "trial_a"];

function select(query: string) {
  return selectionFrom(new URLSearchParams(query));
}

test("round-trips repeated experiment parameters in first selection order", () => {
  const selection = select(
    `experiment=sample-run-7&experiment=Trial_A&experiment=sample-run-7&experiment=trial_a&${new URLSearchParams(window)}`
  );
  expect(selection).toEqual({ scope: { kind: "experiments", ids: experimentIds }, window });
  const params = selectionParams(selection);
  expect([...params]).toEqual([
    ["from", window.from],
    ["to", window.to],
    ["experiment", "sample-run-7"],
    ["experiment", "Trial_A"],
    ["experiment", "trial_a"],
  ]);
  expect(selectionFrom(params)).toEqual(selection);
});

test("serializes an experiment selection without duplicate parameters", () => {
  const params = selectionParams({
    scope: { kind: "experiments", ids: ["Trial_A", "sample-run-7", "Trial_A"] },
    window,
  });
  expect(params.getAll("experiment")).toEqual(["Trial_A", "sample-run-7"]);
  expect(params.has("scope")).toBe(false);
});

test("refuses to serialize an empty experiment selection as an unscoped URL", () => {
  expect(() => selectionParams({ scope: { kind: "experiments", ids: [] }, window })).toThrow(
    SelectionError
  );
});

test("validates the strict experiment scope wire shape", () => {
  const scope: Scope = { kind: "experiments", ids: experimentIds };
  expect(scopeSchema.parse(scope)).toEqual(scope);
  for (const invalid of [
    { kind: "experiment", ids: experimentIds },
    { kind: "experiments" },
    { ...scope, ids: [] },
    { ...scope, ids: "sample-run-7" },
    { ...scope, project: "DEMO" },
    { ...scope, ids: ["../trial"] },
  ]) {
    expect(scopeSchema.safeParse(invalid).success).toBe(false);
  }
});

test("includes the experiment scope in the generated receipt JSON schema", () => {
  const scope = z.toJSONSchema(receiptSchema, { target: "draft-2020-12" }).properties?.scope;
  const experiment =
    typeof scope === "object"
      ? scope.oneOf?.find(
          (branch) => typeof branch === "object" && branch.required?.includes("ids")
        )
      : undefined;
  expect(experiment).toMatchObject({
    type: "object",
    additionalProperties: false,
    required: ["kind", "ids"],
    properties: {
      kind: { const: "experiments" },
      ids: { type: "array", minItems: 1, items: { type: "string", pattern: expect.any(String) } },
    },
  });
});

test("a receipt may state its work rule as plain text apart from its coverage", () => {
  const receipt = {
    scope: { kind: "all" },
    window,
    label: "All projects",
    generation: "generation-1",
    publishedAt: window.to,
    coverage: [
      { source: "read model", host: null, through: window.to, state: "complete", detail: null },
    ],
    refreshError: null,
  };
  const rule = "Each session's work counts once in each total.";
  expect(receiptSchema.parse({ ...receipt, workRule: rule }).workRule).toBe(rule);
  expect(receiptSchema.parse(receipt).workRule).toBeUndefined();
  for (const workRule of ["", null, ["text"]])
    expect(receiptSchema.safeParse({ ...receipt, workRule }).success).toBe(false);
});

test.each(["root=DEMO-1", "related=DEMO-2", "project=DEMO", "scope=all"])(
  "refuses to combine an experiment with %s",
  (selector) => {
    expect(() => select(`experiment=sample-run-7&${selector}`)).toThrow(SelectionError);
  }
);

test("exports a case-preserving experiment identifier validator", () => {
  for (const id of experimentIds) expect(experimentIdSchema.parse(id)).toBe(id);
  for (const id of ["", ".", "..", "../trial", "a/b", "a\\b", "a%2Fb", "a b", "a\n", "a,b"]) {
    expect(experimentIdSchema.safeParse(id).success).toBe(false);
  }
});

test.each(["", "%2e%2e%2ftrial", "a%5cb", "a%252Fb", "a%2Cb"])(
  "refuses malformed experiment parameter %j without echoing it",
  (value) => {
    expect(() => select(`experiment=sample-run-7&experiment=${value}`)).toThrow(
      /^Use valid scope identifiers\.$/
    );
  }
);

test("one experiment value of the form <KEY>/experiment:<id> selects that project's label, and round-trips", () => {
  const selection = select(`experiment=ACME%2Fexperiment%3Aexp-a&${new URLSearchParams(window)}`);
  expect(selection).toEqual({
    scope: { kind: "label", project: "ACME", label: "experiment:exp-a" },
    window,
  });
  const params = selectionParams(selection);
  expect([...params]).toEqual([
    ["from", window.from],
    ["to", window.to],
    ["experiment", "ACME/experiment:exp-a"],
  ]);
  expect(selectionFrom(params)).toEqual(selection);
  expect(experimentScopeOf(["ACME/experiment:exp-a"])).toEqual(selection.scope);
  expect(experimentScopeOf(["exp-a"])).toEqual({ kind: "experiments", ids: ["exp-a"] });
});

test.each(["root=ACME-1", "related=ACME-2", "project=ACME", "scope=all"])(
  "refuses to combine a label with %s",
  (selector) => {
    expect(() => select(`experiment=ACME%2Fexperiment%3Aexp-a&${selector}`)).toThrow(
      SelectionError
    );
  }
);

test.each([
  "acme/experiment:exp-a",
  "ACME/experiment:Exp-A",
  "ACME/experiment:e",
  "ACME/type:proof",
  "ACME/experiment:exp-a/b",
  "/experiment:exp-a",
  "ACME/",
])("refuses the malformed label %j with the scope identifier error", (value) => {
  expect(() => select(`experiment=${encodeURIComponent(value)}`)).toThrow(
    /^Use valid scope identifiers\.$/
  );
});

test("a label among several experiment values is not a label: the set fails the ID rule", () => {
  expect(() =>
    select(`experiment=exp-b&experiment=${encodeURIComponent("ACME/experiment:exp-a")}`)
  ).toThrow(/^Use valid scope identifiers\.$/);
});

test("validates the strict label scope wire shape", () => {
  const scope: Scope = { kind: "label", project: "ACME", label: "experiment:exp-a" };
  expect(scopeSchema.parse(scope)).toEqual(scope);
  for (const invalid of [
    { kind: "label", project: "ACME" },
    { kind: "label", label: "experiment:exp-a" },
    { ...scope, ids: ["exp-a"] },
    { ...scope, label: "experiment:exp-a\n" },
    { ...scope, project: "acme" },
  ]) {
    expect(scopeSchema.safeParse(invalid).success).toBe(false);
  }
});

test("refuses a misspelled scope mode", () => {
  expect(() => select("scope=experiments")).toThrow(expect.objectContaining({ field: "scope" }));
});

test.each([
  {
    query: "root=DEMO-1&related=OTHER-2&related=DEMO-1",
    scope: { kind: "roots", roots: ["DEMO-1", "OTHER-2"] },
  },
  { query: "project=DEMO", scope: { kind: "project", project: "DEMO" } },
  { query: "scope=all", scope: { kind: "all" } },
  { query: "", scope: { kind: "all" } },
] satisfies { query: string; scope: Scope }[])(
  "preserves existing scope at %j",
  ({ query, scope }) => {
    const selection = select(query);
    expect(selection).toEqual({ scope, window: { hours: 24 } });
    expect(selectionParams(selection).get("hours")).toBe("24");
    expect(selectionFrom(selectionParams(selection))).toEqual(selection);
  }
);
