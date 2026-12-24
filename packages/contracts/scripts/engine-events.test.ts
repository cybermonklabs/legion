import { expect, test } from "bun:test";
import Ajv2020 from "ajv/dist/2020";
import addFormats from "ajv-formats";
import { z } from "zod";
import fixtures from "../fixtures/engine-events/events.json";
import { AskAnsweredEventPayloadSchema } from "../src/dispatch-api-asks";
import { EVENT_TYPE_MEMBERS } from "../src/dispatch-api-event-members";
import { CheckStateChangedEventPayloadSchema } from "../src/dispatch-api-issues";
import { engineGoOutputs, renderArchitectEvents } from "./gen-go-engine";

const source = "engine-events.schema.json";
const file = Bun.file(new URL(`../schemas/${source}`, import.meta.url));
const schema = (await file.json()) as { $defs: Record<string, unknown> };
const ajv = new Ajv2020({ allErrors: true });
addFormats(ajv);
ajv.addSchema(schema, source);

test.each(["definition", "payload"] as const)(
  "architect rendering rejects unsupported %s keywords",
  (location) => {
    const unsupported = { contains: { type: "string" } };
    const shape = {
      type: "object",
      properties: {
        type: { const: "work.report_recorded" },
        payload: { type: "string", ...(location === "payload" ? unsupported : {}) },
      },
      ...(location === "definition" ? unsupported : {}),
    };
    expect(() => renderArchitectEvents({ "work.report_recorded.architect": shape })).toThrow(
      "work.report_recorded.architect: unsupported keyword contains"
    );
  }
);

function validatorFor(definition: string) {
  const validate = ajv.getSchema(`${source}#/$defs/${definition}`);
  if (!validate) throw new Error(`missing definition ${definition}`);
  return validate;
}

test.each([
  ["ask.answered.architect", "askAnswered", AskAnsweredEventPayloadSchema],
  ["check.state_changed.architect", "checkStateChanged", CheckStateChangedEventPayloadSchema],
] as const)("%s renders a new Zod field into each output", async (definition, key, payload) => {
  const changed = payload.unwrap().extend({ source_probe: z.boolean().optional() }).readonly();
  const outputs = await engineGoOutputs({ [key]: changed });
  const go = outputs.find(({ path }) => path.endsWith("/engine_events_generated.go"))?.rendered;
  const embedded = go?.match(/^const EventJSONSchema = (.+)$/m)?.[1];
  if (!embedded) throw new Error("missing embedded runtime schema");

  const [fixture] = fixtures[definition];
  const withProbe = { ...fixture, payload: { ...fixture.payload, source_probe: true } };
  const invalid = { ...fixture, payload: { ...fixture.payload, source_probe: "not a boolean" } };
  const assertRuntimeSchema = (doc: object) => {
    const compiler = new Ajv2020({ allErrors: true });
    addFormats(compiler);
    compiler.addSchema(doc, source);
    const validate = compiler.getSchema(`${source}#/$defs/${definition}`);
    if (!validate) throw new Error(`missing definition ${definition}`);
    expect(validate(fixture)).toBe(true);
    expect(validate(withProbe), JSON.stringify(validate.errors)).toBe(true);
    expect(validate(invalid)).toBe(false);
  };
  assertRuntimeSchema(JSON.parse(JSON.parse(embedded)));

  const json = outputs.find(({ path }) => path.endsWith(`/${source}`))?.rendered;
  if (!json) throw new Error("missing standalone runtime schema");
  assertRuntimeSchema(JSON.parse(json));
  expect(go).toContain('SourceProbe *bool `json:"source_probe,omitempty"`');
  const ts = outputs.find(({ path }) => path.endsWith("/dispatch-engine-events.generated.ts"));
  expect(ts?.rendered).toContain('readonly "source_probe"?: boolean;');
});

test("every schema form has a fixture", () => {
  const forms = Object.keys(schema.$defs).filter((name) => /\.(engine|architect)$/.test(name));
  expect(forms.length).toBeGreaterThan(0);
  expect(forms.sort()).toEqual(Object.keys(fixtures).sort());
});

test("Dispatch registers every architect event defined by the engine contract", () => {
  const suffix = ".architect";
  const architectTypes = Object.keys(schema.$defs)
    .filter((key) => key.endsWith(suffix))
    .map((key) => key.slice(0, -suffix.length));
  expect(architectTypes.length).toBeGreaterThan(0);
  const missingFrom = (members: object) =>
    architectTypes.filter((type) => !Object.hasOwn(members, type));
  expect(missingFrom(EVENT_TYPE_MEMBERS)).toEqual([]);

  const { "ask.answered": _, ...withoutAsk } = EVENT_TYPE_MEMBERS;
  expect(missingFrom(withoutAsk)).toEqual(["ask.answered"]);
});

test.each(["defect.recorded.architect", "defect.withdrawn.architect"] as const)(
  "%s requires either a session and agent key or neither",
  (definition) => {
    const [person, session] = fixtures[definition];
    const validate = validatorFor(definition);
    expect(validate(person)).toBe(true);
    expect(validate(session)).toBe(true);
    for (const reporter of [
      { session: session.payload.reporter.session, agent_key: null },
      { session: null, agent_key: session.payload.reporter.agent_key },
    ]) {
      expect(validate({ ...session, payload: { ...session.payload, reporter } })).toBe(false);
    }
  }
);

for (const [definition, events] of Object.entries(fixtures)) {
  test(`${definition} validates every fixture`, () => {
    const validate = validatorFor(definition);
    expect(events.length).toBeGreaterThan(0);
    for (const event of events) expect(validate(event), JSON.stringify(validate.errors)).toBe(true);
    const [sample] = events;
    expect(validate({ ...sample, extra_header: true })).toBe(false);
    expect(validate({ ...sample, payload: { ...sample.payload, extra_field: true } })).toBe(false);
    expect(validate({ ...sample, type: "other" })).toBe(false);
  });
}

test("the shared event envelope requires every field and a date-time", () => {
  const [sample] = fixtures["issue.status_changed.engine"];
  const validate = validatorFor("issue.status_changed.engine");
  expect(validate(sample)).toBe(true);
  for (const key of [
    "event_id",
    "event_seq",
    "type",
    "issue_key",
    "project",
    "revision",
    "run_epoch",
    "mode",
    "mode_epoch",
    "committed_at",
    "payload",
  ]) {
    const missing = { ...sample };
    Reflect.deleteProperty(missing, key);
    expect(validate(missing), key).toBe(false);
  }
  expect(validate({ ...sample, committed_at: "yesterday" })).toBe(false);
});

test("the event envelope distinguishes issue, project and A1 events", () => {
  const [issue] = fixtures["issue.status_changed.engine"];
  const [project] = fixtures["rank.committed.engine"];
  const [a1] = fixtures["work.round_outcome.engine"];
  const validateIssue = validatorFor("issue.status_changed.engine");
  const validateProject = validatorFor("rank.committed.engine");
  const validateA1 = validatorFor("work.round_outcome.engine");
  expect(validateIssue(issue)).toBe(true);
  expect(validateProject(project)).toBe(true);
  expect(validateA1(a1)).toBe(true);
  expect(validateIssue({ ...issue, issue_key: null })).toBe(false);
  expect(validateIssue({ ...issue, revision: null })).toBe(false);
  expect(validateProject({ ...project, issue_key: "DEMO-1" })).toBe(false);
  expect(validateProject({ ...project, revision: 0 })).toBe(false);
  expect(validateA1({ ...a1, mode: "a2" })).toBe(false);
});

for (const [type, key] of [
  ["work.report_recorded", "evidence"],
  ["work.session_requested", "work_label"],
  ["work.obligation_opened", "kind"],
] as const) {
  test(`${type} keeps ${key} off its engine form`, () => {
    const engine = fixtures[`${type}.engine`][0];
    const architect = fixtures[`${type}.architect`][0];
    const validate = validatorFor(`${type}.engine`);
    expect(validatorFor(`${type}.architect`)(architect)).toBe(true);
    expect(validate(engine)).toBe(true);
    const leaked: unknown = Reflect.get(architect.payload, key);
    expect(leaked).toBeDefined();
    expect(validate({ ...engine, payload: { ...engine.payload, [key]: leaked } })).toBe(false);
    expect(validate.errors).toContainEqual(
      expect.objectContaining({
        keyword: "additionalProperties",
        instancePath: "/payload",
        params: { additionalProperty: key },
      })
    );
  });
}

test("the engine subject includes engine facts and not architect-only events", () => {
  const validate = validatorFor("EngineSubjectEvent");
  const [rank] = fixtures["rank.committed.engine"];
  const [report] = fixtures["work.report_recorded.engine"];
  const [fullReport] = fixtures["work.report_recorded.architect"];
  expect(validate(rank)).toBe(true);
  expect(validate(report)).toBe(true);
  expect(validate(fullReport)).toBe(false);
  const architectOnly = new Set<string>();
  for (const [definition, events] of Object.entries(fixtures)) {
    if (!definition.endsWith(".engine")) continue;
    for (const event of events) {
      const carriesFacts = Object.keys(event.payload).length > 0;
      expect(validate(event), definition).toBe(carriesFacts);
      if (!carriesFacts) {
        expect(ajv.validate(source, event), definition).toBe(false);
        architectOnly.add(definition);
      }
    }
  }
  expect(architectOnly.size).toBe(9);
});

test("the replay header requires an issue epoch and a known mode", () => {
  const [event] = fixtures["issue.status_changed.engine"];
  const validate = validatorFor("issue.status_changed.engine");
  expect(validate(event)).toBe(true);
  const { run_epoch: _, ...withoutEpoch } = event;
  expect(validate(withoutEpoch)).toBe(false);
  expect(validate({ ...event, mode: "legacy" })).toBe(false);
  expect(validate({ ...event, issue_key: "a title rather than a key" })).toBe(false);
});

test("the plan projection allows qualified needs but not nested prompt content", () => {
  const [event] = fixtures["work.plan_selected.engine"];
  const validate = validatorFor("work.plan_selected.engine");
  expect(validate(event)).toBe(true);
  const [task] = event.payload.tasks;
  const [step] = task.steps;
  const tasks = [{ ...task, steps: [{ ...step, prompt: "private task text" }] }];
  expect(validate({ ...event, payload: { ...event.payload, tasks } })).toBe(false);
  expect(validate({ ...event, mode: "a2" })).toBe(false);
});

test("a request answer uses its own result schema and only a named refusal reason", () => {
  const answers = fixtures["request.answered.engine"];
  const grant = answers.find(
    (event) =>
      event.payload.request_kind === "admission_grant" && event.payload.answer === "committed"
  );
  const refusal = answers.find((event) => event.payload.answer === "refused");
  const validate = validatorFor("request.answered.engine");
  if (!grant || !refusal) throw new Error("missing request-answer fixtures");
  expect(validate(grant)).toBe(true);
  expect(validate(refusal)).toBe(true);
  expect(
    validate({
      ...grant,
      payload: { ...grant.payload, result: { obligation_id: grant.payload.request_id } },
    })
  ).toBe(false);
  expect(validate({ ...refusal, payload: { ...refusal.payload, reason: "plan_shape" } })).toBe(
    false
  );
});

test("a work decision answer retains action and step request identities without work text", () => {
  const event = fixtures["request.answered.engine"].find(
    (event) =>
      event.payload.request_kind === "work_decision" && event.payload.answer === "committed"
  );
  const result = event?.payload.result;
  if (!event || !result || !("step_requests" in result) || !result.step_requests?.[0]) {
    throw new Error("missing committed work decision fixture");
  }
  const validate = validatorFor("request.answered.engine");
  expect(validate(event), JSON.stringify(validate.errors)).toBe(true);
  expect(
    validate({ ...event, payload: { ...event.payload, result: { record_revision: 6 } } })
  ).toBe(false);
  expect(
    validate({
      ...event,
      payload: {
        ...event.payload,
        result: {
          ...result,
          step_requests: [{ ...result.step_requests[0], text: "private task" }],
        },
      },
    })
  ).toBe(false);
});

test("a plan refusal carries one of the named details in its result", () => {
  const decision = fixtures["request.answered.engine"].find(
    (event) => event.payload.request_kind === "work_decision"
  );
  if (!decision) throw new Error("missing work decision fixture");
  const validate = validatorFor("request.answered.engine");
  const payload = {
    ...decision.payload,
    answer: "refused",
    reason: "plan_cannot_run",
    result: { detail: "cycle" },
  };
  expect(validate(decision)).toBe(true);
  expect(validate({ ...decision, payload })).toBe(true);
  expect(validate({ ...decision, payload: { ...payload, result: null } })).toBe(false);
  expect(
    validate({ ...decision, payload: { ...payload, result: { detail: "unknown_model" } } })
  ).toBe(false);
});

test("a refused delivery set identifies the duplicate binding on the architect form", () => {
  const event = fixtures["request.answered.architect"].find(
    (event) => event.payload.request_kind === "delivery_set"
  );
  if (!event) throw new Error("missing delivery-set fixture");
  const validate = validatorFor("request.answered.architect");
  const payload = {
    ...event.payload,
    answer: "refused",
    reason: "plan_cannot_run",
    result: { detail: "pull_request_bound_twice" },
  };
  expect(validate(event)).toBe(true);
  expect(validate({ ...event, payload })).toBe(true);
  expect(validate({ ...event, payload: { ...payload, result: { detail: "cycle" } } })).toBe(false);
  expect(validatorFor("request.answered.engine")({ ...event, payload })).toBe(false);
});

test("a person's protected-bases answer stays off the engine subject", () => {
  const event = fixtures["request.answered.architect"].find((event) => event.issue_key === null);
  if (!event) throw new Error("missing project answer fixture");
  const architect = validatorFor("request.answered.architect");
  const engine = validatorFor("request.answered.engine");
  expect(architect(event)).toBe(true);
  expect(architect({ ...event, revision: 2 })).toBe(false);
  expect(engine({ ...event, issue_key: "DEMO-1", revision: 2 })).toBe(false);
});

test("a session request carries an opaque handle, not prompt text in the handle", () => {
  const [event] = fixtures["work.session_requested.engine"];
  const validate = validatorFor("work.session_requested.engine");
  expect(validate(event)).toBe(true);
  const uuid = "00000000-0000-4000-8000-000000000007";
  expect(validate({ ...event, payload: { ...event.payload, runtime_handle: `rh_${uuid}` } })).toBe(
    true
  );
  expect(validate({ ...event, payload: { ...event.payload, runtime_handle: uuid } })).toBe(false);
  expect(
    validate({
      ...event,
      payload: { ...event.payload, runtime_handle: "start here, read the prompt" },
    })
  ).toBe(false);
});

test("A1 accepts a sub-owner report without an attempt, but an A2 worker report needs one", () => {
  const [worker, subOwner] = fixtures["work.report_recorded.engine"];
  const validate = validatorFor("work.report_recorded.engine");
  expect(validate(worker)).toBe(true);
  expect(validate(subOwner)).toBe(true);
  expect(validate({ ...worker, payload: { ...worker.payload, session_attempt: null } })).toBe(
    false
  );
  const { session_attempt: _, ...withoutAttempt } = worker.payload;
  expect(validate({ ...worker, payload: withoutAttempt })).toBe(false);
  expect(validate({ ...worker, payload: { ...worker.payload, late: true } })).toBe(false);
  expect(
    validate({ ...worker, payload: { ...worker.payload, late: true, obligation_id: null } })
  ).toBe(true);
});

test("only readable A2 pull request outcomes carry an obligation", () => {
  const [merged, a1, unread] = fixtures["pull_request.finalized.architect"];
  const validate = validatorFor("pull_request.finalized.architect");
  expect(validate(merged)).toBe(true);
  expect(validate(a1)).toBe(true);
  expect(validate(unread)).toBe(true);
  expect(validate({ ...merged, payload: { ...merged.payload, obligation_id: null } })).toBe(false);
  for (const event of [a1, unread]) {
    expect(
      validate({
        ...event,
        payload: { ...event.payload, obligation_id: merged.payload.obligation_id },
      })
    ).toBe(false);
  }
});

test("a report gets a request answer, but a separate review verdict does not", () => {
  const report = fixtures["request.answered.architect"].find(
    (event) => event.payload.request_kind === "report"
  );
  if (!report) throw new Error("missing committed report fixture");
  const validate = validatorFor("request.answered.architect");
  expect(validate(report)).toBe(true);
  expect(
    validate({
      ...report,
      payload: {
        ...report.payload,
        request_kind: "review_verdict",
        result: { evidence_id: report.payload.request_id, round_state: "ready" },
      },
    })
  ).toBe(false);
});
