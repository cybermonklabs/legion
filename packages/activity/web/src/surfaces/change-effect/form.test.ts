import { expect, test } from "bun:test";
import { parseEffectForm, readEffectRoute } from "./form";

const revision = "0123456789abcdef0123456789abcdef01234567";
const changeAt = "2025-01-08T09:10:11.123Z";

function comparisonForm() {
  const form = new FormData();
  for (const [name, value] of Object.entries({
    repository: "  Owner/Example  ",
    changeKind: "deploy",
    changeAt,
    revision,
    number: "42",
    destination: "production",
    metric: "ci-wait",
    "baseline.from": "2025-01-01T00:00:00Z",
    "baseline.to": "2025-01-08T00:00:00Z",
    "comparison.from": "2025-01-09T00:00:00Z",
    "comparison.to": "2025-01-16T00:00:00Z",
    cutoff: "2025-01-16T23:00:00Z",
    "criteria.medianPercent": "75",
    "criteria.medianMinutes": "",
    "criteria.minSamples": "20",
    "criteria.maxMissingPercent": "0",
    "criteria.sourceKind": "change-record",
    "criteria.source": "https://example.com/criteria",
    root: "DEMO-1",
  })) {
    form.set(name, value);
  }
  return form;
}

test("a deploy marker prefills the change and does not run the historical case", () => {
  const route = readEffectRoute(
    `?root=DEMO-1&hours=24&case=example&repository=owner%2Fexample&changeKind=deploy&changeAt=${changeAt}&revision=${revision}&number=42`
  );
  expect(route).toEqual({
    caseId: null,
    draft: { repository: "owner/example", changeKind: "deploy", changeAt, revision, number: "42" },
  });
});

test("an observed deployment marker prefills the exact Dispatch program", () => {
  const route = readEffectRoute(
    `?root=DEMO-1&changeKind=deploy&destination=program%3Aapi&changeAt=${changeAt}`
  );
  expect(route.draft).toEqual({ changeKind: "deploy", destination: "program:api", changeAt });
});

test("a case link runs the case without treating the shell selection as an override", () => {
  expect(readEffectRoute("?project=DEMO&hours=168&case=example")).toEqual({
    caseId: "example",
    draft: {},
  });
});

test("a partial merge marker prefills only its supplied fields", () => {
  expect(readEffectRoute("?changeKind=merge&number=42&root=DEMO-1")).toEqual({
    caseId: null,
    draft: { changeKind: "merge", number: "42" },
  });
});

test("hand entry keeps UTC instants and zero criteria without adding a shell filter", () => {
  const result = parseEffectForm(comparisonForm());
  expect(result.success).toBe(true);
  if (!result.success) throw result.error;
  expect(result.data).toEqual({
    repository: "owner/example",
    changeKind: "deploy",
    changeAt,
    revision,
    number: 42,
    destination: "production",
    metric: "ci-wait",
    baseline: { from: "2025-01-01T00:00:00Z", to: "2025-01-08T00:00:00Z" },
    comparison: { from: "2025-01-09T00:00:00Z", to: "2025-01-16T00:00:00Z" },
    cutoff: "2025-01-16T23:00:00Z",
    criteria: {
      medianPercent: 75,
      medianMinutes: null,
      minSamples: 20,
      maxMissingPercent: 0,
      sourceKind: "change-record",
      source: "https://example.com/criteria",
    },
  });
});

test("a stated tail limit can be used without a median limit", () => {
  const form = comparisonForm();
  form.set("criteria.medianPercent", "");
  form.set("criteria.p90Percent", "100");
  const result = parseEffectForm(form);
  expect(result.success).toBe(true);
  if (!result.success) throw result.error;
  expect(result.data.criteria).toEqual({
    medianPercent: null,
    medianMinutes: null,
    p90Percent: 100,
    minSamples: 20,
    maxMissingPercent: 0,
    sourceKind: "change-record",
    source: "https://example.com/criteria",
  });
});

test("criteria from a change record require a source link, while reader criteria do not", () => {
  const form = comparisonForm();
  form.delete("criteria.source");
  const record = parseEffectForm(form);
  expect(record.success).toBe(false);
  if (record.success) throw new Error("The form accepted an unsourced change record.");
  expect(record.error.issues.map(({ path }) => path.join("."))).toContain("criteria.source");

  form.set("criteria.sourceKind", "reader");
  const reader = parseEffectForm(form);
  if (!reader.success) throw reader.error;
  expect(reader.data.criteria).toMatchObject({ sourceKind: "reader", source: null });
});

test("workflow duration sends the selected event and exact head branch", () => {
  const form = comparisonForm();
  form.set("metric", "workflow-duration");
  form.set("workflow", ".github/workflows/checks.yml");
  form.set("workflowEvent", "push");
  form.set("workflowBranch", "main");
  const result = parseEffectForm(form);
  expect(result.success).toBe(true);
  if (!result.success) throw result.error;
  expect(result.data).toMatchObject({
    workflow: ".github/workflows/checks.yml",
    workflowEvent: "push",
    workflowBranch: "main",
  });

  form.set("workflowBranch", "");
  const allBranches = parseEffectForm(form);
  if (!allBranches.success) throw allBranches.error;
  expect(allBranches.data.workflowBranch).toBeUndefined();

  form.delete("workflowEvent");
  expect(parseEffectForm(form).success).toBe(false);
});

test.each([
  ["changeAt", "2025-01-08T09:10:11", "changeAt"],
  ["baseline.to", "2025-01-15T00:00:00Z", "baseline"],
  ["destination", "refs/heads/main", "workflow"],
  ["criteria.minSamples", "", "criteria.minSamples"],
])("hand entry rejects an invalid %s", (name, value, invalidField) => {
  const form = comparisonForm();
  form.set(name, value);
  const result = parseEffectForm(form);
  expect(result.success).toBe(false);
  if (result.success) throw new Error("The form accepted invalid input.");
  expect(result.error.issues.map(({ path }) => path.join("."))).toContain(invalidField);
});
