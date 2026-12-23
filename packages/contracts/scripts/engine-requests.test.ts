import { expect, test } from "bun:test";
import Ajv2020 from "ajv/dist/2020";
import addFormats from "ajv-formats";

const ajv = new Ajv2020({ allErrors: true });
addFormats(ajv);
const roots = new Map<string, string[]>();
for (const name of ["engine-events", "engine-requests", "engine-records"]) {
  const source = `${name}.schema.json`;
  const file = Bun.file(new URL(`../schemas/${source}`, import.meta.url));
  if (await file.exists()) {
    const schema = (await file.json()) as { anyOf: { $ref: string }[] };
    ajv.addSchema(schema, source);
    roots.set(
      name,
      schema.anyOf.map(({ $ref }) => $ref.slice("#/$defs/".length))
    );
  }
}

function validator(source: "engine-requests" | "engine-records", definition: string) {
  const validate = ajv.getSchema(`${source}.schema.json#/$defs/${definition}`);
  expect(validate, `${source} must define ${definition}`).toBeDefined();
  if (!validate) throw new Error(`missing definition ${definition}`);
  return validate;
}

const id = "56794a83-a304-4c02-bd59-9ecf90eef1f5";
const admission = {
  request_id: id,
  request_kind: "admission_grant",
  answer: "committed",
  current_revision: 9,
  reason: null,
  result: { revision: 9 },
};

test("an admission grant answer cannot carry another request kind's result", () => {
  const validate = validator("engine-requests", "EngineHTTPAnswer");
  expect(validate(admission), ajv.errorsText(validate.errors)).toBe(true);
  expect(validate({ ...admission, result: { obligation_id: id } })).toBe(false);
  expect(validate({ ...admission, result: { ...admission.result, obligation_id: id } })).toBe(
    false
  );
});

test("an admission refusal carries a named reason and no result", () => {
  const validate = validator("engine-requests", "EngineHTTPAnswer");
  const refused = { ...admission, answer: "refused", reason: "not_eligible", result: null };
  expect(validate(refused), ajv.errorsText(validate.errors)).toBe(true);
  expect(validate({ ...refused, reason: "plan_shape" })).toBe(false);
});

test("the engine snapshot does not expose issue parent links", () => {
  const validate = validator("engine-records", "EngineSnapshot");
  const issue = {
    issue_key: "TEST-1",
    status: "todo",
    revision: 5,
    run_epoch: 1,
    mode: "a2",
    mode_epoch: 1,
    mode_state: "active",
    legion: true,
    eligible: true,
    eligibility_revision: 4,
    close_basis_holds: false,
    basis_revision: 3,
    goal_id: null,
    goal_opened_at: null,
    created_at: "2000-01-01T00:00:00Z",
  };
  const snapshot = {
    project: "TEST",
    watermark: 19,
    rank: { rank_revision: 7, ordered_keys: ["TEST-1"] },
    issues: [issue],
    obligations: [],
    session_requests: [],
    plans: [],
    architect_authority: [],
  };
  expect(validate(snapshot), ajv.errorsText(validate.errors)).toBe(true);
  expect(validate({ ...snapshot, issues: [{ ...issue, parent_key: "TEST-2" }] })).toBe(false);
});

test("replay accepts the daemon's event form but not the architect's event", async () => {
  const records = await Bun.file(
    new URL("../fixtures/engine-requests/records.json", import.meta.url)
  ).json();
  const events = await Bun.file(
    new URL("../fixtures/engine-events/events.json", import.meta.url)
  ).json();
  const page = records.EngineEventsPage.find((row: { events: unknown[] }) => row.events.length);
  const architectEvent = events["work.task_terminal.architect"][0];
  const validate = validator("engine-records", "EngineEventsPage");
  expect(validate(page), ajv.errorsText(validate.errors)).toBe(true);
  expect(validate({ ...page, events: [architectEvent] })).toBe(false);
});

test("plan roles keep their prompts at runtime but not in the engine snapshot", async () => {
  const records = await Bun.file(
    new URL("../fixtures/engine-requests/records.json", import.meta.url)
  ).json();
  const runtime = records.EngineRuntimeHandle[0];
  const snapshot = records.EngineSnapshot[0];
  const validateRuntime = validator("engine-records", "EngineRuntimeHandle");
  const validateSnapshot = validator("engine-records", "EngineSnapshot");
  expect(validateRuntime(runtime), ajv.errorsText(validateRuntime.errors)).toBe(true);
  const { prompt: _, ...withoutPrompt } = runtime.role_definition;
  expect(validateRuntime({ ...runtime, role_definition: withoutPrompt })).toBe(false);
  expect(validateSnapshot(snapshot), ajv.errorsText(validateSnapshot.errors)).toBe(true);
  const injected = structuredClone(snapshot);
  injected.plans[0].tasks[0].steps[0].role_definition = runtime.role_definition;
  expect(validateSnapshot(injected)).toBe(false);
});

test("an unbound pull request keeps its source identity in the event and work record", async () => {
  const records = await Bun.file(
    new URL("../fixtures/engine-requests/records.json", import.meta.url)
  ).json();
  const events = await Bun.file(
    new URL("../fixtures/engine-events/events.json", import.meta.url)
  ).json();
  const record = records.EngineWorkRecord[0];
  const event = events["work.obligation_opened.architect"][0];
  const source = {
    kind: "pull_request_unbound",
    source_kind: "pull_request",
    source_id: "TEST-1:example/widgets#18",
  };
  const validateRecord = validator("engine-records", "EngineWorkRecord");
  const validateEvent = ajv.getSchema(
    "engine-events.schema.json#/$defs/work.obligation_opened.architect"
  );
  if (!validateEvent) throw new Error("missing architect obligation event");
  expect(
    validateRecord({ ...record, obligations: [{ ...record.obligations[0], ...source }] }),
    ajv.errorsText(validateRecord.errors)
  ).toBe(true);
  expect(
    validateEvent({ ...event, payload: { ...event.payload, ...source } }),
    ajv.errorsText(validateEvent.errors)
  ).toBe(true);
  expect(
    validateEvent({
      ...event,
      payload: { ...event.payload, ...source, source_id: "pull request 18" },
    })
  ).toBe(false);
});

test("Dispatch assigns the obligation of a report, not the worker", async () => {
  const fixtures = await Bun.file(
    new URL("../fixtures/engine-requests/requests.json", import.meta.url)
  ).json();
  const [report] = fixtures.EngineWorkReportRequest;
  const validate = validator("engine-requests", "EngineWorkReportRequest");
  expect(validate({ ...report, obligation_id: id })).toBe(false);
  expect(validate(report), ajv.errorsText(validate.errors)).toBe(true);
});

for (const [file, source] of [
  ["requests", "engine-requests"],
  ["answers", "engine-requests"],
  ["records", "engine-records"],
] as const) {
  const fixtures = Bun.file(new URL(`../fixtures/engine-requests/${file}.json`, import.meta.url));
  test(`every ${file} fixture validates against its wire schema`, async () => {
    const groups = (await fixtures.json()) as Record<string, unknown[]>;
    const expected = file === "answers" ? ["EngineHTTPAnswer"] : roots.get(source);
    expect(expected?.length).toBeGreaterThan(0);
    expect(Object.keys(groups).sort()).toEqual(expected?.toSorted());
    for (const [name, rows] of Object.entries(groups)) {
      const validate = validator(source, name);
      expect(rows.length, name).toBeGreaterThan(0);
      for (const [index, wire] of rows.entries()) {
        expect(validate(wire), `${name}[${index}]: ${ajv.errorsText(validate.errors)}`).toBe(true);
        if (file !== "requests" || typeof wire !== "object" || wire === null) continue;
        const request = wire as Record<string, unknown>;
        for (const field of [
          "request_id",
          "run_epoch",
          "mode_epoch",
          "expected_revision",
          "authority_epoch",
        ]) {
          const missing = { ...request };
          delete missing[field];
          expect(validate(missing), `${name} accepted missing ${field}`).toBe(false);
        }
        expect(validate({ ...request, request_id: "not-a-uuid" }), name).toBe(false);
        expect(validate({ ...request, requester: "caller-supplied" }), name).toBe(false);
      }
    }
  });
}
