import { expect, test } from "bun:test";
import { intervalsFromRow, sessionCalls } from "../sources/time-split-reads";
import { type ExactWindow, exactWindow, nsOfMs } from "./time-ns";
import {
  type ApiPart,
  type AskSpan,
  type DeclaredWait,
  type EnvoyCall,
  errorKind,
  type GapDefect,
  type GapInput,
  type LegionRecords,
  type Member,
  type PullRequestFacts,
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
const T = Date.UTC(2030, 0, 1, 19);
const window = exact(T, T + 6 * H);
const at = (seconds: number) => T + Math.round(seconds * 1000);
const priorTag = "r6-2026-12-22.2";
const nextTag = "r6-2026-12-28.1";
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
    edges: [],
    lastMessage: null,
    callClasses: new Map(),
    jobs: [],
    envoyCalls: [],
    cutCalls: [],
    unparsed: [],
    declaredWaits: [],
    pullRequests: new Map(),
    legion: null,
    lostIntervals: [],
    asks: [],
    toolCalls: [],
    covered: {
      jobs: { from: -Infinity, to: Infinity },
      admission: { from: -Infinity, to: Infinity },
    },
    ...rest,
  };
}

function envoy(at: number, op: EnvoyCall["op"], topics: EnvoyCall["topics"]): EnvoyCall {
  return { at, op, topics, callId: `${op}-${at}`, outcome: "ok" };
}

function recordedSubscription(at: number, topic: string, operation: EnvoyCall["op"] = "subscribe") {
  return sessionCalls([
    {
      call_id: `${operation}-${at}`,
      newest: [`envoy_${operation}`, at, false, JSON.stringify({ topics: [topic] }), false],
    },
  ]).envoyCalls;
}

function declare(at: number, wakeAt: number, text: string): DeclaredWait {
  return { at, wakeAtNs: nsOfMs(wakeAt), text, callId: `declare-${at}`, outcome: "ok" };
}

function askSpan(from: number, to: number): AskSpan {
  return { from, to, askId: `ask-${from}` };
}

function prFacts(over: Partial<PullRequestFacts>): PullRequestFacts {
  return {
    active: [],
    queue: [],
    ci: [],
    mergedAt: null,
    subscriptionCloses: [],
    closeReceipts: [],
    stateGap: null,
    ...over,
  };
}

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

const call = (callId: string, cls: string, from: number, to: number): ToolCall => ({
  callId,
  class: cls,
  from,
  to,
});
const midnight = Date.UTC(2030, 0, 2);

function spans(split: TimeSplit) {
  return split.slices.map(({ member, startNs, endNs }) => [member, startNs, endNs] as const);
}

function spanAt(member: Member, fromMs: number, toMs: number) {
  return [member, BigInt(fromMs) * 1_000_000n, BigInt(toMs) * 1_000_000n] as const;
}

function expectApartByRuleId(split: TimeSplit, edge: number) {
  const ns = BigInt(edge) * 1_000_000n;
  const before = split.slices.find((s) => s.endNs === ns);
  const after = split.slices.find((s) => s.startNs === ns);
  expect(before === undefined || after === undefined).toBe(false);
  expect(before?.ruleId).not.toBe(after?.ruleId);
}

function members(split: TimeSplit) {
  return Object.fromEntries(Object.entries(split.sums).filter(([, ms]) => ms > 0));
}

function knownToolWork(split: TimeSplit) {
  return split.tools.reduce((total, { class: name, workNs }) => {
    if (workNs === null) throw new Error(`Tool work for ${name} is unknown`);
    return total + workNs;
  }, 0n);
}

function expectIdentities(split: TimeSplit) {
  if (split.openNs === null) expect(split.slices).toEqual([]);
  const sumMembers = activityNames.reduce((total, member) => total + split.sumsNs[member], 0n);
  const sumGroups = groupNames.reduce((total, group) => total + split.groupsNs[group], 0n);
  expect(sumMembers).toBe(split.openNs ?? 0n);
  expect(sumGroups).toBe(split.openNs ?? 0n);
  const inGroups = (member: Member, groups: readonly string[]) =>
    split.slices
      .filter((slice) => slice.member === member && groups.includes(slice.group))
      .reduce((total, slice) => total + slice.endNs - slice.startNs, 0n);
  const failedInWork = inGroups("failed_model_request", ["work"]);
  const ruleGroups = ["waiting", "interrupted", "outside_classifier"];
  const fromRules = waitNames.reduce((total, member) => total + split.sumsNs[member], 0n);
  expect(
    split.groupsNs.waiting +
      split.groupsNs.interrupted +
      split.groupsNs.outside_classifier +
      failedInWork
  ).toBe(fromRules + inGroups("unknown", ruleGroups) - inGroups("cause_unknown", ["work"]));
  expect(split.groupsNs.work).toBe(
    split.sumsNs.model_work +
      split.sumsNs.tool_work +
      failedInWork +
      inGroups("unknown", ["work"]) +
      inGroups("cause_unknown", ["work"])
  );
  let previous: bigint | undefined;
  for (const slice of split.slices) {
    if (previous !== undefined) expect(slice.startNs).toBe(previous);
    expect(slice.endNs > slice.startNs).toBe(true);
    previous = slice.endNs;
  }
  if (split.toolsWorkUnknown === null) expect(knownToolWork(split)).toBe(split.sumsNs.tool_work);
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
    spanAt("model_work", at(0), at(3.41)),
    spanAt("tool_work", at(3.41), at(4.81)),
    spanAt("stalled", at(4.81), at(6)),
    spanAt("residual_gap", at(6), at(8)),
    spanAt("model_work", at(8), at(9)),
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
  const attempt = iv("model", at(0), at(1.25));
  const retry = iv("model", at(1.25), at(20));
  const split = splitSession(
    input([attempt, retry], { messages: [error(attempt.to, rateLimit)] }),
    window
  );
  expect(spans(split)).toEqual([
    spanAt("failed_model_request", attempt.from, attempt.to),
    spanAt("model_work", retry.from, retry.to),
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
  expect(Object.values(partsOf(other)).filter((v) => v !== null)).toEqual([]);
  expect(other.groupsUnknown).toContain("r6-2099-01-01.1");
});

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
  expect(split.toolsWorkUnknown?.reason).toContain("sessions_latest not read");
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
    expect(split.toolsWorkUnknown?.reason).toContain(reason);
  }
});

test("intervals are cut at the window's edges", () => {
  const split = splitSession(input([iv("parked", T - H, T + 7 * H)]), window);
  expect(split.openMs).toBe(6 * H);
  expect(split.slices[0]?.startNs).toBe(BigInt(T) * 1_000_000n);
  expect(split.slices.at(-1)?.endNs).toBe(BigInt(T + 6 * H) * 1_000_000n);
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
    spanAt("cause_unknown", at(0), lost.from),
    spanAt("refused_model_call", lost.from, at(20)),
    spanAt("model_work", at(20), at(30)),
    spanAt("refused_model_call", at(30), lost.to),
    spanAt("interrupted_other", lost.to, at(50)),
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

test("refusal: an unread lost-interval view makes refused_model_call unknown and stops attribution", () => {
  const reason = "stored 0 of the 1024 slices";
  const split = splitSession(
    input([iv("interrupted", at(0), at(2))], {
      lostIntervals: { missing: reason },
      messages: [error(at(2), rateLimit)],
    }),
    window
  );
  expect(split.unknownMembers).toEqual([
    { member: "refused_model_call", reason, sources: [source("lostIntervals", "read", "unread")] },
  ]);
  expect(split.values.refused_model_call).toBeNull();
  expect(members(split)).toEqual({ cause_unknown: at(2) - at(0) });
});

test("R1: a wait that ends at a rate-limit error row is a failed model request", () => {
  const wait = iv("message_wait", at(0), at(2));
  const split = splitSession(input([wait], { messages: [error(wait.to, rateLimit)] }), window);
  expect(spans(split)).toEqual([spanAt("failed_model_request", wait.from, wait.to)]);
});

test("R1 against an abort and a process exit: only the failed request is failed_model_request", () => {
  const interrupted = iv("interrupted", at(0), at(2));
  const wait = iv("message_wait", at(0), at(2));
  const ends = (text: string, interval: StateInterval) =>
    spans(splitSession(input([interval], { messages: [error(interval.to, text)] }), window));
  expect(ends(rateLimit, interrupted)).toEqual([spanAt("failed_model_request", at(0), at(2))]);
  expect(ends(abort, interrupted)).toEqual([spanAt("interrupted_other", at(0), at(2))]);
  expect(ends(abort, wait)).toEqual([spanAt("cause_unknown", at(0), at(2))]);
  expect(ends(processExit, wait)).toEqual([spanAt("idle", at(0), at(2))]);
  expect(ends(processExit, interrupted)).toEqual([spanAt("interrupted_other", at(0), at(2))]);
  const otherError = "stopReason: error\n500 Internal Server Error: upstream reset";
  expect(ends(otherError, wait)).toEqual([spanAt("failed_model_request", at(0), at(2))]);
});

test("R1 excludes a provider's refusal and omp's notices that sent no request", () => {
  const wait = iv("message_wait", at(0), at(2));
  const ends = (text: string) =>
    spans(splitSession(input([wait], { messages: [error(wait.to, text)] }), window));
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
    expect([text, ends(text)]).toEqual([text, [spanAt("cause_unknown", at(0), at(2))]]);
});

function endsAtRow(text: string) {
  const wait = iv("message_wait", at(0), at(2));
  return members(splitSession(input([wait], { messages: [error(wait.to, text)] }), window));
}
const notFailed = { cause_unknown: 2_000 };
const failed = { failed_model_request: 2_000 };

// Each error format the store holds for refusals and refused routes (2026-10-26 to 2026-12-30),
// with made-up text that keeps each real prefix and the words that make it a refusal, and the
// R2/R6 reading of each.
test("each refusal and refused-route format in the store is no failed request; a 429 is one", () => {
  const cases: [string, string, Record<string, number>][] = [
    ["stopReason: refusal\nThe made-up review is still running.", "refusal", notFailed],
    ["stopReason: error\nRefusal (cyber): made-up safeguard text", "refusal", notFailed],
    [
      "stopReason: error\nOpenAI refused content of this session (cyber_policy); no request goes to example/model-a until later",
      "refusal",
      notFailed,
    ],
    ["stopReason: error\ncyber_policy: This content was flagged (made up)", "refusal", notFailed],
    ["stopReason: none\nThis content was flagged for a made-up risk.", "refusal", notFailed],
    [
      "stopReason: none\nInvalid prompt: your prompt was flagged as potentially violating a made-up rule",
      "refusal",
      notFailed,
    ],
    ["stopReason: error\ninvalid_prompt: Invalid prompt: made up", "refusal", notFailed],
    [
      "stopReason: error\nCodex error event: This content was flagged for a made-up risk",
      "refusal",
      notFailed,
    ],
    [
      'stopReason: error\nThe route is cooling; no request goes to example/model-a until later (error: 429 {"type":"rate_limit_error"})',
      "no_request",
      notFailed,
    ],
    [
      "stopReason: error\nThe route is cooling; no request goes to example/model-a until later (refusal: Refusal (cyber): made up)",
      "refusal",
      notFailed,
    ],
    [
      "stopReason: none\nError running remote compact task: Invalid prompt: your prompt was flagged as potentially violating a made-up rule",
      "refusal",
      notFailed,
    ],
    [
      'stopReason: error\n429 {"type":"error","error":{"type":"rate_limit_error"}}',
      "rate_limit",
      failed,
    ],
    ["stopReason: error\nA made-up upstream fault", "other", failed],
  ];
  for (const [row, kind, members] of cases)
    expect([row, errorKind(row), endsAtRow(row)]).toEqual([row, kind, members]);
});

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

test("README lines 54-55 at 5b5bf0e3: a stop reason that starts with refusal is not a failed request; with omp's exit text it is a process exit", () => {
  const declined = "The model declined to answer";
  const row = `stopReason: refusal_policy\n${declined}`;
  expect(endsAtRow(row)).toEqual(notFailed);
  expect(errorKind(row)).toBe("refusal");
  expect(
    errorKind("stopReason: refusal_policy\nPrevious OMP process exited before completing the turn.")
  ).toBe("process_exit");
  expect(endsAtRow(`stopReason: error\n${declined}`)).toEqual(failed);
});

test("README lines 59 and 64-68 at 5b5bf0e3: Claude Code's credit notice with a stop reason other than stop_sequence is a failed request of class quota", () => {
  const notice = "Claude stopped here because claude-opus-4-5 now requires usage credits.";
  const row = `stopReason: error\n${notice}`;
  expect(endsAtRow(row)).toEqual(failed);
  expect(errorKind(row)).toBe("quota");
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
  expect(spans(split)).toEqual([spanAt("idle", wait.from, wait.to)]);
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
    admissionKnownFrom: at(-3600),
    corrupt: [],
    admissionWaiting: [],
  };
  const split = splitSession(
    input([wait], { kind: "worker", messages: [error(wait.from, quota)], legion }),
    window
  );
  expect(spans(split)).toEqual([
    spanAt("cause_unknown", at(0), at(50)),
    spanAt("idle", at(50), at(100)),
  ]);
});

test("R3: an interrupted interval with no refusal and no failed request is interrupted_other", () => {
  const split = splitSession(input([iv("interrupted", at(0), at(9.825))]), window);
  expect(spans(split)).toEqual([spanAt("interrupted_other", at(0), at(9.825))]);
});

test("an interrupted assistant request and its failed retry count as failed request time", () => {
  const attempt = iv("interrupted", at(0), at(1.25));
  const retry = iv("message_wait", at(1.25), at(2.5));
  const split = splitSession(
    input([attempt, retry, iv("model", at(2.5), at(20))], {
      messages: [error(attempt.to, rateLimit), error(retry.to, rateLimit)],
    }),
    window
  );
  expect(split.sumsNs.interrupted_other).toBe(0n);
  expect(split.sumsNs.failed_model_request).toBe(2_500_000_000n);
  expect(split.sumsNs.model_work).toBe(17_500_000_000n);
});

test("the interval that ends at an assistant error row is failed; the wait after it goes by its own rules", () => {
  const attempt = iv("interrupted", at(0), at(1.5));
  const wait = iv("message_wait", at(1.5), at(30));
  const split = splitSession(
    input([attempt, wait], {
      messages: [error(attempt.to, rateLimit)],
      declaredWaits: [declare(at(-5), at(10), "the tester's verdict")],
    }),
    window
  );
  expect(spans(split)).toEqual([
    spanAt("failed_model_request", at(0), at(1.5)),
    spanAt("agent_wait", at(1.5), at(10)),
    spanAt("cause_unknown", at(10), at(30)),
  ]);
  expectApartByRuleId(split, attempt.to);
});

test("an error, a same-model retry, then model work", () => {
  const split = splitSession(
    input(
      [
        iv("interrupted", at(0), at(1.25)),
        iv("message_wait", at(1.25), at(2.5)),
        iv("model", at(2.5), at(20)),
      ],
      { messages: [error(at(1.25), rateLimit), error(at(2.5), rateLimit)] }
    ),
    window
  );
  expect(spans(split)).toEqual([
    spanAt("failed_model_request", at(0), at(1.25)),
    spanAt("failed_model_request", at(1.25), at(2.5)),
    spanAt("model_work", at(2.5), at(20)),
  ]);
  expect(members(split)).toEqual({ failed_model_request: 2_500, model_work: 17_500 });
  expectIdentities(split);
});

test("R4: an R6 target beats a later rule's evidence: a standing subscription, a declared wait, an open ask", () => {
  const later = [
    {
      envoyCalls: [envoy(at(-60), "subscribe", [prTopic(5)])],
      pullRequests: new Map([
        [5, prFacts({ queue: [{ from: at(-100), to: at(100) }], ci: [], subscriptionCloses: [] })],
      ]),
      declaredWaits: [declare(at(-30), at(60), "the tester's verdict")],
    },
    { asks: [askSpan(at(-20), Number.POSITIVE_INFINITY)] },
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
  expect(waitOn("bg_1", "call-wait")).toEqual({ build_wait: ms });
  expect(waitOn("bg_2", "call-wait")).toEqual({ command_wait: ms });
  expect(waitOn("bg_3", "call-wait")).toEqual({ command_wait: ms });
  expect(waitOn("fg", "call-literal")).toEqual({ build_wait: ms });
});

test("R4: an unread call class makes a command's member unknown, not a command wait", () => {
  const split = splitSession(
    input([iv("message_wait", at(0), at(5), [["command", "foreground", "call-1"]])], {
      callClasses: { missing: "tool_call_days_scoped not read" },
    }),
    window
  );
  expect(members(split)).toEqual({ cause_unknown: at(5) - at(0) });
  expect(split.values.build_wait).toBeNull();
});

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
  for (const m of ["build_wait", "command_wait"])
    expect(split.unknownMembers.find((u) => u.member === m)?.reason).toContain("call-launch");
});

test("multiple: distinct kinds get consecutive exact shares in first-appearance order", () => {
  const wait = iv("message_wait", 0, 1_001, [
    ["build", "bg_82"],
    ["subagent", "example-reader"],
    ["build", "bg_83"],
    ["ci", "bg_9"],
  ]);
  const split = splitSession(input([wait]), exact(0, 1_001));
  expect(exactSlices(split)).toEqual([
    ["build_wait", 0n, 333_666_667n],
    ["agent_wait", 333_666_667n, 667_333_334n],
    ["ci_wait", 667_333_334n, 1_001_000_000n],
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
    input([wait], {
      pullRequests: new Map([
        [62, prFacts({ queue: [queue], active: [{ from: wait.from, to: queue.to }] })],
      ]),
    }),
    window
  );
  expect(spans(split)).toEqual([
    spanAt("cause_unknown", at(0), queue.from),
    spanAt("merge_queue_wait", queue.from, at(5)),
    spanAt("build_wait", at(5), at(10)),
  ]);
});

test("R4 envoy: a wait is cut where the pull request enters the queue", () => {
  const queue = { from: at(31.495), to: at(488.533) };
  const wait = iv("message_wait", at(0), at(464.582), [["envoy", prTopic(119)]]);
  const split = splitSession(
    input([wait], {
      pullRequests: new Map([
        [119, prFacts({ queue: [queue], active: [{ from: wait.from, to: queue.to }] })],
      ]),
    }),
    window
  );
  expect(spans(split)).toEqual([
    spanAt("cause_unknown", wait.from, queue.from),
    spanAt("merge_queue_wait", queue.from, wait.to),
  ]);
});

test("R4 envoy: a checks topic is a CI wait while the run is queued or running, then needs a completeness witness", () => {
  const run = { from: at(-36.177), to: at(299.823) };
  const wait = iv("message_wait", at(0), at(310.134), [["envoy", prTopic(97, ".checks")]]);
  const split = splitSession(
    input([wait], { pullRequests: new Map([[97, prFacts({ ci: [run], active: [wait] })]]) }),
    window
  );
  expect(spans(split)).toEqual([
    spanAt("ci_wait", wait.from, run.to),
    spanAt("cause_unknown", run.to, wait.to),
  ]);
});

test("R4 envoy: a topic that gives no cause falls through to the later rules", () => {
  const wait = iv("message_wait", at(0), at(10), [["envoy", "weather.today"]]);
  const split = splitSession(
    input([wait], {
      declaredWaits: [declare(at(-5), at(4), "EXA-1004 tester verdict")],
    }),
    window
  );
  expect(spans(split)).toEqual([
    spanAt("agent_wait", at(0), at(4)),
    spanAt("cause_unknown", at(4), at(10)),
  ]);
});

test("R5: a standing subscription to a pull request goes by its state", () => {
  const queue = { from: at(31.495), to: at(488.533) };
  const wait = iv("message_wait", at(47.785), at(488.078));
  const split = splitSession(
    input([wait], {
      envoyCalls: [envoy(at(-34.257), "subscribe", [prTopic(62)])],
      pullRequests: new Map([[62, prFacts({ queue: [queue], mergedAt: queue.to })]]),
    }),
    window
  );
  expect(spans(split)).toEqual([spanAt("merge_queue_wait", wait.from, wait.to)]);
});

test("R5: merge queue beats CI beats a wait on agents across live subscriptions", () => {
  const wait = iv("parked", at(0), at(30));
  const pullRequests = new Map([
    [5, prFacts({ queue: [{ from: at(20), to: at(25) }], mergedAt: at(25) })],
    [
      6,
      prFacts({
        active: [{ from: at(10), to: at(22) }],
        ci: [{ from: at(10), to: at(22) }],
        mergedAt: at(22),
      }),
    ],
  ]);
  const split = splitSession(
    input([wait], {
      envoyCalls: [
        ...recordedSubscription(at(-9), "notifications.dispatch.issue.EXA.EXA-1009.>"),
        envoy(at(10), "subscribe", [prTopic(6, ".checks")]),
        envoy(at(20), "subscribe", [prTopic(5)]),
      ],
      pullRequests,
    }),
    window
  );
  expect(spans(split)).toEqual([
    spanAt("agent_wait", at(0), at(10)),
    spanAt("ci_wait", at(10), at(20)),
    spanAt("merge_queue_wait", at(20), at(25)),
    spanAt("agent_wait", at(25), at(30)),
  ]);
});

test("R5: an unsubscribe ends the subscription", () => {
  const wait = iv("parked", at(0), at(30));
  const topic = "dispatch.issue.EXA.EXA-1007.>";
  const split = splitSession(
    input([wait], {
      envoyCalls: [envoy(at(-9), "subscribe", [topic]), envoy(at(-3), "unsubscribe", [topic])],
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
      envoyCalls: [envoy(at(-600), "subscribe", [prTopic(62)])],
      pullRequests: new Map([
        [62, prFacts({ queue: [{ from: at(-500), to: merged }], mergedAt: merged })],
      ]),
    }),
    window
  );
  expect(spans(split)).toEqual([spanAt("cause_unknown", wait.from, wait.to)]);
});

test("R5: a subscription renewed after the pull request closed is a cause again; one held from before is not", () => {
  const closed = at(-300);
  const requeued = { from: at(-100), to: at(500) };
  const pullRequests = new Map([
    [
      70,
      prFacts({
        queue: [{ from: at(-900), to: closed }, requeued],
        ci: [],
        subscriptionCloses: [closed],
      }),
    ],
  ]);
  const wait = iv("message_wait", at(0), at(20));
  const held = splitSession(
    input([wait], {
      envoyCalls: [envoy(at(-1000), "subscribe", [prTopic(70)])],
      pullRequests,
    }),
    window
  );
  expect(members(held)).toEqual({ cause_unknown: wait.to - wait.from });
  const renewed = splitSession(
    input([wait], {
      envoyCalls: [
        envoy(at(-1000), "subscribe", [prTopic(70)]),
        envoy(at(-50), "subscribe", [prTopic(70)]),
      ],
      pullRequests,
    }),
    window
  );
  expect(members(renewed)).toEqual({ merge_queue_wait: wait.to - wait.from });
  const declared = splitSession(
    input([wait], {
      envoyCalls: [envoy(at(-1000), "subscribe", [prTopic(70)])],
      declaredWaits: [declare(at(-50), at(5), `${repository}#70 in the queue again`)],
      pullRequests,
    }),
    window
  );
  expect(spans(declared)).toEqual([spanAt("merge_queue_wait", wait.from, wait.to)]);
});

test("R5: a subscription whose topics give no cause falls through to the declared wait", () => {
  const wait = iv("parked", at(0), at(30));
  const split = splitSession(
    input([wait], {
      envoyCalls: [envoy(at(-9), "subscribe", ["weather.today"])],
      declaredWaits: [declare(at(-5), at(60), "the tester's verdict")],
    }),
    window
  );
  expect(spans(split)).toEqual([spanAt("agent_wait", at(0), at(30))]);
});

test("R6: an accepted declared wait counts until its wake_at; one naming a pull request goes by it", () => {
  const wait = iv("message_wait", at(0), at(100));
  const plain = splitSession(
    input([wait], {
      declaredWaits: [declare(at(-5), at(40), "EXA-1003's remaining proof")],
    }),
    window
  );
  expect(spans(plain)).toEqual([
    spanAt("agent_wait", at(0), at(40)),
    spanAt("cause_unknown", at(40), at(100)),
  ]);
  const queue = { from: at(10), to: at(70) };
  const named = splitSession(
    input([wait], {
      declaredWaits: [declare(at(-5), at(200), "Formatter PR #115 is enqueued, not merged.")],
      pullRequests: new Map([
        [
          115,
          prFacts({
            queue: [queue],
            active: [{ from: wait.from, to: queue.to }],
            mergedAt: queue.to,
          }),
        ],
      ]),
    }),
    window
  );
  expect(spans(named)).toEqual([
    spanAt("cause_unknown", at(0), queue.from),
    spanAt("merge_queue_wait", queue.from, queue.to),
    spanAt("cause_unknown", queue.to, at(100)),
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
  admissionKnownFrom: at(-3600),
  corrupt: [],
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
    admissionKnownFrom: at(-3600),
    corrupt: [],
    admissionWaiting: [],
  };
  const split = splitSession(input([wait], { kind: "worker", legion }), window);
  expect(spans(split)).toEqual([
    spanAt("cause_unknown", at(0), at(765.472)),
    spanAt("idle", at(765.472), wait.to),
  ]);
});

test("R8: a phase worker whose claim is idle while another role owns the phase is idle, cut at the claim change", () => {
  const wait = iv("parked", at(0), at(20075));
  const split = splitSession(input([wait], { kind: "worker", legion: planner() }), window);
  expect(spans(split)).toEqual([
    spanAt("cause_unknown", at(0), at(0.629)),
    spanAt("idle", at(0.629), wait.to),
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
    admissionKnownFrom: at(-3600),
    corrupt: [],
    admissionWaiting: [{ from: at(320), to: at(330) }],
  };
  const split = splitSession(input([wait], { kind: "worker", legion }), window);
  expect(spans(split)).toEqual([
    spanAt("agent_wait", at(0), at(300)),
    spanAt("cause_unknown", at(300), at(320)),
    spanAt("agent_wait", at(320), at(330)),
    spanAt("cause_unknown", at(330), wait.to),
  ]);
});

test("R10: a subagent after its own answer until its parent writes is idle", () => {
  const wait = iv("parked", at(0), at(817.3));
  const answer: SessionMessage = { at: wait.from, role: "assistant", kind: "assistant" };
  const parent = (role: string, kind: string): SessionMessage => ({ at: wait.to, role, kind });
  const split = (end: SessionMessage) =>
    members(splitSession(input([wait], { kind: "subagent", edges: [answer, end] }), window));
  const ms = wait.to - wait.from;
  expect(split(parent("custom:irc:incoming", "system"))).toEqual({ idle: ms });
  expect(split(parent("user:agent", "user"))).toEqual({ idle: ms });
  expect(split(parent("custom:async-result", "system"))).toEqual({ cause_unknown: ms });
});

test("R10a: the session's own open Dispatch ask is a person wait when no earlier rule matched, cut at its close", () => {
  const ask = askSpan(at(-20.148), at(60));
  const wait = iv("message_wait", at(0), at(100));
  const split = splitSession(input([wait], { asks: [ask] }), window);
  expect(spans(split)).toEqual([
    spanAt("person_wait", wait.from, ask.to),
    spanAt("cause_unknown", ask.to, wait.to),
  ]);
  const open = splitSession(
    input([wait], { asks: [askSpan(ask.from, Number.POSITIVE_INFINITY)] }),
    window
  );
  expect(members(open)).toEqual({ person_wait: wait.to - wait.from });
  const reply = iv("message_wait", at(0), at(100), [["reply", ""]]);
  const earlier = splitSession(input([reply], { asks: [ask] }), window);
  expect(members(earlier)).toEqual({ agent_wait: reply.to - reply.from });
});

test("R10a: an open ask never takes model work, tool work or a recorded build, CI or merge-queue wait", () => {
  const ask = askSpan(at(-10), Number.POSITIVE_INFINITY);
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

test("R10a: an unread ask view makes person_wait unknown with the read reason", () => {
  const reason = "dispatch_events_public not read";
  const split = splitSession(
    input([iv("parked", at(0), at(50))], { asks: { missing: reason } }),
    window
  );
  expect(split.unknownMembers).toEqual([
    { member: "person_wait", reason, sources: [source("asks", "read", "unread")] },
  ]);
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
    spanAt("cause_unknown", span.from, last.from),
    spanAt("model_work", last.from, last.to),
    spanAt("idle", last.to, span.to),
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
    spanAt("model_work", at(0), at(10)),
    spanAt("cause_unknown", at(10), at(500)),
    spanAt("idle", at(500), span.to),
  ]);
});

test("outside: the seconds after the last record go through the time rules; an open ask gives person_wait", () => {
  const ask = askSpan(at(100), at(100 + 10368.279));
  const last = iv("model", at(90), at(100 + 36.497));
  const span = { from: at(90), to: at(100 + 10368.279 + 600) };
  const split = splitSession(input([last], { span, asks: [ask] }), window);
  expect(spans(split)).toEqual([
    spanAt("model_work", last.from, last.to),
    spanAt("person_wait", last.to, ask.to),
    spanAt("cause_unknown", ask.to, span.to),
  ]);
});

test("outside: a standing subscription before the first record gives its cause", () => {
  const first = iv("model", at(200), at(210));
  const span = { from: at(100), to: at(210) };
  const split = splitSession(
    input([first], {
      span,
      envoyCalls: [envoy(at(0), "subscribe", ["dispatch.issue.EXA.EXA-1007.>"])],
    }),
    window
  );
  expect(spans(split)).toEqual([
    spanAt("agent_wait", span.from, first.from),
    spanAt("model_work", first.from, first.to),
  ]);
});

test("the time rules run in one order on a wait interval and on outside seconds: of two rules that give a second, the earlier takes it", () => {
  const first = iv("model", at(200), at(210));
  const span = { from: at(100), to: at(210) };
  const subscribed = {
    envoyCalls: [envoy(at(0), "subscribe", [prTopic(62)])],
    pullRequests: new Map([
      [62, prFacts({ active: [{ from: at(0), to: at(300) }], ci: [{ from: at(0), to: at(300) }] })],
    ]),
  };
  const declared = {
    declaredWaits: [declare(at(0), at(300), "the tester's verdict")],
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
  const ask = { asks: [askSpan(at(0), at(300))] };
  const cases = [
    ["R5 subscription before R6 declared wait", { ...subscribed, ...declared }, "ci_wait"],
    ["R6 declared wait before R7 Legion's end", { ...declared, ...ended }, "agent_wait"],
    ["R7 Legion's end before R10a open ask", { ...ended, ...ask }, "idle"],
  ] as const;
  for (const [name, over, member] of cases) {
    const outside = splitSession(input([first], { span, ...over }), window);
    expect([name, spans(outside)[0]]).toEqual([name, spanAt(member, span.from, first.from)]);
    const wait = iv("parked", span.from, first.from);
    const inWait = splitSession(input([wait, first], { span, ...over }), window);
    expect([name, spans(inWait)[0]]).toEqual([name, spanAt(member, span.from, first.from)]);
  }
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
  expect(spans(outside).at(-1)).toEqual(spanAt("idle", last.to, at(200)));
  const wait = iv("parked", last.to, at(200));
  const parent: SessionMessage = { at: wait.to, role: "user:agent", kind: "user" };
  const inWait = splitSession(
    input([last, wait], { kind: "subagent", edges: [answer, parent], ...ask }),
    window
  );
  expect(spans(inWait).at(-1)).toEqual(spanAt("idle", last.to, at(200)));
});

test("a subagent's declared wait comes before its idle time after its answer, in a wait and outside", () => {
  const last = iv("model", at(100), at(110));
  const answer: SessionMessage = { at: last.to, role: "assistant", kind: "assistant" };
  const parent: SessionMessage = { at: at(200), role: "user:agent", kind: "user" };
  const wait = iv("parked", last.to, at(200));
  const declared = [declare(at(105), at(300), "the reviewer's verdict")];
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
    expect(spans(outside).at(-1)).toEqual(spanAt(member, last.to, at(200)));
    const inWait = splitSession(
      input([last, wait], { kind: "subagent", edges: [answer, parent], declaredWaits }),
      window
    );
    expect(spans(inWait).at(-1)).toEqual(spanAt(member, last.to, at(200)));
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
  expect(errorKind("stopReason: error\nline 429: unexpected token")).toBe("rate_limit");
  expect(errorKind("stopReason: error\n500 Internal Server Error: upstream reset")).toBe("other");
  expect(errorKind("stopReason: refusal\nThe model refused")).toBe("refusal");
  expect(errorKind("stopReason: error\nProvider finish_reason: content_filter")).toBe("refusal");
  expect(errorKind("stopReason: error\nThe route is cooling; no request goes to x")).toBe(
    "no_request"
  );
});

test("the port trims spaces only, and its patterns' `.` crosses a newline, as the capture's SQL does", () => {
  const cases: [string, string][] = [
    ["stopReason: error\n\nThe apiKey command `pass x` produced no key", "other"],
    ["stopReason: error\nProvider finish_reason: content_filter\n", "other"],
    ["stopReason: error\n\t400 Bad Request", "other"],
    ["stopReason: error\n\nThinking loop detected", "other"],
    ["stopReason: error\n  Thinking loop detected  ", "loop_detected"],
    ["stopReason: error\n Provider finish_reason: content_filter ", "refusal"],
    ["stopReason: error\nrate\nlimit reached", "rate_limit"],
    ["stopReason: error\nThe apiKey command op\nread produced no key", "no_request"],
    [
      "stopReason: stop_sequence\nClaude stopped here because the\nmodel now requires usage credits",
      "no_request",
    ],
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
    const calls: [string, number, number][] = [];
    let t = T + rnd(-2 * H, H);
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
    const first = intervals[0]?.from ?? T;
    const span = { from: first - rnd(0, 5000), to: t + rnd(0, 3 * H) };
    const pullRequests = new Map(
      [1, 2, 3, 4].map((pr) => {
        const q = T + rnd(-H, 5 * H);
        return [
          pr,
          prFacts({
            queue: [{ from: q, to: q + rnd(1, H) }],
            ci: [{ from: q - rnd(1, H), to: q }],
            active: [{ from: q - H, to: q + H }],
            subscriptionCloses: rnd(0, 1) ? [q + H] : [],
          }),
        ];
      })
    );
    const legion = {
      issue: "EXA-1",
      role: rnd(0, 1) ? "architect" : "tester",
      lifecycle: [
        { at: first - H, kind: "launch" as const },
        { at: T + rnd(0, 6 * H), kind: "end" as const },
      ],
      claims: [
        { at: first - H, role: "architect", claim: "idle" },
        { at: T + rnd(0, 6 * H), role: "tester", claim: rnd(0, 1) ? "working" : "idle" },
      ],
      phases: [{ at: first - H, phase: rnd(0, 1) ? "testing" : "reviewing" }],
      admissionKnownFrom: at(-3600),
      corrupt: [],
      admissionWaiting: [{ from: T + rnd(0, 3 * H), to: T + rnd(3 * H, 6 * H) }],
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
          envoy(first - 10, "subscribe", [prTopic(rnd(1, 4)), "dispatch.issue.EXA.EXA-2.>"]),
        ],
        declaredWaits: [declare(first, first + rnd(0, 4 * H), `PR #${rnd(1, 4)}`)],
        pullRequests,
        legion: rnd(0, 4) === 0 ? { missing: "not read" } : legion,
        lostIntervals: [
          {
            from: T + rnd(0, 3 * H),
            to: T + rnd(3 * H, 6 * H),
            causes: ["refusal"],
          },
        ],
        asks: [askSpan(T + rnd(0, 3 * H), T + rnd(3 * H, 6 * H))],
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
    expect(knownToolWork(split)).toBe(split.sumsNs.tool_work);
    const expected = Object.fromEntries(groupNames.map((g) => [g, 0])) as TimeSplit["groups"];
    const clip = (from: number, to: number) =>
      Math.max(0, Math.min(to, T + 6 * H) - Math.max(from, T));
    let previous = first;
    for (const i of intervals) {
      const group = Object.hasOwn(stateGroup, i.state) ? stateGroup[i.state] : undefined;
      expected[group ?? "unknown"] += clip(i.from, i.to);
      expected.residual_gap += clip(previous, i.from);
      previous = i.to;
    }
    expected.outside_classifier += clip(span.from, first) + clip(t, span.to);
    expect(split.groups).toEqual(expected);
    expect(split.openMs).toBe(clip(span.from, span.to));
  }
});

type Rnd = (lo: number, hi: number) => number;
const pick = <T>(rnd: Rnd, values: readonly T[]): T => values[rnd(0, values.length - 1)] as T;
const readKeys = [
  "messages",
  "edges",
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
    case "edges":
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
      return Array.from({ length: rnd(0, 4) }, () =>
        envoy(
          when(),
          pick(rnd, ["subscribe", "subscribe", "unsubscribe"] as const),
          rnd(0, 5) === 0 ? null : [topic(), topic()]
        )
      );
    case "declaredWaits":
      return Array.from({ length: rnd(0, 3) }, () => {
        const at = when();
        const n = pr();
        const text = pick(rnd, [
          `PR #${n}`,
          `${repository}#${n} in the queue`,
          "the tester's verdict",
        ]);
        return declare(at, at + rnd(1_000, 120_000), text);
      });
    case "pullRequests":
      return new Map(
        [1, 2, 3, 4]
          .filter(() => rnd(0, 3) > 0)
          .map((n) => [
            n,
            prFacts({
              queue: [span()],
              ci: [span()],
              active: [span()],
              subscriptionCloses: rnd(0, 1) ? [when()] : [],
            }),
          ])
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
        admissionKnownFrom: at(-3600),
        corrupt: [],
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
        return askSpan(s.from, rnd(0, 2) === 0 ? Number.POSITIVE_INFINITY : s.to);
      });
    case "facts":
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
  let t = T + rnd(0, 2 * H);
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

function withRead(base: SessionInput, key: ReadKey, value: unknown): SessionInput {
  if (key !== "facts") return { ...base, [key]: value };
  return { ...base, set: { ...setOf(base), facts: value as StateSet["facts"] } };
}

test("a refused read has an explicit source only on slices that reach it", () => {
  const rnd = random(14_597);
  const reached = new Set<ReadKey>();
  for (let n = 0; n < 150; n++) {
    const base = randomSession(rnd);
    const reference = splitSession(base, window);
    const { intervals } = setOf(base);
    expectApiSums(reference, intervals);
    for (const key of readKeys) {
      if (key === "facts" && setOf(base).facts === null) continue;
      const reason = `${key} not read`;
      const blind = splitSession(withRead(base, key, { missing: reason }), window);
      expectApiSums(blind, intervals);
      expect(blind.mayInclude).toEqual([]);
      if (key === "toolCalls") {
        expect(blind.sumsNs).toEqual(reference.sumsNs);
        expect(blind.toolsUnknown).toEqual({
          reason,
          source: source("toolCalls", "read", "unread"),
        });
        reached.add(key);
        continue;
      }
      for (const slice of blind.slices.filter((slice) =>
        slice.sources.some((item) => item.input === key && item.defect === "unread")
      )) {
        reached.add(key);
        expect(slice).toMatchObject({ member: "cause_unknown", ruleId: "gap", notes: [] });
        expect(slice.reason).toContain(reason);
        for (const member of slice.unknownMembers) expect(blind.values[member]).toBeNull();
      }
      const changed = splitSession(withRead(base, key, recordsOf(key, rnd, intervals)), window);
      expectApiSums(changed, intervals);
      expect(changed.groupsNs).toEqual(reference.groupsNs);
    }
  }
  expect([...reached].sort()).toEqual([...readKeys].sort());
}, 60_000);

test("the parts are the API design's 20 parts, and every activity has a sum and a value unless it is unknown", () => {
  const split = splitSession(input([iv("model", at(0), at(1))]), window);
  expect(Object.keys(partsOf(split)).sort()).toEqual([...apiPartNames].sort());
  expect(Object.keys(split.sums).sort()).toEqual([...activityNames].sort());
  const parts = Object.keys(partsOf(split));
  expect(activityNames.filter((m) => !parts.includes(m))).toEqual(["tool_work"]);
  for (const member of activityNames) expect(split.values[member]).toBe(split.sums[member]);
});

test("parts_unknown reports the first applicable refused input with its source", () => {
  const parked = [iv("parked", at(0), at(10))];
  const asks = { missing: "asks not read" };
  const both = splitSession(
    input(parked, { lostIntervals: { missing: "lost intervals not read" }, asks }),
    window
  );
  expect(partsUnknownOf(both)).toEqual([
    {
      part: "refused_model_call",
      reason: "lost intervals not read",
      sources: [source("lostIntervals", "read", "unread")],
    },
  ]);
  expect(partsOf(both).person_wait).toBe(0);
  const onlyAsk = splitSession(input(parked, { asks }), window);
  expect(partsUnknownOf(onlyAsk)).toEqual([
    { part: "person_wait", reason: "asks not read", sources: [source("asks", "read", "unread")] },
  ]);
  expect(partsUnknownOf(splitSession(input(parked), window))).toEqual([]);
});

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
    spanAt("model_work", at(0), at(2)),
    spanAt("interrupted_other", at(2), at(3)),
    spanAt("build_wait", at(3), at(10)),
    spanAt("failed_model_request", at(10), at(12)),
    spanAt("model_work", at(12), at(12.5)),
    spanAt("failed_model_request", at(12.5), at(14)),
    spanAt("cause_unknown", at(14), at(15)),
  ]);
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
    spanAt("model_work", at(0), at(3)),
    spanAt("command_wait", at(3), at(10)),
    spanAt("failed_model_request", at(10), at(12)),
    spanAt("model_work", at(12), at(12.5)),
    spanAt("cause_unknown", at(12.5), at(14)),
    spanAt("cause_unknown", at(14), at(15)),
  ]);
  expect(
    next.slices.filter((slice) => slice.member === "cause_unknown").map((slice) => slice.sources)
  ).toEqual([
    [source("intervals", `message_wait [${at(12.5)},${at(14)})`, "absent")],
    [source("intervals", `message_wait [${at(14)},${at(15)})`, "absent")],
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
  const none = splitSession(input(intervals, { classifier: nextTag, facts: [] }), window);
  expect(none.values.failed_model_request).toBe(0);
  expect(none.values.model_work).toBe(3_000);
  const unread = splitSession(
    input(intervals, { classifier: nextTag, facts: { missing: "no facts column" } }),
    window
  );
  expectIdentities(unread);
  expect(unread.values.failed_model_request).toBeNull();
  expect(unread.values.model_work).toBeNull();
  expect(unread.unknownMembers.map((u) => u.reason)).toContain("no facts column");
  const unmatched = splitSession(
    input(intervals, {
      classifier: nextTag,
      facts: [fact("model_request_failed", "quota", at(1), at(2), false)],
    }),
    window
  );
  expectIdentities(unmatched);
  expect(spans(unmatched)).toEqual([
    spanAt("model_work", at(0), at(1)),
    spanAt("unknown", at(1), at(2)),
    spanAt("model_work", at(2), at(3)),
    spanAt("cause_unknown", at(3), at(5)),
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
    spanAt("model_work", at(0), at(3)),
    spanAt("failed_model_request", at(3), at(5)),
    spanAt("model_work", at(5), at(10)),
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

const exitAsFailure = "stopReason: error\nPrevious OMP process exited before completing the turn.";

test("omp's exit text on a row the capture's rule calls a failed request is failed time, never idle, in both R6 versions", () => {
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
    spanAt("failed_model_request", at(0), at(2)),
    spanAt("interrupted_other", at(2), at(5)),
  ]);
  expectIdentities(next);
  expect(errorKind(exitAsFailure)).toBe("other");
  for (const state of ["interrupted", "message_wait", "model"]) {
    const prior = splitSession(
      input([iv(state, at(0), at(2))], {
        classifier: priorTag,
        messages: [error(at(2), exitAsFailure)],
      }),
      window
    );
    expect([state, spans(prior)]).toEqual([state, [spanAt("failed_model_request", at(0), at(2))]]);
  }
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
    expect([classifier, spans(exit)]).toEqual([classifier, [spanAt("idle", at(0), at(2))]]);
  }
});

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
      expect([label, before(iv("tool_work", at(0), at(2)))]).toEqual([
        label,
        [spanAt("tool_work", at(0), at(2))],
      ]);
      expect([label, before(iv("poll_loop", at(0), at(2), [["build", "bg_1"]]))]).toEqual([
        label,
        [spanAt("build_wait", at(0), at(2))],
      ]);
      expect([label, before(iv("interrupted", at(0), at(2)))]).toEqual([
        label,
        [spanAt("interrupted_other", at(0), at(2))],
      ]);
      expect([label, before(iv("message_wait", at(0), at(2)))]).toEqual([
        label,
        [spanAt("idle", at(0), at(2))],
      ]);
      expect([label, before(iv("parked", at(0), at(700)))]).toEqual([
        label,
        [spanAt("idle", at(0), at(700))],
      ]);
    }
  const failed = `stopReason: error\n${exitText}`;
  for (const state of ["poll_loop", "interrupted", "message_wait"]) {
    const split = splitSession(
      input([iv(state, at(0), at(2))], { classifier: priorTag, messages: [error(at(2), failed)] }),
      window
    );
    expect([state, spans(split)]).toEqual([state, [spanAt("failed_model_request", at(0), at(2))]]);
  }
});

test("the refusal rule keeps the seconds it takes in both versions; a failed-request fact counts only on a model interval", () => {
  const lost = { from: at(1), to: at(5), causes: ["refusal"] };
  const prior = splitSession(
    input([iv("interrupted", at(0), at(2)), iv("message_wait", at(2), at(5))], {
      classifier: priorTag,
      messages: [error(at(2), rateLimit)],
      lostIntervals: [lost],
    }),
    window
  );
  expect(spans(prior)).toEqual([
    spanAt("failed_model_request", at(0), at(1)),
    spanAt("refused_model_call", at(1), at(2)),
    spanAt("refused_model_call", at(2), at(5)),
  ]);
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
    spanAt("failed_model_request", at(0), at(2)),
    spanAt("refused_model_call", at(2), at(5)),
  ]);
  const offModel = splitSession(
    input([iv("interrupted", at(0), at(2)), iv("message_wait", at(2), at(5))], {
      classifier: nextTag,
      facts: [fact("model_request_failed", "rate_limit", at(0), at(2)), after],
      lostIntervals: [lost],
    }),
    window
  );
  expect(spans(offModel)).toEqual([
    spanAt("unknown", at(0), at(1)),
    spanAt("unknown", at(1), at(2)),
    spanAt("refused_model_call", at(2), at(5)),
  ]);
  expect(
    offModel.slices.slice(0, 2).map(({ sources, unknownMembers }) => ({ sources, unknownMembers }))
  ).toEqual([
    {
      sources: [source("facts", `model_request_failed [${at(0)},${at(2)})`, "corrupt")],
      unknownMembers: ["failed_model_request", "interrupted_other"],
    },
    {
      sources: [source("facts", `model_request_failed [${at(0)},${at(2)})`, "corrupt")],
      unknownMembers: ["failed_model_request", "refused_model_call"],
    },
  ]);
  expect(offModel.values.failed_model_request).toBeNull();
  const reason = offModel.unknownMembers.find((u) => u.member === "failed_model_request")?.reason;
  expect(reason).toContain(nextTag);
  expect(reason).toContain("model_request_failed");
});

test("a fact the reader marks matched, whose interval the module did not receive, breaks the reader's contract: its span is unknown", () => {
  const split = splitSession(
    input([iv("model", at(0), at(3)), iv("message_wait", at(3), at(5))], {
      classifier: nextTag,
      facts: [fact("model_request_failed", "quota", at(3.5), at(4.5))],
    }),
    window
  );
  expect(spans(split)).toEqual([
    spanAt("model_work", at(0), at(3)),
    spanAt("cause_unknown", at(3), at(3.5)),
    spanAt("unknown", at(3.5), at(4.5)),
    spanAt("cause_unknown", at(4.5), at(5)),
  ]);
  expect(split.values.failed_model_request).toBeNull();
  const reason = split.unknownMembers.find((u) => u.member === "failed_model_request")?.reason;
  expect(reason).toContain("model_request_failed");
  expect(reason).toContain("matched");
});

test("an unmatched fact's span is unknown wherever it falls: an interval, a residual gap or outside seconds", () => {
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
    spanAt("model_work", at(0), at(2)),
    spanAt("unknown", at(2), at(4)),
    spanAt("model_work", at(4), at(9)),
    spanAt("unknown", at(9), at(10)),
    spanAt("unknown", at(10), at(12)),
    spanAt("residual_gap", at(12), at(16)),
    spanAt("unknown", at(16), at(18)),
    spanAt("residual_gap", at(18), at(20)),
    spanAt("model_work", at(20), at(30)),
    spanAt("cause_unknown", at(30), at(32)),
    spanAt("unknown", at(32), at(35)),
    spanAt("cause_unknown", at(35), at(40)),
  ]);
  expect([split.groups.work, split.groups.residual_gap, split.groups.outside_classifier]).toEqual([
    20_000, 10_000, 10_000,
  ]);
  expectIdentities(split);
});

test("a failed-request fact on tool work is unmatched, not a failed request", () => {
  const split = splitSession(
    input([iv("model", at(0), at(1)), iv("tool_work", at(1), at(4))], {
      classifier: nextTag,
      facts: [fact("model_request_failed", "connection", at(1), at(4))],
    }),
    window
  );
  expect(spans(split)).toEqual([
    spanAt("model_work", at(0), at(1)),
    spanAt("unknown", at(1), at(4)),
  ]);
  expect(split.values.failed_model_request).toBeNull();
  const reason = split.unknownMembers.find((u) => u.member === "failed_model_request")?.reason;
  expect(reason).toContain(nextTag);
  expect(reason).toContain("model_request_failed");
});

function expectApiSums(split: TimeSplit, intervals: readonly StateInterval[]) {
  const parts = partsOf(split);
  const unknown = new Set(partsUnknownOf(split).map(({ part }) => part));
  expect(
    Object.keys(parts)
      .filter((part) => parts[part as ApiPart] === null)
      .sort()
  ).toEqual([...unknown].sort());
  const failedInModel = split.slices
    .filter((slice) => slice.group === "work" && slice.member === "failed_model_request")
    .reduce((total, slice) => total + slice.endNs - slice.startNs, 0n);
  for (const part of Object.keys(parts) as ApiPart[]) {
    if (unknown.has(part)) continue;
    const ns =
      part === "failed_request_in_model"
        ? failedInModel
        : Object.hasOwn(split.groupsNs, part)
          ? split.groupsNs[part as keyof TimeSplit["groupsNs"]]
          : split.sumsNs[part as Member];
    expect([part, parts[part]]).toEqual([part, Number(ns) / 1e6]);
  }
  if (!unknown.has("model_work") && !unknown.has("failed_request_in_model")) {
    const statesModel = intervals
      .filter(({ state }) => state === "model")
      .reduce(
        (total, row) =>
          total +
          BigInt(Math.max(0, Math.min(row.to, T + 6 * H) - Math.max(row.from, T))) * 1_000_000n,
        0n
      );
    expect(split.sumsNs.model_work + failedInModel).toBe(statesModel);
  }
  expectIdentities(split);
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

test("an unmatched after_failed_request over a wait makes the wait's member unknown, and the API sums hold", () => {
  const intervals = [iv("model", at(0), at(3)), iv("message_wait", at(3), at(6))];
  const split = splitSession(
    input(intervals, {
      classifier: nextTag,
      facts: [fact("after_failed_request", "rate_limit", at(3.5), at(5), false)],
    }),
    window
  );
  expect(spans(split)).toEqual([
    spanAt("model_work", at(0), at(3)),
    spanAt("cause_unknown", at(3), at(3.5)),
    spanAt("unknown", at(3.5), at(5)),
    spanAt("cause_unknown", at(5), at(6)),
  ]);
  expect(split.values.cause_unknown).toBeNull();
  expect(partsOf(split).cause_unknown).toBeNull();
  const reason = split.unknownMembers.find((u) => u.member === "cause_unknown")?.reason;
  expect(reason).toContain("after_failed_request");
  expect(split.values.model_work).toBe(3_000);
  expectIdentities(split);
  expectApiSums(split, intervals);
});

test("an unmatched after_failed_request over model time makes model_work unknown, and the API sums hold", () => {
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
  expect(split.values.cause_unknown).toBe(2_000);
  expectIdentities(split);
  expectApiSums(split, intervals);
});

test("an unmatched model_request_failed inside model makes model_work and the failed request unknown", () => {
  const intervals = [iv("model", at(0), at(10))];
  const split = splitSession(
    input(intervals, {
      classifier: nextTag,
      facts: [fact("model_request_failed", "connection", at(4), at(5), false)],
    }),
    window
  );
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

test("an unmatched fact over tool work with a call open makes tool_work and every work share unknown", () => {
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
  expect(split.toolsWorkUnknown?.reason).toContain("after_failed_request");
  expect(split.tools.map((t) => [t.class, t.workMs])).toEqual([["tool:read", null]]);
  expect(split.values.model_work).toBe(1_000);
  expectIdentities(split);
  expectApiSums(split, intervals);
});

test("a fact that takes stalled or residual-gap seconds makes that API part null, with the fact's reason", () => {
  const cases = [
    [
      "stalled",
      [iv("model", at(0), at(10)), iv("stalled", at(10), at(20))],
      fact("model_request_failed", "connection", at(10), at(20)),
    ],
    [
      "residual_gap",
      [iv("model", at(0), at(10)), iv("model", at(20), at(30))],
      fact("after_failed_request", "connection", at(12), at(18), false),
    ],
  ] as const;
  for (const [part, intervals, orphan] of cases) {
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

test("model work and the failed time inside model are unknown together when the error rows are not read", () => {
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
    sources: [source("messages", "read", "unread")],
  });
  expect(partsOf(split).model_work).toBeNull();
  expect(partsOf(split).failed_request_in_model).toBeNull();
});

test("in an R6 next set, unread error rows make only idle unknown; failed time comes from the set's facts and an exit row moves only a wait", () => {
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

test("an unread pull request stops subscription and direct target attribution before the ask rule", () => {
  const reason = "github deliveries not read";
  const wait = iv("message_wait", at(0), at(10));
  const named = {
    envoyCalls: [envoy(at(-60), "subscribe", [prTopic(62)])],
    declaredWaits: [declare(at(-30), at(60), `${repository}#62 in the queue`)],
    asks: [askSpan(at(-20), Number.POSITIVE_INFINITY)],
  };
  for (const interval of [wait, iv("message_wait", at(0), at(10), [["envoy", prTopic(62)]])]) {
    const split = splitSession(
      input([interval], { ...named, pullRequests: { missing: reason } }),
      window
    );
    expect(spans(split)).toEqual([spanAt("cause_unknown", at(0), at(10))]);
    expect(split.unknownMembers).toEqual(
      (["agent_wait", "ci_wait", "merge_queue_wait"] as const).map((member) => ({
        member,
        reason,
        sources: [source("pullRequests", "read", "unread")],
      }))
    );
    expect(partsOf(split).person_wait).toBe(0);
  }
});

test("a pull request with no fact in the read is not read for the wait that names it, never open", () => {
  const wait = iv("message_wait", at(0), at(10));
  const pullRequests = new Map([[70, prFacts({ mergedAt: at(-600) })]]);
  const ask = { asks: [askSpan(at(-20), Number.POSITIVE_INFINITY)] };
  for (const over of [
    { envoyCalls: [envoy(at(-60), "subscribe", [prTopic(62)])] },
    { declaredWaits: [declare(at(-30), at(60), `${repository}#62 in the queue`)] },
  ]) {
    for (const interval of [wait, iv("message_wait", at(0), at(10), [["envoy", prTopic(62)]])]) {
      const split = splitSession(input([interval], { ...over, ...ask, pullRequests }), window);
      expect(spans(split)).toEqual([spanAt("cause_unknown", at(0), at(10))]);
      expect(split.values.agent_wait).toBeNull();
      expect(split.values.merge_queue_wait).toBeNull();
      expect(split.values.ci_wait).toBeNull();
      expect(split.unknownMembers.every((u) => u.reason.includes("62"))).toBe(true);
      expect(split.slices[0]?.sources).toEqual([
        source("pullRequests", "pull request 62", "absent"),
      ]);
      expect(split.mayInclude).toEqual([]);
    }
  }
});

test("an unread lost-interval rule stops an otherwise known idle rule", () => {
  const legion = {
    issue: "EXA-1002",
    role: "architect",
    lifecycle: [
      { at: at(-900), kind: "launch" as const },
      { at: at(-5), kind: "end" as const },
    ],
    claims: [{ at: at(-900), role: "architect", claim: "working" }],
    phases: [{ at: at(-900), phase: "merging" }],
    admissionKnownFrom: at(-3600),
    corrupt: [],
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
  expect(members(split)).toEqual({ cause_unknown: 10_000 });
  expect(split.mayInclude).toEqual([]);
  expect(split.slices[0]?.sources).toEqual([source("lostIntervals", "read", "unread")]);
});

test("an earlier unread source stops the wait while an outside slice can reach another unread source", () => {
  const split = splitSession(
    input([iv("message_wait", at(0), at(10))], {
      span: { from: at(0), to: at(20) },
      lostIntervals: { missing: "lost intervals not read" },
      envoyCalls: { missing: "Envoy calls not read" },
      declaredWaits: [declare(at(-5), at(15), "the tester's verdict")],
    }),
    window
  );
  expect(members(split)).toEqual({ cause_unknown: 20_000 });
  expect(split.slices.map(({ sources }) => sources)).toEqual([
    [source("lostIntervals", "read", "unread")],
    [source("envoyCalls", "read", "unread")],
  ]);
  expect(split.values.agent_wait).toBeNull();
  expect(split.mayInclude).toEqual([]);
});

const endedArchitect = {
  issue: "EXA-1002",
  role: "architect",
  lifecycle: [
    { at: at(-900), kind: "launch" as const },
    { at: at(10), kind: "end" as const },
  ],
  claims: [{ at: at(-900), role: "architect", claim: "working" }],
  phases: [{ at: at(-900), phase: "merging" }],
  admissionKnownFrom: at(-3600),
  corrupt: [],
  admissionWaiting: [],
};
const unsubscribeAll = envoy(at(20), "unsubscribe", null);
const noteOf = (split: ReturnType<typeof splitSession>) => {
  const noted = split.mayInclude.map((m) => m.member);
  expect(new Set(noted).size).toBe(noted.length);
  expect(new Set(split.mayInclude.map((m) => m.reason)).size).toBe(1);
  return { members: [...noted].sort(), reason: split.mayInclude[0]?.reason };
};

test("the idle and cause_unknown seconds from a cut call to a read unsubscribe of all topics may include waits on agents", () => {
  const wait = iv("parked", at(0), at(30));
  const over = {
    kind: "worker" as const,
    legion: endedArchitect,
    cutCalls: [{ at: at(5), tool: "eval" as const }],
    envoyCalls: [unsubscribeAll],
  };
  const split = splitSession(input([wait], over), window);
  expectIdentities(split);
  expect(spans(split)).toEqual([
    spanAt("cause_unknown", at(0), at(5)),
    spanAt("cause_unknown", at(5), at(10)),
    spanAt("idle", at(10), at(20)),
    spanAt("idle", at(20), at(30)),
  ]);
  expect(split.cutCallMs).toBe(15_000);
  const evalNote = noteOf(split);
  expect(evalNote.members).toEqual(["cause_unknown", "idle"]);
  expect(split.unknownMembers).toEqual([]);
  const blind = splitSession(
    input([wait], { ...over, envoyCalls: { missing: "Envoy calls not read" } }),
    window
  );
  expect(blind.cutCallNs).toBe(0n);
  expect(blind.cutSubscriptionWaitNs).toBe(0n);
  expect(blind.mayInclude).toEqual([]);
  expect(blind.slices[0]?.sources).toEqual([source("envoyCalls", "read", "unread")]);
  const write = splitSession(
    input([wait], { ...over, cutCalls: [{ at: at(5), tool: "write" as const }] }),
    window
  );
  expect(write.cutCallMs).toBe(15_000);
  const writeNote = noteOf(write);
  expect(writeNote.members).toEqual(["cause_unknown", "idle"]);
  expect(writeNote.reason).not.toBe(evalNote.reason);
  const declared = splitSession(
    input([iv("message_wait", at(0), at(10))], {
      cutCalls: [{ at: at(0), tool: "eval" }],
      declaredWaits: [declare(at(0), at(4), "the tester's verdict")],
    }),
    window
  );
  expect(members(declared)).toEqual({ agent_wait: 4_000, cause_unknown: 6_000 });
  expect(declared.mayInclude.map((m) => m.member)).toEqual(["cause_unknown"]);
  expect(declared.cutCallMs).toBe(6_000);
});

test("a cut call's note runs past a read subscribe or unsubscribe of named topics to the session's end, and ends at a read unsubscribe of all topics", () => {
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
        envoy(at(16), "subscribe", ["agent.exa.events.>"]),
        envoy(at(20), "unsubscribe", ["agent.exa.events.>"]),
      ],
    }),
    window
  );
  expectIdentities(past);
  expect(members(past)).toEqual({ cause_unknown: 10_000, idle: 30_000 });
  expect(past.cutCallMs).toBe(28_000);
  const pastNote = noteOf(past);
  expect(pastNote.members).toEqual(["idle"]);
  const pastWrite = splitSession(
    input([wait], {
      ...cutAt12,
      cutCalls: [{ at: at(12), tool: "write" }],
      envoyCalls: [
        envoy(at(16), "subscribe", ["agent.exa.events.>"]),
        envoy(at(20), "unsubscribe", ["agent.exa.events.>"]),
      ],
    }),
    window
  );
  const pastWriteNote = noteOf(pastWrite);
  expect(pastWriteNote.members).toEqual(["idle"]);
  expect(pastWriteNote.reason).not.toBe(pastNote.reason);
  const reset = splitSession(
    input([wait], {
      ...cutAt12,
      envoyCalls: [
        envoy(at(16), "subscribe", ["agent.exa.events.>"]),
        envoy(at(24), "unsubscribe", null),
      ],
    }),
    window
  );
  expect(members(reset)).toEqual({ cause_unknown: 10_000, idle: 30_000 });
  expect(reset.cutCallMs).toBe(12_000);
  const resetFirst = splitSession(
    input([wait], { ...cutAt12, envoyCalls: [envoy(at(16), "unsubscribe", null)] }),
    window
  );
  expect(resetFirst.cutCallMs).toBe(4_000);
});

test("the agent_wait seconds a subscription read before a cut call gives may include other activities, to a read unsubscribe of all topics; a subscription read after the cut call carries no such note", () => {
  const issue = "dispatch.issue.EXA.EXA-1.>";
  const wait = iv("parked", at(0), at(30));
  const cutAt5 = {
    kind: "worker" as const,
    legion: endedArchitect,
    cutCalls: [{ at: at(5), tool: "eval" as const }],
  };
  const before = splitSession(
    input([wait], { ...cutAt5, envoyCalls: [envoy(at(0), "subscribe", [issue])] }),
    window
  );
  expectIdentities(before);
  expect(members(before)).toEqual({ agent_wait: 30_000 });
  expect(before.values.agent_wait).toBe(30_000);
  expect(before.cutSubscriptionWaitMs).toBe(25_000);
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
        envoy(at(0), "subscribe", [issue]),
        envoy(at(15), "unsubscribe", null),
        envoy(at(20), "subscribe", [issue]),
      ],
    }),
    window
  );
  expect(members(resubscribed)).toEqual({ agent_wait: 25_000, idle: 5_000 });
  expect(resubscribed.cutSubscriptionWaitMs).toBe(10_000);
  expect(resubscribed.cutCallMs).toBe(0);
  const after = splitSession(
    input([wait], { ...cutAt5, envoyCalls: [envoy(at(8), "subscribe", [issue])] }),
    window
  );
  expect(members(after)).toEqual({ cause_unknown: 8_000, agent_wait: 22_000 });
  expect(after.cutSubscriptionWaitMs).toBe(0);
  expect(after.cutCallMs).toBe(3_000);
  expect(after.mayInclude.map((m) => m.member)).toEqual(["cause_unknown"]);
});

test("the ci_wait and merge_queue_wait seconds a pull request subscription read before a cut call gives may include other activities; none with no cut call or a subscription read after it", () => {
  const wait = iv("parked", at(0), at(30));
  const pullRequests = new Map([
    [
      62,
      prFacts({
        active: [wait],
        queue: [{ from: at(15), to: at(30) }],
        ci: [{ from: at(0), to: at(15) }],
      }),
    ],
  ]);
  const base = { kind: "worker" as const, legion: endedArchitect, pullRequests };
  const cut = { cutCalls: [{ at: at(5), tool: "eval" as const }] };
  const subscribe = (s: number) => [envoy(at(s), "subscribe", [prTopic(62)])];
  const before = splitSession(input([wait], { ...base, ...cut, envoyCalls: subscribe(0) }), window);
  expectIdentities(before);
  expect(members(before)).toEqual({ ci_wait: 15_000, merge_queue_wait: 15_000 });
  expect(before.mayInclude.map((m) => m.member).sort()).toEqual(["ci_wait", "merge_queue_wait"]);
  expect(before.cutSubscriptionWaitMs).toBe(25_000);
  const noCut = splitSession(input([wait], { ...base, envoyCalls: subscribe(0) }), window);
  expect(members(noCut)).toEqual({ ci_wait: 15_000, merge_queue_wait: 15_000 });
  expect(noCut.mayInclude).toEqual([]);
  expect(noCut.cutSubscriptionWaitMs).toBe(0);
  const after = splitSession(input([wait], { ...base, ...cut, envoyCalls: subscribe(8) }), window);
  expect(after.values.ci_wait).toBe(7_000);
  expect(after.values.merge_queue_wait).toBe(15_000);
  expect(after.mayInclude.map((m) => m.member)).not.toContain("ci_wait");
  expect(after.mayInclude.map((m) => m.member)).not.toContain("merge_queue_wait");
  expect(after.cutSubscriptionWaitMs).toBe(0);
});

test("merge_queue_wait from a pull request subscription read before a cut call may include other activities where a subscription read after the cut gives another member, as an unsubscribe of all topics in the cut call would give; no note with no cut call, or after a later subscription that gives the same member", () => {
  const wait = iv("parked", at(0), at(30));
  const pullRequests = new Map([
    [62, prFacts({ queue: [{ from: at(0), to: at(30) }], ci: [], subscriptionCloses: [] })],
  ]);
  const base = { kind: "worker" as const, legion: endedArchitect, pullRequests };
  const cut = { cutCalls: [{ at: at(5), tool: "eval" as const }] };
  const pr = envoy(at(0), "subscribe", [prTopic(62)]);
  const issue = envoy(at(8), "subscribe", ["dispatch.issue.EXA.EXA-1.>"]);
  const noted = splitSession(input([wait], { ...base, ...cut, envoyCalls: [pr, issue] }), window);
  expectIdentities(noted);
  expect(members(noted)).toEqual({ merge_queue_wait: 30_000 });
  expect(noted.cutSubscriptionWaitMs).toBe(25_000);
  expect(noted.mayInclude.map((m) => m.member)).toEqual(["merge_queue_wait"]);
  const byWrite = splitSession(
    input([wait], { ...base, cutCalls: [{ at: at(5), tool: "write" }], envoyCalls: [pr, issue] }),
    window
  );
  expect(byWrite.mayInclude[0]?.reason).not.toBe(noted.mayInclude[0]?.reason);
  const endedAtCut = envoy(at(5), "unsubscribe", null);
  const ended = splitSession(
    input([wait], { ...base, envoyCalls: [pr, endedAtCut, issue] }),
    window
  );
  expect(members(ended)).toEqual({
    merge_queue_wait: 5_000,
    cause_unknown: 3_000,
    agent_wait: 22_000,
  });
  const noCut = splitSession(input([wait], { ...base, envoyCalls: [pr, issue] }), window);
  expect(members(noCut)).toEqual({ merge_queue_wait: 30_000 });
  expect(noCut.mayInclude).toEqual([]);
  const renewed = splitSession(
    input([wait], { ...base, ...cut, envoyCalls: [pr, { ...pr, at: at(8) }] }),
    window
  );
  expect(members(renewed)).toEqual({ merge_queue_wait: 30_000 });
  expect(renewed.cutSubscriptionWaitMs).toBe(3_000);
  const renewedNote = noteOf(renewed);
  expect(renewedNote.members).toEqual(["merge_queue_wait"]);
  const renewedByWrite = splitSession(
    input([wait], {
      ...base,
      cutCalls: [{ at: at(5), tool: "write" }],
      envoyCalls: [pr, { ...pr, at: at(8) }],
    }),
    window
  );
  const renewedWriteNote = noteOf(renewedByWrite);
  expect(renewedWriteNote.members).toEqual(["merge_queue_wait"]);
  expect(renewedWriteNote.reason).not.toBe(renewedNote.reason);
});

test("the reverse note: a subscription read after the cut call ends it where both give agent_wait, one read in the cut call's own millisecond keeps it, an unused Legion refusal leaves agent_wait known, and a write's note is the write's", () => {
  const wait = iv("parked", at(0), at(30));
  const sub = (s: number, topic: string) => envoy(at(s), "subscribe", [topic]);
  const split = (
    cutAt: number,
    tool: "eval" | "write",
    envoyCalls: EnvoyCall[],
    legion: SessionInput["legion"] = endedArchitect
  ) =>
    splitSession(
      input([wait], { kind: "worker", legion, cutCalls: [{ at: at(cutAt), tool }], envoyCalls }),
      window
    );
  const one = [sub(0, "dispatch.issue.EXA.EXA-1.>")];
  const two = [...one, sub(8, "dispatch.issue.EXA.EXA-2.>")];
  expect(split(5, "eval", one).cutSubscriptionWaitMs).toBe(25_000);
  const renewed = split(5, "eval", two);
  expect(members(renewed)).toEqual({ agent_wait: 30_000 });
  expect(renewed.cutSubscriptionWaitMs).toBe(3_000);
  expect(renewed.slices.at(-1)?.sources).toEqual([
    source(
      "envoyCalls",
      JSON.stringify([`subscribe-${at(8)}`, "dispatch.issue.EXA.EXA-2.>"]),
      null
    ),
  ]);
  const sameMs = [sub(5, "dispatch.issue.EXA.EXA-1.>")];
  expect(split(5, "eval", sameMs).cutSubscriptionWaitMs).toBe(25_000);
  expect(split(5, "eval", [sub(5.001, "dispatch.issue.EXA.EXA-1.>")]).cutSubscriptionWaitMs).toBe(
    0
  );
  const unread = split(5, "eval", one, { missing: "no Legion worker events for this session" });
  expect(unread.values.agent_wait).toBe(30_000);
  expect(unread.cutSubscriptionWaitNs).toBe(25_000_000_000n);
  const byEval = split(5, "eval", one).mayInclude;
  const byWrite = split(5, "write", one).mayInclude;
  expect(byWrite.map((m) => m.member)).toEqual(["agent_wait"]);
  expect(byWrite[0]?.reason).not.toBe(byEval[0]?.reason);
});

test("a session with no cut call carries neither note", () => {
  for (const envoyCalls of [
    [unsubscribeAll],
    [envoy(at(0), "subscribe", ["dispatch.issue.EXA.EXA-1.>"])],
  ]) {
    const split = splitSession(
      input([iv("parked", at(0), at(30))], { kind: "worker", legion: endedArchitect, envoyCalls }),
      window
    );
    expect(split.cutCallMs).toBe(0);
    expect(split.cutSubscriptionWaitMs).toBe(0);
    expect(split.mayInclude).toEqual([]);
  }
});

test("a read unsubscribe of all topics in the cut call's own millisecond does not end its note, since the hidden call may come after it", () => {
  const wait = iv("parked", at(0), at(40));
  const cutAt = (reset: number) =>
    splitSession(
      input([wait], {
        kind: "worker",
        legion: endedArchitect,
        cutCalls: [{ at: at(12), tool: "eval" }],
        envoyCalls: [envoy(at(reset), "unsubscribe", null)],
      }),
      window
    );
  expect(cutAt(12).cutCallMs).toBe(28_000);
  expect(cutAt(12.001).cutCallMs).toBe(1);
});

test("idle that a process exit decides carries no cut note: no subscription changes time the process was down", () => {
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
  expect(toolsOf(split)).toEqual([
    { class: "lean build", work_ms: 500 },
    { class: "tool:read", work_ms: 500 },
  ]);
  expect(split.toolsUnknown).toBeNull();
  expect(split.toolsWorkUnknown).toBeNull();
  expect(toolsOf(split)).toEqual([
    { class: "lean build", work_ms: 500 },
    { class: "tool:read", work_ms: 500 },
  ]);
  const unknownWork = { ...split, tools: split.tools.map((t) => ({ ...t, workMs: null })) };
  expect(toolsOf(unknownWork).map((t) => t.work_ms)).toEqual([null, null]);
});

test("two cut calls on either side of a read unsubscribe of all topics: the first note ends there, the second runs from its own call", () => {
  const split = splitSession(
    input([iv("parked", at(0), at(30))], {
      kind: "worker",
      legion: endedArchitect,
      cutCalls: [
        { at: at(5), tool: "eval" },
        { at: at(15), tool: "write" },
      ],
      envoyCalls: [envoy(at(10), "unsubscribe", null)],
    }),
    window
  );
  expect(split.cutCallMs).toBe(20_000);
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
  expect(toolsOf(split)).toEqual([
    { class: "tool:bash", work_ms: 500 },
    { class: "tool:read", work_ms: 500 },
  ]);
});

test("tools: the work shares count epoch positions in class-name order", () => {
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
  expect(exactTools(tie)).toEqual({
    "lean build": 333_333_334n,
    "other shell": 333_333_333n,
    "tool:read": 333_333_333n,
  });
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
  expect(exactTools(remainders)).toEqual({
    "lean build": 250_000n,
    "other shell": 250_000n,
    "tool:bash": 250_000n,
    "tool:edit": 750_000n,
    "tool:eval": 750_000n,
    "tool:grep": 750_000n,
    "tool:read": 250_000n,
    "tool:write": 750_000n,
  });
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
  expect(toolsOf(split)).toEqual([
    { class: "lean build", work_ms: 1_500 },
    { class: "tool:read", work_ms: 500 },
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
  expect(toolsOf(split)).toEqual([
    { class: "tool:bash", work_ms: 1_000 },
    { class: "tool:read", work_ms: 1_000 },
  ]);
});

test("tools: tool work with no call open makes every work share unknown", () => {
  const split = splitSession(
    input([iv("tool_work", at(0), at(2))], {
      toolCalls: [call("c1", "tool:read", at(0), at(1))],
    }),
    window
  );
  expect(toolsOf(split)).toEqual([{ class: "tool:read", work_ms: null }]);
  expect(split.toolsUnknown).toBeNull();
  expect(split.toolsWorkUnknown?.reason).toContain("no call open");
});

test("tools: unread calls make the list and its work shares unknown, with the read's reason", () => {
  const reason = "tool_call_days_scoped not read";
  const split = splitSession(
    input([iv("tool_work", at(0), at(2))], { toolCalls: { missing: reason } }),
    window
  );
  expect(split.tools).toEqual([]);
  expect(split.toolsUnknown?.reason).toBe(reason);
  expect(split.toolsWorkUnknown?.reason).toBe(reason);
});

test("an interval is cut at the transcript's span as well as at the window: no second outside the span is open", () => {
  const split = splitSession(
    input([iv("model", at(0), at(30))], { span: { from: at(5), to: at(20) } }),
    window
  );
  expect(spans(split)).toEqual([spanAt("model_work", at(5), at(20))]);
  expect(split.openMs).toBe(15_000);
});

test("a kind, a state or a fact kind named like an object's own property is not a known one", () => {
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
    spanAt("model_work", at(0), at(1)),
    spanAt("unknown", at(1), at(2)),
    spanAt("model_work", at(2), at(3)),
  ]);
  expect(orphan.unknownMembers.map((u) => u.member)).toEqual(["model_work"]);
});

test("the module knows both R6 versions by their own names, whatever the shared timeline's version", () => {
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
    admissionKnownFrom: at(-3600),
    corrupt: [],
    admissionWaiting: [],
  });
  const split = (role: string) =>
    members(splitSession(input([wait], { kind: "worker", legion: legion(role) }), window));
  for (const role of ["planner", "implementer", "reviewer", "merger", "investigator"])
    expect([role, split(role)]).toEqual([role, { idle: 100_000 }]);
  for (const role of ["tester", "architect"])
    expect([role, split(role)]).toEqual([role, { cause_unknown: 100_000 }]);
});

function exact(from: string | number, to: string | number): ExactWindow {
  const window = exactWindow(from, to);
  if ("missing" in window) throw new Error(window.missing);
  return window;
}

const recoveryIdle: LegionRecords = {
  issue: "EX-1",
  role: "planner",
  lifecycle: [{ at: -10, kind: "launch" }],
  claims: [{ at: -10, role: "planner", claim: "idle" }],
  phases: [{ at: -10, phase: "implementing" }],
  admissionWaiting: [],
  admissionKnownFrom: -10,
  corrupt: [],
};
const recoveryWait = iv("parked", 100, 1000);
const recoveryWindow = exact(100, 1000);
const prSubscription: EnvoyCall = {
  at: 50,
  callId: "subscribe-7",
  op: "subscribe",
  topics: [prTopic(7)],
  outcome: "ok",
};
const recoverPr = (over: Partial<PullRequestFacts> = {}): PullRequestFacts => ({
  queue: [],
  ci: [],
  active: [{ from: 0, to: 2000 }],
  mergedAt: null,
  subscriptionCloses: [],
  closeReceipts: [],
  stateGap: null,
  ...over,
});

function recoveryInput(intervals: StateInterval[], over: Partial<SessionInput> = {}): SessionInput {
  const from = Math.min(...intervals.map((i) => i.from));
  const to = Math.max(...intervals.map((i) => i.to));
  return {
    kind: "other",
    repository,
    span: { from, to },
    set: { classifier: priorTag, classified: { from, to }, intervals, facts: null },
    messages: [],
    edges: [],
    lastMessage: null,
    callClasses: new Map(),
    jobs: [],
    envoyCalls: [],
    cutCalls: [],
    declaredWaits: [],
    unparsed: [],
    pullRequests: new Map(),
    legion: null,
    lostIntervals: [],
    asks: [],
    toolCalls: [],
    covered: {
      jobs: { from: -Infinity, to: Infinity },
      admission: { from: -Infinity, to: Infinity },
    },
    ...over,
  };
}

const source = (input: GapInput, key: string, defect: GapDefect | null) => ({ input, key, defect });
const exactSlices = (split: TimeSplit) =>
  split.slices.map(({ member, startNs, endNs }) => [member, startNs, endNs]);
const exactTools = (split: TimeSplit) =>
  Object.fromEntries(split.tools.map((tool) => [tool.class, tool.workNs]));

test("a foreign Envoy pull request topic cannot use queue evidence from the assigned repository", () => {
  const target = "github.example.project.v2.pr.7.pr.8.>";
  const wait = iv("message_wait", 0, 2000, [["envoy", target]]);
  const queue = prFacts({ queue: [{ from: 0, to: 1250 }] });
  const read = (repository: string, pr: number) =>
    splitSession(
      recoveryInput([wait], {
        repository,
        kind: "worker",
        legion: {
          ...recoveryIdle,
          issue: "EXAMPLE-1",
          role: "builder",
          lifecycle: [{ at: 0, kind: "launch" }],
          claims: [{ at: 0, role: "builder", claim: "idle" }],
          phases: [{ at: 0, phase: "reviewer" }],
        },
        pullRequests: new Map([[pr, queue]]),
      }),
      exact(0, 2000)
    );

  const foreign = read("example/project.v2", 7);
  expect(foreign.sumsNs.merge_queue_wait).toBe(0n);
  expect(exactSlices(foreign)).toEqual([["idle", 0n, 2_000_000_000n]]);
  const assigned = read("example/project.v2.pr.7", 8);
  expect(assigned.sumsNs.merge_queue_wait).toBe(0n);
  expect(exactSlices(assigned)).toEqual([["idle", 0n, 2_000_000_000n]]);
});

test("a raw dotted Envoy subscription to descendants of an event gives no queue credit", () => {
  const wait = iv("message_wait", 0, 2000);
  const split = splitSession(
    recoveryInput([wait], {
      repository: "example/project.v2",
      envoyCalls: recordedSubscription(0, "notifications.github.example.project.v2.pr.7.checks.>"),
      pullRequests: new Map([[7, prFacts({ queue: [{ from: 0, to: 2000 }] })]]),
    }),
    exact(0, 2000)
  );
  expect(exactSlices(split)).toEqual([["cause_unknown", 0n, 2_000_000_000n]]);
  expect(split.slices[0]?.sources).toEqual([
    source(
      "envoyCalls",
      '["subscribe-0","notifications.github.example.project.v2.pr.7.checks.>"]',
      "unrecognized"
    ),
    source("intervals", "message_wait [0,2000)", "absent"),
  ]);
});

test.each([
  ["github.example.project.pr.7.>", 2_000_000_000n, "6", "7"],
  ["notifications.github.example.project.pr.7.>", 2_000_000_000n, "6", "7"],
  ["notifications.notifications.github.example.project.pr.7.>", 0n, "14", "14"],
] as const)(
  "an Envoy topic normalizes the namespace once for %s",
  (topic, queue, directRule, subscriptionRule) => {
    const pullRequests = new Map([[7, prFacts({ queue: [{ from: 0, to: 2000 }] })]]);
    const direct = splitSession(
      recoveryInput([iv("message_wait", 0, 2000, [["envoy", topic]])], {
        repository: "example/project",
        pullRequests,
      }),
      exact(0, 2000)
    );
    expect(direct.sumsNs.merge_queue_wait).toBe(queue);
    expect(direct.slices[0]?.ruleId).toBe(directRule);
    const envoyCalls = recordedSubscription(0, topic);
    expect(envoyCalls).toHaveLength(1);
    const subscription = splitSession(
      recoveryInput([iv("message_wait", 0, 2000)], {
        repository: "example/project",
        pullRequests,
        envoyCalls,
      }),
      exact(0, 2000)
    );
    expect(subscription.sumsNs.merge_queue_wait).toBe(queue);
    expect(subscription.slices[0]?.ruleId).toBe(subscriptionRule);
  }
);

test.each([
  [
    "shared repository spelling",
    "example/project_v2",
    "github.example.project_v2.pr.7.>",
    "absent",
  ],
  ["numeric suffix", "example/project", "github.example.project.pr.7.8", "corrupt"],
  ["invented event", "example/project", "github.example.project.pr.7.invented", "corrupt"],
  ["zero-padded number", "example/project", "github.example.project.pr.007", "absent"],
] as const)(
  "an Envoy pull request topic with %s gives no queue credit",
  (_, repository, topic, defect) => {
    const pullRequests = new Map([[7, prFacts({ queue: [{ from: 0, to: 2000 }] })]]);
    const direct = splitSession(
      recoveryInput([iv("message_wait", 0, 2000, [["envoy", topic]])], {
        repository,
        pullRequests,
      }),
      exact(0, 2000)
    );
    expect(direct.sumsNs.merge_queue_wait).toBe(0n);
    expect(exactSlices(direct)).toEqual([["cause_unknown", 0n, 2_000_000_000n]]);
    expect(direct.slices[0]?.sources).toEqual([source("intervals", topic, defect)]);
  }
);

test("a confirmed Envoy subscription to a numeric suffix gives no queue credit", () => {
  const topic = "github.example.project.pr.7.8";
  const split = splitSession(
    recoveryInput([iv("message_wait", 0, 2000)], {
      repository: "example/project",
      envoyCalls: [envoy(0, "subscribe", [topic])],
      pullRequests: new Map([[7, prFacts({ queue: [{ from: 0, to: 2000 }] })]]),
    }),
    exact(0, 2000)
  );
  expect(split.sumsNs.merge_queue_wait).toBe(0n);
  expect(exactSlices(split)).toEqual([["cause_unknown", 0n, 2_000_000_000n]]);
  expect(split.slices[0]?.sources).toEqual([
    source("envoyCalls", "github.example.project.pr.7.8", "corrupt"),
  ]);
});

type TopicCaseVerdict =
  | "queue"
  | "corrupt"
  | "corruptWithoutIdle"
  | "absent"
  | "idle"
  | "missing"
  | "agent"
  | "unknown"
  | "ci";
type TopicCase = [
  id: string,
  topic: string,
  expected: TopicCaseVerdict,
  repository?: string,
  queuedPr?: number,
];
const topicCases: readonly TopicCase[] = [
  ["P01", "notifications.github.example.project.pr.7", "queue"],
  ["P02", "notifications.github.example.project.pr.7.comment", "queue"],
  ["P03", "notifications.github.example.project.pr.7.review", "queue"],
  ["P04", "notifications.github.example.project.pr.7.mention", "queue"],
  ["P05", "notifications.github.example.project.pr.7.checks", "queue"],
  ["P06", "notifications.github.example.project.pr.7.merge_state", "queue"],
  ["P07", "notifications.github.example.project.pr.7.*", "queue"],
  ["P08", "notifications.github.example.project.pr.7.>", "queue"],
  ["P09", "github.example.project.pr.7.>", "queue"],
  ["P10", "notifications.github.Example.Project.pr.7.checks", "queue", "Example/Project"],
  ["P11", "notifications.github.example.Project.pr.7.merge_state", "queue", "example/Project"],
  ["P12", "notifications.github.example.project-v2.pr.7.>", "queue", "example/project-v2"],
  ["P13", "notifications.github.Example.project.pr.7", "absent"],
  ["P14", "notifications.github.example.Project.pr.7.merge_state", "absent"],
  ["P15", "notifications.github.example.project.pr.7.*", "absent", "Example/Project"],
  ["P16", "notifications.github.example.project.PR.7.checks", "unknown"],
  ["P17", "notifications.github.example.project.pr.7.Checks", "corruptWithoutIdle"],
  ["P18", "notifications.github.example.project.pr.8.checks", "queue", "example/project", 8],
  ["P19", "notifications.github.example.project.pr.8.checks", "missing"],
  ["R01", "github.example.project.v2.pr.7", "unknown", "example/project.v2"],
  ["R02", "github.example.project.v2.pr.7.>", "unknown", "example/project.v2"],
  ["R03", "notifications.github.example.project.v2.pr.7.*", "unknown", "example/project.v2"],
  ["R04", "notifications.github.example.project.v2.pr.7.checks", "unknown", "example/project.v2"],
  ["R05", "notifications.github.example.project.v2.pr.7.checks.>", "unknown", "example/project.v2"],
  ["R06", "notifications.github.example.project.v2.pr.7.checks.*", "unknown", "example/project.v2"],
  ["R07", "github.example.project.v2.pr.7.pr.8.>", "unknown", "example/project.v2.pr.7", 8],
  ["R08", "github.example.project.v2.pr.7.pr.8.>", "unknown", "example/project.v2"],
  ["R09", "notifications.github.example.project_v2.pr.7.checks", "absent", "example/project.v2"],
  ["R10", "notifications.github.example.project_v2.pr.7.checks", "absent", "example/project_v2"],
  ["R11", "notifications.github.example.project_v2.pr.7.>", "absent", "example/project.v2"],
  ["R12", "notifications.github.example.project_v2.pr.7.>", "absent", "example/project_v2"],
  [
    "R13",
    "notifications.github.example.project_v2_pr_7.pr.8.merge_state",
    "absent",
    "example/project.v2.pr.7",
    8,
  ],
  ["R14", "notifications.github.example.project_v2.pr.7.checks.>", "unknown", "example/project.v2"],
  ["R15", "notifications.github.other.project.pr.7.>", "absent"],
  ["R16", "notifications.github.example.other.pr.7.checks", "absent"],
  ["R17", "notifications.github.example.project.v2.pr.7.>", "unknown"],
  ["R18", "notifications.github.example.project%2Ev2.pr.7.checks", "absent", "example/project.v2"],
  ["R19", "notifications.github.example.project-\u212a.pr.7.>", "absent", "example/project-k"],
  ["R20", "notifications.github.example.old-project.pr.7.merge_state", "absent"],
  ["W01", "notifications.github.example.project.pr.*", "absent"],
  ["W02", "notifications.github.example.project.pr.>", "absent"],
  ["W03", "notifications.github.example.project.pr.*.checks", "absent"],
  ["W04", "notifications.github.example.project.pr.*.merge_state", "absent"],
  ["W05", "notifications.github.example.project.pr.*.*", "absent"],
  ["W06", "notifications.github.example.project.pr.*.>", "absent"],
  ["W07", "notifications.github.*.project.pr.7.checks", "absent"],
  ["W08", "notifications.github.example.*.pr.7.>", "absent"],
  ["W09", "notifications.github.*.*.pr.7.merge_state", "absent"],
  ["W10", "notifications.github.*.*.pr.>.checks", "corrupt"],
  ["W11", "notifications.github.example.project.*.7", "agent"],
  ["W12", "notifications.github.example.project.*.7.checks", "agent"],
  ["W13", "notifications.github.example.project.*.>", "agent"],
  ["W14", "notifications.github.example.project.>", "agent"],
  ["W15", "notifications.github.example.project.*", "agent"],
  ["W16", "notifications.github.example.>", "agent"],
  ["W17", "github.>", "agent"],
  ["W18", "notifications.>", "agent"],
  ["W19", ">", "agent"],
  ["W20", "*", "unknown"],
  ["W21", "*.github.example.project.pr.7.checks", "queue"],
  ["W22", "notifications.*.example.project.pr.7.checks", "agent"],
  ["X01", "notifications.github.example.project.pr.7.checks.>", "unknown"],
  ["X02", "notifications.github.example.project.pr.7.checks.*", "unknown"],
  ["X03", "notifications.github.example.project.pr.7.comment.reply", "unknown"],
  ["X04", "notifications.github.example.project.pr.7.review.>", "unknown"],
  ["X05", "notifications.github.example.project.pr.7.mention.*", "unknown"],
  ["X06", "notifications.github.example.project.pr.7.merge_state.>", "unknown"],
  ["X07", "notifications.github.example.project.pr.7.8", "corruptWithoutIdle"],
  ["X08", "notifications.github.example.project.pr.7.invented", "corruptWithoutIdle"],
  ["X09", "notifications.github.example.project.pr.7.*.>", "unknown"],
  ["X10", "notifications.github.example.project.pr.*.*.>", "unknown"],
  ["X11", "notifications.github.example.project.pr.7.>.checks", "corrupt"],
  ["X12", "notifications.github.example.project.pr.>.7", "corrupt"],
  ["X13", "notifications.github.>.project.pr.7.checks", "corrupt"],
  ["X14", "notifications.github.example.project.pr.7.*.pr.8", "unknown"],
  ["X15", "notifications.github.example.project.pr.checks.7", "corruptWithoutIdle"],
  ["X16", "notifications.github.example.project.pr.7*", "unknown"],
  ["X17", "notifications.github.example.project.pr.7.checks>", "unknown"],
  ["X18", "notifications.github.example.project.pr.7.**", "unknown"],
  ["X19", "notifications.github.example.project.pr.7.>>", "unknown"],
  ["X20", "notifications.github.example.project.pr", "absent"],
  ["X21", "notifications.github.example.project.pr.7.", "corrupt"],
  ["X22", "notifications.github.example.project.pr..7.checks", "corrupt"],
  ["X23", "notifications.github.example..pr.7.checks", "corrupt"],
  ["X24", "notifications.github..project.pr.7.checks", "corrupt"],
  ["X25", "notifications.github.example.project.pr.7. checks", "corrupt"],
  ["X26", "notifications.github.example.project.pr.007", "absent"],
  ["X27", "notifications.github.example.project.pr.0", "absent"],
  ["X28", "notifications.github.example.project.pr.-7", "corruptWithoutIdle"],
  ["X29", "notifications.github.example.project.pr.+7", "corruptWithoutIdle"],
  ["X30", "notifications.github.example.project.pr.\uff17.checks", "corruptWithoutIdle"],
  ["X31", "notifications.github.example.project.pr.7e0", "corruptWithoutIdle"],
  [
    "X32",
    "notifications.github.example.project.pr.2147483647.merge_state",
    "queue",
    "example/project",
    2147483647,
  ],
  [
    "X33",
    "notifications.github.example.project.pr.2147483648.merge_state",
    "corruptWithoutIdle",
    "example/project",
    2147483648,
  ],
  [
    "X34",
    "notifications.github.example.project.pr.2147483648.>",
    "queue",
    "example/project",
    2147483648,
  ],
  [
    "X35",
    "notifications.github.example.project.pr.9007199254740991.checks",
    "queue",
    "example/project",
    9007199254740991,
  ],
  ["X36", "notifications.github.example.project.pr.9007199254740992.checks", "absent"],
  ["X37", `notifications.github.example.project.pr.7.${"x".repeat(3990)}`, "corruptWithoutIdle"],
  ["X38", `notifications.github.example.project.pr.7.${"x".repeat(3991)}`, "corrupt"],
  ["X39-BOM", "notifications.github.example.project.pr.7.checks\uFEFF", "corruptWithoutIdle"],
  ["X40-NBSP", "notifications.github.example.project.pr.7.checks\u00A0", "corruptWithoutIdle"],
  ["X41-ZWSP", "notifications.github.example.project.pr.7.checks\u200B", "corruptWithoutIdle"],
  ["X42-LF", "notifications.github.example.project.pr.7.checks\n", "corrupt"],
  ["X43-space", "notifications.github.example.project.pr.7.checks ", "corrupt"],
  [
    "X44-tab",
    "github.example.project.pr.7\tnotifications.github.example.project.pr.7.>",
    "corrupt",
  ],
  ["D01-tab-in-key", "notifications.dispatch.issue.EXAM\tPLE-1.>", "corrupt"],
  [
    "D02-tab-separator",
    "notifications.dispatch.issue.EXAMPLE-1.>\tnotifications.github.example.project.pr.7.checks",
    "corrupt",
  ],
  [
    "D03-double-space",
    "notifications.dispatch.issue.EXAMPLE-1.>  notifications.github.example.project.pr.7.checks",
    "corrupt",
  ],
  ["D04-leading-space", " notifications.github.example.project.pr.7.checks", "corrupt"],
  [
    "D05-invalid-member",
    "notifications.dispatch.issue.EXAMPLE-1.> notifications.github.example.project.pr.7.checks.>",
    "corrupt",
  ],
  ["D06-invalid-legacy-key", "notifications.dispatch.issue.example-1.>", "corruptWithoutIdle"],
  [
    "D07-invalid-qualified-key",
    "notifications.dispatch.issue.EXAMPLE.EXAMPLE-.>",
    "corruptWithoutIdle",
  ],
  ["D08-event-descendants", "notifications.dispatch.issue.EXAMPLE-1.issue.closed.>", "corrupt"],
  ["D09-invented-event", "notifications.dispatch.issue.EXAMPLE-1.invented.event", "corrupt"],
  ["D10-legacy-issue", "notifications.dispatch.issue.EXAMPLE-1.issue.closed", "agent"],
  ["D11-project-selector", "notifications.dispatch.issue.OTHER.>", "agent"],
  ["D12-qualified-issue", "notifications.dispatch.issue.OTHER.EXAMPLE-1.artifact.*", "agent"],
  [
    "D13-unusable-field-with-queue",
    "notifications.github.example.project.pr.7.checks github.example.project.pr.7.checks.>",
    "corrupt",
  ],
  ["D14-project-event", "notifications.dispatch.issue.EXAMPLE-1.user_state.updated", "corrupt"],
  ["D15-no-status-event", "notifications.dispatch.issue.EXAMPLE.EXAMPLE-1.status.>", "corrupt"],
  ["D16-wildcard-project", "notifications.dispatch.issue.*.EXAMPLE-1.issue.updated", "agent"],
  ["D17-wildcard-legacy", "notifications.dispatch.issue.*.issue.updated", "agent"],
  ["D18-unmatchable-wildcard-legacy", "notifications.dispatch.issue.*.status.>", "corrupt"],
  ["F01", "notifications.notifications.github.example.project.pr.7.>", "idle"],
  ["F02", "GitHub.example.project.pr.7.>", "idle"],
  ["F03", "notifications.GitHub.example.project.pr.7.>", "idle"],
  ["F04", "Notifications.github.example.project.pr.7.>", "idle"],
  ["F05", ".notifications.github.example.project.pr.7.>", "corrupt"],
  ["F06", "", "corrupt"],
  ["F07", "notifications.github.example.project.issue.7.comment", "agent"],
  ["F08", "notifications.github.example.project.mention", "agent"],
  ["F09", "notifications.github.example.project.merge_group", "agent"],
  ["F10", "notifications.github.example.project.ci.pull_request.enqueued", "absent"],
  ["F11", "notifications.github.example.project.stream.7.updated", "corrupt"],
  ["F12", "notifications.github.example.project.workflow.pr.completed", "agent"],
  ["F13", "notifications.dispatch.issue.EXA.EXA-1006.>", "agent"],
  ["F14", "notifications.github.other.project.pr.7.checks", "absent"],
  ["F15", "notifications.github.example.project.pr.7.checks", "ci"],
  ["F01 without idle", "notifications.notifications.github.example.project.pr.7.>", "unknown"],
  ["F02 without idle", "GitHub.example.project.pr.7.>", "unknown"],
  ["F03 without idle", "notifications.GitHub.example.project.pr.7.>", "unknown"],
  ["F04 without idle", "Notifications.github.example.project.pr.7.>", "unknown"],
  [
    "F11 without idle",
    "notifications.github.example.project.stream.7.updated",
    "corruptWithoutIdle",
  ],
  [
    "D14 without idle",
    "notifications.dispatch.issue.EXAMPLE-1.user_state.updated",
    "corruptWithoutIdle",
  ],
  ["D14 project", "notifications.dispatch.project.EXAMPLE.user_state.updated", "agent"],
  ["historical issue key", "notifications.dispatch.issue.T-1.issue.updated", "agent"],
  ["qualified historical issue key", "notifications.dispatch.issue.TT.T-1.issue.updated", "agent"],
  ["legacy role", "notifications.role.unread", "agent"],
  ["legacy role exception", "notifications.envoy.exceptions.notifications.role.unread", "agent"],
  ["no-project agent", "notifications.agent._.ses_sample", "agent"],
  ["no-project role", "notifications.role._.lead-reviewer", "agent"],
  ["no legacy agent descendants", "notifications.agent.ses_sample.>", "unknown"],
  ["Actions zero run number", "notifications.github.example.project.job.0.completed", "agent"],
  ["Actions padded run number", "notifications.github.example.project.job.007.completed", "agent"],
  ["single wrapped team", "notifications.envoy.exceptions.notifications.team.sample", "agent"],
  [
    "double wrapped team",
    "notifications.envoy.exceptions.notifications.envoy.exceptions.notifications.team.sample",
    "unknown",
  ],
  ["Ghost Wispr", "notifications.ghostwispr.20260326041405.session.ended", "agent"],
  [
    "dotted WhatsApp ID",
    "notifications.whatsapp.15551234567.5551234567@s.whatsapp.net.message",
    "agent",
  ],
  [
    "WhatsApp bridge group message",
    "notifications.whatsapp.15559876543.group-abc@g.us.message",
    "agent",
  ],
  [
    "WhatsApp bridge group message with extra suffix",
    "notifications.whatsapp.15559876543.group-abc@g.us.message.extra",
    "unknown",
  ],
  ["global Legion wake", "notifications.legion.wake", "agent"],
  [
    "kept role at one minute",
    "notifications.envoy.kept.for.1.role.legion-priv-controller",
    "agent",
  ],
  [
    "kept project role at 180 minutes",
    "notifications.envoy.kept.for.180.role.PRIV.lead-reviewer",
    "agent",
  ],
  ["kept no-project role", "notifications.envoy.kept.for.90.role._.lead-reviewer", "agent"],
  ["kept project cursor", "notifications.envoy.kept.for.180.cursor.PRIV.lead-reviewer", "agent"],
  ["kept NaN minutes", "notifications.envoy.kept.for.NaN.role.lead-reviewer", "corrupt"],
  ["kept zero minutes", "notifications.envoy.kept.for.0.role.lead-reviewer", "corrupt"],
  ["kept 181 minutes", "notifications.envoy.kept.for.181.role.lead-reviewer", "corrupt"],
  ["kept padded minutes", "notifications.envoy.kept.for.01.role.lead-reviewer", "corrupt"],
  ["kept empty role", "notifications.envoy.kept.for.1.role.", "corrupt"],
  ["kept three-token role", "notifications.envoy.kept.for.1.role.PRIV.lead.reviewer", "corrupt"],
  [
    "kept two lowercase role tokens",
    "notifications.envoy.kept.for.1.role.lead.reviewer",
    "corrupt",
  ],
  [
    "takeover of a plain role",
    "notifications.envoy.takeover.plain-role.ses_previous.handover-ses_successor",
    "agent",
  ],
  [
    "takeover of a project role",
    "notifications.envoy.takeover.ACME.reviewer.ses_a.handover-ses_b",
    "agent",
  ],
  [
    "takeover with excess role tokens",
    "notifications.envoy.takeover.ACME.lead.reviewer.ses_a.handover-ses_b",
    "corrupt",
  ],
  [
    "takeover missing its attempt",
    "notifications.envoy.takeover.plain-role.ses_previous",
    "unknown",
  ],
  [
    "single wrapped pull request",
    "notifications.envoy.exceptions.notifications.github.example.project.pr.7.checks",
    "agent",
  ],
  ["CI lane workflow job", "notifications.ci.example.project.workflow_job", "agent"],
  ["CI lane workflow run", "notifications.ci.example.project.workflow_run", "agent"],
  ["CI lane rejects check run", "notifications.ci.example.project.check_run", "corrupt"],
  ["Slack channel message", "slack.team.channel.message", "agent"],
  ["Slack channel kind is normalized", "slack.team.channel.app_mention", "corrupt"],
  ["Slack thread mention", "slack.team.channel.thread.7.mention", "agent"],
  ["Slack thread rejects another kind", "slack.team.channel.thread.7.other", "corrupt"],
  ["B5 exactly 4,032 wire bytes", `team.${"x".repeat(4013)}`, "agent"],
  ["B5 over the wire limit by one", `team.${"x".repeat(4014)}`, "corrupt"],
  ["wildcard requires more publishable bytes", `*.role.*.${"x".repeat(4023)}`, "unknown"],
  [
    "Dispatch wildcard requires more publishable bytes",
    `dispatch.issue.T-${"7".repeat(3999)}.>`,
    "unknown",
  ],
  ["broker wake alone", "notifications.envoy.brokerwake.example-session_7", "unknown"],
  [
    "broker wake exception uses the agent topic",
    "envoy.exceptions.notifications.agent.example-session_7",
    "agent",
  ],
  ["broker wake invalid native token", "envoy.brokerwake.bad~session", "corruptWithoutIdle"],
];

const topicIdle: LegionRecords = {
  ...recoveryIdle,
  issue: "EXAMPLE-1",
  role: "builder",
  lifecycle: [{ at: 0, kind: "launch" }],
  claims: [{ at: 0, role: "builder", claim: "idle" }],
  phases: [{ at: 0, phase: "reviewer" }],
};

const topicSlice = ({ member, startNs, endNs, ruleId, sources }: TimeSplit["slices"][number]) =>
  [member, startNs, endNs, ruleId, sources] as const;

function recordedEnvoyWait(topic: string | null, from = 0, to = 2000): StateSet {
  return intervalsFromRow({
    host: "example-host",
    session_id: "example-session",
    set_version: 1,
    classifier_version: priorTag,
    classified_from: from,
    classified_to: to,
    in_window: [
      [
        "message_wait",
        from,
        to,
        topic === null ? "unknown" : "envoy",
        topic === null ? [] : [["envoy", topic, "example-call"]],
      ],
    ],
  });
}

for (const [id, topic, expected, repository = "example/project", pr = 7] of topicCases) {
  for (const path of ["direct", "subscription"] as const) {
    test(`Envoy topic ${id} ${path}`, () => {
      const direct = path === "direct";
      const envoyCalls = direct ? [] : recordedSubscription(0, topic);
      if (!direct) expect(envoyCalls).toHaveLength(1);
      const set = recordedEnvoyWait(direct ? topic : null);
      const full = { from: 0, to: 2000 };
      const pullRequests = new Map([[pr, prFacts({ queue: [full] })]]);
      if (id === "P18") pullRequests.set(7, prFacts({ queue: [{ from: 0, to: 1000 }] }));
      if (expected === "ci") pullRequests.set(7, prFacts({ active: [full], ci: [full] }));
      const withoutIdle = expected === "unknown" || expected === "corruptWithoutIdle";
      const split = splitSession(
        recoveryInput([...set.intervals], {
          set,
          kind: withoutIdle ? "other" : "worker",
          legion: topicIdle,
          repository,
          pullRequests,
          envoyCalls,
        }),
        exact(0, 2000)
      );
      const rule = direct ? "6" : "7";
      const inputSource = direct ? "intervals" : "envoyCalls";
      const credited = source(
        inputSource,
        JSON.stringify([direct ? "example-call" : "subscribe-0", topic]),
        null
      );
      const corrupt = ["cause_unknown", "gap", [source(inputSource, topic, "corrupt")]] as const;
      const verdicts = {
        queue: ["merge_queue_wait", rule, [credited]],
        ci: ["ci_wait", rule, [credited]],
        agent: ["agent_wait", rule, [credited]],
        idle: ["idle", "10", []],
        unknown: [
          "cause_unknown",
          "14",
          [
            source(
              inputSource,
              JSON.stringify([direct ? "example-call" : "subscribe-0", topic]),
              "unrecognized"
            ),
            source("intervals", "message_wait [0,2000)", "absent"),
          ],
        ],
        missing: ["cause_unknown", "gap", [source("pullRequests", "pull request 8", "absent")]],
        absent: ["cause_unknown", "gap", [source(inputSource, topic, "absent")]],
        corrupt,
        corruptWithoutIdle: corrupt,
      } as const;
      const [member, ruleId, sources] = verdicts[expected];
      expect(split.slices.map(topicSlice)).toEqual([[member, 0n, 2_000_000_000n, ruleId, sources]]);
      expect(split.sumsNs.merge_queue_wait).toBe(expected === "queue" ? 2_000_000_000n : 0n);
      expect(split.sumsNs[member]).toBe(2_000_000_000n);
      if (withoutIdle) {
        const narrow = splitSession(
          recoveryInput([...set.intervals], { set, repository, pullRequests, envoyCalls }),
          exact(100, 1600)
        );
        expect(narrow.slices.map(topicSlice)).toEqual([
          ["cause_unknown", 100_000_000n, 1_600_000_000n, ruleId, sources],
        ]);
      }
      if (expected === "absent")
        expect(split.slices[0]?.reason).toMatch(/repository|identify one pull request/);
      if (expected === "corrupt" || expected === "corruptWithoutIdle") {
        expect(split.slices[0]?.reason).toMatch(/topic|subject/);
      }
    });
  }
}

test.each([
  [
    "an unmatched first selector",
    "github.example.project.pr.7.checks.> notifications.dispatch.issue.EXAMPLE-1.>",
    "notifications.dispatch.issue.EXAMPLE-1.>",
    '["example-call","notifications.dispatch.issue.EXAMPLE-1.>"]',
  ],
  [
    "unknown stream event",
    "notifications.dispatch.issue.EXAMPLE-1.> notifications.github.example.project.stream.7.frobnicate",
    "notifications.dispatch.issue.EXAMPLE-1.>",
    '["example-call","notifications.dispatch.issue.EXAMPLE-1.>"]',
  ],
  [
    "invalid number in another repository",
    "dispatch.issue.TT.T-1.issue.updated notifications.github.other.project.pr.seven.checks",
    "dispatch.issue.TT.T-1.issue.updated",
    '["example-call","dispatch.issue.TT.T-1.issue.updated"]',
  ],
  [
    "unknown wrapped pull request event",
    "notifications.dispatch.issue.EXAMPLE-1.> notifications.envoy.exceptions.notifications.github.example.project.pr.7.frobnicate",
    "notifications.dispatch.issue.EXAMPLE-1.>",
    '["example-call","notifications.dispatch.issue.EXAMPLE-1.>"]',
  ],
] as const)("a packed direct field is corrupt with %s", (_, field, clean, creditedKey) => {
  const read = (raw: string) => {
    const set = recordedEnvoyWait(raw);
    return splitSession(recoveryInput([...set.intervals], { set }), exact(0, 2000));
  };
  expect(read(field).slices.map(topicSlice)).toEqual([
    ["cause_unknown", 0n, 2_000_000_000n, "gap", [source("intervals", field, "corrupt")]],
  ]);
  expect(read(clean).slices.map(topicSlice)).toEqual([
    ["agent_wait", 0n, 2_000_000_000n, "6", [source("intervals", creditedKey, null)]],
  ]);
});

const brokerWakeIssue = "notifications.dispatch.issue.EXAMPLE-1.>";
const brokerWakeIssueSource = '["example-call","notifications.dispatch.issue.EXAMPLE-1.>"]';

test.each([
  ["literal", "notifications.envoy.brokerwake.example-session_7"],
  ["short alias", "envoy.brokerwake.example-session_7"],
  ["single-token wildcard", "envoy.brokerwake.*"],
  ["trailing wildcard", "envoy.brokerwake.>"],
  ["minimum native ID", "envoy.brokerwake.a"],
  ["maximum native ID", `envoy.brokerwake.${"a".repeat(1905)}`],
])("broker wake %s leaves the Dispatch sibling eligible in a direct wait", (_, wake) => {
  for (const field of [`${wake} ${brokerWakeIssue}`, `${brokerWakeIssue} ${wake}`]) {
    const set = recordedEnvoyWait(field);
    const split = splitSession(recoveryInput([...set.intervals], { set }), exact(0, 2000));
    expect(split.slices.map(topicSlice)).toEqual([
      ["agent_wait", 0n, 2_000_000_000n, "6", [source("intervals", brokerWakeIssueSource, null)]],
    ]);
  }
});

test.each([
  ["oversize native ID", `envoy.brokerwake.${"a".repeat(1906)}`],
  ["dotted native ID", "envoy.brokerwake.bad.session"],
  [
    "physical wake inside an exception subject",
    "envoy.exceptions.notifications.envoy.brokerwake.example-session_7",
  ],
])("broker wake direct field is corrupt with %s", (_, wake) => {
  const field = `${brokerWakeIssue} ${wake}`;
  const set = recordedEnvoyWait(field);
  const split = splitSession(recoveryInput([...set.intervals], { set }), exact(0, 2000));
  expect(split.slices.map(topicSlice)).toEqual([
    ["cause_unknown", 0n, 2_000_000_000n, "gap", [source("intervals", field, "corrupt")]],
  ]);
});

test("broker wake and Dispatch keep their own filters in a confirmed subscription", () => {
  const wake = "envoy.brokerwake.example-session_7";
  for (const topics of [
    [wake, brokerWakeIssue],
    [brokerWakeIssue, wake],
  ]) {
    const read = (filters: string[]) =>
      splitSession(
        recoveryInput([iv("message_wait", 0, 2000)], {
          envoyCalls: [envoy(0, "subscribe", filters)],
        }),
        exact(0, 2000)
      );
    expect(read(topics).slices.map(topicSlice)).toEqual([
      [
        "agent_wait",
        0n,
        2_000_000_000n,
        "7",
        [source("envoyCalls", '["subscribe-0","notifications.dispatch.issue.EXAMPLE-1.>"]', null)],
      ],
    ]);
    const packed = topics.join(" ");
    expect(read([packed]).slices.map(topicSlice)).toEqual([
      ["cause_unknown", 0n, 2_000_000_000n, "gap", [source("envoyCalls", packed, "corrupt")]],
    ]);
  }
});

test.each([
  ["bare prefix", "envoy.brokerwake"],
  ["dotted session", "notifications.envoy.brokerwake.bad.session"],
  ["embedded wildcard", "envoy.brokerwake.bad*session"],
  ["extra wildcard token", "notifications.envoy.brokerwake.*.>"],
])("malformed broker wake %s stops a confirmed declared wait", (_, wake) => {
  const orders = [[wake], [wake, brokerWakeIssue], [brokerWakeIssue, wake]];
  const declaredWaits = [declare(0, 2000, "another agent")];
  for (const topics of orders) {
    const field = topics.join(" ");
    const set = recordedEnvoyWait(field);
    const direct = splitSession(
      recoveryInput([...set.intervals], { set, declaredWaits }),
      exact(0, 2000)
    );
    expect(direct.slices.map(topicSlice)).toEqual([
      ["cause_unknown", 0n, 2_000_000_000n, "gap", [source("intervals", field, "corrupt")]],
    ]);

    const subscription = splitSession(
      recoveryInput([iv("message_wait", 0, 2000)], {
        declaredWaits,
        envoyCalls: [envoy(0, "subscribe", topics)],
      }),
      exact(0, 2000)
    );
    expect(subscription.slices.map(topicSlice)).toEqual([
      ["cause_unknown", 0n, 2_000_000_000n, "gap", [source("envoyCalls", wake, "corrupt")]],
    ]);
  }
});

const qualifiedDependency =
  "notifications.dispatch.issue.EXAMPLE.EXAMPLE-1.workflow.task.dependency_changed";
const legacyDependency = "notifications.dispatch.issue.EXAMPLE-1.workflow.task.dependency_changed";
const wrappedDependency =
  "notifications.envoy.exceptions.notifications.dispatch.issue.EXAMPLE.EXAMPLE-1.workflow.task.dependency_changed";
const dependencyRelease = Date.parse("2026-12-29T05:04:59Z");
const dependencyWaitFrom = dependencyRelease + 1;
const dependencyWaitTo = dependencyWaitFrom + 2000;

for (const [path, inputSource, rule] of [
  ["direct", "intervals", "6"],
  ["subscription", "envoyCalls", "7"],
] as const) {
  test.each([
    ["qualified 1 ms before release", qualifiedDependency, -1, "inactive"],
    ["qualified at release", qualifiedDependency, 0, "credit"],
    ["qualified 1 ms after release", qualifiedDependency, 1, "credit"],
    ["legacy 1 ms after release", legacyDependency, 1, "corrupt"],
    ["wrapped 1 ms before release", wrappedDependency, -1, "inactive"],
    ["wrapped at release", wrappedDependency, 0, "credit"],
  ] as const)(
    `${path} dependency wake uses the original call start for %s`,
    (_, raw, offset, expected) => {
      const callAt = dependencyRelease + offset;
      const direct = path === "direct";
      const set = recordedEnvoyWait(direct ? raw : null, dependencyWaitFrom, dependencyWaitTo);
      const session = recoveryInput([...set.intervals], {
        set,
        callStarts: direct ? new Map([["example-call", callAt]]) : undefined,
        envoyCalls: direct ? [] : recordedSubscription(callAt, raw),
      });
      const split = splitSession(session, exact(dependencyWaitFrom, dependencyWaitTo));
      const fromNs = nsOfMs(dependencyWaitFrom);
      const toNs = nsOfMs(dependencyWaitTo);
      const key = JSON.stringify([direct ? "example-call" : `subscribe-${callAt}`, raw]);
      const fallback = [
        source(inputSource, key, "unrecognized"),
        source("intervals", `message_wait [${dependencyWaitFrom},${dependencyWaitTo})`, "absent"),
      ];
      const verdict = {
        credit: ["agent_wait", rule, [source(inputSource, key, null)]],
        inactive: ["cause_unknown", "14", fallback],
        corrupt: ["cause_unknown", "gap", [source(inputSource, raw, "corrupt")]],
      } as const;
      const [member, ruleId, sources] = verdict[expected];
      expect(split.slices.map(topicSlice)).toEqual([[member, fromNs, toNs, ruleId, sources]]);
    }
  );
}

test("an inactive dependency selector leaves its sibling eligible", () => {
  const set = recordedEnvoyWait(
    "notifications.dispatch.issue.EXAMPLE.EXAMPLE-1.workflow.task.dependency_changed notifications.team.stable",
    dependencyWaitFrom,
    dependencyWaitTo
  );
  const waitWindow = exact(dependencyWaitFrom, dependencyWaitTo);
  const callAt = dependencyRelease - 1;
  const direct = splitSession(
    recoveryInput([...set.intervals], {
      set,
      callStarts: new Map([["example-call", callAt]]),
    }),
    waitWindow
  );
  const subscription = splitSession(
    recoveryInput([iv("message_wait", dependencyWaitFrom, dependencyWaitTo)], {
      envoyCalls: [
        {
          at: callAt,
          callId: "before-release",
          op: "subscribe",
          topics: [qualifiedDependency, "notifications.team.stable"],
          outcome: "ok",
        },
      ],
    }),
    waitWindow
  );
  const fromNs = nsOfMs(dependencyWaitFrom);
  const toNs = nsOfMs(dependencyWaitTo);
  expect(direct.slices.map(topicSlice)).toEqual([
    [
      "agent_wait",
      fromNs,
      toNs,
      "6",
      [source("intervals", '["example-call","notifications.team.stable"]', null)],
    ],
  ]);
  expect(subscription.slices.map(topicSlice)).toEqual([
    [
      "agent_wait",
      fromNs,
      toNs,
      "7",
      [source("envoyCalls", '["before-release","notifications.team.stable"]', null)],
    ],
  ]);
});

test("a direct publisher tie preserves the recorded selector order", () => {
  const set = recordedEnvoyWait("team.first notifications.team.second");
  const split = splitSession(recoveryInput([...set.intervals], { set }), exact(0, 2000));
  expect(split.slices.map(topicSlice)).toEqual([
    [
      "agent_wait",
      0n,
      2_000_000_000n,
      "6",
      [source("intervals", '["example-call","team.first"]', null)],
    ],
  ]);
});

test.each([
  [
    "latest actual start",
    [
      { at: 100, callId: "a-earlier", op: "subscribe", topics: ["team.a"], outcome: "ok" },
      { at: 200, callId: "z-later", op: "subscribe", topics: ["team.b"], outcome: "ok" },
    ],
    '["z-later","team.b"]',
  ],
  [
    "same-time calls ordered by call ID before selector spelling",
    [
      { at: 100, callId: "z-second", op: "subscribe", topics: ["team.a"], outcome: "ok" },
      { at: 100, callId: "a-first", op: "subscribe", topics: ["team.b"], outcome: "ok" },
    ],
    '["a-first","team.b"]',
  ],
  [
    "same-canonical calls ordered by UTF-16 call ID",
    [
      {
        at: 100,
        callId: "\uE000",
        op: "subscribe",
        topics: ["notifications.team.a"],
        outcome: "ok",
      },
      { at: 100, callId: "\u{10000}", op: "subscribe", topics: ["team.a"], outcome: "ok" },
    ],
    '["\u{10000}","team.a"]',
  ],
  [
    "one call's selectors ordered by UTF-16 spelling",
    [
      {
        at: 100,
        callId: "same",
        op: "subscribe",
        topics: ["team.\uE000", "team.\u{10000}"],
        outcome: "ok",
      },
    ],
    '["same","team.\u{10000}"]',
  ],
  [
    "one call's same-canonical aliases ordered by raw spelling",
    [
      {
        at: 100,
        callId: "same",
        op: "subscribe",
        topics: ["notifications.team.a", "team.a"],
        outcome: "ok",
      },
    ],
    '["same","notifications.team.a"]',
  ],
] as const)("confirmed subscription source uses %s", (_, envoyCalls, key) => {
  const split = splitSession(
    recoveryInput([iv("message_wait", 1000, 3000)], { envoyCalls }),
    exact(1000, 3000)
  );
  expect(split.slices.map(topicSlice)).toEqual([
    ["agent_wait", 1_000_000_000n, 3_000_000_000n, "7", [source("envoyCalls", key, null)]],
  ]);
});

test("a declared PR renewal ends the cut note and keeps the actual subscription source", () => {
  const calls = sessionCalls([
    {
      call_id: "subscribed",
      newest: [
        "envoy_subscribe",
        100,
        false,
        '{"topics":["github.example.project.pr.7.checks"]}',
        false,
      ],
    },
    { call_id: "cut", newest: ["eval", 500, false, "{", true] },
    {
      call_id: "renew",
      newest: [
        "legion",
        600,
        false,
        '{"op":"declare_wait","waiting_on":"PR 7","wake_at":"1970-01-01T00:00:02Z"}',
        false,
      ],
    },
  ]);
  const split = splitSession(
    recoveryInput([iv("message_wait", 0, 2000)], {
      ...calls,
      repository: "example/project",
      pullRequests: new Map([[7, prFacts({ queue: [{ from: 0, to: 2000 }] })]]),
    }),
    exact(0, 2000)
  );
  expect(split.cutSubscriptionWaitNs).toBe(100_000_000n);
  const credited = source(
    "envoyCalls",
    '["subscribed","github.example.project.pr.7.checks"]',
    null
  );
  expect(split.slices.find((slice) => slice.startNs === 500_000_000n)?.sources).toEqual([credited]);
  expect(split.slices.at(-1)?.sources).toEqual([credited]);
});

test("an uncertain compatible subscription emits only its outcome defect", () => {
  const { envoyCalls } = sessionCalls([
    {
      call_id: "uncertain",
      newest: ["envoy_subscribe", 200, null, '{"topics":["team.a"]}', false],
    },
  ]);
  const split = splitSession(
    recoveryInput([iv("message_wait", 1000, 3000)], { envoyCalls }),
    exact(1000, 3000)
  );
  expect(split.slices.map(topicSlice)).toEqual([
    [
      "cause_unknown",
      1_000_000_000n,
      3_000_000_000n,
      "gap",
      [source("envoyCalls", "uncertain", "outcome_unknown")],
    ],
  ]);
});

test.each(["ok", "unknown"] as const)(
  "an uncertain retry at release can match after an earlier %s subscribe",
  (firstOutcome) => {
    const release = Date.parse("2026-12-27T09:16:18Z");
    const raw = "notifications.dispatch.issue.EXAMPLE-1.workflow.report.accepted";
    const from = release + 100;
    const to = from + 2000;
    const split = splitSession(
      recoveryInput([iv("message_wait", from, to)], {
        envoyCalls: [
          {
            at: release - 1,
            callId: "earlier",
            op: "subscribe",
            topics: [raw],
            outcome: firstOutcome,
          },
          {
            at: release,
            callId: "at-release",
            op: "subscribe",
            topics: [raw],
            outcome: "unknown",
          },
        ],
      }),
      exact(from, to)
    );
    expect(split.slices.map(topicSlice)).toEqual([
      [
        "cause_unknown",
        nsOfMs(from),
        nsOfMs(to),
        "gap",
        [source("envoyCalls", "at-release", "outcome_unknown")],
      ],
    ]);
  }
);

test("an uncertain alias retry keeps the first unmatched call as evidence", () => {
  const raw = "github.example.project.issue.seven.comment";
  const split = splitSession(
    recoveryInput([iv("message_wait", 0, 2000)], {
      envoyCalls: [
        { at: 0, callId: "earlier", op: "subscribe", topics: [raw], outcome: "unknown" },
        {
          at: 100,
          callId: "later",
          op: "subscribe",
          topics: [`notifications.${raw}`],
          outcome: "unknown",
        },
      ],
    }),
    exact(200, 1900)
  );
  expect(split.slices.map(topicSlice)).toEqual([
    [
      "cause_unknown",
      200_000_000n,
      1_900_000_000n,
      "gap",
      [
        source("envoyCalls", "earlier", "outcome_unknown"),
        source("envoyCalls", "github.example.project.issue.seven.comment", "corrupt"),
        source("envoyCalls", "later", "outcome_unknown"),
      ],
    ],
  ]);
});

test("separate direct fields order supplementary characters before BMP private-use characters", () => {
  const session = recoveryInput([
    iv("message_wait", 0, 2000, [
      ["envoy", "weather.\uE000", "example-call"],
      ["envoy", "weather.\u{10000}", "example-call"],
    ]),
  ]);
  const split = splitSession(session, exact(0, 2000));
  expect(split.slices.map(topicSlice)).toEqual([
    [
      "cause_unknown",
      0n,
      2_000_000_000n,
      "14",
      [
        source("intervals", '["example-call","weather.\u{10000}"]', "unrecognized"),
        source("intervals", '["example-call","weather.\uE000"]', "unrecognized"),
        source("intervals", "message_wait [0,2000)", "absent"),
      ],
    ],
  ]);
});

test.each([
  ["weather.x", "notifications.weather.x"],
  ["notifications.weather.x", "weather.x"],
])("%s remains as evidence after unsubscribing from %s", (subscribed, other) => {
  const set = recordedEnvoyWait(null);
  const session = recoveryInput([...set.intervals], {
    set,
    envoyCalls: [
      ...recordedSubscription(0, subscribed),
      ...recordedSubscription(1000, other, "unsubscribe"),
    ],
  });
  const sources = [
    source("envoyCalls", JSON.stringify(["subscribe-0", subscribed]), "unrecognized"),
    source("intervals", "message_wait [0,2000)", "absent"),
  ];
  const full = splitSession(session, exact(0, 2000));
  expect(full.slices.map(topicSlice)).toEqual([
    ["cause_unknown", 0n, 2_000_000_000n, "14", sources],
  ]);
  const narrow = splitSession(session, exact(1100, 1900));
  expect(narrow.slices.map(topicSlice)).toEqual([
    ["cause_unknown", 1_100_000_000n, 1_900_000_000n, "14", sources],
  ]);
});

test.each([
  "notifications.github.example.project.issue.7.comment",
  "notifications.github.example.project.mention",
  "notifications.github.example.project.merge_group",
  "notifications.github.example.project.workflow.pr.completed",
])("a publisher filter gives time even without independent idle evidence for %s", (raw) => {
  const direct = splitSession(recoveryInput([...recordedEnvoyWait(raw).intervals]), exact(0, 2000));
  const subscription = splitSession(
    recoveryInput([...recordedEnvoyWait(null).intervals], {
      envoyCalls: recordedSubscription(0, raw),
    }),
    exact(0, 2000)
  );
  expect(direct.slices.map(topicSlice)).toEqual([
    [
      "agent_wait",
      0n,
      2_000_000_000n,
      "6",
      [source("intervals", JSON.stringify(["example-call", raw]), null)],
    ],
  ]);
  expect(subscription.slices.map(topicSlice)).toEqual([
    [
      "agent_wait",
      0n,
      2_000_000_000n,
      "7",
      [source("envoyCalls", JSON.stringify(["subscribe-0", raw]), null)],
    ],
  ]);
});

test.each([
  [
    "notifications.dispatch.issue.EXAMPLE-1.> notifications.github.example.project.pr.7.checks",
    true,
  ],
  [
    "notifications.github.example.project.pr.7.checks notifications.dispatch.issue.*.status.>",
    false,
  ],
  [
    "notifications.dispatch.issue.*.EXAMPLE-1.issue.updated notifications.github.example.project.pr.7.checks",
    true,
  ],
] as const)("PR topic packed direct target attributes %s", (field, queue) => {
  const set = recordedEnvoyWait(field);
  const split = splitSession(
    recoveryInput([...set.intervals], {
      set,
      repository: "example/project",
      pullRequests: new Map([[7, prFacts({ queue: [{ from: 0, to: 2000 }] })]]),
    }),
    exact(0, 2000)
  );
  const credited = source(
    "intervals",
    '["example-call","notifications.github.example.project.pr.7.checks"]',
    null
  );
  expect(split.slices.map(topicSlice)).toEqual(
    queue
      ? [["merge_queue_wait", 0n, 2_000_000_000n, "6", [credited]]]
      : [["cause_unknown", 0n, 2_000_000_000n, "gap", [source("intervals", field, "corrupt")]]]
  );
  expect(split.sumsNs.merge_queue_wait).toBe(queue ? 2_000_000_000n : 0n);
});

test.each([
  [
    "F16",
    "github.example.project.pr.7.>",
    "notifications.github.example.project.pr.7.>",
    1_000_000_000n,
  ],
  [
    "F17",
    "notifications.github.example.project.pr.7.>",
    "notifications.notifications.github.example.project.pr.7.>",
    2_000_000_000n,
  ],
] as const)("PR topic %s subscription", (_, subscribed, unsubscribed, queueEnd) => {
  const envoyCalls = [
    ...recordedSubscription(0, subscribed),
    ...recordedSubscription(1000, unsubscribed, "unsubscribe"),
  ];
  expect(envoyCalls).toHaveLength(2);
  const split = splitSession(
    recoveryInput([iv("message_wait", 0, 2000)], {
      kind: "worker",
      legion: topicIdle,
      repository: "example/project",
      pullRequests: new Map([[7, prFacts({ queue: [{ from: 0, to: 2000 }] })]]),
      envoyCalls,
    }),
    exact(0, 2000)
  );
  const credited = [source("envoyCalls", JSON.stringify(["subscribe-0", subscribed]), null)];
  expect(split.slices.map(topicSlice)).toEqual(
    queueEnd === 1_000_000_000n
      ? [
          ["merge_queue_wait", 0n, 1_000_000_000n, "7", credited],
          ["idle", 1_000_000_000n, 2_000_000_000n, "10", []],
        ]
      : [["merge_queue_wait", 0n, 2_000_000_000n, "7", credited]]
  );
  expect(split.sumsNs.merge_queue_wait).toBe(queueEnd);
  expect(split.sumsNs.idle).toBe(2_000_000_000n - queueEnd);
});

test("PR topic X01 subscription cannot renew a closed PR", () => {
  const checks = "notifications.github.example.project.pr.7.checks";
  const envoyCalls = [
    ...recordedSubscription(0, checks),
    ...recordedSubscription(1200, `${checks}.>`),
  ];
  expect(envoyCalls).toHaveLength(2);
  const split = splitSession(
    recoveryInput([iv("message_wait", 0, 2000)], {
      kind: "worker",
      legion: topicIdle,
      repository: "example/project",
      pullRequests: new Map([
        [
          7,
          prFacts({
            queue: [
              { from: 0, to: 1000 },
              { from: 1500, to: 2000 },
            ],
            subscriptionCloses: [1000],
          }),
        ],
      ]),
      envoyCalls,
    }),
    exact(0, 2000)
  );
  expect(split.slices.map(topicSlice)).toEqual([
    [
      "merge_queue_wait",
      0n,
      1_000_000_000n,
      "7",
      [
        source(
          "envoyCalls",
          '["subscribe-0","notifications.github.example.project.pr.7.checks"]',
          null
        ),
      ],
    ],
    ["idle", 1_000_000_000n, 2_000_000_000n, "10", []],
  ]);
  expect(split.sumsNs.merge_queue_wait).toBe(1_000_000_000n);
  expect(split.sumsNs.idle).toBe(1_000_000_000n);
  expect(split.sumsNs.cause_unknown).toBe(0n);
});

test.each(["ok", "unknown"] as const)(
  "an uncertain retry after witnessed closure can re-subscribe after a %s earlier call",
  (outcome) => {
    const raw = "notifications.github.example.project.pr.7.checks";
    const resumed = { from: 900, to: 1700 };
    const session = recoveryInput([iv("message_wait", 1000, 2000)], {
      repository: "example/project",
      pullRequests: new Map([
        [
          7,
          recoverPr({
            queue: [resumed],
            active: [resumed],
            subscriptionCloses: [400, 1700],
            closeReceipts: [450, 1750],
          }),
        ],
      ]),
      envoyCalls: [
        { at: 0, callId: "before-close", op: "subscribe", topics: [raw], outcome },
        { at: 900, callId: "after-close", op: "subscribe", topics: [raw], outcome: "unknown" },
      ],
    });
    const split = splitSession(session, exact(1000, 2000));
    expect(split.slices.map(topicSlice)).toEqual([
      [
        "cause_unknown",
        1_000_000_000n,
        1_700_000_000n,
        "gap",
        [source("envoyCalls", "after-close", "outcome_unknown")],
      ],
      [
        "cause_unknown",
        1_700_000_000n,
        2_000_000_000n,
        "14",
        [source("intervals", "message_wait [1000,2000)", "absent")],
      ],
    ]);
    expect(split.sumsNs.merge_queue_wait).toBe(0n);
  }
);

test("recovery C-CUT1 and C-CUT2 preserve cut notes only on decided time", () => {
  const over = { kind: "worker", cutCalls: [{ at: 50, tool: "eval" }] } as const;
  const read = (legion: LegionRecords) =>
    splitSession(recoveryInput([recoveryWait], { ...over, legion }), recoveryWindow);
  const positive = read(recoveryIdle);
  expect(positive.sumsNs.idle).toBe(900_000_000n);
  expect(positive.sumsNs.cause_unknown).toBe(0n);
  expect(positive.cutCallNs).toBe(900_000_000n);
  expect(positive.cutSubscriptionWaitNs).toBe(0n);
  expect(positive.mayInclude).toEqual([
    { member: "idle", reason: expect.stringContaining("eval cell cut") },
  ]);
  const negative = read({ ...recoveryIdle, corrupt: [{ at: 50, seq: 1 }] });
  expect(negative.sumsNs.cause_unknown).toBe(900_000_000n);
  expect(negative.slices[0]).toMatchObject({
    member: "cause_unknown",
    ruleId: "gap",
    sources: [source("legion", "Legion state event at 50 seq 1", "corrupt")],
  });
  expect(partsOf(negative).idle).toBeNull();
  expect(negative.mayInclude).toEqual([]);
  expect(negative.cutCallNs).toBe(0n);
  expect(negative.cutSubscriptionWaitNs).toBe(0n);
});

test("recovery C-CI1 through C-CI3 require a covering attempt, witnessed queue or compatible merge", () => {
  const run = { from: 100, to: 1000, key: "run-b" };
  const read = (pullRequests: SessionInput["pullRequests"]) =>
    splitSession(
      recoveryInput([recoveryWait], {
        kind: "worker",
        legion: recoveryIdle,
        envoyCalls: [prSubscription],
        pullRequests,
      }),
      recoveryWindow
    );
  expect(read(new Map([[7, recoverPr({ ci: [run] })]])).sumsNs.ci_wait).toBe(900_000_000n);
  for (const ci of [[], [{ from: 0, to: 50, key: "run-a" }]]) {
    const gap = read(new Map([[7, recoverPr({ ci })]]));
    expect(gap.slices[0]).toMatchObject({
      member: "cause_unknown",
      ruleId: "gap",
      sources: [source("ciRuns", "pull request 7", "absent")],
    });
    expect(partsOf(gap)).toMatchObject({ ci_wait: null, agent_wait: null });
  }
  expect(read(new Map([[7, recoverPr({ active: [], mergedAt: 100 })]])).sumsNs.idle).toBe(
    900_000_000n
  );
  expect(read(new Map([[7, recoverPr({ queue: [run], ci: [run] })]])).sumsNs.merge_queue_wait).toBe(
    900_000_000n
  );
  expect(read(new Map()).slices[0]?.sources).toEqual([
    source("pullRequests", "pull request 7", "absent"),
  ]);
  expect(read({ missing: "pull-request read refused" }).slices[0]?.sources).toEqual([
    source("pullRequests", "read", "unread"),
  ]);
});

test("recovery C-CI4 ends an open attempt at the source duration limit", () => {
  const day = 86_400_000;
  const wait = iv("parked", 0, 6 * H);
  const read = (ci: PullRequestFacts["ci"], window: ExactWindow) =>
    splitSession(
      recoveryInput([wait], {
        envoyCalls: [{ ...prSubscription, at: 0 }],
        pullRequests: new Map([[7, recoverPr({ active: [wait], ci })]]),
      }),
      window
    );
  const wide = exact(0, 6 * H);
  const narrow = exact(5 * H, 6 * H);
  const open = { from: -35 * day + 4 * H, to: Infinity };
  expect(read([open], wide).sumsNs.ci_wait).toBe(14_400_000_000_000n);
  expect(read([open], wide).slices.at(-1)?.sources).toEqual(read([], narrow).slices[0]?.sources);
  const covering = { from: 5 * H - day, to: 7 * H };
  expect(read([covering], wide).sumsNs.ci_wait).toBe(21_600_000_000_000n);
  expect(read([covering], narrow).sumsNs.ci_wait).toBe(3_600_000_000_000n);
});

test("recovery C-CI5, C-CI7 and C-CI8 distinguish state bounds, occurrence and receipt", () => {
  const queue = [
    { from: 0, to: 1500 },
    { from: 1600, to: 1900 },
  ] as const;
  const whole = exact(1000, 2000);
  const read = (facts: PullRequestFacts, subscriptionAt: number | null, window = whole) =>
    splitSession(
      recoveryInput(
        [
          subscriptionAt === null
            ? iv("parked", 1000, 2000, [["envoy", prTopic(7)]])
            : iv("parked", 1000, 2000),
        ],
        {
          kind: "worker",
          legion: recoveryIdle,
          envoyCalls: subscriptionAt === null ? [] : [{ ...prSubscription, at: subscriptionAt }],
          pullRequests: new Map([[7, facts]]),
        }
      ),
      window
    );
  const merged = recoverPr({ active: queue.slice(0, 1), queue: queue.slice(0, 1), mergedAt: 1500 });
  expect(exactSlices(read(merged, 50))).toEqual([
    ["merge_queue_wait", 1_000_000_000n, 1_500_000_000n],
    ["idle", 1_500_000_000n, 2_000_000_000n],
  ]);
  expect(read({ ...merged, mergedAt: null }, 50).slices.at(-1)?.sources).toEqual([
    source("pullRequests", "pull request 7", "absent"),
  ]);
  const withReceipt = recoverPr({ active: queue, queue, closeReceipts: [1500] });
  expect(read(withReceipt, 1700, exact(1750, 1751)).sumsNs.merge_queue_wait).toBe(1_000_000n);
  const delayed = { ...withReceipt, closeReceipts: [1800] };
  for (const at of [1750, 1850]) {
    const point = exact(at, at + 1);
    expect(read(delayed, 1700, point).slices[0]?.sources).toEqual([
      source("pullRequests", "pull request 7", "absent"),
    ]);
    expect(
      read({ ...delayed, subscriptionCloses: [1500] }, 1700, point).sumsNs.merge_queue_wait
    ).toBe(1_000_000n);
  }
  expect(read(delayed, null, exact(1850, 1851)).sumsNs.merge_queue_wait).toBe(1_000_000n);
  expect(read(delayed, 1810, exact(1850, 1851)).sumsNs.merge_queue_wait).toBe(1_000_000n);
  const late = [queue[0], { from: 1800, to: 1900 }];
  for (const renewal of [null, 1700]) {
    expect(
      read({ ...withReceipt, active: late, queue: late }, renewal, exact(1750, 1751)).slices[0]
        ?.sources
    ).toEqual([source("pullRequests", "pull request 7", "absent")]);
  }
  expect(
    read({ ...withReceipt, subscriptionCloses: [1500] }, 50, exact(1500, 1501)).sumsNs.idle
  ).toBe(1_000_000n);
});

test("recovery C-ADM1 waits for a witnessed admission snapshot", () => {
  const wait = iv("parked", 0, 1000);
  const architect: LegionRecords = {
    ...recoveryIdle,
    role: "architect",
    claims: [],
    phases: [],
    admissionWaiting: [{ from: -100, to: 500 }],
    admissionKnownFrom: -100,
  };
  const read = (legion: LegionRecords) =>
    splitSession(recoveryInput([wait], { kind: "worker", legion }), exact(0, 1000));
  expect(read(architect).sumsNs.agent_wait).toBe(500_000_000n);
  for (const knownFrom of [500, null]) {
    const split = read({ ...architect, admissionKnownFrom: knownFrom, admissionWaiting: [] });
    expect(split.slices[0]).toMatchObject({
      startNs: 0n,
      endNs: knownFrom === null ? 1_000_000_000n : 500_000_000n,
      ruleId: "gap",
      sources: [source("admission", "admission", "absent")],
    });
  }
});

test("recovery C-JOB1 requires the background launch and its class", () => {
  const wait = (target: string) => iv("parked", 100, 1000, [["command", target, "call-9"]]);
  const launch = { job: "bg_3", callId: "launch-1", at: 50 };
  const read = (jobs: SessionInput["jobs"], target = "bg_3", hasLaunchClass = true) =>
    splitSession(
      recoveryInput([wait(target)], {
        jobs,
        callClasses: new Map(
          hasLaunchClass
            ? [
                ["call-9", "other shell"],
                ["launch-1", "lean build"],
              ]
            : [["call-9", "other shell"]]
        ),
      }),
      recoveryWindow
    );
  expect(read([launch]).sumsNs.build_wait).toBe(900_000_000n);
  expect(read([], "call-9").sumsNs.command_wait).toBe(900_000_000n);
  for (const jobs of [[], [{ ...launch, at: 101 }], [{ ...launch, job: "bg_4" }]]) {
    const drop = read(jobs);
    expect(drop.slices[0]?.sources).toEqual([source("jobs", "bg_3", "absent")]);
    expect(partsOf(drop)).toMatchObject({ build_wait: null, command_wait: null });
    expect(drop.sumsNs.command_wait).toBe(0n);
  }
  expect(read([{ undecodable: { at: 50, callId: "broken" } }]).slices[0]?.sources).toEqual([
    source("jobs", "broken", "corrupt"),
  ]);
  expect(read([launch], "bg_3", false).slices[0]?.sources).toEqual([
    source("callClasses", "launch-1", "absent"),
  ]);
});

test("recovery C-LEG1 a corrupt worker event stops attribution until both valid changes", () => {
  const waitBefore = iv("parked", 0, 40);
  const read = (legion: LegionRecords) =>
    splitSession(
      recoveryInput([waitBefore, recoveryWait], {
        legion,
        kind: "worker",
        asks: [{ askId: "ask-a", from: 50, to: Infinity }],
      }),
      exact(0, 1000)
    );
  expect(read(recoveryIdle).sumsNs.idle).toBe(940_000_000n);
  const corrupt = { ...recoveryIdle, corrupt: [{ at: 50, seq: 2 }] };
  const missing = read(corrupt);
  expect(missing.sumsNs.idle).toBe(40_000_000n);
  expect(missing.sumsNs.person_wait).toBe(0n);
  expect(missing.sumsNs.cause_unknown).toBe(900_000_000n);
  expect(
    read({
      ...corrupt,
      claims: [...corrupt.claims, { at: 60, role: "planner", claim: "idle" }],
      phases: [...corrupt.phases, { at: 70, phase: "implementing" }],
    }).sumsNs.idle
  ).toBe(940_000_000n);
});

test("recovery C-ASK1 distinguishes an open ask, a missing close and an unread unused source", () => {
  const read = (asks: SessionInput["asks"], wait = recoveryWait) =>
    splitSession(recoveryInput([wait], { asks }), recoveryWindow);
  expect(read([{ askId: "ask-a", from: 100, to: Infinity }]).slices[0]).toMatchObject({
    member: "person_wait",
    ruleId: "13",
    startNs: 100_000_000n,
    endNs: 1_000_000_000n,
  });
  expect(read([{ askId: "ask-a", from: 50, to: 100 }]).sumsNs.person_wait).toBe(0n);
  expect(partsOf(read([])).person_wait).toBe(0);
  for (const defect of ["absent", "conflict"] as const) {
    expect(read([{ askId: "ask-a", at: 100, defect }]).slices[0]?.sources).toEqual([
      source("asks", "ask-a", defect),
    ]);
  }
  expect(
    partsOf(read({ missing: "asks refused" }, iv("parked", 100, 1000, [["build"]]))).person_wait
  ).toBe(0);
});

test("recovery C-OUT1 uncertain calls stop attribution only while they can matter", () => {
  const run = { from: 100, to: 1000 };
  const read = (
    envoyCalls: SessionInput["envoyCalls"],
    unparsed: SessionInput["unparsed"] = [],
    pr = recoverPr({ ci: [run] })
  ) =>
    splitSession(
      recoveryInput([iv("parked", 0, 40), recoveryWait], {
        envoyCalls,
        unparsed,
        kind: "worker",
        legion: recoveryIdle,
        pullRequests: new Map([[7, pr]]),
      }),
      exact(0, 1000)
    );
  expect(read([prSubscription]).sumsNs.ci_wait).toBe(900_000_000n);
  expect(read([]).sumsNs.idle).toBe(940_000_000n);
  const unknown = { ...prSubscription, outcome: "unknown" } as const;
  expect(read([unknown]).slices.at(-1)?.sources).toEqual([
    source("envoyCalls", "subscribe-7", "outcome_unknown"),
  ]);
  const reset: EnvoyCall = {
    callId: "reset",
    at: 500,
    op: "unsubscribe",
    topics: null,
    outcome: "ok",
  };
  expect(exactSlices(read([unknown, reset])).slice(-2)).toEqual([
    ["cause_unknown", 100_000_000n, 500_000_000n],
    ["idle", 500_000_000n, 1_000_000_000n],
  ]);
  expect(read([unknown], [], recoverPr({ active: [], mergedAt: 100 })).sumsNs.idle).toBe(
    940_000_000n
  );
  const wild = read(
    [],
    [{ at: 50, callId: "wild", input: "envoyCalls", reason: "invalid arguments" }]
  );
  expect(wild.slices[0]?.member).toBe("idle");
  expect(wild.slices.at(-1)?.sources).toEqual([source("envoyCalls", "wild", "corrupt")]);
});

test("recovery C-LOST1 a refusal read is required only for an applicable wait", () => {
  const intervals = [recoveryWait, iv("model", 1000, 1100)];
  const read = (lostIntervals: SessionInput["lostIntervals"]) =>
    splitSession(recoveryInput(intervals, { lostIntervals }), exact(100, 1100));
  expect(read([{ from: 100, to: 1100, causes: ["refusal"] }]).sumsNs).toMatchObject({
    refused_model_call: 900_000_000n,
    model_work: 100_000_000n,
  });
  expect(read([{ from: 100, to: 1100, causes: ["compaction"] }]).sumsNs.refused_model_call).toBe(
    0n
  );
  const unread = read({ missing: "lost intervals refused" });
  expect(unread.slices[0]).toMatchObject({
    reason: "lost intervals refused",
    sources: [source("lostIntervals", "read", "unread")],
  });
  expect(unread.sumsNs).toMatchObject({ cause_unknown: 900_000_000n, model_work: 100_000_000n });
  expect(partsOf(unread).refused_model_call).toBeNull();
});

test("recovery C-CONF1 gives intersecting counted intervals one conflict slice", () => {
  const model = iv("model", 0, 900);
  const build = (from: number, to: number) => iv("parked", from, to, [["build"]]);
  const read = (intervals: StateInterval[]) =>
    splitSession(recoveryInput(intervals), exact(0, 1800));
  expect(read([model, build(900, 1800)]).sumsNs).toMatchObject({
    model_work: 900_000_000n,
    build_wait: 900_000_000n,
    cause_unknown: 0n,
  });
  const simultaneous = read([model, build(0, 900)]);
  expect(simultaneous.slices).toHaveLength(1);
  expect(simultaneous.slices[0]).toMatchObject({
    member: "cause_unknown",
    group: "waiting",
    ruleId: "conflict",
    sources: [source("intervals", "model [0,900) and parked [0,900)", "conflict")],
  });
  expect(partsOf(simultaneous)).toMatchObject({
    work: null,
    waiting: null,
    model_work: null,
    build_wait: null,
  });
  expect(read([build(0, 900), model]).slices).toEqual(simultaneous.slices);
  expect(exactSlices(read([model, build(600, 1200)]))).toEqual([
    ["model_work", 0n, 600_000_000n],
    ["cause_unknown", 600_000_000n, 900_000_000n],
    ["build_wait", 900_000_000n, 1_200_000_000n],
  ]);
  expect(read([model, iv("tool_work", 0, 900)]).slices[0]?.unknownMembers).toEqual([
    "model_work",
    "tool_work",
  ]);
});

test("recovery C-STATE1 reports an unrecognized state separately from a complete read with no cause", () => {
  const read = (state: string) =>
    splitSession(recoveryInput([iv(state, 100, 1000)]), recoveryWindow);
  expect(read("parked").slices[0]).toMatchObject({
    member: "cause_unknown",
    ruleId: "14",
    sources: [source("intervals", "parked [100,1000)", "absent")],
    reason: "the records do not identify the cause",
  });
  const unknown = read("dreaming");
  expect(unknown.slices[0]).toMatchObject({
    member: "unknown",
    ruleId: "L1-unknown",
    reason: 'R6 state "dreaming" is not one the module knows',
  });
  expect(unknown.unknownMembers).toEqual([]);
  expect(unknown.unknownTime[0]?.ns).toBe(900_000_000n);
});

test("recovery C-MODEL1 unknown model attribution preserves observed work", () => {
  const intervals = [iv("model", 0, 900), iv("tool_work", 900, 1000)];
  const read = (over: Partial<SessionInput> = {}) =>
    splitSession(
      recoveryInput(intervals, {
        toolCalls: [call("one", "read", 900, 1000)],
        ...over,
      }),
      exact(0, 1000)
    );
  expect(read().sumsNs.model_work).toBe(900_000_000n);
  const failed = read({ messages: [error(900, quota)] });
  expect(failed.sumsNs.failed_model_request).toBe(900_000_000n);
  expect(partsOf(failed)).toMatchObject({
    waiting: 0,
    failed_request_in_model: 900,
    failed_model_request: 900,
  });
  for (const [over, expected] of [
    [{ messages: { missing: "marks refused" } }, source("messages", "read", "unread")],
    [
      {
        set: {
          classifier: nextTag,
          classified: { from: 0, to: 1000 },
          intervals,
          facts: { missing: "facts refused" },
        },
      },
      source("facts", "read", "unread"),
    ],
  ] as const) {
    const gap = read(over);
    expect(gap.groupsNs).toMatchObject({ work: 1_000_000_000n, waiting: 0n });
    expect(gap.slices[0]).toMatchObject({
      member: "cause_unknown",
      group: "work",
      sources: [expected],
    });
    expect(gap.unknownTime[0]).toMatchObject({
      member: "cause_unknown",
      group: "work",
      ns: 900_000_000n,
    });
    expect(gap.sumsNs.tool_work).toBe(100_000_000n);
    expect(partsOf(gap)).toMatchObject({
      work: 1000,
      model_work: null,
      failed_model_request: null,
      failed_request_in_model: null,
    });
  }
});

test("recovery C-SOURCES1 and C-API1 keep independent source triples in sorted order", () => {
  const wait = iv("parked", 100, 1000, [
    ["command", "bg_3", "wait"],
    ["command", "call-fg", "call-fg"],
  ]);
  const read = (targets: StateInterval["targets"]) =>
    splitSession(
      recoveryInput([{ ...wait, targets }], {
        jobs: [{ undecodable: { callId: "bad-launch", at: 50 } }],
        callClasses: { missing: "classes refused" },
      }),
      recoveryWindow
    );
  const expected = [
    source("callClasses", "read", "unread"),
    source("jobs", "bad-launch", "corrupt"),
  ];
  for (const targets of [wait.targets, [...wait.targets].reverse()]) {
    const split = read(targets);
    expect(split.slices[0]?.sources).toEqual(expected);
    expect(split.unknownTime[0]?.sources).toEqual(expected);
    expect(partsUnknownOf(split).find(({ part }) => part === "command_wait")?.sources).toEqual(
      expected
    );
  }
});

test("recovery C-OPEN1 an exact open span and a structured span defect are exclusive", () => {
  const window = exact("1970-01-01T00:00:00.235000001Z", "1970-01-01T00:00:00.997000002Z");
  const read = (span: SessionInput["span"]) =>
    splitSession(recoveryInput([iv("model", 0, 1000)], { span }), window);
  expect(read({ from: 0, to: 1000 })).toMatchObject({ openNs: 762_000_001n, openUnknown: null });
  for (const [span, defect] of [
    [{ missing: "span refused" }, "unread"],
    [{ missing: "sessions_latest holds no row for the session" }, "absent"],
    [{ from: 1000, to: 0 }, "corrupt"],
  ] as const) {
    expect(read(span)).toMatchObject({
      openNs: null,
      slices: [],
      openUnknown: { source: { input: "span", defect } },
    });
  }
});

test("recovery C-WIN1 clips model work on whole-millisecond and fractional edges", () => {
  const make = (window: ExactWindow) => splitSession(recoveryInput([iv("model", 0, 1000)]), window);
  expect(exactSlices(make(exact(235, 997)))).toEqual([["model_work", 235_000_000n, 997_000_000n]]);
  expect(
    exactSlices(make(exact("1970-01-01T00:00:00.235000001Z", "1970-01-01T00:00:00.997000002Z")))
  ).toEqual([["model_work", 235_000_001n, 997_000_002n]]);
});

test("recovery C-WIN3 and C-WIN4 split the full extent by first appearance of wait kind", () => {
  const read = (from: number, to: number) =>
    splitSession(recoveryInput([iv("parked", 0, 1200, [["build"], ["ci"]])]), exact(from, to));
  expect(exactSlices(read(700, 950))).toEqual([["ci_wait", 700_000_000n, 950_000_000n]]);
  expect(exactSlices(read(550, 650))).toEqual([
    ["build_wait", 550_000_000n, 600_000_000n],
    ["ci_wait", 600_000_000n, 650_000_000n],
  ]);
  expect(
    [read(0, 600), read(600, 900), read(900, 1200)].map((s) => [
      s.sumsNs.build_wait,
      s.sumsNs.ci_wait,
    ])
  ).toEqual([
    [600_000_000n, 0n],
    [0n, 300_000_000n],
    [0n, 300_000_000n],
  ]);
  const three = recoveryInput([iv("parked", 0, 10, [["build"], ["ci"], ["person"]])]);
  const shares = new Map<Member, number>();
  for (let sample = 0n; sample < 10n; sample++) {
    const fromNs = sample * 1_000_000n;
    const member = splitSession(three, { fromNs, toNs: fromNs + 1n }).slices[0]?.member;
    if (member === undefined) throw new Error("sample has no wait share");
    shares.set(member, (shares.get(member) ?? 0) + 1);
  }
  expect([...shares]).toEqual([
    ["build_wait", 4],
    ["ci_wait", 3],
    ["person_wait", 3],
  ]);
  expect(splitSession(three, exact(0, 10)).sumsNs).toMatchObject({
    build_wait: 3_333_334n,
    ci_wait: 3_333_333n,
    person_wait: 3_333_333n,
  });
});

test("recovery C-TOOL1 shares fractional, uneven and overlapping call windows", () => {
  const half = splitSession(
    recoveryInput([iv("tool_work", 0, 2000)], {
      toolCalls: [call("a1", "a", 0, 2000)],
    }),
    exact("1970-01-01T00:00:00.99975Z", "1970-01-01T00:00:01.00025Z")
  );
  expect(exactTools(half)).toEqual({ a: 500_000n });
  expect(toolsOf(half)).toEqual([{ class: "a", work_ms: 0.5 }]);
  const work = iv("tool_work", 0, 900);
  const rows = [call("a1", "a", 0, 900), call("b1", "b", 300, 900), call("a2", "a", 300, 750)];
  for (const [from, to, want] of [
    [0, 900, { a: 600_000_000n, b: 300_000_000n }],
    [450, 750, { a: 150_000_000n, b: 150_000_000n }],
    [150, 450, { a: 225_000_000n, b: 75_000_000n }],
    [0, 150, { a: 150_000_000n }],
    [450, 900, { a: 225_000_000n, b: 225_000_000n }],
  ] as const) {
    expect(
      exactTools(splitSession(recoveryInput([work], { toolCalls: rows }), exact(from, to)))
    ).toEqual(want);
  }
});

test("recovery C-TOOL2 counts epoch positions across negative and positive windows", () => {
  const allocation = (classes: readonly string[], fromNs: bigint, toNs: bigint) =>
    exactTools(
      splitSession(
        recoveryInput([iv("tool_work", -1, 1)], {
          toolCalls: classes.map((cls) => call(`call-${cls}`, cls, -1, 1)),
        }),
        { fromNs, toNs }
      )
    );
  const three = ["a", "b", "c"];
  expect(allocation(three, 0n, 1_000_000n)).toEqual({ a: 333_334n, b: 333_333n, c: 333_333n });
  for (const start of [-3n, 0n]) {
    expect(allocation(three, start, start + 3n)).toEqual({ a: 1n, b: 1n, c: 1n });
    expect(allocation(three, start, start + 1n)).toEqual({ a: 1n, b: 0n, c: 0n });
    expect(allocation(three, start + 1n, start + 2n)).toEqual({ a: 0n, b: 1n, c: 0n });
    expect(allocation(three, start + 2n, start + 3n)).toEqual({ a: 0n, b: 0n, c: 1n });
  }
  for (let count = 1; count <= 4; count++) {
    const classes = ["a", "b", "c", "d"].slice(0, count);
    for (let lo = -7; lo <= 7; lo++)
      for (let hi = lo + 1; hi <= 7; hi++) {
        const expected = Object.fromEntries(classes.map((cls) => [cls, 0n]));
        for (let pos = lo; pos < hi; pos++) {
          const cls = classes[(pos + 28 * count) % count];
          if (cls === undefined) throw new Error("Expected a class for every position");
          expected[cls] = (expected[cls] ?? 0n) + 1n;
        }
        expect(allocation(classes, BigInt(lo), BigInt(hi))).toEqual(expected);
      }
  }
});

test("recovery C-TOOL3 dropping an early nonoverlapping call preserves the epoch rank", () => {
  const rows = [call("x", "x", 0, 100), ...["a", "b", "c"].map((cls) => call(cls, cls, 50, 300))];
  const read = (toolCalls: ToolCall[], window: ExactWindow) =>
    splitSession(recoveryInput([iv("tool_work", 0, 300)], { toolCalls }), window);
  const wide = read(rows, exact(0, 300));
  expect(exactTools(wide)).toEqual({
    a: 79_166_666n,
    b: 79_166_667n,
    c: 79_166_667n,
    x: 62_500_000n,
  });
  const point = { fromNs: 150_000_000n, toNs: 150_000_001n };
  const narrow = read(rows.slice(1), point);
  expect(exactTools(narrow)).toEqual({ a: 1n, b: 0n, c: 0n });
  expect(narrow.slices[0]?.openClasses).toEqual(["a", "b", "c"]);
  expect(
    wide.slices.find((s) => s.startNs <= point.fromNs && s.endNs >= point.toNs)?.openClasses
  ).toEqual(["a", "b", "c"]);
});

test("recovery C-NEST1 narrowed reads keep exact attribution, reasons, cut notes and tool shares", () => {
  const rng = random(5201);
  for (let n = 0; n < 200; n++) {
    const begin = rng(-4, 0);
    const end = rng(4, 8);
    const divide = rng(1, 3);
    const intervals = [
      iv("parked", begin, divide, [["build"], ["person"], ["weather"]]),
      iv("tool_work", divide + 1, end),
    ];
    const rows = [call("a", "a", divide + 1, end), call("b", "b", divide + 2, end)];
    const input = recoveryInput(intervals, {
      kind: "worker",
      legion: n % 3 === 0 ? { ...recoveryIdle, corrupt: [{ at: begin, seq: 2 }] } : recoveryIdle,
      cutCalls: [{ at: begin, tool: "eval" }],
      toolCalls: rows,
    });
    const wide = splitSession(input, exact(begin, end));
    const place = rng(begin, end - 1);
    const fromNs = nsOfMs(place) + BigInt(rng(0, 999_998));
    const toNs = fromNs + BigInt(rng(1, 12));
    const narrow = splitSession(
      {
        ...input,
        toolCalls: rows.filter((row) => nsOfMs(row.from) < toNs && nsOfMs(row.to) > fromNs),
      },
      { fromNs, toNs }
    );
    const at = (split: TimeSplit, point: bigint) => {
      const slice = split.slices.find((slice) => slice.startNs <= point && point < slice.endNs);
      if (slice === undefined) throw new Error(`no slice covers ${point}`);
      return {
        member: slice.member,
        group: slice.group,
        ruleId: slice.ruleId,
        sources: slice.sources,
        reason: slice.reason,
        notes: slice.notes,
        openClasses: slice.openClasses,
        unknownMembers: slice.unknownMembers,
        unknownGroups: slice.unknownGroups,
      };
    };
    const sums = new Map<Member, bigint>();
    const allocation = new Map<string, bigint>();
    let cut = 0n;
    let cutSubscription = 0n;
    for (let point = fromNs; point < toNs; point++) {
      const expected = at(wide, point);
      expect(at(narrow, point)).toEqual(expected);
      sums.set(expected.member, (sums.get(expected.member) ?? 0n) + 1n);
      if (expected.notes.some((note) => note.cut === "call")) cut++;
      if (expected.notes.some((note) => note.cut === "subscription")) cutSubscription++;
      const count = expected.openClasses.length;
      const cls =
        count === 0 ? undefined : expected.openClasses[(Number(point) + 24_000_000) % count];
      if (cls !== undefined) allocation.set(cls, (allocation.get(cls) ?? 0n) + 1n);
    }
    expect(
      Object.entries(narrow.sumsNs)
        .filter(([, ns]) => ns !== 0n)
        .sort()
    ).toEqual([...sums].sort());
    expect(
      Object.entries(exactTools(narrow))
        .filter(([, ns]) => ns !== 0n)
        .sort()
    ).toEqual([...allocation].sort());
    expect(narrow.cutCallNs).toBe(cut);
    expect(narrow.cutSubscriptionWaitNs).toBe(cutSubscription);
  }
});

test("recovery rule 12 takes outside idle only from the witnessed last answer", () => {
  const model = iv("model", 0, 100);
  const split = splitSession(
    recoveryInput([model], {
      kind: "subagent",
      span: { from: 0, to: 300 },
      lastMessage: { at: 200, kind: "assistant", role: "assistant" },
    }),
    exact(100, 300)
  );
  expect(exactSlices(split)).toEqual([
    ["cause_unknown", 100_000_000n, 200_000_000n],
    ["idle", 200_000_000n, 300_000_000n],
  ]);
});
