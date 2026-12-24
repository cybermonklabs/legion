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
  const obligationResult = { obligation_id: id, addressed_issue: "TEST-1" };
  expect(validate({ ...admission, request_kind: "obligation", result: obligationResult })).toBe(
    true
  );
  expect(validate({ ...admission, result: obligationResult })).toBe(false);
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
  const engineEvent = events["work.session_cancelled.engine"][0];
  const architectEvent = events["work.session_cancelled.architect"][0];
  const validate = validator("engine-records", "EngineEventsPage");
  expect(validate({ ...page, events: [engineEvent] }), ajv.errorsText(validate.errors)).toBe(true);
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

test("the reviewer reports outcome, round and reviewed head in one write", async () => {
  const fixtures = await Bun.file(
    new URL("../fixtures/engine-requests/requests.json", import.meta.url)
  ).json();
  const [report] = fixtures.EngineWorkReportRequest;
  const validateReport = validator("engine-requests", "EngineWorkReportRequest");
  const validateRequest = ajv.getSchema("engine-requests.schema.json");
  if (!validateRequest) throw new Error("missing engine request schema");
  expect(validateReport({ ...report, round_id: id }), ajv.errorsText(validateReport.errors)).toBe(
    true
  );
  expect(validateReport({ ...report, round_id: null })).toBe(true);
  expect(validateReport({ ...report, round_id: "not-a-uuid" })).toBe(false);
  const first = report.evidence.pull_requests[0];
  expect(first).toBeDefined();
  expect(
    validateRequest({
      request_id: report.request_id,
      run_epoch: report.run_epoch,
      mode_epoch: report.mode_epoch,
      expected_revision: report.expected_revision,
      authority_epoch: null,
      round_id: id,
      verdict: "changes",
      reviewed: [first],
      session_request_id: report.session_request_id,
      session_attempt: report.session_attempt,
    })
  ).toBe(false);
});

test("a stalled attempt is an ended session fact on every wire surface", async () => {
  const fixtures = await Bun.file(
    new URL("../fixtures/engine-requests/requests.json", import.meta.url)
  ).json();
  const events = await Bun.file(
    new URL("../fixtures/engine-events/events.json", import.meta.url)
  ).json();
  const fact = fixtures.EngineSessionFactRequest.find(
    (row: { cause: string }) => row.cause === "stalled"
  );
  const event = events["session.fact_recorded.architect"][0];
  const validateFact = validator("engine-requests", "EngineSessionFactRequest");
  const validateRecord = validator("engine-records", "EngineWorkSessionFact");
  const validateEvent = ajv.getSchema(
    "engine-events.schema.json#/$defs/session.fact_recorded.architect"
  );
  if (!validateEvent) throw new Error("missing session fact event");
  const record = {
    fact_id: id,
    session_attempt: fact.session_attempt,
    request_id: fact.request_id_of_session,
    role: fact.role,
    cause: "stalled",
    session_id: fact.session_id,
    recorded_at: event.committed_at,
  };
  expect(validateFact({ ...fact, state: "ended" }), ajv.errorsText(validateFact.errors)).toBe(true);
  expect(validateFact({ ...fact, state: "stalled" })).toBe(false);
  expect(validateFact({ ...fact, state: "running" })).toBe(false);
  expect(validateRecord({ ...record, state: "ended" }), ajv.errorsText(validateRecord.errors)).toBe(
    true
  );
  expect(validateRecord({ ...record, state: "stalled" })).toBe(false);
  expect(validateRecord({ ...record, state: "running" })).toBe(false);
  const payload = { ...event.payload, state: "ended", cause: "stalled" };
  expect(validateEvent({ ...event, payload }), ajv.errorsText(validateEvent.errors)).toBe(true);
  expect(validateEvent({ ...event, payload: { ...payload, state: "stalled" } })).toBe(false);
  expect(validateEvent({ ...event, payload: { ...payload, state: "running" } })).toBe(false);
});

test("the work record keeps ask answers, not engine request answers", async () => {
  const records = await Bun.file(
    new URL("../fixtures/engine-requests/records.json", import.meta.url)
  ).json();
  const answers = await Bun.file(
    new URL("../fixtures/engine-requests/answers.json", import.meta.url)
  ).json();
  const [record] = records.EngineWorkRecord;
  const answer = {
    ask_id: id,
    asker_session: "session-architect",
    obligation_id: id,
    answered_at: record.tasks[0].last_movement_at,
  };
  const validate = validator("engine-records", "EngineWorkRecord");
  expect(validate({ ...record, answers: [answer] }), ajv.errorsText(validate.errors)).toBe(true);
  expect(validate({ ...record, answers: answers.EngineHTTPAnswer })).toBe(false);
  expect(validate({ ...record, answers: [{ ...answer, asker_session: null }] })).toBe(false);
});

test("the daemon supplies a positive epoch when it assigns architect authority", async () => {
  const fixtures = await Bun.file(
    new URL("../fixtures/engine-requests/requests.json", import.meta.url)
  ).json();
  const [request] = fixtures.EngineArchitectAuthorityRequest;
  const validate = validator("engine-requests", "EngineArchitectAuthorityRequest");
  expect(validate({ ...request, authority_epoch: 1 }), ajv.errorsText(validate.errors)).toBe(true);
  expect(validate({ ...request, authority_epoch: null })).toBe(false);
  expect(validate({ ...request, authority_epoch: 0 })).toBe(false);
});

test("a task's work record lists its current pull request bindings", async () => {
  const fixtures = await Bun.file(
    new URL("../fixtures/engine-requests/records.json", import.meta.url)
  ).json();
  const [record] = fixtures.EngineWorkRecord;
  const [task] = record.tasks;
  const binding = { repo: "example/widgets", number: 18 };
  const validate = validator("engine-records", "EngineWorkTask");
  expect(validate({ ...task, pull_requests: [binding] }), ajv.errorsText(validate.errors)).toBe(
    true
  );
  expect(validate({ ...task, pull_requests: [{ ...binding, number: 0 }] })).toBe(false);
});

test("a session request may name an original task in another issue", async () => {
  const fixtures = await Bun.file(
    new URL("../fixtures/engine-requests/requests.json", import.meta.url)
  ).json();
  const action = fixtures.EngineWorkDecisionRequest[0].actions.find(
    ({ kind }: { kind: string }) => kind === "session_request"
  );
  if (!action) throw new Error("missing session request fixture");
  const validate = validator("engine-requests", "EngineSessionRequestAction");
  expect(validate(action), ajv.errorsText(validate.errors)).toBe(true);
  expect(validate({ ...action, task_issue_key: "TEST-1" }), ajv.errorsText(validate.errors)).toBe(
    true
  );
  expect(validate({ ...action, task_issue_key: null })).toBe(false);
  expect(validate({ ...action, task_issue_key: "not an issue" })).toBe(false);
});

test("an architect's close refusal lists the unmet conditions", async () => {
  const validate = validator("engine-requests", "EngineHTTPAnswer");
  const refused = {
    ...admission,
    request_kind: "work_decision",
    answer: "refused",
    reason: "close_basis_unmet",
    result: null,
  };
  const detailed = {
    ...refused,
    result: {
      unmet: [
        { condition: "delivery", ref: "acme/widgets#31" },
        { condition: "check", ref: "dispatch://TEST-1/artifact/verification#b-k1%2Estep" },
      ],
    },
  };
  expect(validate(detailed), ajv.errorsText(validate.errors)).toBe(true);
  expect(validate(refused)).toBe(false);
  expect(validate({ ...refused, request_kind: "close_request" })).toBe(true);
  expect(validate({ ...detailed, request_kind: "close_request" })).toBe(false);
  const events = await Bun.file(
    new URL("../fixtures/engine-events/events.json", import.meta.url)
  ).json();
  const [engine] = events["request.answered.engine"];
  const [architect] = events["request.answered.architect"];
  const validateEngine = ajv.getSchema("engine-events.schema.json#/$defs/request.answered.engine");
  const validateArchitect = ajv.getSchema(
    "engine-events.schema.json#/$defs/request.answered.architect"
  );
  if (!validateEngine || !validateArchitect) throw new Error("missing answer event forms");
  expect(
    validateEngine({ ...engine, payload: { ...refused, request_kind: "close_request" } })
  ).toBe(true);
  expect(validateEngine({ ...engine, payload: detailed })).toBe(false);
  expect(validateArchitect({ ...architect, payload: detailed })).toBe(true);
});

test("work claim refusals carry the same detail in HTTP and both events", () => {
  const http = validator("engine-requests", "EngineHTTPAnswer");
  for (const audience of ["engine", "architect"]) {
    const event = ajv.getSchema(`engine-events.schema.json#/$defs/request.answered.${audience}`);
    if (!event) throw new Error(`missing answer for ${audience}`);
    const record = {
      event_id: "dispatch-200",
      event_seq: 200,
      type: "request.answered",
      issue_key: "TEST-1",
      project: "TEST",
      revision: 10,
      run_epoch: 2,
      mode: "a2",
      mode_epoch: 1,
      committed_at: "2026-01-01T00:00:00Z",
    };
    for (const [result, expected] of [
      [null, true],
      [{ holder_issue: "TEST-2" }, true],
      [{ condition: "source_approval_pending" }, true],
      [{ condition: "task_not_open" }, true],
      [{ condition: "prerequisites_not_done" }, true],
      [{ holder_issue: "bad" }, false],
      [{ holder_issue: "TEST-2", condition: "task_not_open" }, false],
      [{ condition: "something_else" }, false],
    ] as const) {
      const payload = {
        ...admission,
        request_kind: "work_decision",
        answer: "refused",
        reason: "writer_not_permitted",
        result,
      };
      expect(http(payload), ajv.errorsText(http.errors)).toBe(expected);
      expect(event({ ...record, payload }), ajv.errorsText(event.errors)).toBe(expected);
      if (result !== null) {
        expect(http({ ...payload, request_kind: "report" })).toBe(false);
        expect(event({ ...record, payload: { ...payload, reason: "not_custodian" } })).toBe(false);
      }
    }
  }
});

test("both cancel take receipts carry the request and revision, not its reason", async () => {
  const fixtures = await Bun.file(
    new URL("../fixtures/engine-events/events.json", import.meta.url)
  ).json();
  for (const audience of ["engine", "architect"]) {
    const key = `work.session_cancel_delivered.${audience}`;
    const check = ajv.getSchema(`engine-events.schema.json#/$defs/${key}`);
    if (!check) throw new Error(`missing ${key}`);
    const [record] = fixtures[key];
    expect(Object.keys(record.payload).sort()).toEqual(["record_revision", "request_id"]);
    expect(check(record), ajv.errorsText(check.errors)).toBe(true);
    expect(check({ ...record, payload: { ...record.payload, reason: "private reason" } })).toBe(
      false
    );
  }
});

test("the event contract preserves model fallback and retires the separate verdict answer", async () => {
  const requests = await Bun.file(
    new URL("../fixtures/engine-requests/requests.json", import.meta.url)
  ).json();
  const records = await Bun.file(
    new URL("../fixtures/engine-requests/records.json", import.meta.url)
  ).json();
  const events = await Bun.file(
    new URL("../fixtures/engine-events/events.json", import.meta.url)
  ).json();
  const [decision] = requests.EngineWorkDecisionRequest;
  const [session] = events["work.session_requested.architect"];
  const runtime = records.EngineRuntimeHandle.find((row: { model: unknown }) => row.model === null);
  const validateDecision = validator("engine-requests", "EngineWorkDecisionRequest");
  const validateRuntime = validator("engine-records", "EngineRuntimeHandle");
  const validateEvent = ajv.getSchema(
    "engine-events.schema.json#/$defs/work.session_requested.architect"
  );
  if (!validateEvent) throw new Error("missing architect session request event");
  expect(
    decision.actions.some(
      (row: { kind: string; model: unknown }) =>
        row.kind === "session_request" && row.model === null
    )
  ).toBe(true);
  expect(validateDecision(decision), ajv.errorsText(validateDecision.errors)).toBe(true);
  expect(validateRuntime(runtime), ajv.errorsText(validateRuntime.errors)).toBe(true);
  const validateAnswer = validator("engine-requests", "EngineHTTPAnswer");
  expect({
    nullableModel: validateEvent({ ...session, payload: { ...session.payload, model: null } }),
    badModel: validateEvent({ ...session, payload: { ...session.payload, model: 1 } }),
    retiredAnswer: validateAnswer({
      ...admission,
      request_kind: "review_verdict",
      result: { evidence_id: id, round_state: "ready" },
    }),
  }).toEqual({ nullableModel: true, badModel: false, retiredAnswer: false });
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

test("a review handle pins an opaque round and the exact pull request heads", async () => {
  const records = await Bun.file(
    new URL("../fixtures/engine-requests/records.json", import.meta.url)
  ).json();
  const validateRuntime = validator("engine-records", "EngineRuntimeHandle");
  const [old, pinned] = records.EngineRuntimeHandle;
  expect(validateRuntime(old)).toBe(true);
  expect(pinned.review_round.pull_requests[0]).toEqual({
    repo: "example/widgets",
    number: 27,
    head: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
  });
  expect(validateRuntime(pinned), ajv.errorsText(validateRuntime.errors)).toBe(true);
  expect(
    validateRuntime({ ...pinned, review_round: { ...pinned.review_round, pull_requests: [] } })
  ).toBe(false);
});

test("reviewers and testers require a checkout commit", async () => {
  const requests = await Bun.file(
    new URL("../fixtures/engine-requests/requests.json", import.meta.url)
  ).json();
  const action = requests.EngineWorkDecisionRequest[0].actions.find(
    (row: { kind: string }) => row.kind === "session_request"
  );
  const validate = validator("engine-requests", "EngineSessionRequestAction");
  const commit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
  for (const role of ["reviewer", "tester"]) {
    expect(
      validate({ ...action, role, checkout: { ...action.checkout, commit } }),
      ajv.errorsText(validate.errors)
    ).toBe(true);
    expect(validate({ ...action, role, checkout: { ...action.checkout, commit: null } })).toBe(
      false
    );
  }
  expect(
    validate({ ...action, role: "implementer", checkout: { ...action.checkout, commit: null } })
  ).toBe(true);
});

test("an uncounted acceptance has a nullable evidence ID", () => {
  const validate = validator("engine-requests", "EngineHTTPAnswer");
  expect(
    validate({
      ...admission,
      request_kind: "acceptance",
      result: { evidence_id: null, standing: "unread" },
    }),
    ajv.errorsText(validate.errors)
  ).toBe(true);
});

test("keyed starting recovery requires a request UUID", async () => {
  const requests = await Bun.file(
    new URL("../fixtures/engine-requests/requests.json", import.meta.url)
  ).json();
  const [base] = requests.EngineSessionFactRequest;
  const ajvCheck = validator("engine-requests", "EngineSessionFactRequest");
  for (const [id, expected] of [
    ["00000000-0000-4000-8000-000000000202", true],
    [null, false],
    ["not-a-uuid", false],
  ] as const) {
    const fact = {
      ...base,
      state: "starting",
      cause: "keyed_session_lost",
      request_id_of_session: id,
    };
    expect(ajvCheck(fact), ajv.errorsText(ajvCheck.errors)).toBe(expected);
  }
});

test("a work record names a root or child architect when the field is present", async () => {
  const records = await Bun.file(
    new URL("../fixtures/engine-requests/records.json", import.meta.url)
  ).json();
  const [base] = records.EngineWorkRecord;
  const ajvCheck = validator("engine-records", "EngineWorkRecord");
  expect(ajvCheck(base)).toBe(true);
  for (const [kind, expected] of [
    ["root", true],
    ["child", true],
    ["worker", false],
  ] as const) {
    expect(ajvCheck({ ...base, architect_kind: kind }), ajv.errorsText(ajvCheck.errors)).toBe(
      expected
    );
  }
});
