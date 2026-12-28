import { expect, test } from "bun:test";
import {
  type ApiPart,
  errorKind,
  type Member,
  partsOf,
  partsUnknownOf,
  type SessionInput,
  type SessionMessage,
  type SetFact,
  type Span,
  type StateInterval,
  type StateSet,
  splitSession,
  type TimeSplit,
  type ToolCall,
  toolsOf,
} from "./time-split";

const H = 3_600_000;
const T = Date.UTC(2026, 11, 26, 19);
const window = { from: T, to: T + 6 * H };
const at = (seconds: number) => T + Math.round(seconds * 1000);
// The two R6 versions of the capture contract, written here, not taken from the module.
const priorTag = "r6-2026-12-22.2";
const nextTag = "r6-2026-12-28.1";
// The API design's 20 parts (`total.parts`, `roles[].parts`, `sessions[].parts`), written here.
const apiPartNames = [
  "work",
  "model_work",
  "failed_request_in_model",
  "waiting",
  "stalled",
  "interrupted",
  "outside_classifier",
  "residual_gap",
  "unknown",
  "build_wait",
  "ci_wait",
  "merge_queue_wait",
  "person_wait",
  "refused_model_call",
  "failed_model_request",
  "agent_wait",
  "command_wait",
  "idle",
  "interrupted_other",
  "cause_unknown",
];
// The method's section 1 table: R6's seven groups, and the group of each R6 state.
const groupNames = [
  "work",
  "waiting",
  "stalled",
  "interrupted",
  "outside_classifier",
  "residual_gap",
  "unknown",
] as const;
const stateGroup: Record<string, (typeof groupNames)[number]> = {
  model: "work",
  tool_work: "work",
  message_wait: "waiting",
  parked: "waiting",
  poll_loop: "waiting",
  stalled: "stalled",
  interrupted: "interrupted",
};
// The method's rules give these members to waiting, interrupted and outside seconds.
const waitNames: readonly Member[] = [
  "refused_model_call",
  "failed_model_request",
  "build_wait",
  "ci_wait",
  "merge_queue_wait",
  "person_wait",
  "agent_wait",
  "command_wait",
  "idle",
  "interrupted_other",
  "cause_unknown",
];
// R2's activities: the API parts below the groups, and tool_work, which the API gives by class.
const activityNames: readonly Member[] = [
  "model_work",
  "tool_work",
  "stalled",
  "residual_gap",
  "unknown",
  ...waitNames,
];
const repository = "acme/exp-a";
const prTopic = (n: number, rest = ".>") => `github.acme.exp-a.pr.${n}${rest}`;
const rateLimit = "stopReason: error\n429 Rate limit reached for gpt-6.2-sol in organization org-x";
const quota = "stopReason: error\ninsufficient_quota: You have no credits remaining.";
const abort = "stopReason: aborted\nRequest was aborted";
// omp writes its process exit with stop reason aborted, which the capture's rule excepts.
const processExit = "stopReason: aborted\nPrevious OMP process exited before completing the turn.";
const relaunch =
  "Your previous process ended because its last turn ran while the pull request stood at a head other than the one it reads.";

function iv(
  state: string,
  from: number,
  to: number,
  kinds: [string, string?, string?][] = []
): StateInterval {
  const targets = kinds.map(([kind, target = "", callId = ""]) => ({ kind, target, callId }));
  const distinct = new Set(kinds.map(([kind]) => kind));
  const waitKind =
    state === "message_wait" || state === "parked" || state === "poll_loop"
      ? distinct.size === 0
        ? "unknown"
        : distinct.size === 1
          ? ([...distinct][0] ?? "unknown")
          : "multiple"
      : "";
  return { state, from, to, waitKind, targets };
}

// The set's fields go beside the session's own, as the tests write them; `set` replaces them all.
type InputOver = Partial<Omit<SessionInput, "set">> & {
  set?: SessionInput["set"];
  classifier?: string;
  classified?: Span;
  facts?: StateSet["facts"];
};

function input(intervals: StateInterval[], over: InputOver = {}): SessionInput {
  const from = Math.min(...intervals.map((i) => i.from));
  const to = Math.max(...intervals.map((i) => i.to));
  const { classifier = priorTag, classified = { from, to }, facts = null, ...rest } = over;
  return {
    kind: "other",
    repository,
    span: { from, to },
    set: { classifier, classified, intervals, facts },
    messages: [],
    lastMessage: null,
    callClasses: new Map(),
    jobs: [],
    envoyCalls: [],
    cutCalls: [],
    declaredWaits: [],
    pullRequests: new Map(),
    legion: null,
    lostIntervals: [],
    asks: [],
    toolCalls: [],
    ...rest,
  };
}

// The set of an input whose set was read; a test that reads it built it so.
function setOf(session: SessionInput): StateSet {
  if ("missing" in session.set) throw new Error(session.set.missing);
  return session.set;
}

const error = (when: number, text: string): SessionMessage => ({
  at: when,
  role: "assistant",
  kind: "error",
  text,
});

// Tool time by class (plan decision 11): `workMs` is each class's share of R6 tool_work, each
// second shared equally by the classes with a call open in it. Open time and starts are the
// Experiment page's read (`toolHoursSql`), not the module's (finding 5(b)).
const call = (callId: string, cls: string, from: number, to: number): ToolCall => ({
  callId,
  class: cls,
  from,
  to,
});
// The window crosses this UTC midnight, where the pipeline starts a new row for a call.
const midnight = Date.UTC(2026, 11, 27);

// Each slice as [member, from, to].
function spans(split: TimeSplit) {
  return split.slices.map((s) => [s.member, s.startMs, s.endMs] as const);
}

// Two slices that touch and that two different rules named.
function expectApartByRule(split: TimeSplit, edge: number) {
  const before = split.slices.find((s) => s.endMs === edge);
  const after = split.slices.find((s) => s.startMs === edge);
  expect(before === undefined || after === undefined).toBe(false);
  expect(before?.rule).not.toBe(after?.rule);
}

function members(split: TimeSplit) {
  return Object.fromEntries(Object.entries(split.sums).filter(([, ms]) => ms > 0));
}

function expectIdentities(split: TimeSplit) {
  // An unread span leaves the open time unknown and lays no second down.
  if (split.openMs === null) expect(split.slices).toEqual([]);
  const open = split.openMs ?? 0;
  const sumMembers = activityNames.reduce((total, m) => total + split.sums[m], 0);
  expect(sumMembers).toBe(open);
  const sumGroups = groupNames.reduce((total, g) => total + split.groups[g], 0);
  expect(sumGroups).toBe(open);
  // A failed attempt that R6 labels model keeps its group, work, and takes failed_model_request;
  // the span of an unmatched fact keeps its group and takes unknown.
  const inGroups = (member: Member, groups: readonly string[]) =>
    split.slices
      .filter((s) => s.member === member && groups.includes(s.group))
      .reduce((total, s) => total + s.endMs - s.startMs, 0);
  const failedInWork = inGroups("failed_model_request", ["work"]);
  const ruleGroups = ["waiting", "interrupted", "outside_classifier"];
  const fromRules = waitNames.reduce((total, m) => total + split.sums[m], 0);
  expect(
    split.groups.waiting + split.groups.interrupted + split.groups.outside_classifier + failedInWork
  ).toBe(fromRules + inGroups("unknown", ruleGroups));
  expect(split.groups.work).toBe(
    split.sums.model_work + split.sums.tool_work + failedInWork + inGroups("unknown", ["work"])
  );
  let previous = Number.NEGATIVE_INFINITY;
  for (const slice of split.slices) {
    expect(Number.isInteger(slice.startMs) && Number.isInteger(slice.endMs)).toBe(true);
    expect(slice.startMs).toBeGreaterThanOrEqual(previous);
    expect(slice.endMs).toBeGreaterThan(slice.startMs);
    previous = slice.endMs;
  }
  // Plan decision 11: the classes' work shares add up to tool_work whenever they are known.
  if (split.toolsWorkUnknown === null)
    expect(split.tools.reduce((total, t) => total + (t.workMs ?? Number.NaN), 0)).toBe(
      split.sums.tool_work
    );
}

test("model, tool_work, stalled and residual gaps keep their level-one member", () => {
  const intervals = [
    iv("model", at(0), at(3.41)),
    iv("tool_work", at(3.41), at(4.81)),
    iv("stalled", at(4.81), at(6)),
    iv("model", at(8), at(9)),
  ];
  const split = splitSession(input(intervals), window);
  expect(spans(split)).toEqual([
    ["model_work", at(0), at(3.41)],
    ["tool_work", at(3.41), at(4.81)],
    ["stalled", at(4.81), at(6)],
    ["residual_gap", at(6), at(8)],
    ["model_work", at(8), at(9)],
  ]);
  expectIdentities(split);
});

test("R1: a 429 or quota text in a row that is not an assistant error starts no failed request", () => {
  const wait = iv("message_wait", at(0), at(10));
  for (const row of [
    { at: wait.to, role: "toolResult", kind: "error", text: rateLimit },
    { at: wait.to, role: "toolResult", kind: "tool_result", text: rateLimit },
    { at: wait.to, role: "user", kind: "user", text: quota },
  ])
    expect(members(splitSession(input([wait], { messages: [row] }), window))).toEqual({
      cause_unknown: 10_000,
    });
  expect(
    members(splitSession(input([wait], { messages: [error(wait.to, rateLimit)] }), window))
  ).toEqual({ failed_model_request: 10_000 });
});

test("R1: time that R6 labels model and that ends at a failed request stays a failed request", () => {
  // A fix of R6 may label a failed attempt `model`; the retry's breakdown must not fold into model work.
  const attempt = iv("model", at(0), at(1.778));
  const retry = iv("model", at(1.778), at(30.568));
  const split = splitSession(
    input([attempt, retry], { messages: [error(attempt.to, rateLimit)] }),
    window
  );
  expect(spans(split)).toEqual([
    ["failed_model_request", attempt.from, attempt.to],
    ["model_work", retry.from, retry.to],
  ]);
  expect(split.groups.work).toBe(retry.to - attempt.from);
});

test("a state or classifier version the module does not know is unknown", () => {
  const known = splitSession(input([iv("dreaming", at(0), at(2))]), window);
  expect(members(known)).toEqual({ unknown: at(2) - at(0) });
  const other = splitSession(
    input([iv("model", at(0), at(2))], { classifier: "r6-2099-01-01.1" }),
    window
  );
  expect(members(other)).toEqual({ unknown: at(2) - at(0) });
  expect(other.groups.unknown).toBe(at(2) - at(0));
  // Finding 2(c): the states of a version the module does not know say nothing, so no part is a
  // known 0; each is null with a reason that names the version.
  expect(Object.values(partsOf(other)).filter((v) => v !== null)).toEqual([]);
  expect(other.groupsUnknown).toContain("r6-2099-01-01.1");
});

// Finding 2(c), round 1's N10: an unread span or set, or no `ok` set, is unknown with its reason.
test("an unread transcript span leaves every part and the open time unknown, not a shrunken span", () => {
  const split = splitSession(
    input([iv("model", at(0), at(5))], { span: { missing: "sessions_latest not read" } }),
    window
  );
  expect(split.openMs).toBeNull();
  expect(Object.values(partsOf(split)).filter((v) => v !== null)).toEqual([]);
  expect(split.groupsUnknown).toContain("sessions_latest not read");
  for (const m of activityNames) {
    expect([m, split.values[m]]).toEqual([m, null]);
    expect(split.unknownMembers.find((u) => u.member === m)?.reason).toContain(
      "sessions_latest not read"
    );
  }
  expect(split.toolsWorkUnknown).toContain("sessions_latest not read");
});

test("an unread set, or a session with no ok set and no intervals, is unknown with the reason, not work 0", () => {
  for (const reason of ["session_state_sets not read", "no ok R6 set for the session"]) {
    const split = splitSession(
      input([], {
        span: { from: at(0), to: at(30) },
        set: { missing: reason },
        toolCalls: [call("c1", "tool:read", at(1), at(4))],
      }),
      window
    );
    // The span is read, so the open time is its 30 s in the window; nothing inside it is known.
    expect([reason, split.openMs]).toEqual([reason, 30_000]);
    const parts = partsOf(split);
    expect([reason, parts.work, parts.model_work, parts.cause_unknown]).toEqual([
      reason,
      null,
      null,
      null,
    ]);
    expect(Object.values(parts).filter((v) => v !== null)).toEqual([]);
    expect(split.groupsUnknown).toContain(reason);
    expect(split.unknownMembers.map((u) => u.member).sort()).toEqual([...activityNames].sort());
    expect(split.tools.map((t) => t.workMs)).toEqual([null]);
    expect(split.toolsWorkUnknown).toContain(reason);
  }
});

test("intervals are cut at the window's edges", () => {
  const split = splitSession(input([iv("parked", T - H, T + 7 * H)]), window);
  expect(split.openMs).toBe(6 * H);
  expect(split.slices[0]?.startMs).toBe(window.from);
  expect(split.slices.at(-1)?.endMs).toBe(window.to);
});

test("refusal: a pipeline lost interval with cause refusal gives refused_model_call, model seconds stay model work", () => {
  const lost = { from: at(10), to: at(40), causes: ["refusal"] };
  const intervals = [
    iv("message_wait", at(0), at(20)),
    iv("model", at(20), at(30)),
    iv("interrupted", at(30), at(50)),
  ];
  const split = splitSession(input(intervals, { lostIntervals: [lost] }), window);
  expect(spans(split)).toEqual([
    ["cause_unknown", at(0), lost.from],
    ["refused_model_call", lost.from, at(20)],
    ["model_work", at(20), at(30)],
    ["refused_model_call", at(30), lost.to],
    ["interrupted_other", lost.to, at(50)],
  ]);
  expectIdentities(split);
});

test("refusal: a lost interval without cause refusal gives nothing", () => {
  const lost = { from: at(0), to: at(20), causes: ["compaction", "restart"] };
  const split = splitSession(
    input([iv("message_wait", at(0), at(20))], { lostIntervals: [lost] }),
    window
  );
  expect(members(split)).toEqual({ cause_unknown: at(20) - at(0) });
});

test("refusal: an unread lost-interval view makes refused_model_call unknown and its seconds go on", () => {
  const reason = "stored 0 of the 1024 slices";
  const split = splitSession(
    input([iv("interrupted", at(0), at(2))], {
      lostIntervals: { missing: reason },
      messages: [error(at(2), rateLimit)],
    }),
    window
  );
  expect(split.unknownMembers).toEqual([{ member: "refused_model_call", reason }]);
  expect(split.values.refused_model_call).toBeNull();
  expect(members(split)).toEqual({ failed_model_request: at(2) - at(0) });
});

test("R1: a wait that ends at a rate-limit error row is a failed model request", () => {
  const wait = iv("message_wait", at(0), at(2));
  const split = splitSession(input([wait], { messages: [error(wait.to, rateLimit)] }), window);
  expect(spans(split)).toEqual([["failed_model_request", wait.from, wait.to]]);
});

test("R1 against an abort and a process exit: only the failed request is failed_model_request", () => {
  const interrupted = iv("interrupted", at(0), at(2));
  const wait = iv("message_wait", at(0), at(2));
  const ends = (text: string, interval: StateInterval) =>
    spans(splitSession(input([interval], { messages: [error(interval.to, text)] }), window));
  expect(ends(rateLimit, interrupted)).toEqual([["failed_model_request", at(0), at(2)]]);
  expect(ends(abort, interrupted)).toEqual([["interrupted_other", at(0), at(2)]]);
  expect(ends(abort, wait)).toEqual([["cause_unknown", at(0), at(2)]]);
  expect(ends(processExit, wait)).toEqual([["idle", at(0), at(2)]]);
  // After a tool result R6 gives interrupted, and the exit row is no agent event: R3, not idle.
  expect(ends(processExit, interrupted)).toEqual([["interrupted_other", at(0), at(2)]]);
  // Any other error of a request is a failed request too.
  const otherError = "stopReason: error\n500 Internal Server Error: upstream reset";
  expect(ends(otherError, wait)).toEqual([["failed_model_request", at(0), at(2)]]);
});

test("R1 excludes a provider's refusal and omp's notices that sent no request", () => {
  const wait = iv("message_wait", at(0), at(2));
  const ends = (text: string) =>
    spans(splitSession(input([wait], { messages: [error(wait.to, text)] }), window));
  // The capture lead's exclusions (28 December), as omp writes them with stopReason error.
  for (const text of [
    "stopReason: refusal\nThe model refused",
    "stopReason: error\nRefusal (the model declined to continue)",
    "stopReason: error\n400 invalid_prompt: the prompt was flagged",
    "stopReason: error\ncyber_policy: this request violates the usage policy",
    "stopReason: error\nProvider finish_reason: content_filter",
    "stopReason: error\ninvalid_request_error: Request blocked.",
    "stopReason: error\nThe route is cooling; no request goes to gpt-6.2-sol until 21:40:00",
    "stopReason: error\nThe apiKey command `op read x` produced no key",
  ])
    expect([text, ends(text)]).toEqual([text, [["cause_unknown", at(0), at(2)]]]);
});

// The capture contract of r6-2026-12-28.1: agent-infra pull request 23497 at 5b5bf0e3,
// transcript-store/transcript_store/intervals/README.md, "Failed requests" (lines 49-69). Test
// names cite that README's lines at 5b5bf0e3, as the module does.
function endsAtRow(text: string) {
  const wait = iv("message_wait", at(0), at(2));
  return members(splitSession(input([wait], { messages: [error(wait.to, text)] }), window));
}
const notFailed = { cause_unknown: 2_000 };
const failed = { failed_model_request: 2_000 };

test("README lines 57-58 at 5b5bf0e3: misalignment_policy_violation is a provider's safety block, never a failed request", () => {
  const row = "stopReason: error\nmisalignment_policy_violation: the provider blocked this request";
  expect(endsAtRow(row)).toEqual(notFailed);
  expect(errorKind(row)).toBe("refusal");
});

test("README line 58 at 5b5bf0e3: Provider finish_reason: content_filter is a provider's safety block, never a failed request", () => {
  const row = "stopReason: error\nProvider finish_reason: content_filter";
  expect(endsAtRow(row)).toEqual(notFailed);
  expect(errorKind(row)).toBe("refusal");
});

test("README line 58 at 5b5bf0e3: invalid_request_error: Request blocked. is a provider's safety block, never a failed request", () => {
  const row = "stopReason: error\ninvalid_request_error: Request blocked.";
  expect(endsAtRow(row)).toEqual(notFailed);
  expect(errorKind(row)).toBe("refusal");
});

test("README lines 64-68 at 5b5bf0e3: requires usage credits, or a credit balance too low, is class quota and a failed request", () => {
  for (const row of [
    "stopReason: error\nclaude-opus-4-5 requires usage credits",
    'stopReason: error\n400 {"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API."}}',
  ]) {
    expect([row, endsAtRow(row)]).toEqual([row, failed]);
    expect([row, errorKind(row)]).toEqual([row, "quota"]);
  }
});

test("README line 59 at 5b5bf0e3: Claude Code's own stop_sequence notice that a model needs usage credits is not a failed request", () => {
  const row =
    "stopReason: stop_sequence\nClaude stopped here because claude-opus-4-5 now requires usage credits.";
  expect(endsAtRow(row)).toEqual(notFailed);
});

// inputs.py:163 at 5b5bf0e3 reads `startsWith(stop, 'refusal')`: every stop reason that starts
// with refusal is excepted, not `refusal` alone (tester round 3, gap P2).
test("README lines 54-55 at 5b5bf0e3: a stop reason that starts with refusal is not a failed request; with omp's exit text it is a process exit", () => {
  const declined = "The model declined to answer";
  const row = `stopReason: refusal_policy\n${declined}`;
  expect(endsAtRow(row)).toEqual(notFailed);
  expect(errorKind(row)).toBe("refusal");
  expect(
    errorKind("stopReason: refusal_policy\nPrevious OMP process exited before completing the turn.")
  ).toBe("process_exit");
  // The control: the same text with stop reason error is a failed request.
  expect(endsAtRow(`stopReason: error\n${declined}`)).toEqual(failed);
});

// inputs.py:166 at 5b5bf0e3 excepts Claude Code's credit notice only with stop reason
// stop_sequence; under another, its text is class quota (tester round 3, gap X2).
test("README lines 59 and 64-68 at 5b5bf0e3: Claude Code's credit notice with a stop reason other than stop_sequence is a failed request of class quota", () => {
  const notice = "Claude stopped here because claude-opus-4-5 now requires usage credits.";
  const row = `stopReason: error\n${notice}`;
  expect(endsAtRow(row)).toEqual(failed);
  expect(errorKind(row)).toBe("quota");
  // The control: with stop_sequence it is the notice, which sent no request.
  expect(errorKind(`stopReason: stop_sequence\n${notice}`)).toBe("no_request");
});

test("README line 56 at 5b5bf0e3: the lost-interval view's refusal texts, in any case, are refusals", () => {
  for (const row of [
    "stopReason: error\nThe provider returned a refusal for this prompt",
    "stopReason: error\nYour content was flagged by the provider's filter",
    "stopReason: error\nThis request was flagged as potentially violating the usage policy",
  ]) {
    expect([row, endsAtRow(row)]).toEqual([row, notFailed]);
    expect([row, errorKind(row)]).toEqual([row, "refusal"]);
  }
});

test("README lines 57-58 at 5b5bf0e3: a content_filter or Request blocked text in another form is a failed request", () => {
  for (const row of [
    "stopReason: error\ncontent_filter: the response was filtered",
    "stopReason: error\nRequest blocked by the provider",
  ])
    expect([row, endsAtRow(row)]).toEqual([row, failed]);
});

test("README line 60 at 5b5bf0e3: omp's notice that it sends no request is not a failed request, in any wording the capture reads", () => {
  const row = "stopReason: error\nNo request goes to gpt-6.2-sol until 21:40:00";
  expect(endsAtRow(row)).toEqual(notFailed);
  expect(errorKind(row)).toBe("no_request");
});

test("README lines 64-66 at 5b5bf0e3: the class is the first that fits after omp's retry prefix; every class is a failed request", () => {
  const retry = "stopReason: error\nRetry budget exhausted after 3 retries: ";
  for (const [row, kind] of [
    ["stopReason: error\nThinking loop detected in the response", "loop_detected"],
    [`${retry}Thinking loop detected in the response`, "loop_detected"],
    ["stopReason: error\n529 Overloaded", "overloaded"],
    ["stopReason: error\nOpenAI responses stream timed out", "stalled_stream"],
    ["stopReason: error\n400 BadRequestError: the tool schema is invalid", "bad_request"],
    ["stopReason: error\n", "unknown"],
  ] as const) {
    expect([row, errorKind(row)]).toEqual([row, kind]);
    expect([row, endsAtRow(row)]).toEqual([row, failed]);
  }
  const blocked = `${retry}misalignment_policy_violation: the provider blocked this request`;
  expect(endsAtRow(blocked)).toEqual(notFailed);
});

test("the capture's rule: a row with no stop reason is not a failed request (inputs.py failure_note_sql)", () => {
  expect(endsAtRow("429 Rate limit reached for gpt-6.2-sol")).toEqual(notFailed);
});

test("process exit: the daemon's relaunch turn ends the time the process was down", () => {
  const wait = iv("parked", at(0), at(600));
  const turn: SessionMessage = { at: wait.to, role: "user", kind: "user", text: relaunch };
  const split = splitSession(input([wait], { messages: [turn] }), window);
  expect(spans(split)).toEqual([["idle", wait.from, wait.to]]);
});

test("R1 and R2 match the original interval's edge to the millisecond", () => {
  const wait = iv("message_wait", at(0), at(2));
  const offByOne = splitSession(input([wait], { messages: [error(wait.to + 1, quota)] }), window);
  expect(members(offByOne)).toEqual({ cause_unknown: wait.to - wait.from });
});

test("the wait after a failed request is not failed time: it goes by its own rules", () => {
  const wait = iv("message_wait", at(0), at(100));
  const legion = {
    issue: "EXA-1",
    role: "planner",
    lifecycle: [{ at: at(-100), kind: "launch" as const }],
    claims: [
      { at: at(-100), role: "planner", claim: "working" },
      { at: at(50), role: "planner", claim: "idle" },
    ],
    phases: [{ at: at(-100), phase: "implementing" }],
    admissionWaiting: [],
  };
  const split = splitSession(
    input([wait], { kind: "worker", messages: [error(wait.from, quota)], legion }),
    window
  );
  expect(spans(split)).toEqual([
    ["cause_unknown", at(0), at(50)],
    ["idle", at(50), at(100)],
  ]);
});

test("R3: an interrupted interval with no refusal and no failed request is interrupted_other", () => {
  const split = splitSession(input([iv("interrupted", at(0), at(9.825))]), window);
  expect(spans(split)).toEqual([["interrupted_other", at(0), at(9.825)]]);
});

test("R3: a failed request that R6 labels interrupted does not land in interrupted_other", () => {
  const interrupted = iv("interrupted", at(0), at(1.778));
  const wait = iv("message_wait", at(1.778), at(3.778));
  const split = splitSession(
    input(
      [interrupted, iv("model", at(3.778), at(32.568)), wait].sort((a, b) => a.from - b.from),
      {
        messages: [error(at(1.778), rateLimit), error(at(3.778), rateLimit)],
      }
    ),
    window
  );
  expect(split.sums.interrupted_other).toBe(0);
  expect(split.sums.failed_model_request).toBe(at(3.778) - at(0));
  expect(split.sums.model_work).toBe(at(32.568) - at(3.778));
});

test("decision 9: the interval that ends at an assistant error row is failed; the wait after it goes by its own rules", () => {
  const attempt = iv("interrupted", at(0), at(1.5));
  const wait = iv("message_wait", at(1.5), at(30));
  const split = splitSession(
    input([attempt, wait], {
      messages: [error(attempt.to, rateLimit)],
      declaredWaits: [{ at: at(-5), wakeAt: at(10), text: "the tester's verdict" }],
    }),
    window
  );
  expect(spans(split)).toEqual([
    ["failed_model_request", at(0), at(1.5)],
    ["agent_wait", at(1.5), at(10)],
    ["cause_unknown", at(10), at(30)],
  ]);
  expectApartByRule(split, attempt.to);
});

test("decision 9, the method's F4: an error, a same-model retry, then model work: 3.778 s failed, 28.790 s model", () => {
  // H+38:34.226 a tool result; H+38:36.004 and H+38:38.004 two 429 rows; H+39:06.794 a tool start.
  const m = (seconds: number) => at(38 * 60 + seconds);
  const row429 = "stopReason: error\n429 Rate limit reached for gpt-6.2-sol";
  const split = splitSession(
    input(
      [
        iv("tool_work", m(30), m(34.226)),
        iv("interrupted", m(34.226), m(36.004)),
        iv("message_wait", m(36.004), m(38.004)),
        iv("model", m(38.004), m(66.794)),
        iv("tool_work", m(66.794), m(70)),
      ],
      { messages: [error(m(36.004), row429), error(m(38.004), row429)] }
    ),
    window
  );
  expect(spans(split)).toEqual([
    ["tool_work", m(30), m(34.226)],
    ["failed_model_request", m(34.226), m(36.004)],
    ["failed_model_request", m(36.004), m(38.004)],
    ["model_work", m(38.004), m(66.794)],
    ["tool_work", m(66.794), m(70)],
  ]);
  expect(split.sums.failed_model_request).toBe(3_778);
  expect(split.sums.model_work).toBe(28_790);
});

test("R4: an R6 target beats a later rule's evidence: a standing subscription, a declared wait, an open ask", () => {
  // Two sets of later evidence. In the first, a standing subscription to pull request 5, which is in
  // the merge queue, and a declared wait would give merge_queue_wait; in the second, an open ask
  // would give person_wait. Each target's member is the method's rule 6 table.
  const later = [
    {
      envoyCalls: [{ at: at(-60), op: "subscribe" as const, topics: [prTopic(5)] }],
      pullRequests: new Map([
        [5, { queue: [{ from: at(-100), to: at(100) }], ci: [], closed: [] }],
      ]),
      declaredWaits: [{ at: at(-30), wakeAt: at(60), text: "the tester's verdict" }],
    },
    { asks: [{ from: at(-20), to: Number.POSITIVE_INFINITY }] },
  ];
  const ten = at(10) - at(0);
  for (const [kind, target, member] of [
    ["build", "bg_541", "build_wait"],
    ["sleep", "", "command_wait"],
    ["lock", "", "command_wait"],
    ["ci", "bg_264", "ci_wait"],
    ["merge_queue", "", "merge_queue_wait"],
    ["person", "dispatch://EXA-1001/ask/a1b2c3d4", "person_wait"],
    ["subagent", "RetroClaims", "agent_wait"],
    ["reply", "", "agent_wait"],
    ["envoy", "notifications.dispatch.issue.EXA.EXA-1006.>", "agent_wait"],
  ] as const)
    for (const over of later) {
      const wait = iv("message_wait", at(0), at(10), [[kind, target]]);
      expect([kind, members(splitSession(input([wait], over), window))]).toEqual([
        kind,
        { [member]: ten },
      ]);
    }
});

test("R4: a command goes by the pipeline's class of its call, through the job's launching call", () => {
  const callClasses = new Map([
    ["call-literal", "lean build"],
    ["call-dynamic", "other shell"],
    ["call-cell", "tool:eval"],
  ]);
  const jobs = [
    { job: "bg_1", callId: "call-literal", at: at(-30) },
    { job: "bg_2", callId: "call-dynamic", at: at(-20) },
    { job: "bg_3", callId: "call-cell", at: at(-10) },
  ];
  const waitOn = (job: string, callId: string) =>
    members(
      splitSession(
        input([iv("message_wait", at(0), at(436.021), [["command", job, callId]])], {
          callClasses,
          jobs,
        }),
        window
      )
    );
  const ms = at(436.021) - at(0);
  // A literal `eval 'lake build X'`, a dynamic `eval "$cmd"` and an omp eval cell: the class alone decides.
  expect(waitOn("bg_1", "call-wait")).toEqual({ build_wait: ms });
  expect(waitOn("bg_2", "call-wait")).toEqual({ command_wait: ms });
  expect(waitOn("bg_3", "call-wait")).toEqual({ command_wait: ms });
  expect(waitOn("fg", "call-literal")).toEqual({ build_wait: ms });
});

test("R4: an unread call class makes a command's member unknown, not a command wait", () => {
  const split = splitSession(
    input([iv("message_wait", at(0), at(5), [["command", "bg_1", "call-1"]])], {
      callClasses: { missing: "tool_call_days_scoped not read" },
    }),
    window
  );
  expect(members(split)).toEqual({ cause_unknown: at(5) - at(0) });
  expect(split.values.build_wait).toBeNull();
});

// Finding 2(b): an absent class entry reads as an unread class map does, never a command wait.
test("R4: a command whose call the class read does not hold makes its members unknown, naming the call", () => {
  const split = splitSession(
    input([iv("message_wait", at(0), at(10), [["command", "bg_7", "call-absent"]])], {
      callClasses: new Map([["call-other", "lean build"]]),
      jobs: [{ job: "bg_7", callId: "call-launch", at: at(-5) }],
    }),
    window
  );
  expect(members(split)).toEqual({ cause_unknown: 10_000 });
  expect(split.values.build_wait).toBeNull();
  expect(split.values.command_wait).toBeNull();
  // The job's launching call is the one looked up, and its id is in the reason.
  for (const m of ["build_wait", "command_wait"])
    expect(split.unknownMembers.find((u) => u.member === m)?.reason).toContain("call-launch");
});

test("multiple: one equal consecutive piece per distinct kind, the remainder to the last", () => {
  const wait = iv("message_wait", at(0), at(1.001), [
    ["build", "bg_82"],
    ["subagent", "CallerVerdictRead"],
    ["build", "bg_83"],
    ["ci", "bg_9"],
  ]);
  const split = splitSession(input([wait]), window);
  const length = wait.to - wait.from;
  const piece = Math.floor(length / 3);
  expect(spans(split)).toEqual([
    ["build_wait", wait.from, wait.from + piece],
    ["agent_wait", wait.from + piece, wait.from + 2 * piece],
    ["ci_wait", wait.from + 2 * piece, wait.to],
  ]);
  expectIdentities(split);
});

test("multiple: the kind pieces are cut before the pull request's state", () => {
  const queue = { from: at(2), to: at(100) };
  const wait = iv("message_wait", at(0), at(10), [
    ["envoy", prTopic(62)],
    ["build", "bg_1"],
  ]);
  const split = splitSession(
    input([wait], { pullRequests: new Map([[62, { queue: [queue], ci: [], closed: [] }]]) }),
    window
  );
  expect(spans(split)).toEqual([
    ["agent_wait", at(0), queue.from],
    ["merge_queue_wait", queue.from, at(5)],
    ["build_wait", at(5), at(10)],
  ]);
});

test("R4 envoy: a wait is cut where the pull request enters the queue", () => {
  const queue = { from: at(31.495), to: at(488.533) };
  const wait = iv("message_wait", at(0), at(464.582), [["envoy", prTopic(119)]]);
  const split = splitSession(
    input([wait], {
      pullRequests: new Map([[119, { queue: [queue], ci: [], closed: [at(488.533)] }]]),
    }),
    window
  );
  expect(spans(split)).toEqual([
    ["agent_wait", wait.from, queue.from],
    ["merge_queue_wait", queue.from, wait.to],
  ]);
});

test("R4 envoy: a checks topic is a CI wait while the run is queued or running, then a wait on agents", () => {
  const run = { from: at(-36.177), to: at(299.823) };
  const wait = iv("message_wait", at(0), at(310.134), [["envoy", prTopic(97, ".checks")]]);
  const split = splitSession(
    input([wait], { pullRequests: new Map([[97, { queue: [], ci: [run], closed: [] }]]) }),
    window
  );
  expect(spans(split)).toEqual([
    ["ci_wait", wait.from, run.to],
    ["agent_wait", run.to, wait.to],
  ]);
});

test("R4 envoy: a topic that gives no cause falls through to the later rules", () => {
  const wait = iv("message_wait", at(0), at(10), [["envoy", "weather.today"]]);
  const split = splitSession(
    input([wait], {
      declaredWaits: [{ at: at(-5), wakeAt: at(4), text: "EXA-1004 tester verdict" }],
    }),
    window
  );
  expect(spans(split)).toEqual([
    ["agent_wait", at(0), at(4)],
    ["cause_unknown", at(4), at(10)],
  ]);
});

test("R5: a standing subscription to a pull request goes by its state", () => {
  const queue = { from: at(31.495), to: at(488.533) };
  const wait = iv("message_wait", at(47.785), at(488.078));
  const split = splitSession(
    input([wait], {
      envoyCalls: [{ at: at(-34.257), op: "subscribe", topics: [prTopic(62)] }],
      pullRequests: new Map([[62, { queue: [queue], ci: [], closed: [queue.to] }]]),
    }),
    window
  );
  expect(spans(split)).toEqual([["merge_queue_wait", wait.from, wait.to]]);
});

test("R5: merge queue beats CI beats a wait on agents across live subscriptions", () => {
  const wait = iv("parked", at(0), at(30));
  const pullRequests = new Map([
    [5, { queue: [{ from: at(20), to: at(25) }], ci: [], closed: [] }],
    [6, { queue: [], ci: [{ from: at(10), to: at(22) }], closed: [] }],
  ]);
  const split = splitSession(
    input([wait], {
      envoyCalls: [
        { at: at(-9), op: "subscribe", topics: ["notifications.dispatch.issue.EXA.EXA-1009.>"] },
        { at: at(-8), op: "subscribe", topics: [prTopic(5), prTopic(6, ".checks")] },
      ],
      pullRequests,
    }),
    window
  );
  expect(spans(split)).toEqual([
    ["agent_wait", at(0), at(10)],
    ["ci_wait", at(10), at(20)],
    ["merge_queue_wait", at(20), at(25)],
    ["agent_wait", at(25), at(30)],
  ]);
});

test("R5: an unsubscribe ends the subscription", () => {
  const wait = iv("parked", at(0), at(30));
  const topic = "dispatch.issue.EXA.EXA-1007.>";
  const split = splitSession(
    input([wait], {
      envoyCalls: [
        { at: at(-9), op: "subscribe", topics: [topic] },
        { at: at(-3), op: "unsubscribe", topics: [topic] },
      ],
    }),
    window
  );
  expect(members(split)).toEqual({ cause_unknown: at(30) - at(0) });
});

test("R5: a subscription to a pull request that merged gives nothing", () => {
  const merged = at(-60);
  const wait = iv("message_wait", at(0), at(20));
  const split = splitSession(
    input([wait], {
      envoyCalls: [{ at: at(-600), op: "subscribe", topics: [prTopic(62)] }],
      pullRequests: new Map([
        [62, { queue: [{ from: at(-500), to: merged }], ci: [], closed: [merged] }],
      ]),
    }),
    window
  );
  expect(spans(split)).toEqual([["cause_unknown", wait.from, wait.to]]);
});

test("R5: a subscription renewed after the pull request closed is a cause again; one held from before is not", () => {
  const closed = at(-300);
  const requeued = { from: at(-100), to: at(500) };
  const pullRequests = new Map([
    [70, { queue: [{ from: at(-900), to: closed }, requeued], ci: [], closed: [closed] }],
  ]);
  const wait = iv("message_wait", at(0), at(20));
  const held = splitSession(
    input([wait], {
      envoyCalls: [{ at: at(-1000), op: "subscribe", topics: [prTopic(70)] }],
      pullRequests,
    }),
    window
  );
  expect(members(held)).toEqual({ cause_unknown: wait.to - wait.from });
  const renewed = splitSession(
    input([wait], {
      envoyCalls: [
        { at: at(-1000), op: "subscribe", topics: [prTopic(70)] },
        { at: at(-50), op: "subscribe", topics: [prTopic(70)] },
      ],
      pullRequests,
    }),
    window
  );
  expect(members(renewed)).toEqual({ merge_queue_wait: wait.to - wait.from });
  const declared = splitSession(
    input([wait], {
      envoyCalls: [{ at: at(-1000), op: "subscribe", topics: [prTopic(70)] }],
      declaredWaits: [{ at: at(-50), wakeAt: at(5), text: `${repository}#70 in the queue again` }],
      pullRequests,
    }),
    window
  );
  expect(spans(declared)).toEqual([["merge_queue_wait", wait.from, wait.to]]);
});

test("R5: a subscription whose topics give no cause falls through to the declared wait", () => {
  const wait = iv("parked", at(0), at(30));
  const split = splitSession(
    input([wait], {
      envoyCalls: [{ at: at(-9), op: "subscribe", topics: ["weather.today"] }],
      declaredWaits: [{ at: at(-5), wakeAt: at(60), text: "the tester's verdict" }],
    }),
    window
  );
  expect(spans(split)).toEqual([["agent_wait", at(0), at(30)]]);
});

test("R6: an accepted declared wait counts until its wake_at; one naming a pull request goes by it", () => {
  const wait = iv("message_wait", at(0), at(100));
  const plain = splitSession(
    input([wait], {
      declaredWaits: [{ at: at(-5), wakeAt: at(40), text: "EXA-1003's remaining proof" }],
    }),
    window
  );
  expect(spans(plain)).toEqual([
    ["agent_wait", at(0), at(40)],
    ["cause_unknown", at(40), at(100)],
  ]);
  const queue = { from: at(10), to: at(70) };
  const named = splitSession(
    input([wait], {
      declaredWaits: [
        { at: at(-5), wakeAt: at(200), text: "Formatter PR #115 is enqueued, not merged." },
      ],
      pullRequests: new Map([[115, { queue: [queue], ci: [], closed: [queue.to] }]]),
    }),
    window
  );
  expect(spans(named)).toEqual([
    ["agent_wait", at(0), queue.from],
    ["merge_queue_wait", queue.from, queue.to],
    ["cause_unknown", queue.to, at(100)],
  ]);
});

const planner = (
  over: Partial<NonNullable<Exclude<SessionInput["legion"], { missing: string }>>> = {}
) => ({
  issue: "EXA-1005",
  role: "planner",
  lifecycle: [{ at: at(-3600), kind: "launch" as const }],
  claims: [
    { at: at(-3600), role: "planner", claim: "working" },
    { at: at(0.629), role: "planner", claim: "idle" },
  ],
  phases: [
    { at: at(-3600), phase: "planning" },
    { at: at(-7.576), phase: "implementing" },
  ],
  admissionWaiting: [],
  ...over,
});

test("R7: a worker between Legion's end and its next launch is idle", () => {
  const wait = iv("parked", at(0), at(849.877));
  const legion = {
    issue: "EXA-1002",
    role: "architect",
    lifecycle: [
      { at: at(-900), kind: "launch" as const },
      { at: at(765.472), kind: "end" as const },
      { at: at(860), kind: "launch" as const },
    ],
    claims: [{ at: at(-900), role: "architect", claim: "working" }],
    phases: [{ at: at(-900), phase: "merging" }],
    admissionWaiting: [],
  };
  const split = splitSession(input([wait], { kind: "worker", legion }), window);
  expect(spans(split)).toEqual([
    ["cause_unknown", at(0), at(765.472)],
    ["idle", at(765.472), wait.to],
  ]);
});

test("R8: a phase worker whose claim is idle while another role owns the phase is idle, cut at the claim change", () => {
  const wait = iv("parked", at(0), at(20075));
  const split = splitSession(input([wait], { kind: "worker", legion: planner() }), window);
  expect(spans(split)).toEqual([
    ["cause_unknown", at(0), at(0.629)],
    ["idle", at(0.629), wait.to],
  ]);
});

test("R8: a worker idle in its own phase is not idle by R8", () => {
  const wait = iv("parked", at(0), at(100));
  const split = splitSession(
    input([wait], {
      kind: "worker",
      legion: planner({ phases: [{ at: at(-3600), phase: "planning" }] }),
    }),
    window
  );
  expect(members(split)).toEqual({ cause_unknown: wait.to - wait.from });
});

test("R9: an idle architect while another role works, or an issue in the admission line, waits on agents", () => {
  const wait = iv("message_wait", at(0), at(342.8));
  const legion = {
    issue: "EXA-1007",
    role: "architect",
    lifecycle: [{ at: at(-3600), kind: "launch" as const }],
    claims: [
      { at: at(-3600), role: "architect", claim: "idle" },
      { at: at(-60), role: "implementer", claim: "working" },
      { at: at(300), role: "implementer", claim: "idle" },
    ],
    phases: [{ at: at(-3600), phase: "implementing" }],
    admissionWaiting: [{ from: at(320), to: at(330) }],
  };
  const split = splitSession(input([wait], { kind: "worker", legion }), window);
  expect(spans(split)).toEqual([
    ["agent_wait", at(0), at(300)],
    ["cause_unknown", at(300), at(320)],
    ["agent_wait", at(320), at(330)],
    ["cause_unknown", at(330), wait.to],
  ]);
});

test("R10: a subagent after its own answer until its parent writes is idle", () => {
  const wait = iv("parked", at(0), at(817.3));
  const answer: SessionMessage = { at: wait.from, role: "assistant", kind: "assistant" };
  const parent = (role: string, kind: string): SessionMessage => ({ at: wait.to, role, kind });
  const split = (end: SessionMessage) =>
    members(splitSession(input([wait], { kind: "subagent", messages: [answer, end] }), window));
  const ms = wait.to - wait.from;
  expect(split(parent("custom:irc:incoming", "system"))).toEqual({ idle: ms });
  expect(split(parent("user:agent", "user"))).toEqual({ idle: ms });
  expect(split(parent("custom:async-result", "system"))).toEqual({ cause_unknown: ms });
});

test("R10a: the session's own open Dispatch ask is a person wait when no earlier rule matched, cut at its close", () => {
  // The architect 0190000b opened its ask at 00:52:21.852 and Legion resolved it at 03:45:10.131.
  const ask = { from: at(-20.148), to: at(60) };
  const wait = iv("message_wait", at(0), at(100));
  const split = splitSession(input([wait], { asks: [ask] }), window);
  expect(spans(split)).toEqual([
    ["person_wait", wait.from, ask.to],
    ["cause_unknown", ask.to, wait.to],
  ]);
  const open = splitSession(
    input([wait], { asks: [{ from: ask.from, to: Number.POSITIVE_INFINITY }] }),
    window
  );
  expect(members(open)).toEqual({ person_wait: wait.to - wait.from });
  const reply = iv("message_wait", at(0), at(100), [["reply", ""]]);
  const earlier = splitSession(input([reply], { asks: [ask] }), window);
  expect(members(earlier)).toEqual({ agent_wait: reply.to - reply.from });
});

test("R10a: an open ask never takes model work, tool work or a recorded build, CI or merge-queue wait", () => {
  const ask = { from: at(-10), to: Number.POSITIVE_INFINITY };
  const model = iv("model", at(0), at(10));
  const tool = iv("tool_work", at(10), at(20));
  const build = iv("message_wait", at(20), at(30), [["build", "bg_1"]]);
  const ci = iv("message_wait", at(30), at(40), [["ci", "gh pr checks 1"]]);
  const queue = iv("message_wait", at(40), at(50), [["merge_queue", "lander-queue 1"]]);
  const free = iv("message_wait", at(50), at(60));
  const split = splitSession(input([model, tool, build, ci, queue, free], { asks: [ask] }), window);
  expect(members(split)).toEqual({
    model_work: 10_000,
    tool_work: 10_000,
    build_wait: 10_000,
    ci_wait: 10_000,
    merge_queue_wait: 10_000,
    person_wait: 10_000,
  });
});

test("R10a: an unread ask view makes person_wait unknown; the seconds go on", () => {
  const reason = "dispatch_events_public not read";
  const split = splitSession(
    input([iv("parked", at(0), at(50))], { asks: { missing: reason } }),
    window
  );
  expect(split.unknownMembers).toEqual([{ member: "person_wait", reason }]);
  expect(split.values.person_wait).toBeNull();
  expect(members(split)).toEqual({ cause_unknown: at(50) - at(0) });
});

test("outside: a subagent after its last interval is idle when its last message is its own answer, with no cap", () => {
  const last = iv("model", at(100), at(110));
  const span = { from: at(98.328), to: at(110 + 7200) };
  const classified = { from: last.from, to: last.to };
  const answer: SessionMessage = { at: last.to, role: "assistant", kind: "assistant" };
  const split = splitSession(
    input([last], { kind: "subagent", span, classified, lastMessage: answer }),
    window
  );
  expect(spans(split)).toEqual([
    ["cause_unknown", span.from, last.from],
    ["model_work", last.from, last.to],
    ["idle", last.to, span.to],
  ]);
  const prompt: SessionMessage = { at: last.to, role: "user:agent", kind: "user" };
  const other = splitSession(
    input([last], { kind: "subagent", span, classified, lastMessage: prompt }),
    window
  );
  expect(other.sums.idle).toBe(0);
  expect(other.sums.cause_unknown).toBe(span.to - span.from - (last.to - last.from));
  expectIdentities(split);
});

test("outside: a worker after its last interval goes by R8", () => {
  const last = iv("model", at(0), at(10));
  const span = { from: at(0), to: at(1000) };
  const legion = planner({
    claims: [
      { at: at(-3600), role: "planner", claim: "working" },
      { at: at(500), role: "planner", claim: "idle" },
    ],
  });
  const split = splitSession(input([last], { kind: "worker", span, legion }), window);
  expect(spans(split)).toEqual([
    ["model_work", at(0), at(10)],
    ["cause_unknown", at(10), at(500)],
    ["idle", at(500), span.to],
  ]);
});

test("outside: the seconds after the last record go through the time rules; an open ask gives person_wait", () => {
  // The architect 0190000b opened its ask at 00:52:21.852 (here at(100)); its last classified entry
  // ended 36.497 s later and Legion resolved the ask 10,368.279 s after it opened.
  const ask = { from: at(100), to: at(100 + 10368.279) };
  const last = iv("model", at(90), at(100 + 36.497));
  const span = { from: at(90), to: at(100 + 10368.279 + 600) };
  const split = splitSession(input([last], { span, asks: [ask] }), window);
  expect(spans(split)).toEqual([
    ["model_work", last.from, last.to],
    ["person_wait", last.to, ask.to],
    ["cause_unknown", ask.to, span.to],
  ]);
});

test("outside: a standing subscription before the first record gives its cause", () => {
  const first = iv("model", at(200), at(210));
  const span = { from: at(100), to: at(210) };
  const split = splitSession(
    input([first], {
      span,
      envoyCalls: [{ at: at(0), op: "subscribe", topics: ["dispatch.issue.EXA.EXA-1007.>"] }],
    }),
    window
  );
  expect(spans(split)).toEqual([
    ["agent_wait", span.from, first.from],
    ["model_work", first.from, first.to],
  ]);
});

test("the time rules run in one order on a wait interval and on outside seconds: of two rules that give a second, the earlier takes it", () => {
  // Reviewer round 2, item 7: each case gives two neighbouring time rules different members on the
  // same seconds, so swapping the two, in either place, changes the answer.
  const first = iv("model", at(200), at(210));
  const span = { from: at(100), to: at(210) };
  const subscribed = {
    envoyCalls: [{ at: at(0), op: "subscribe" as const, topics: [prTopic(62)] }],
    pullRequests: new Map([[62, { queue: [], ci: [{ from: at(0), to: at(300) }], closed: [] }]]),
  };
  const declared = {
    declaredWaits: [{ at: at(0), wakeAt: at(300), text: "the tester's verdict" }],
  };
  const ended = {
    kind: "worker" as const,
    legion: planner({
      lifecycle: [
        { at: at(-3600), kind: "launch" as const },
        { at: at(0), kind: "end" as const },
      ],
    }),
  };
  const ask = { asks: [{ from: at(0), to: at(300) }] };
  const cases = [
    ["R5 subscription before R6 declared wait", { ...subscribed, ...declared }, "ci_wait"],
    ["R6 declared wait before R7 Legion's end", { ...declared, ...ended }, "agent_wait"],
    ["R7 Legion's end before R10a open ask", { ...ended, ...ask }, "idle"],
  ] as const;
  for (const [name, over, member] of cases) {
    const outside = splitSession(input([first], { span, ...over }), window);
    expect([name, spans(outside)[0]]).toEqual([name, [member, span.from, first.from]]);
    const wait = iv("parked", span.from, first.from);
    const inWait = splitSession(input([wait, first], { span, ...over }), window);
    expect([name, spans(inWait)[0]]).toEqual([name, [member, span.from, first.from]]);
  }
  // R10 before R10a: a subagent after its own answer, with its own ask open.
  const last = iv("model", at(100), at(110));
  const answer: SessionMessage = { at: last.to, role: "assistant", kind: "assistant" };
  const outside = splitSession(
    input([last], {
      kind: "subagent",
      span: { from: last.from, to: at(200) },
      lastMessage: answer,
      ...ask,
    }),
    window
  );
  expect(spans(outside).at(-1)).toEqual(["idle", last.to, at(200)]);
  const wait = iv("parked", last.to, at(200));
  const parent: SessionMessage = { at: wait.to, role: "user:agent", kind: "user" };
  const inWait = splitSession(
    input([last, wait], { kind: "subagent", messages: [answer, parent], ...ask }),
    window
  );
  expect(spans(inWait).at(-1)).toEqual(["idle", last.to, at(200)]);
});

// Tester round 3, gap P3: rule 8, a declared wait, comes before rule 12, a subagent's idle time
// after its answer, on a wait interval and on outside seconds.
test("a subagent's declared wait comes before its idle time after its answer, in a wait and outside", () => {
  const last = iv("model", at(100), at(110));
  const answer: SessionMessage = { at: last.to, role: "assistant", kind: "assistant" };
  const parent: SessionMessage = { at: at(200), role: "user:agent", kind: "user" };
  const wait = iv("parked", last.to, at(200));
  const declared = [{ at: at(105), wakeAt: at(300), text: "the reviewer's verdict" }];
  // The control first: without the declared wait, both are idle.
  for (const [declaredWaits, member] of [
    [[], "idle"],
    [declared, "agent_wait"],
  ] as const) {
    const outside = splitSession(
      input([last], {
        kind: "subagent",
        span: { from: last.from, to: at(200) },
        lastMessage: answer,
        declaredWaits,
      }),
      window
    );
    expect(spans(outside).at(-1)).toEqual([member, last.to, at(200)]);
    const inWait = splitSession(
      input([last, wait], { kind: "subagent", messages: [answer, parent], declaredWaits }),
      window
    );
    expect(spans(inWait).at(-1)).toEqual([member, last.to, at(200)]);
  }
});

test("outside: a lost refusal does not take outside seconds; it covers only seconds R6 labels", () => {
  const last = iv("model", at(0), at(10));
  const span = { from: at(0), to: at(100) };
  const split = splitSession(
    input([last], { span, lostIntervals: [{ from: at(0), to: at(100), causes: ["refusal"] }] }),
    window
  );
  expect(members(split)).toEqual({ model_work: at(10) - at(0), cause_unknown: at(100) - at(10) });
});

test("missing Legion records make idle and agent_wait unknown for a worker; the seconds go on", () => {
  const reason = "no Legion worker events for this session";
  const split = splitSession(
    input([iv("parked", at(0), at(50))], { kind: "worker", legion: { missing: reason } }),
    window
  );
  expect(split.unknownMembers.every((u) => u.reason === reason)).toBe(true);
  expect(split.values.idle).toBeNull();
  expect(members(split)).toEqual({ cause_unknown: at(50) - at(0) });
});

test("error rows are sorted into failed requests, aborts and process exits by their text", () => {
  expect(errorKind(rateLimit)).toBe("rate_limit");
  expect(errorKind("stopReason: error\nrate_limit_error: slow down")).toBe("rate_limit");
  expect(errorKind(quota)).toBe("quota");
  expect(errorKind("stopReason: error\nlitellm.APIConnectionError: Connection error.")).toBe(
    "connection"
  );
  expect(
    errorKind("stopReason: error\nOpenAI responses stream stalled while waiting for the next event")
  ).toBe("stalled_stream");
  expect(errorKind(abort)).toBe("abort");
  expect(errorKind("stopReason: aborted\nInterrupted by user")).toBe("abort");
  expect(errorKind(processExit)).toBe("process_exit");
  // The capture's rate-limit class takes any whole 429 (inputs.py:110); the row is failed either way.
  expect(errorKind("stopReason: error\nline 429: unexpected token")).toBe("rate_limit");
  expect(errorKind("stopReason: error\n500 Internal Server Error: upstream reset")).toBe("other");
  expect(errorKind("stopReason: refusal\nThe model refused")).toBe("refusal");
  expect(errorKind("stopReason: error\nProvider finish_reason: content_filter")).toBe("refusal");
  expect(errorKind("stopReason: error\nThe route is cooling; no request goes to x")).toBe(
    "no_request"
  );
});

// Finding 4: the port gives the capture's answer on the same text. Each expected value is derived
// by hand from `failure_note_sql` (agent-infra#23497 at 5b5bf0e3, inputs.py:88-120, 155-169), as
// ClickHouse runs it: `trimBoth` takes off spaces only; `.` crosses a newline; `^` and `$` hold
// only at the text's ends. The store test in time-split-reads.test.ts runs the capture's own
// expression on these texts too.
test("the port trims spaces only, and its patterns' `.` crosses a newline, as the capture's SQL does", () => {
  const cases: [string, string][] = [
    // An edge newline or tab stays, so an anchored form does not fit: a failed request.
    ["stopReason: error\n\nThe apiKey command `pass x` produced no key", "other"],
    ["stopReason: error\nProvider finish_reason: content_filter\n", "other"],
    ["stopReason: error\n\t400 Bad Request", "other"],
    ["stopReason: error\n\nThinking loop detected", "other"],
    // Spaces are taken off: the anchored forms fit.
    ["stopReason: error\n  Thinking loop detected  ", "loop_detected"],
    ["stopReason: error\n Provider finish_reason: content_filter ", "refusal"],
    // A newline inside a form that `.` spans.
    ["stopReason: error\nrate\nlimit reached", "rate_limit"],
    ["stopReason: error\nThe apiKey command op\nread produced no key", "no_request"],
    [
      "stopReason: stop_sequence\nClaude stopped here because the\nmodel now requires usage credits",
      "no_request",
    ],
    // A marker anywhere in the whole text: past character 300 too.
    [`stopReason: error\n${"x".repeat(400)} refusal`, "refusal"],
  ];
  for (const [text, kind] of cases) expect([text, errorKind(text)]).toEqual([text, kind]);
});

function random(seed: number) {
  let state = seed >>> 0;
  return (lo: number, hi: number) => {
    state = (state + 0x6d2b79f5) >>> 0;
    let x = Math.imul(state ^ (state >>> 15), 1 | state);
    x = (x + Math.imul(x ^ (x >>> 7), 61 | x)) ^ x;
    return lo + (((x ^ (x >>> 14)) >>> 0) % (hi - lo + 1));
  };
}

test("the identities hold exactly on a random mix of sessions", () => {
  const rnd = random(9398);
  const states = [
    "model",
    "tool_work",
    "message_wait",
    "parked",
    "poll_loop",
    "interrupted",
    "stalled",
    "odd",
  ];
  const kinds = [
    "build",
    "command",
    "ci",
    "envoy",
    "subagent",
    "reply",
    "person",
    "sleep",
    "lock",
    "merge_queue",
    "new",
  ];
  const texts = [rateLimit, quota, abort, processExit, "stopReason: error\nsomething else"];
  const classes = ["lean build", "other shell", "tool:read", "tool:eval"];
  for (let n = 0; n < 300; n++) {
    const intervals: StateInterval[] = [];
    const messages: SessionMessage[] = [];
    // Each tool_work interval has a call open throughout; other calls run on into later waits.
    const calls: [string, number, number][] = [];
    let t = window.from + rnd(-2 * H, H);
    const count = rnd(1, 40);
    for (let i = 0; i < count; i++) {
      t += rnd(0, 3) === 0 ? rnd(1, 90_000) : 0;
      const length = rnd(1, rnd(0, 4) === 0 ? 2 * H : 120_000);
      const state = states[rnd(0, states.length - 1)] ?? "model";
      const targets: [string, string?, string?][] = [];
      if (rnd(0, 2) === 0)
        for (let k = rnd(1, 3); k > 0; k--) {
          const kind = kinds[rnd(0, kinds.length - 1)] ?? "build";
          targets.push([
            kind,
            kind === "envoy" ? prTopic(rnd(1, 4)) : `bg_${rnd(1, 3)}`,
            `call-${rnd(1, 3)}`,
          ]);
        }
      intervals.push(iv(state, t, t + length, targets));
      if (state === "tool_work") calls.push([classes[rnd(0, 3)] ?? "", t, t + length]);
      if (rnd(0, 2) === 0)
        calls.push([classes[rnd(0, 3)] ?? "", t + rnd(0, length), t + length + rnd(0, 200_000)]);
      if (rnd(0, 3) === 0)
        messages.push(error(rnd(0, 1) ? t : t + length, texts[rnd(0, texts.length - 1)] ?? ""));
      t += length;
    }
    const first = intervals[0]?.from ?? window.from;
    const span = { from: first - rnd(0, 5000), to: t + rnd(0, 3 * H) };
    const pullRequests = new Map(
      [1, 2, 3, 4].map((pr) => {
        const q = window.from + rnd(-H, 5 * H);
        return [
          pr,
          {
            queue: [{ from: q, to: q + rnd(1, H) }],
            ci: [{ from: q - rnd(1, H), to: q }],
            closed: rnd(0, 1) ? [q + H] : [],
          },
        ];
      })
    );
    const legion = {
      issue: "EXA-1",
      role: rnd(0, 1) ? "architect" : "tester",
      lifecycle: [
        { at: first - H, kind: "launch" as const },
        { at: window.from + rnd(0, 6 * H), kind: "end" as const },
      ],
      claims: [
        { at: first - H, role: "architect", claim: "idle" },
        { at: window.from + rnd(0, 6 * H), role: "tester", claim: rnd(0, 1) ? "working" : "idle" },
      ],
      phases: [{ at: first - H, phase: rnd(0, 1) ? "testing" : "reviewing" }],
      admissionWaiting: [
        { from: window.from + rnd(0, 3 * H), to: window.from + rnd(3 * H, 6 * H) },
      ],
    };
    const split = splitSession(
      input(intervals, {
        kind: rnd(0, 1) ? "worker" : "subagent",
        span,
        classified: { from: first, to: t },
        messages,
        lastMessage: { at: t, role: "assistant", kind: "assistant" },
        callClasses: new Map([
          ["call-1", "lean build"],
          ["call-2", "other shell"],
        ]),
        envoyCalls: [
          {
            at: first - 10,
            op: "subscribe",
            topics: [prTopic(rnd(1, 4)), "dispatch.issue.EXA.EXA-2.>"],
          },
        ],
        declaredWaits: [{ at: first, wakeAt: first + rnd(0, 4 * H), text: `PR #${rnd(1, 4)}` }],
        pullRequests,
        legion: rnd(0, 4) === 0 ? { missing: "not read" } : legion,
        lostIntervals: [
          {
            from: window.from + rnd(0, 3 * H),
            to: window.from + rnd(3 * H, 6 * H),
            causes: ["refusal"],
          },
        ],
        asks: [{ from: window.from + rnd(0, 3 * H), to: window.from + rnd(3 * H, 6 * H) }],
        // The pipeline keeps one row per call per UTC day.
        toolCalls: calls.flatMap(([cls, from, to], k) =>
          from < midnight && midnight < to
            ? [call(`c${k}`, cls, from, midnight), call(`c${k}`, cls, midnight, to)]
            : [call(`c${k}`, cls, from, to)]
        ),
      }),
      window
    );
    expectIdentities(split);
    expectApiSums(split, intervals);
    expect(split.toolsWorkUnknown).toBeNull();
    expect(split.tools.reduce((total, x) => total + (x.workMs ?? Number.NaN), 0)).toBe(
      split.sums.tool_work
    );
    // The level-one groups come from the records alone, by the method's section 1 table: each
    // interval's state, the span's seconds between intervals, and its seconds before and after them.
    const expected = Object.fromEntries(groupNames.map((g) => [g, 0])) as TimeSplit["groups"];
    const clip = (from: number, to: number) =>
      Math.max(0, Math.min(to, window.to) - Math.max(from, window.from));
    let previous = first;
    for (const i of intervals) {
      const group = Object.hasOwn(stateGroup, i.state) ? stateGroup[i.state] : undefined;
      expected[group ?? "unknown"] += clip(i.from, i.to);
      expected.residual_gap += clip(previous, i.from);
      previous = i.to;
    }
    expected.outside_classifier += clip(span.from, first) + clip(t, span.to);
    expect(split.groups).toEqual(expected);
    // Finding 6(a): the open time is the transcript span clipped to the window, from the records.
    expect(split.openMs).toBe(clip(span.from, span.to));
  }
});

// B6(d): the members an input moves are found by changing its records, not from a list.
type Rnd = (lo: number, hi: number) => number;
const pick = <T>(rnd: Rnd, values: readonly T[]): T => values[rnd(0, values.length - 1)] as T;
const readKeys = [
  "messages",
  "lastMessage",
  "callClasses",
  "jobs",
  "envoyCalls",
  "declaredWaits",
  "pullRequests",
  "legion",
  "lostIntervals",
  "asks",
  "facts",
  "toolCalls",
] as const;
type ReadKey = (typeof readKeys)[number];

// One random record set for `key`, over the intervals [first, last) of a session.
function recordsOf(key: ReadKey, rnd: Rnd, intervals: readonly StateInterval[]): unknown {
  const first = intervals[0]?.from ?? T;
  const last = intervals.at(-1)?.to ?? T;
  const when = () => rnd(first - 60_000, last);
  const pr = () => pick(rnd, [1, 2, 3, 4, 9]);
  const topic = () =>
    pick(rnd, [prTopic(pr()), prTopic(pr(), ".checks"), "dispatch.issue.EXA.EXA-2.>"]);
  const span = () => {
    const from = when();
    return { from, to: from + rnd(1_000, 90_000) };
  };
  switch (key) {
    case "messages":
      return intervals.flatMap((i): SessionMessage[] => [
        ...(rnd(0, 2) === 0
          ? [
              error(
                i.to,
                pick(rnd, [rateLimit, quota, abort, processExit, "stopReason: error\nboom"])
              ),
            ]
          : []),
        ...(rnd(0, 7) === 0 ? [{ at: i.to, role: "user", kind: "user", text: relaunch }] : []),
        ...(rnd(0, 3) === 0 ? [{ at: i.from, role: "assistant", kind: "assistant" }] : []),
        ...(rnd(0, 3) === 0
          ? [
              {
                at: i.to,
                role: pick(rnd, ["user:agent", "custom:irc:incoming", "custom:x"]),
                kind: "user",
              },
            ]
          : []),
      ]);
    case "lastMessage":
      return pick(rnd, [
        null,
        { at: last, role: "assistant", kind: "assistant" },
        { at: last, role: "user:agent", kind: "user" },
      ]);
    case "callClasses":
      return new Map([1, 2, 3].map((k) => [`call-${k}`, pick(rnd, ["lean build", "other shell"])]));
    case "jobs":
      return [1, 2, 3].map((k) => ({
        job: `bg_${k}`,
        callId: `call-${rnd(1, 3)}`,
        at: first - rnd(1, 9_000),
      }));
    case "envoyCalls":
      return Array.from({ length: rnd(0, 4) }, () => ({
        at: when(),
        op: pick(rnd, ["subscribe", "subscribe", "unsubscribe"] as const),
        topics: rnd(0, 5) === 0 ? null : [topic(), topic()],
      }));
    case "declaredWaits":
      return Array.from({ length: rnd(0, 3) }, () => {
        const at = when();
        const n = pr();
        const text = pick(rnd, [
          `PR #${n}`,
          `${repository}#${n} in the queue`,
          "the tester's verdict",
        ]);
        return { at, wakeAt: at + rnd(1_000, 120_000), text };
      });
    case "pullRequests":
      return new Map(
        [1, 2, 3, 4]
          .filter(() => rnd(0, 3) > 0)
          .map((n) => [n, { queue: [span()], ci: [span()], closed: rnd(0, 1) ? [when()] : [] }])
      );
    case "legion":
      return {
        issue: "EXA-1",
        role: pick(rnd, ["architect", "tester", "planner", "implementer"]),
        lifecycle: [
          { at: first - H, kind: "launch" as const },
          ...(rnd(0, 1) ? [{ at: when(), kind: "end" as const }] : []),
        ],
        claims: [
          { at: first - H, role: "architect", claim: pick(rnd, ["idle", "working"]) },
          { at: when(), role: "tester", claim: pick(rnd, ["idle", "working"]) },
          { at: when(), role: "planner", claim: pick(rnd, ["idle", "working"]) },
        ],
        phases: [{ at: first - H, phase: pick(rnd, ["testing", "planning", "reviewing"]) }],
        admissionWaiting: rnd(0, 1) ? [span()] : [],
      };
    case "lostIntervals":
      return Array.from({ length: rnd(0, 2) }, () => ({
        ...span(),
        causes: pick(rnd, [["refusal"], ["compaction"]]),
      }));
    case "asks":
      return Array.from({ length: rnd(0, 2) }, () => {
        const s = span();
        return rnd(0, 2) === 0 ? { from: s.from, to: Number.POSITIVE_INFINITY } : s;
      });
    case "facts":
      // Facts as the contract writes them: each on the span of an interval of its set.
      return intervals.flatMap((i, k) => [
        ...(i.state === "model" && rnd(0, 2) === 0
          ? [fact("model_request_failed", "rate_limit", i.from, i.to)]
          : []),
        ...(k > 0 && rnd(0, 3) === 0
          ? [fact("after_failed_request", "rate_limit", i.from, i.to)]
          : []),
        ...(i.state === "model" && rnd(0, 4) === 0
          ? [fact("model_across_inbound", "inter_agent", i.from, i.to)]
          : []),
      ]);
    case "toolCalls":
      return Array.from({ length: rnd(0, 4) }, (_, k) => {
        const s = span();
        return call(`c${k}`, pick(rnd, ["lean build", "tool:read"]), s.from, s.to);
      });
  }
}

function randomSession(rnd: Rnd): SessionInput {
  const intervals: StateInterval[] = [];
  let t = window.from + rnd(0, 2 * H);
  for (let k = rnd(3, 14); k > 0; k--) {
    t += rnd(0, 3) === 0 ? rnd(1, 30_000) : 0;
    const length = rnd(1_000, 60_000);
    const state = pick(rnd, [
      "model",
      "tool_work",
      "message_wait",
      "parked",
      "poll_loop",
      "interrupted",
      "stalled",
    ]);
    const targets: [string, string?, string?][] = [];
    if (state !== "interrupted" && rnd(0, 1) === 0)
      for (let n = rnd(1, 2); n > 0; n--) {
        const kind = pick(rnd, [
          "command",
          "envoy",
          "build",
          "ci",
          "person",
          "subagent",
          "merge_queue",
        ]);
        const target =
          kind === "envoy"
            ? pick(rnd, [prTopic(pick(rnd, [1, 2, 9])), "dispatch.issue.EXA.EXA-3.>"])
            : `bg_${rnd(1, 3)}`;
        targets.push([kind, target, `call-${rnd(1, 3)}`]);
      }
    intervals.push(
      iv(state, t, t + length, state === "message_wait" || state === "parked" ? targets : [])
    );
    t += length;
  }
  const first = intervals[0]?.from ?? T;
  const classifier = pick(rnd, [priorTag, nextTag]);
  const { facts, ...records } = Object.fromEntries(
    readKeys.map((key) => [key, recordsOf(key, rnd, intervals)])
  );
  return input(intervals, {
    ...(records as Partial<SessionInput>),
    kind: pick(rnd, ["worker", "subagent", "other"] as const),
    classifier,
    span: { from: first - rnd(0, 30_000), to: t + rnd(0, 60_000) },
    classified: { from: first, to: t },
    facts: classifier === nextTag ? (facts as SetFact[]) : null,
  });
}

// `base` with input `key` replaced; the facts are the set's.
function withRead(base: SessionInput, key: ReadKey, value: unknown): SessionInput {
  if (key !== "facts") return { ...base, [key]: value };
  return { ...base, set: { ...setOf(base), facts: value as StateSet["facts"] } };
}

// Builds and splits about 12 inputs × many sessions; it runs for several seconds under load.
test("B6(d): every member an input's records move is unknown or may include, when that input is not read", () => {
  const rnd = random(14_597);
  const failures: string[] = [];
  // So that a pass is not a run that moved nothing: the members each input moved at least once.
  const moved = new Map<ReadKey, Set<Member>>(readKeys.map((key) => [key, new Set()]));
  for (let n = 0; n < 150; n++) {
    const base = randomSession(rnd);
    const reference = splitSession(base, window);
    const { intervals } = setOf(base);
    expectApiSums(reference, intervals);
    for (const key of readKeys) {
      if (key === "facts" && setOf(base).facts === null) continue;
      const blind = splitSession(withRead(base, key, { missing: `${key} not read` }), window);
      const unknown = blind.unknownMembers.map((u) => u.member);
      const included = blind.mayInclude.map((m) => m.member);
      // A member is listed at most once, and never both unknown and in mayInclude.
      expect(new Set(included).size).toBe(included.length);
      expect(included.filter((m) => unknown.includes(m))).toEqual([]);
      const covered = new Set([...unknown, ...included]);
      const changed = [
        blind,
        ...[1, 2, 3].map(() =>
          splitSession(withRead(base, key, recordsOf(key, rnd, intervals)), window)
        ),
      ];
      for (const split of changed) {
        expectApiSums(split, intervals);
        for (const m of activityNames)
          if (split.sums[m] !== reference.sums[m]) {
            moved.get(key)?.add(m);
            if (!covered.has(m))
              failures.push(
                `session ${n}: ${key} moves ${m}, which is neither unknown nor may include`
              );
          }
      }
    }
  }
  expect(failures.slice(0, 10)).toEqual([]);
  // Tool calls never move a member; every other input moves at least one.
  expect([...(moved.get("toolCalls") ?? [])]).toEqual([]);
  for (const key of readKeys)
    if (key !== "toolCalls") expect([key, (moved.get(key)?.size ?? 0) > 0]).toEqual([key, true]);
}, 60_000);

test("the parts are the API design's 20 parts, and every activity has a sum and a value unless it is unknown", () => {
  const split = splitSession(input([iv("model", at(0), at(1))]), window);
  expect(Object.keys(partsOf(split)).sort()).toEqual([...apiPartNames].sort());
  expect(Object.keys(split.sums).sort()).toEqual([...activityNames].sort());
  // Each activity but tool_work is an API part; the API gives tool_work by class (decision 11).
  const parts = Object.keys(partsOf(split));
  expect(activityNames.filter((m) => !parts.includes(m))).toEqual(["tool_work"]);
  for (const member of activityNames) expect(split.values[member]).toBe(split.sums[member]);
});

// R8 at the API (tester round 3, gap P1): `parts_unknown` names each null part with its input's
// reason, and no part that has a value.
test("parts_unknown gives each null part with its reason, and no part that has a value", () => {
  const parked = [iv("parked", at(0), at(10))];
  const split = splitSession(
    input(parked, {
      lostIntervals: { missing: "lost intervals not read" },
      asks: { missing: "asks not read" },
    }),
    window
  );
  expect(partsUnknownOf(split).sort((a, b) => (a.part < b.part ? -1 : 1))).toEqual([
    { part: "person_wait", reason: expect.stringContaining("asks not read") },
    { part: "refused_model_call", reason: expect.stringContaining("lost intervals not read") },
  ]);
  const nulls = Object.entries(partsOf(split)).filter(([, v]) => v === null);
  expect(nulls.map(([part]) => part).sort()).toEqual(["person_wait", "refused_model_call"]);
  // The control: with every input read, no part is null and none is listed.
  expect(partsUnknownOf(splitSession(input(parked), window))).toEqual([]);
});

// Capture's contract for r6-2026-12-28.1 (INFRA-979 capture lead, 28 December): a fact's span
// equals one interval's span in its set.
const fact = (kind: string, cls: string, from: number, to: number, matched = true): SetFact => ({
  kind,
  class: cls,
  from,
  to,
  matched,
});
const buildCall = new Map([["call-build", "lean build"]]);
const buildJob = [{ job: "bg_1", callId: "call-build", at: at(1) }];

test("R6 versions: a prior set derives F2 and F4; a next set reads them from its facts and derives neither", () => {
  const rows = [error(at(12), rateLimit), error(at(14), rateLimit)];
  const records = { messages: rows, callClasses: buildCall, jobs: buildJob };
  const prior = splitSession(
    input(
      [
        iv("model", at(0), at(2)),
        iv("interrupted", at(2), at(3)),
        iv("message_wait", at(3), at(10), [["command", "bg_1", "call-build"]]),
        iv("interrupted", at(10), at(12)),
        iv("model", at(12), at(12.5)),
        iv("message_wait", at(12.5), at(14)),
        iv("message_wait", at(14), at(15)),
      ],
      { classifier: priorTag, ...records }
    ),
    window
  );
  expectIdentities(prior);
  expect(spans(prior)).toEqual([
    ["model_work", at(0), at(2)],
    ["interrupted_other", at(2), at(3)],
    ["build_wait", at(3), at(10)],
    ["failed_model_request", at(10), at(12)],
    ["model_work", at(12), at(12.5)],
    ["failed_model_request", at(12.5), at(14)],
    ["cause_unknown", at(14), at(15)],
  ]);
  // The same session as a next set: model across the inbound message, the build wait R6 does
  // not class `build` is a command, the failed attempt and the gap after it come from facts, and
  // an error row alone derives nothing.
  const next = splitSession(
    input(
      [
        iv("model", at(0), at(2)),
        iv("model", at(2), at(3)),
        iv("message_wait", at(3), at(10), [["command", "bg_1", "call-build"]]),
        iv("model", at(10), at(12)),
        iv("model", at(12), at(12.5)),
        iv("message_wait", at(12.5), at(14)),
        iv("message_wait", at(14), at(15)),
      ],
      {
        classifier: nextTag,
        ...records,
        facts: [
          fact("model_across_inbound", "inter_agent", at(2), at(3)),
          fact("model_request_failed", "rate_limit", at(10), at(12)),
          fact("after_failed_request", "rate_limit", at(14), at(15)),
        ],
      }
    ),
    window
  );
  expectIdentities(next);
  expect(spans(next)).toEqual([
    ["model_work", at(0), at(3)],
    ["command_wait", at(3), at(10)],
    ["failed_model_request", at(10), at(12)],
    ["model_work", at(12), at(12.5)],
    ["cause_unknown", at(12.5), at(15)],
  ]);
  expect(next.unknownMembers).toEqual([]);
});

test("R6 versions: a next set does not need the call classes that a prior set needs", () => {
  const wait = iv("message_wait", at(0), at(10), [["command", "bg_1", "call-build"]]);
  const lacking = { callClasses: { missing: "call classes not read" } } as const;
  const prior = splitSession(input([wait], { classifier: priorTag, ...lacking }), window);
  expect(prior.values.build_wait).toBeNull();
  const next = splitSession(input([wait], { classifier: nextTag, facts: [], ...lacking }), window);
  expect(next.values.build_wait).toBe(0);
  expect(next.values.command_wait).toBe(10_000);
});

test("R6 versions: a next set's missing or unmatched fact reads its part unknown, with the reason", () => {
  const intervals = [iv("model", at(0), at(3)), iv("message_wait", at(3), at(5))];
  // No facts: the empty array of a next set says there is no failed request.
  const none = splitSession(input(intervals, { classifier: nextTag, facts: [] }), window);
  expect(none.values.failed_model_request).toBe(0);
  expect(none.values.model_work).toBe(3_000);
  // Facts the reader could not read: failed attempts may hide in model, so both parts are unknown.
  const unread = splitSession(
    input(intervals, { classifier: nextTag, facts: { missing: "no facts column" } }),
    window
  );
  expectIdentities(unread);
  expect(unread.values.failed_model_request).toBeNull();
  expect(unread.values.model_work).toBeNull();
  expect(unread.unknownMembers.map((u) => u.reason)).toContain("no facts column");
  // A fact whose span no interval has: that span is unknown, and so is the fact's part.
  const unmatched = splitSession(
    input(intervals, {
      classifier: nextTag,
      facts: [fact("model_request_failed", "quota", at(1), at(2), false)],
    }),
    window
  );
  expectIdentities(unmatched);
  expect(spans(unmatched)).toEqual([
    ["model_work", at(0), at(1)],
    ["unknown", at(1), at(2)],
    ["model_work", at(2), at(3)],
    ["cause_unknown", at(3), at(5)],
  ]);
  expect(unmatched.values.failed_model_request).toBeNull();
  const reason = unmatched.unknownMembers.find((u) => u.member === "failed_model_request")?.reason;
  expect(reason).toContain(nextTag);
  expect(reason).toContain("model_request_failed");
});

test("R6 versions: a failed interval inside model time counts once, as a failed request", () => {
  const split = splitSession(
    input([iv("model", at(0), at(3)), iv("model", at(3), at(5)), iv("model", at(5), at(10))], {
      classifier: nextTag,
      facts: [fact("model_request_failed", "connection", at(3), at(5))],
    }),
    window
  );
  expectIdentities(split);
  expect(spans(split)).toEqual([
    ["model_work", at(0), at(3)],
    ["failed_model_request", at(3), at(5)],
    ["model_work", at(5), at(10)],
  ]);
  expect(split.sums.model_work + split.sums.failed_model_request).toBe(split.openMs ?? Number.NaN);
  expect(split.groups.work).toBe(10_000);
});

test("R6 versions: the gap after a failed request goes by its own state in both versions, never as failed time", () => {
  const rows = [error(at(2), rateLimit)];
  for (const [state, after] of [
    ["message_wait", { cause_unknown: 3_000 }],
    ["model", { model_work: 3_000 }],
  ] as const) {
    const prior = splitSession(
      input([iv("interrupted", at(0), at(2)), iv(state, at(2), at(5))], {
        classifier: priorTag,
        messages: rows,
      }),
      window
    );
    const next = splitSession(
      input([iv("model", at(0), at(2)), iv(state, at(2), at(5))], {
        classifier: nextTag,
        messages: rows,
        facts: [
          fact("model_request_failed", "rate_limit", at(0), at(2)),
          fact("after_failed_request", "rate_limit", at(2), at(5)),
        ],
      }),
      window
    );
    for (const split of [prior, next]) {
      expectIdentities(split);
      expect(members(split)).toEqual({ failed_model_request: 2_000, ...after });
    }
  }
});

// The capture lead's decision 2 (envoy fa8174fe, 28 December) and answer (10:37Z, through the
// architect): omp's exit text decides only where the capture's rule gives no failed request. A
// row whose stop reason the rule does not except is a failed request (agent-infra#23497 at
// 5b5bf0e3, inputs.py:155-169 `failure_note_sql`): this text fits no class, so it is `other`.
const exitAsFailure = "stopReason: error\nPrevious OMP process exited before completing the turn.";

test("decision 2: omp's exit text on a row the capture's rule calls a failed request is failed time, never idle, in both R6 versions", () => {
  // A next set: the classifier's fact decides; the failed request's seconds are `model`.
  const next = splitSession(
    input([iv("model", at(0), at(2)), iv("interrupted", at(2), at(5))], {
      classifier: nextTag,
      messages: [error(at(2), exitAsFailure)],
      facts: [
        fact("model_request_failed", "other", at(0), at(2)),
        fact("after_failed_request", "other", at(2), at(5)),
      ],
    }),
    window
  );
  expect(spans(next)).toEqual([
    ["failed_model_request", at(0), at(2)],
    ["interrupted_other", at(2), at(5)],
  ]);
  expectIdentities(next);
  expect(errorKind(exitAsFailure)).toBe("other");
  // A prior set: the port of failure_note_sql stands in for the classifier, whatever the state
  // of the interval that ends at the row.
  for (const state of ["interrupted", "message_wait", "model"]) {
    const prior = splitSession(
      input([iv(state, at(0), at(2))], {
        classifier: priorTag,
        messages: [error(at(2), exitAsFailure)],
      }),
      window
    );
    expect([state, spans(prior)]).toEqual([state, [["failed_model_request", at(0), at(2)]]]);
  }
  // With stop reason aborted the row gives no fact; before it, in a wait, the process was down.
  for (const [classifier, facts] of [
    [priorTag, null],
    [nextTag, []],
  ] as const) {
    const exit = splitSession(
      input([iv("message_wait", at(0), at(2))], {
        classifier,
        facts,
        messages: [error(at(2), processExit)],
      }),
      window
    );
    expect([classifier, spans(exit)]).toEqual([classifier, [["idle", at(0), at(2)]]]);
  }
});

// The capture lead's answer (28 December, 10:37Z, through the architect), from agent-infra#23497
// at 5b5bf0e3. Two shapes of omp's exit text are no failed request, so they give no fact and no
// model time (README "Failed requests" lines 53-54; inputs.py:157,162-163, where `no_failure`
// holds `stop IN ('', 'aborted')` and `startsWith(stop, 'refusal')`): shape A has stop reason
// refusal, shape B no `stopReason:` first line. The state of the interval before such a row
// (session_timeline.py:1959-1985, the gap's state; :211 `is_agent_event`; :487
// `mark_model_spans`): (1) with a call open, the call's state: tool_work, stalled or poll_loop;
// (2) otherwise after a tool result or a compaction, interrupted, never model, as the row is no
// agent event; (3) otherwise message_wait, or parked past the long gap. The process was down only
// in (3), where the exit text gives idle; (2) is R3's interrupted_other, and (1) the call's time.
const exitText = "Previous OMP process exited before completing the turn.";

test("an exit row the capture excepts (shapes A and B): idle before it only in a wait; interrupted_other after a tool result; the call's time with a call open; in both R6 versions", () => {
  for (const [shape, text] of [
    ["A", `stopReason: refusal\n${exitText}`],
    ["B", exitText],
  ] as const)
    for (const [classifier, facts] of [
      [priorTag, null],
      [nextTag, []],
    ] as const) {
      const label = `shape ${shape}, ${classifier}`;
      const before = (interval: StateInterval) =>
        spans(
          splitSession(
            input([interval], { classifier, facts, messages: [error(interval.to, text)] }),
            window
          )
        );
      // (1) A call open: R6 keeps the call's state. Tool work is the call's tool time; a wait
      // tool's poll_loop goes by the target it waits on (the method's rule 6 table: build).
      expect([label, before(iv("tool_work", at(0), at(2)))]).toEqual([
        label,
        [["tool_work", at(0), at(2)]],
      ]);
      expect([label, before(iv("poll_loop", at(0), at(2), [["build", "bg_1"]]))]).toEqual([
        label,
        [["build_wait", at(0), at(2)]],
      ]);
      // (2) After a tool result: interrupted, R3's interrupted_other.
      expect([label, before(iv("interrupted", at(0), at(2)))]).toEqual([
        label,
        [["interrupted_other", at(0), at(2)]],
      ]);
      // (3) A wait with no call open: the process was down until it ran again.
      expect([label, before(iv("message_wait", at(0), at(2)))]).toEqual([
        label,
        [["idle", at(0), at(2)]],
      ]);
      expect([label, before(iv("parked", at(0), at(700)))]).toEqual([
        label,
        [["idle", at(0), at(700)]],
      ]);
    }
  // Omp's exit text with stop reason error is a failed request of class other (decision 2): a
  // prior set's wait that ends at it is failed time, in any of the three positions.
  const failed = `stopReason: error\n${exitText}`;
  for (const state of ["poll_loop", "interrupted", "message_wait"]) {
    const split = splitSession(
      input([iv(state, at(0), at(2))], { classifier: priorTag, messages: [error(at(2), failed)] }),
      window
    );
    expect([state, spans(split)]).toEqual([state, [["failed_model_request", at(0), at(2)]]]);
  }
});

test("B2: the refusal rule keeps the seconds it takes in both versions; a failed-request fact counts only on a model interval", () => {
  const lost = { from: at(1), to: at(5), causes: ["refusal"] };
  // The live version: R6 labels the failed attempt interrupted, and it ends at the error row.
  const prior = splitSession(
    input([iv("interrupted", at(0), at(2)), iv("message_wait", at(2), at(5))], {
      classifier: priorTag,
      messages: [error(at(2), rateLimit)],
      lostIntervals: [lost],
    }),
    window
  );
  expect(spans(prior)).toEqual([
    ["failed_model_request", at(0), at(1)],
    ["refused_model_call", at(1), at(2)],
    ["refused_model_call", at(2), at(5)],
  ]);
  // The next version labels the failed attempt model: rule 1 takes no model second.
  const after = fact("after_failed_request", "rate_limit", at(2), at(5));
  const next = splitSession(
    input([iv("model", at(0), at(2)), iv("message_wait", at(2), at(5))], {
      classifier: nextTag,
      facts: [fact("model_request_failed", "rate_limit", at(0), at(2)), after],
      lostIntervals: [lost],
    }),
    window
  );
  expect(spans(next)).toEqual([
    ["failed_model_request", at(0), at(2)],
    ["refused_model_call", at(2), at(5)],
  ]);
  // A failed-request fact on an interval R6 does not label model is unmatched: its span is
  // unknown, never a failed request that takes the refusal's seconds.
  const offModel = splitSession(
    input([iv("interrupted", at(0), at(2)), iv("message_wait", at(2), at(5))], {
      classifier: nextTag,
      facts: [fact("model_request_failed", "rate_limit", at(0), at(2)), after],
      lostIntervals: [lost],
    }),
    window
  );
  expect(spans(offModel)).toEqual([
    ["unknown", at(0), at(2)],
    ["refused_model_call", at(2), at(5)],
  ]);
  expect(offModel.values.failed_model_request).toBeNull();
  const reason = offModel.unknownMembers.find((u) => u.member === "failed_model_request")?.reason;
  expect(reason).toContain(nextTag);
  expect(reason).toContain("model_request_failed");
});

test("a fact the reader marks matched, whose interval the module did not receive, breaks the reader's contract: its span is unknown", () => {
  // Decision 3 (the capture lead, envoy fa8174fe): the reader sends a matched fact only with its
  // counted interval, and drops a fact on an uncounted interval with that interval. A matched fact
  // with no interval here is a fault of the read, so its span and part are unknown, never placed.
  const split = splitSession(
    input([iv("model", at(0), at(3)), iv("message_wait", at(3), at(5))], {
      classifier: nextTag,
      facts: [fact("model_request_failed", "quota", at(3.5), at(4.5))],
    }),
    window
  );
  expect(spans(split)).toEqual([
    ["model_work", at(0), at(3)],
    ["cause_unknown", at(3), at(3.5)],
    ["unknown", at(3.5), at(4.5)],
    ["cause_unknown", at(4.5), at(5)],
  ]);
  expect(split.values.failed_model_request).toBeNull();
  const reason = split.unknownMembers.find((u) => u.member === "failed_model_request")?.reason;
  expect(reason).toContain("model_request_failed");
  expect(reason).toContain("matched");
});

test("B5: an unmatched fact's span is unknown wherever it falls: an interval, a residual gap or outside seconds", () => {
  const orphan = (from: number, to: number) =>
    fact("model_request_failed", "connection", from, to, false);
  const split = splitSession(
    input([iv("model", at(0), at(10)), iv("model", at(20), at(30))], {
      classifier: nextTag,
      span: { from: at(0), to: at(40) },
      classified: { from: at(0), to: at(30) },
      facts: [
        orphan(at(2), at(4)),
        orphan(at(9), at(12)),
        orphan(at(16), at(18)),
        orphan(at(32), at(35)),
      ],
    }),
    window
  );
  expect(spans(split)).toEqual([
    ["model_work", at(0), at(2)],
    ["unknown", at(2), at(4)],
    ["model_work", at(4), at(9)],
    ["unknown", at(9), at(10)],
    ["unknown", at(10), at(12)],
    ["residual_gap", at(12), at(16)],
    ["unknown", at(16), at(18)],
    ["residual_gap", at(18), at(20)],
    ["model_work", at(20), at(30)],
    ["cause_unknown", at(30), at(32)],
    ["unknown", at(32), at(35)],
    ["cause_unknown", at(35), at(40)],
  ]);
  // The level-one groups stay R6's.
  expect([split.groups.work, split.groups.residual_gap, split.groups.outside_classifier]).toEqual([
    20_000, 10_000, 10_000,
  ]);
  expectIdentities(split);
});

test("N14: a failed-request fact on tool work is unmatched, not a failed request", () => {
  const split = splitSession(
    input([iv("model", at(0), at(1)), iv("tool_work", at(1), at(4))], {
      classifier: nextTag,
      facts: [fact("model_request_failed", "connection", at(1), at(4))],
    }),
    window
  );
  expect(spans(split)).toEqual([
    ["model_work", at(0), at(1)],
    ["unknown", at(1), at(4)],
  ]);
  expect(split.values.failed_model_request).toBeNull();
  const reason = split.unknownMembers.find((u) => u.member === "failed_model_request")?.reason;
  expect(reason).toContain(nextTag);
  expect(reason).toContain("model_request_failed");
});

// The API design's sums, written from its text: a failed request inside R6 `model` is in `work`
// and `failed_model_request` once each, and never in `model_work`. "When no part is null" the sums
// hold; an answer that cannot hold one of them has a null part in it. With every part and the
// work shares known, the classes' `work_ms` add up to `work - model_work - failed_request_in_model`.
function expectApiSums(split: TimeSplit, intervals: readonly StateInterval[]) {
  const p = partsOf(split);
  const total = (keys: readonly ApiPart[]) =>
    keys.some((k) => p[k] === null) ? null : keys.reduce((t, k) => t + (p[k] ?? 0), 0);
  const holds = (what: string, left: number | null, right: number | null) => {
    if (left !== null && right !== null) expect([what, left]).toEqual([what, right]);
  };
  holds(
    "parts of open_ms",
    total([
      "work",
      "waiting",
      "stalled",
      "interrupted",
      "outside_classifier",
      "residual_gap",
      "unknown",
    ]),
    split.openMs
  );
  holds(
    "wait parts",
    total(["waiting", "interrupted", "outside_classifier", "failed_request_in_model"]),
    total([
      "refused_model_call",
      "failed_model_request",
      "build_wait",
      "ci_wait",
      "merge_queue_wait",
      "person_wait",
      "agent_wait",
      "command_wait",
      "idle",
      "interrupted_other",
      "cause_unknown",
    ])
  );
  // states.model: the R6 `model` seconds of the records, clipped to the window.
  const statesModel = intervals
    .filter((i) => i.state === "model")
    .reduce(
      (t, i) => t + Math.max(0, Math.min(i.to, window.to) - Math.max(i.from, window.from)),
      0
    );
  holds("states.model", total(["model_work", "failed_request_in_model"]), statesModel);
  const work = total(["work"]);
  const netModel = total(["model_work", "failed_request_in_model"]);
  holds(
    "tool shares",
    split.toolsWorkUnknown === null
      ? split.tools.reduce((t, x) => t + (x.workMs ?? Number.NaN), 0)
      : null,
    work === null || netModel === null ? null : work - netModel
  );
}

function expectAllPartsKnown(split: TimeSplit) {
  const nulls = Object.entries(partsOf(split)).filter(([, v]) => v === null);
  expect(nulls).toEqual([]);
}

test("the API sums hold for a session with a failed request inside R6 model, in both versions", () => {
  const intervals = [
    iv("model", at(0), at(3)),
    iv("model", at(3), at(5)),
    iv("message_wait", at(5), at(9)),
    iv("model", at(9), at(12)),
  ];
  const prior = splitSession(
    input(intervals, { classifier: priorTag, messages: [error(at(5), rateLimit)] }),
    window
  );
  expect(partsOf(prior).failed_request_in_model).toBe(2_000);
  expect(partsOf(prior).model_work).toBe(6_000);
  expectAllPartsKnown(prior);
  expectApiSums(prior, intervals);
  const next = splitSession(
    input(intervals, {
      classifier: nextTag,
      facts: [
        fact("model_request_failed", "rate_limit", at(3), at(5)),
        fact("after_failed_request", "rate_limit", at(5), at(9)),
      ],
    }),
    window
  );
  expect(partsOf(next).failed_request_in_model).toBe(2_000);
  expect(partsOf(next).model_work).toBe(6_000);
  expectAllPartsKnown(next);
  expectApiSums(next, intervals);
});

// Decision 3 (the capture lead, envoy fa8174fe): a fact that matches no whole interval breaks the
// contract, and makes its span unknown and its activity unknown, with a reason. So each member
// that would hold those seconds is null with the fact's reason, at the API too.
test("decision 3: an unmatched after_failed_request over a wait makes the wait's member unknown, and the API sums hold", () => {
  const intervals = [iv("model", at(0), at(3)), iv("message_wait", at(3), at(6))];
  const split = splitSession(
    input(intervals, {
      classifier: nextTag,
      facts: [fact("after_failed_request", "rate_limit", at(3.5), at(5), false)],
    }),
    window
  );
  expect(spans(split)).toEqual([
    ["model_work", at(0), at(3)],
    ["cause_unknown", at(3), at(3.5)],
    ["unknown", at(3.5), at(5)],
    ["cause_unknown", at(5), at(6)],
  ]);
  expect(split.values.cause_unknown).toBeNull();
  expect(partsOf(split).cause_unknown).toBeNull();
  const reason = split.unknownMembers.find((u) => u.member === "cause_unknown")?.reason;
  expect(reason).toContain("after_failed_request");
  expect(split.values.model_work).toBe(3_000);
  expectIdentities(split);
  expectApiSums(split, intervals);
});

test("decision 3: an unmatched after_failed_request over model time makes model_work unknown, and the API sums hold", () => {
  const intervals = [iv("model", at(0), at(3)), iv("message_wait", at(3), at(5))];
  const split = splitSession(
    input(intervals, {
      classifier: nextTag,
      facts: [fact("after_failed_request", "rate_limit", at(1), at(2), false)],
    }),
    window
  );
  expect(split.values.model_work).toBeNull();
  expect(partsOf(split).model_work).toBeNull();
  const reason = split.unknownMembers.find((u) => u.member === "model_work")?.reason;
  expect(reason).toContain("after_failed_request");
  // The wait it does not touch stays known.
  expect(split.values.cause_unknown).toBe(2_000);
  expectIdentities(split);
  expectApiSums(split, intervals);
});

test("decision 3: an unmatched model_request_failed inside model makes model_work and the failed request unknown", () => {
  const intervals = [iv("model", at(0), at(10))];
  const split = splitSession(
    input(intervals, {
      classifier: nextTag,
      facts: [fact("model_request_failed", "connection", at(4), at(5), false)],
    }),
    window
  );
  // The second could be model work or a failed request: neither part is known.
  expect(split.values.model_work).toBeNull();
  expect(split.values.failed_model_request).toBeNull();
  expect(partsOf(split).model_work).toBeNull();
  expect(partsOf(split).failed_request_in_model).toBeNull();
  for (const member of ["model_work", "failed_model_request"])
    expect(split.unknownMembers.find((u) => u.member === member)?.reason).toContain(
      "model_request_failed"
    );
  expectIdentities(split);
  expectApiSums(split, intervals);
});

test("decision 3: an unmatched fact over tool work with a call open makes tool_work and every work share unknown", () => {
  const intervals = [iv("model", at(0), at(1)), iv("tool_work", at(1), at(11))];
  const split = splitSession(
    input(intervals, {
      classifier: nextTag,
      facts: [fact("after_failed_request", "connection", at(4), at(6), false)],
      toolCalls: [call("c1", "tool:read", at(1), at(11))],
    }),
    window
  );
  expect(split.values.tool_work).toBeNull();
  expect(split.toolsWorkUnknown).toContain("after_failed_request");
  expect(split.tools.map((t) => [t.class, t.workMs])).toEqual([["tool:read", null]]);
  expect(split.values.model_work).toBe(1_000);
  expectIdentities(split);
  expectApiSums(split, intervals);
});

// Reviewer round 3, finding 1: `stalled` and `residual_gap` name both an R6 group and an activity,
// and the API gives one part for each. When the module calls the activity unknown, that part is
// null with the fact's reason, as every other part is, never the group's seconds with no reason.
test("decision 3: a fact that takes stalled or residual-gap seconds makes that API part null, with the fact's reason", () => {
  const cases = [
    // A failed request on a stalled interval, not on a model interval: it breaks the contract.
    [
      "stalled",
      [iv("model", at(0), at(10)), iv("stalled", at(10), at(20))],
      fact("model_request_failed", "connection", at(10), at(20)),
    ],
    // A fact in the residual gap between two intervals, which no whole interval has.
    [
      "residual_gap",
      [iv("model", at(0), at(10)), iv("model", at(20), at(30))],
      fact("after_failed_request", "connection", at(12), at(18), false),
    ],
  ] as const;
  for (const [part, intervals, orphan] of cases) {
    // The control: without the fact, the part holds its 10 seconds.
    const clean = splitSession(input([...intervals], { classifier: nextTag, facts: [] }), window);
    expect([part, partsOf(clean)[part]]).toEqual([part, 10_000]);
    const split = splitSession(
      input([...intervals], { classifier: nextTag, facts: [orphan] }),
      window
    );
    expect([part, split.values[part]]).toEqual([part, null]);
    expect([part, partsOf(split)[part]]).toEqual([part, null]);
    const reason = partsUnknownOf(split).find((u) => u.part === part)?.reason;
    expect([part, reason]).toEqual([part, expect.stringContaining(orphan.kind)]);
    expectIdentities(split);
    expectApiSums(split, intervals);
  }
});

test("B6(a): model work and the failed time inside model are unknown together when the error rows are not read", () => {
  const split = splitSession(
    input([iv("model", at(0), at(5))], {
      classifier: priorTag,
      messages: { missing: "messages not read" },
    }),
    window
  );
  expect(split.values.model_work).toBeNull();
  expect(split.unknownMembers).toContainEqual({
    member: "model_work",
    reason: "messages not read",
  });
  expect(partsOf(split).model_work).toBeNull();
  expect(partsOf(split).failed_request_in_model).toBeNull();
});

test("B6(a) in an R6 next set: unread error rows make only idle unknown; failed time comes from the set's facts and an exit row moves only a wait", () => {
  // The capture lead's answer of 28 December: omp's exit text gives idle only before a wait with
  // no call open, so in a next set an error row can change no member but idle.
  const reason = "messages not read";
  const split = splitSession(
    input(
      [
        iv("model", at(0), at(5)),
        iv("interrupted", at(5), at(8)),
        iv("message_wait", at(8), at(10)),
      ],
      { classifier: nextTag, facts: [], messages: { missing: reason } }
    ),
    window
  );
  expect(
    split.unknownMembers.filter((u) => u.reason.includes(reason)).map((u) => u.member)
  ).toEqual(["idle"]);
  expect(split.values.idle).toBeNull();
  expect(split.values.model_work).toBe(5_000);
  expect(split.values.interrupted_other).toBe(3_000);
  expect(split.values.failed_model_request).toBe(0);
});

test("B6(b): unread pull request facts do not end the rule chain: the later rules run, and the pull request waits are unknown", () => {
  const reason = "github deliveries not read";
  const wait = iv("message_wait", at(0), at(10));
  // A subscription, an R6 target and a declared wait name pull request 62; the session's own ask is open.
  const named = {
    envoyCalls: [{ at: at(-60), op: "subscribe" as const, topics: [prTopic(62)] }],
    declaredWaits: [{ at: at(-30), wakeAt: at(60), text: `${repository}#62 in the queue` }],
    asks: [{ from: at(-20), to: Number.POSITIVE_INFINITY }],
  };
  for (const interval of [wait, iv("message_wait", at(0), at(10), [["envoy", prTopic(62)]])]) {
    const split = splitSession(
      input([interval], { ...named, pullRequests: { missing: reason } }),
      window
    );
    expect(spans(split)).toEqual([["person_wait", at(0), at(10)]]);
    expect(split.unknownMembers).toEqual([
      { member: "merge_queue_wait", reason },
      { member: "ci_wait", reason },
      { member: "agent_wait", reason },
    ]);
  }
});

test("B10: a pull request with no fact in the read is not read for the wait that names it, never open", () => {
  const wait = iv("message_wait", at(0), at(10));
  // Facts were read, but none of pull request 62: only of pull request 70.
  const pullRequests = new Map([[70, { queue: [], ci: [], closed: [at(-600)] }]]);
  const ask = { asks: [{ from: at(-20), to: Number.POSITIVE_INFINITY }] };
  for (const over of [
    { envoyCalls: [{ at: at(-60), op: "subscribe" as const, topics: [prTopic(62)] }] },
    { declaredWaits: [{ at: at(-30), wakeAt: at(60), text: `${repository}#62 in the queue` }] },
  ]) {
    for (const interval of [wait, iv("message_wait", at(0), at(10), [["envoy", prTopic(62)]])]) {
      const split = splitSession(input([interval], { ...over, ...ask, pullRequests }), window);
      expect(spans(split)).toEqual([["person_wait", at(0), at(10)]]);
      expect(split.values.agent_wait).toBeNull();
      expect(split.values.merge_queue_wait).toBeNull();
      expect(split.values.ci_wait).toBeNull();
      expect(split.unknownMembers.every((u) => u.reason.includes("62"))).toBe(true);
      expect(split.mayInclude.map((m) => m.member)).toEqual(["person_wait"]);
    }
  }
});

test("N7: a known member that takes the seconds of an unread rule says what it may include", () => {
  // The architect's example: lost intervals not read, so a wait that ends as idle may hold a refused call.
  const legion = {
    issue: "EXA-1002",
    role: "architect",
    lifecycle: [
      { at: at(-900), kind: "launch" as const },
      { at: at(-5), kind: "end" as const },
    ],
    claims: [{ at: at(-900), role: "architect", claim: "working" }],
    phases: [{ at: at(-900), phase: "merging" }],
    admissionWaiting: [],
  };
  const split = splitSession(
    input([iv("parked", at(0), at(10))], {
      kind: "worker",
      legion,
      lostIntervals: { missing: "stored 0 of the 1024 slices" },
    }),
    window
  );
  expect(members(split)).toEqual({ idle: 10_000 });
  // Finding 6(b): the member, and the unread input's own reason in its text.
  expect(split.mayInclude.map((m) => m.member)).toEqual(["idle"]);
  expect(split.mayInclude[0]?.reason).toContain("stored 0 of the 1024 slices");
});

test("N7: each member is listed once, naming every unread input, and never both unknown and in mayInclude", () => {
  const split = splitSession(
    input([iv("message_wait", at(0), at(10)), iv("parked", at(10), at(20))], {
      lostIntervals: { missing: "lost intervals not read" },
      envoyCalls: { missing: "Envoy calls not read" },
      declaredWaits: [{ at: at(-5), wakeAt: at(5), text: "the tester's verdict" }],
    }),
    window
  );
  // agent_wait takes seconds after both unread rules, but it is unknown: the Envoy rule gives it.
  expect(members(split)).toEqual({ agent_wait: 5_000, cause_unknown: 15_000 });
  expect(split.values.agent_wait).toBeNull();
  expect(split.mayInclude.map((m) => m.member)).toEqual(["cause_unknown"]);
  for (const reason of ["lost intervals not read", "Envoy calls not read"])
    expect(split.mayInclude[0]?.reason).toContain(reason);
  const unknown = new Set(split.unknownMembers.map((u) => u.member));
  for (const { member } of split.mayInclude) expect(unknown.has(member)).toBe(false);
});

// The architect's option 3 (brief-reviewfix2 A): an eval cell or a write that the pipeline cut at
// 4,000 characters, and whose kept text names no Envoy call, may hold one past the cut. That call
// could change the state only from the cut to the next Envoy call read.
const endedArchitect = {
  issue: "EXA-1002",
  role: "architect",
  lifecycle: [
    { at: at(-900), kind: "launch" as const },
    { at: at(10), kind: "end" as const },
  ],
  claims: [{ at: at(-900), role: "architect", claim: "working" }],
  phases: [{ at: at(-900), phase: "merging" }],
  admissionWaiting: [],
};
const unsubscribeAll = { at: at(20), op: "unsubscribe" as const, topics: null };

test("option 3: the idle and cause_unknown seconds from a cut call to a read unsubscribe of all topics may include waits on agents", () => {
  const wait = iv("parked", at(0), at(30));
  const over = {
    kind: "worker" as const,
    legion: endedArchitect,
    cutCalls: [{ at: at(5), tool: "eval" as const }],
    envoyCalls: [unsubscribeAll],
  };
  const split = splitSession(input([wait], over), window);
  expectIdentities(split);
  // cause_unknown until Legion's end, idle after it; the cut call and the call read cut the seconds.
  expect(spans(split)).toEqual([
    ["cause_unknown", at(0), at(5)],
    ["cause_unknown", at(5), at(10)],
    ["idle", at(10), at(20)],
    ["idle", at(20), at(30)],
  ]);
  expect(split.cutCallMs).toBe(15_000);
  const reasons = Object.fromEntries(split.mayInclude.map((m) => [m.member, m.reason]));
  expect(Object.keys(reasons).sort()).toEqual(["cause_unknown", "idle"]);
  for (const reason of Object.values(reasons)) {
    expect(reason).toContain("may include waits on agents");
    expect(reason).toContain("an eval cell cut at 4,000 characters may hold an Envoy call");
  }
  expect(split.unknownMembers).toEqual([]);
  // With the Envoy calls not read, the note runs to the session's end.
  const blind = splitSession(
    input([wait], { ...over, envoyCalls: { missing: "Envoy calls not read" } }),
    window
  );
  expect(blind.cutCallMs).toBe(25_000);
  // A cut write whose kept text gives no path says so.
  const write = splitSession(
    input([wait], { ...over, cutCalls: [{ at: at(5), tool: "write" as const }] }),
    window
  );
  expect(write.cutCallMs).toBe(15_000);
  expect(write.mayInclude.map((m) => m.member).sort()).toEqual(["cause_unknown", "idle"]);
  const evalReasons = split.mayInclude.map((m) => m.reason);
  for (const { member, reason } of write.mayInclude)
    expect([member, evalReasons.includes(reason)]).toEqual([member, false]);
  // Seconds an earlier rule took never passed the subscription rule; the note is on idle and
  // cause_unknown only (the architect's decision), so a declared wait after it carries none.
  const declared = splitSession(
    input([iv("message_wait", at(0), at(10))], {
      cutCalls: [{ at: at(0), tool: "eval" }],
      declaredWaits: [{ at: at(0), wakeAt: at(4), text: "the tester's verdict" }],
    }),
    window
  );
  expect(members(declared)).toEqual({ agent_wait: 4_000, cause_unknown: 6_000 });
  expect(declared.mayInclude.map((m) => m.member)).toEqual(["cause_unknown"]);
  expect(declared.cutCallMs).toBe(6_000);
});

test("option 3: a cut call's note runs past a read subscribe or unsubscribe of named topics to the session's end, and ends at a read unsubscribe of all topics", () => {
  const wait = iv("parked", at(0), at(40));
  const cutAt12 = {
    kind: "worker" as const,
    legion: endedArchitect,
    cutCalls: [{ at: at(12), tool: "eval" as const }],
  };
  const past = splitSession(
    input([wait], {
      ...cutAt12,
      envoyCalls: [
        { at: at(16), op: "subscribe", topics: ["agent.exa.events.>"] },
        { at: at(20), op: "unsubscribe", topics: ["agent.exa.events.>"] },
      ],
    }),
    window
  );
  expectIdentities(past);
  expect(members(past)).toEqual({ cause_unknown: 10_000, idle: 30_000 });
  expect(past.cutCallMs).toBe(28_000);
  expect(past.mayInclude.map((m) => m.member)).toEqual(["idle"]);
  const reset = splitSession(
    input([wait], {
      ...cutAt12,
      envoyCalls: [
        { at: at(16), op: "subscribe", topics: ["agent.exa.events.>"] },
        { at: at(24), op: "unsubscribe", topics: null },
      ],
    }),
    window
  );
  expect(members(reset)).toEqual({ cause_unknown: 10_000, idle: 30_000 });
  expect(reset.cutCallMs).toBe(12_000);
  const resetFirst = splitSession(
    input([wait], { ...cutAt12, envoyCalls: [{ at: at(16), op: "unsubscribe", topics: null }] }),
    window
  );
  expect(resetFirst.cutCallMs).toBe(4_000);
});

test("option 3: the agent_wait seconds a subscription read before a cut call gives may include idle time, to a read unsubscribe of all topics; a subscription read after the cut call carries no such note", () => {
  const issue = "dispatch.issue.EXA.EXA-1.>";
  const wait = iv("parked", at(0), at(30));
  const cutAt5 = {
    kind: "worker" as const,
    legion: endedArchitect,
    cutCalls: [{ at: at(5), tool: "eval" as const }],
  };
  const before = splitSession(
    input([wait], { ...cutAt5, envoyCalls: [{ at: at(0), op: "subscribe", topics: [issue] }] }),
    window
  );
  expectIdentities(before);
  expect(members(before)).toEqual({ agent_wait: 30_000 });
  expect(before.values.agent_wait).toBe(30_000);
  expect(before.cutAgentWaitMs).toBe(25_000);
  expect(before.cutCallMs).toBe(0);
  expect(before.mayInclude.map((m) => m.member)).toEqual(["agent_wait"]);
  const idleNote = splitSession(input([wait], { ...cutAt5, envoyCalls: [] }), window);
  expect(idleNote.mayInclude.map((m) => m.member).sort()).toEqual(["cause_unknown", "idle"]);
  const idleReasons = idleNote.mayInclude.map((m) => m.reason);
  expect(idleReasons.includes(before.mayInclude[0]?.reason ?? "")).toBe(false);
  const resubscribed = splitSession(
    input([wait], {
      ...cutAt5,
      envoyCalls: [
        { at: at(0), op: "subscribe", topics: [issue] },
        { at: at(15), op: "unsubscribe", topics: null },
        { at: at(20), op: "subscribe", topics: [issue] },
      ],
    }),
    window
  );
  expect(members(resubscribed)).toEqual({ agent_wait: 25_000, idle: 5_000 });
  expect(resubscribed.cutAgentWaitMs).toBe(10_000);
  expect(resubscribed.cutCallMs).toBe(0);
  const after = splitSession(
    input([wait], { ...cutAt5, envoyCalls: [{ at: at(8), op: "subscribe", topics: [issue] }] }),
    window
  );
  expect(members(after)).toEqual({ cause_unknown: 8_000, agent_wait: 22_000 });
  expect(after.cutAgentWaitMs).toBe(0);
  expect(after.cutCallMs).toBe(3_000);
  expect(after.mayInclude.map((m) => m.member)).toEqual(["cause_unknown"]);
});

test("option 3: a session with no cut call carries neither note", () => {
  for (const envoyCalls of [
    [unsubscribeAll],
    [{ at: at(0), op: "subscribe" as const, topics: ["dispatch.issue.EXA.EXA-1.>"] }],
  ]) {
    const split = splitSession(
      input([iv("parked", at(0), at(30))], { kind: "worker", legion: endedArchitect, envoyCalls }),
      window
    );
    expect(split.cutCallMs).toBe(0);
    expect(split.cutAgentWaitMs).toBe(0);
    expect(split.mayInclude).toEqual([]);
  }
});

test("option 3: a read unsubscribe of all topics in the cut call's own millisecond does not end its note, since the hidden call may come after it", () => {
  const wait = iv("parked", at(0), at(40));
  const cutAt = (reset: number) =>
    splitSession(
      input([wait], {
        kind: "worker",
        legion: endedArchitect,
        cutCalls: [{ at: at(12), tool: "eval" }],
        envoyCalls: [{ at: at(reset), op: "unsubscribe", topics: null }],
      }),
      window
    );
  expect(cutAt(12).cutCallMs).toBe(28_000);
  expect(cutAt(12.001).cutCallMs).toBe(1);
});

test("option 3: idle that a process exit decides carries no cut note: no subscription changes time the process was down", () => {
  const wait = iv("message_wait", at(0), at(10));
  const cutCalls = [{ at: at(2), tool: "eval" as const }];
  const exited = splitSession(
    input([wait], { cutCalls, messages: [error(wait.to, processExit)] }),
    window
  );
  expect(members(exited)).toEqual({ idle: 10_000 });
  expect(exited.cutCallMs).toBe(0);
  expect(exited.mayInclude).toEqual([]);
  const parked = iv("parked", at(0), at(600));
  const turn: SessionMessage = { at: parked.to, role: "user", kind: "user", text: relaunch };
  const relaunched = splitSession(
    input([parked], { cutCalls: [{ at: at(100), tool: "eval" }], messages: [turn] }),
    window
  );
  expect(members(relaunched)).toEqual({ idle: 600_000 });
  expect(relaunched.cutCallMs).toBe(0);
  expect(relaunched.mayInclude).toEqual([]);
  const control = splitSession(input([wait], { cutCalls }), window);
  expect(members(control)).toEqual({ cause_unknown: 10_000 });
  expect(control.cutCallMs).toBe(8_000);
});

test("tools: two classes open through one second of tool work get 500 ms of work each", () => {
  const split = splitSession(
    input([iv("tool_work", at(0), at(1))], {
      toolCalls: [call("c1", "tool:read", at(0), at(1)), call("c2", "lean build", at(0), at(1))],
    }),
    window
  );
  expect(split.tools).toEqual([
    { class: "lean build", workMs: 500 },
    { class: "tool:read", workMs: 500 },
  ]);
  expect(split.toolsUnknown).toBeNull();
  expect(split.toolsWorkUnknown).toBeNull();
  // The module's part of the API's items: the API adds `ms` and `starts` from `toolHoursSql`.
  expect(toolsOf(split)).toEqual([
    { class: "lean build", work_ms: 500 },
    { class: "tool:read", work_ms: 500 },
  ]);
});

test("tools: a second of tool work is shared per class, not per call", () => {
  const split = splitSession(
    input([iv("tool_work", at(0), at(1))], {
      toolCalls: [
        call("c1", "tool:read", at(0), at(1)),
        call("c2", "tool:read", at(0), at(1)),
        call("c3", "tool:bash", at(0), at(1)),
      ],
    }),
    window
  );
  expect(split.tools).toEqual([
    { class: "tool:bash", workMs: 500 },
    { class: "tool:read", workMs: 500 },
  ]);
});

test("tools: the work shares add up to tool_work, by largest remainder, ties by class name", () => {
  // Three classes through one second: 333.33 ms each; the one left over goes to the first name.
  const tie = splitSession(
    input([iv("tool_work", at(0), at(1))], {
      toolCalls: [
        call("c1", "tool:read", at(0), at(1)),
        call("c2", "other shell", at(0), at(1)),
        call("c3", "lean build", at(0), at(1)),
      ],
    }),
    window
  );
  expect(tie.tools).toEqual([
    { class: "lean build", workMs: 334 },
    { class: "other shell", workMs: 333 },
    { class: "tool:read", workMs: 333 },
  ]);
  // 3 ms shared by four classes (0.75 ms each) and 1 ms by four others (0.25 ms each): the four
  // larger remainders take the 4 ms, whatever their names.
  const four = ["tool:edit", "tool:eval", "tool:grep", "tool:write"];
  const others = ["lean build", "other shell", "tool:bash", "tool:read"];
  const remainders = splitSession(
    input([iv("tool_work", at(0), at(0.004))], {
      toolCalls: [
        ...four.map((cls, k) => call(`a${k}`, cls, at(0), at(0.003))),
        ...others.map((cls, k) => call(`b${k}`, cls, at(0.003), at(0.004))),
      ],
    }),
    window
  );
  expect(remainders.tools).toEqual([
    { class: "lean build", workMs: 0 },
    { class: "other shell", workMs: 0 },
    { class: "tool:bash", workMs: 0 },
    { class: "tool:edit", workMs: 1 },
    { class: "tool:eval", workMs: 1 },
    { class: "tool:grep", workMs: 1 },
    { class: "tool:read", workMs: 0 },
    { class: "tool:write", workMs: 1 },
  ]);
});

test("tools: a call open while the agent waits takes no work share; a class with no call open in the window is not listed", () => {
  const split = splitSession(
    input([iv("tool_work", at(0), at(2)), iv("message_wait", at(2), at(10))], {
      toolCalls: [
        call("c1", "lean build", at(0), at(10)),
        call("c2", "tool:read", T - 30_000, at(1)),
        call("c3", "tool:grep", T - 30_000, T - 10_000),
      ],
    }),
    window
  );
  expect(split.tools).toEqual([
    { class: "lean build", workMs: 1_500 },
    { class: "tool:read", workMs: 500 },
  ]);
});

test("tools: a call that crosses midnight is two rows with one call id", () => {
  const split = splitSession(
    input([iv("tool_work", midnight - 1_000, midnight + 1_000)], {
      toolCalls: [
        call("c1", "tool:read", midnight - 1_000, midnight),
        call("c1", "tool:read", midnight, midnight + 1_000),
        call("c2", "tool:bash", midnight - 1_000, midnight + 1_000),
      ],
    }),
    window
  );
  expect(split.tools).toEqual([
    { class: "tool:bash", workMs: 1_000 },
    { class: "tool:read", workMs: 1_000 },
  ]);
});

test("tools: tool work with no call open makes every work share unknown", () => {
  const split = splitSession(
    input([iv("tool_work", at(0), at(2))], {
      toolCalls: [call("c1", "tool:read", at(0), at(1))],
    }),
    window
  );
  expect(split.tools).toEqual([{ class: "tool:read", workMs: null }]);
  expect(split.toolsUnknown).toBeNull();
  expect(split.toolsWorkUnknown).toContain("no call open");
});

test("tools: unread calls make the list and its work shares unknown, with the read's reason", () => {
  const reason = "tool_call_days_scoped not read";
  const split = splitSession(
    input([iv("tool_work", at(0), at(2))], { toolCalls: { missing: reason } }),
    window
  );
  expect(split.tools).toEqual([]);
  expect(split.toolsUnknown).toBe(reason);
  expect(split.toolsWorkUnknown).toBe(reason);
});

test("N1: an interval is cut at the transcript's span as well as at the window: no second outside the span is open", () => {
  const split = splitSession(
    input([iv("model", at(0), at(30))], { span: { from: at(5), to: at(20) } }),
    window
  );
  expect(spans(split)).toEqual([["model_work", at(5), at(20)]]);
  expect(split.openMs).toBe(15_000);
});

test("N2: a kind, a state or a fact kind named like an object's own property is not a known one", () => {
  const wait = iv("message_wait", at(0), at(10), [["constructor"]]);
  expect(members(splitSession(input([wait]), window))).toEqual({ cause_unknown: 10_000 });
  expect(members(splitSession(input([iv("toString", at(0), at(2))]), window))).toEqual({
    unknown: 2_000,
  });
  const orphan = splitSession(
    input([iv("model", at(0), at(3))], {
      classifier: nextTag,
      facts: [fact("constructor", "x", at(1), at(2), false)],
    }),
    window
  );
  expect(spans(orphan)).toEqual([
    ["model_work", at(0), at(1)],
    ["unknown", at(1), at(2)],
    ["model_work", at(2), at(3)],
  ]);
  // The member its span took is unknown with its reason; "constructor" names no part of its own.
  expect(orphan.unknownMembers.map((u) => u.member)).toEqual(["model_work"]);
});

test("N5: the module knows both R6 versions by their own names, whatever the shared timeline's version", () => {
  const prior = splitSession(input([iv("model", at(0), at(2))], { classifier: priorTag }), window);
  expect(members(prior)).toEqual({ model_work: 2_000 });
  const next = splitSession(
    input([iv("model", at(0), at(2))], { classifier: nextTag, facts: [] }),
    window
  );
  expect(members(next)).toEqual({ model_work: 2_000 });
});

test("F8: every worker role but the architect is idle while its claim is idle in another role's phase", () => {
  const wait = iv("parked", at(0), at(100));
  const legion = (role: string) => ({
    issue: "EXA-1",
    role,
    lifecycle: [{ at: at(-3600), kind: "launch" as const }],
    claims: [{ at: at(-60), role, claim: "idle" }],
    phases: [{ at: at(-60), phase: "testing" }],
    admissionWaiting: [],
  });
  const split = (role: string) =>
    members(splitSession(input([wait], { kind: "worker", legion: legion(role) }), window));
  // A role with no phase of its own: every phase is another role's.
  for (const role of ["planner", "implementer", "reviewer", "merger", "investigator"])
    expect([role, split(role)]).toEqual([role, { idle: 100_000 }]);
  // Its own phase, and the architect: rule 10 does not apply.
  for (const role of ["tester", "architect"])
    expect([role, split(role)]).toEqual([role, { cause_unknown: 100_000 }]);
});
