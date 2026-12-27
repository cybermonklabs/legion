import { expect, test } from "bun:test";
import vectors from "../fixtures/envoy-native/role-service.json";
import { contextId } from "./envoy-native-context";
import {
  type CanonicalScope,
  decodeRoleCompletionAnswer,
  decodeRoleCompletionMessage,
  decodeRoleCompletionRequest,
  decodeRoleControlAnswer,
  decodeRoleControlClaimRequest,
  decodeRoleControlReleaseRequest,
  decodeRoleExecuteMessage,
  decodeRoleExecuteRequest,
  decodeRoleRequestAuthority,
  decodeRoleSendAnswer,
  decodeRoleSendRequest,
  encodeRoleCompletionAnswer,
  encodeRoleCompletionMessage,
  encodeRoleCompletionRequest,
  encodeRoleControlAnswer,
  encodeRoleControlClaimRequest,
  encodeRoleControlReleaseRequest,
  encodeRoleExecuteMessage,
  encodeRoleExecuteRequest,
  encodeRoleRequestAuthority,
  encodeRoleSendAnswer,
  encodeRoleSendRequest,
  listenerContextId,
  parseRoleServiceSubject,
  ROLE_SERVICE_ANSWER_MAX_BYTES,
  ROLE_SERVICE_TEXT_MAX_BYTES,
  roleClaimSubject,
  rolePublisherSourceStatus,
  roleReleaseSubject,
  roleScopeMaySend,
  roleServiceReplyPrefix,
  roleServiceSubject,
  validateRoleAuthority,
  validRoleServiceReply,
} from "./envoy-native-role-service";

const codecs = {
  send_request: [decodeRoleSendRequest, encodeRoleSendRequest],
  send_answer: [decodeRoleSendAnswer, encodeRoleSendAnswer],
  execute: [decodeRoleExecuteRequest, encodeRoleExecuteRequest],
  completion: [decodeRoleCompletionRequest, encodeRoleCompletionRequest],
  authority: [decodeRoleRequestAuthority, encodeRoleRequestAuthority],
} as const;

for (const row of vectors.codecs) {
  test(`role service ${row.name}`, () => {
    const [decode, encode] = codecs[row.codec as keyof typeof codecs];
    if (row.refused) {
      expect(() => decode(row.body)).toThrow();
    } else {
      const decoded = decode(row.body);
      expect(decode(new TextEncoder().encode(row.body))).toEqual(decoded);
      if (!("decode_only" in row && row.decode_only)) {
        expect(decode((encode as (value: never) => string)(decoded as never))).toEqual(decoded);
      }
    }
  });
}

interface ControlVectors {
  readonly accepted: readonly {
    readonly name: string;
    readonly codec: string;
    readonly arm?: string;
    readonly body: Readonly<Record<string, unknown>>;
  }[];
  readonly refused: readonly {
    readonly name: string;
    readonly from: string;
    readonly set?: Readonly<Record<string, unknown>>;
    readonly unset?: readonly string[];
    readonly refusal: string;
  }[];
  readonly bounds: readonly {
    readonly name: string;
    readonly from: string;
    readonly member: string;
    readonly unit: string;
    readonly count: number;
    readonly refusal?: string;
  }[];
}

interface WireCodec {
  readonly decode: (body: string | Uint8Array) => unknown;
  readonly reencode: (body: string | Uint8Array) => string;
}

function wireCodec<T>(
  decode: (body: string | Uint8Array) => T,
  encode: (value: T) => string
): WireCodec {
  return { decode, reencode: (body) => encode(decode(body)) };
}

const control: ControlVectors = vectors.control;

const controlCodecs: Readonly<Record<string, WireCodec>> = {
  control_claim: wireCodec(decodeRoleControlClaimRequest, encodeRoleControlClaimRequest),
  control_release: wireCodec(decodeRoleControlReleaseRequest, encodeRoleControlReleaseRequest),
  control_answer: wireCodec(decodeRoleControlAnswer, encodeRoleControlAnswer),
  execute_message: wireCodec(decodeRoleExecuteMessage, encodeRoleExecuteMessage),
  completion_message: wireCodec(decodeRoleCompletionMessage, encodeRoleCompletionMessage),
  completion_answer: wireCodec(decodeRoleCompletionAnswer, encodeRoleCompletionAnswer),
};

const sendCodecs: Readonly<Record<string, WireCodec | undefined>> = {
  execute_message: wireCodec(decodeRoleExecuteRequest, encodeRoleExecuteRequest),
  completion_message: wireCodec(decodeRoleCompletionRequest, encodeRoleCompletionRequest),
};

function acceptedControl(name: string): ControlVectors["accepted"][number] {
  const row = control.accepted.find((candidate) => candidate.name === name);
  if (row === undefined) throw new Error(`no accepted vector is named ${name}`);
  return row;
}

for (const row of control.accepted) {
  test(`role control takes ${row.name}`, () => {
    const { decode, reencode } = controlCodecs[row.codec] as WireCodec;
    const body = JSON.stringify(row.body);
    const decoded = decode(body);
    expect(JSON.parse(reencode(body))).toEqual(row.body);
    expect(decode(new TextEncoder().encode(body))).toEqual(decoded);
    if (row.arm !== undefined) expect(Object.keys(decoded as object)).toEqual([row.arm]);
    expect(() => decode(JSON.stringify({ ...row.body, unexpected: true }))).toThrow(
      "unknown field unexpected"
    );
  });
}

for (const row of control.refused) {
  test(`role control refuses ${row.name}`, () => {
    const from = acceptedControl(row.from);
    const { decode } = controlCodecs[from.codec] as WireCodec;
    const body: Record<string, unknown> = { ...from.body, ...row.set };
    for (const key of row.unset ?? []) delete body[key];
    expect(() => decode(JSON.stringify(body))).toThrow(row.refusal);
  });
}

for (const row of control.bounds) {
  test(`role control bounds ${row.name}`, () => {
    const from = acceptedControl(row.from);
    const { decode, reencode } = controlCodecs[from.codec] as WireCodec;
    const body = JSON.stringify({ ...from.body, [row.member]: "@" }).replace(
      '"@"',
      `"${row.unit.repeat(row.count)}"`
    );
    if (row.refusal === undefined) {
      expect(JSON.parse(reencode(body))).toEqual(JSON.parse(body));
    } else {
      expect(() => decode(body)).toThrow(row.refusal);
    }
  });
}

test("the unions carry a SEND's bytes unchanged, and a SEND reader takes no CONTROL arm", () => {
  for (const row of control.accepted) {
    const send = sendCodecs[row.codec];
    if (send === undefined) continue;
    const body = JSON.stringify(row.body);
    if (row.arm === "send") {
      expect(controlCodecs[row.codec]?.reencode(body)).toBe(send.reencode(body));
    } else {
      expect(() => send.decode(body)).toThrow();
    }
  }
});

test("a claim and a release have subjects of their own", () => {
  const cctx = vectors.listener_context;
  const caller = { kind: "listener", identity: "edge-a", context_id: cctx };
  const claim = roleClaimSubject("listener", "edge-a", cctx);
  const release = roleReleaseSubject("listener", "edge-a", cctx);
  expect(claim).toBe(`envoy.roles.v1.claim.listener.edge-a.${cctx}`);
  expect(release).toBe(`envoy.roles.v1.release.listener.edge-a.${cctx}`);
  expect(parseRoleServiceSubject(claim)).toEqual({ verb: "claim", caller });
  expect(parseRoleServiceSubject(release)).toEqual({ verb: "release", caller });
  expect(() => roleClaimSubject("listener", "edge-a", "")).toThrow();
  expect(() => roleReleaseSubject("listener", "edge.a", cctx)).toThrow();
});

test("a claim at revision 0 keeps the condition that an unconditional claim leaves out", () => {
  const unconditional = decodeRoleControlClaimRequest(
    JSON.stringify(acceptedControl("claim").body)
  );
  expect("if_claim_revision" in unconditional).toBe(false);
  const unclaimed = { ...unconditional, if_claim_revision: 0 };
  const body = encodeRoleControlClaimRequest(unclaimed);
  expect(JSON.parse(body).if_claim_revision).toBe(0);
  expect(decodeRoleControlClaimRequest(body)).toEqual(unclaimed);
});

test("every result that a callback carries fits a CONTROL answer", () => {
  const result = '"'.repeat(ROLE_SERVICE_ANSWER_MAX_BYTES);
  const { control_result } = decodeRoleCompletionMessage(
    JSON.stringify(acceptedControl("control result").body)
  );
  if (control_result === undefined) throw new Error("the control result has another arm");
  const callback = { control_result: { ...control_result, result } };
  expect(decodeRoleCompletionMessage(encodeRoleCompletionMessage(callback))).toEqual(callback);
  const control_id = '"'.repeat(ROLE_SERVICE_TEXT_MAX_BYTES);
  const answer = { control_id, outcome: "done", result };
  expect(decodeRoleControlAnswer(encodeRoleControlAnswer(answer))).toEqual(answer);

  const longer = `${result}"`;
  expect(() =>
    encodeRoleCompletionMessage({ control_result: { ...control_result, result: longer } })
  ).toThrow("result is longer than 16384 bytes");
  expect(() => encodeRoleControlAnswer({ ...answer, result: longer })).toThrow(
    "result is longer than 16384 bytes"
  );
});

const scope: CanonicalScope = {
  scope: "named",
  read_only: false,
  approve_only: false,
  projects: ["INFRA"],
  owner: "",
  binding_generation: 0,
};

test("session subjects and original replies bind the exact context", () => {
  const ctx = contextId("ses_a", scope.scope, false, scope.projects, "", 0);
  const subject = roleServiceSubject("send", "session", "ses_a", ctx);
  expect(subject).toBe(`envoy.roles.v1.send.session.ses_a.${ctx}`);
  const parsed = parseRoleServiceSubject(subject);
  expect(parsed?.caller).toEqual({ kind: "session", identity: "ses_a", context_id: ctx });
  if (!parsed) throw new Error("subject refused");
  expect(validateRoleAuthority(parsed.caller, { scope }, null).scope.projects).toEqual(["INFRA"]);
  const prefix = roleServiceReplyPrefix("session", "ses_a", ctx);
  expect(validRoleServiceReply(`${prefix}.reply`, parsed.caller)).toBe(true);
  for (const reply of ["", prefix, `${prefix}x.reply`, "_R_.managed", `${prefix}.x.*`]) {
    expect(validRoleServiceReply(reply, parsed.caller)).toBe(false);
  }
  expect(() =>
    validateRoleAuthority(parsed.caller, { scope: { ...scope, owner: "other" } }, null)
  ).toThrow();
});

test("listener ceiling cannot delegate above its verified project authority", () => {
  const ceiling = { ...scope, projects: ["INFRA", "LEGION"] };
  const cctx = listenerContextId("edge-a", ceiling);
  expect(cctx).toMatch(/^[0-9a-f]{64}$/);
  expect(cctx).toBe(vectors.listener_context);
  for (const word of vectors.account_words) expect(cctx).not.toBe(word);
  const caller = { kind: "listener", identity: "edge-a", context_id: cctx };
  const delegated = { kind: "session", identity: "ses_a", session: "ses_a", process: "", scope };
  expect(validateRoleAuthority(caller, { ceiling, delegated }, null).scope.projects).toEqual([
    "INFRA",
  ]);
  expect(() =>
    validateRoleAuthority(
      caller,
      { ceiling, delegated: { ...delegated, scope: { ...scope, projects: ["OTHER"] } } },
      null
    )
  ).toThrow();
  expect(() =>
    validateRoleAuthority(caller, { ceiling, delegated: { ...delegated, kind: "listener" } }, null)
  ).toThrow();
  expect(() =>
    decodeRoleRequestAuthority(JSON.stringify({ ceiling, delegated: { ...delegated, caller: {} } }))
  ).toThrow();
});

test("trusted service scope is configured rather than asserted by the request", () => {
  const caller = { kind: "dispatch", identity: "dispatch-a", context_id: "" };
  expect(() => validateRoleAuthority(caller, { scope }, null)).toThrow();
  expect(validateRoleAuthority(caller, { scope }, scope).scope.projects).toEqual(["INFRA"]);
  expect(() =>
    validateRoleAuthority(caller, { scope: { ...scope, projects: ["OTHER"] } }, scope)
  ).toThrow();
});

test("strict codecs reject unknown fields at every action boundary", () => {
  for (const row of vectors.codecs.filter((row) => !row.refused)) {
    const [decode] = codecs[row.codec as keyof typeof codecs];
    expect(() => decode(JSON.stringify({ ...JSON.parse(row.body), unexpected: true }))).toThrow();
  }
});

test("send request preserves the original envelope and refuses malformed nested input", () => {
  const request = {
    publication_id: "publication-a",
    role: "controller",
    project: "INFRA",
    envelope: vectors.envelope,
    delivery_mode: "ordinary",
    authority: { scope },
  };
  expect(decodeRoleSendRequest(encodeRoleSendRequest(request))).toEqual(request);
  for (const invalid of [
    { ...request, envelope: "{}" },
    { ...request, delivery_mode: "unknown" },
    { ...request, project: "infra" },
    { ...request, publication_id: "" },
  ]) {
    expect(() => encodeRoleSendRequest(invalid)).toThrow();
  }
});

test("execute and completion retain every immutable action field", () => {
  const action = decodeRoleExecuteRequest(JSON.stringify(vectors.action));
  expect(decodeRoleExecuteRequest(encodeRoleExecuteRequest(action))).toEqual(action);
  expect(action.role).toBe("INFRA.controller");
  expect(action.target).toBe("notifications.envoy.kept.INFRA.controller");
  expect(action.msg_id).toBe("keep:publication-a");
  const authority = { ceiling: { ...scope, scope: "all", projects: [] } };
  for (const evidence of [
    { outcome: "own_copy", copy: vectors.copy, duplicate_at: "2026-12-26T00:00:02Z" },
    {
      outcome: "binding",
      binding: JSON.stringify({
        digest: action.publication_digest,
        kind: "repeat",
        copy: {
          ...vectors.copy,
          stored_at: "2026-12-26T00:00:01.000000000Z",
          keep_until: "2026-12-29T00:00:01.000000000Z",
        },
      }),
    },
    { outcome: "preempt", nonce: "0123456789abcdef0123456789abcdef" },
    { outcome: "uncertain" },
    { outcome: "not_sent" },
    { outcome: "no_responders" },
    { outcome: "uncaptured_subject" },
    { outcome: "turn_refused" },
  ]) {
    const completion = { action, authority, ...evidence };
    expect(decodeRoleCompletionRequest(encodeRoleCompletionRequest(completion))).toEqual(
      completion
    );
  }
  for (const changed of [
    { ...vectors.action, generation: 2 },
    { ...vectors.action, msg_id: "other" },
    { ...vectors.action, publication_digest: "0".repeat(64) },
    { ...vectors.action, deadline: "2026-12-29T00:00:00Z" },
    { ...vectors.action, target: "notifications.*" },
    { ...vectors.action, holder: {} },
    { ...vectors.action, id_form: "legacy" },
    { ...vectors.action, role: "controller" },
    { ...vectors.action, role: "INFRA.legion-infra-controller" },
    { ...vectors.action, role: "LEGION.controller" },
    { ...vectors.action, role: "INFRA.Controller" },
  ])
    expect(() => decodeRoleExecuteRequest(JSON.stringify(changed))).toThrow();
  for (const valid of [
    { ...vectors.action, role: "legion-infra-controller", project: "INFRA" },
    { ...vectors.action, role: "controller", project: "_" },
  ])
    expect(decodeRoleExecuteRequest(JSON.stringify(valid)).role).toBe(valid.role);
  expect(() =>
    encodeRoleCompletionRequest({ action, authority, outcome: "uncertain", copy: vectors.copy })
  ).toThrow();
  expect(() =>
    encodeRoleCompletionRequest({ action, authority, outcome: "preempt", nonce: "short" })
  ).toThrow();
  expect(() =>
    encodeRoleCompletionRequest({
      action,
      authority,
      outcome: "binding",
      binding: JSON.stringify({ digest: "0".repeat(64) }),
    })
  ).toThrow();
});

test("a listener context cannot be mistaken for any store account reply suffix", () => {
  for (const word of vectors.account_words) {
    expect(() => roleServiceReplyPrefix("listener", "edge-a", word)).toThrow();
    expect(parseRoleServiceSubject(`envoy.roles.v1.send.listener.edge-a.${word}`)).toBeUndefined();
  }
});

test("read authority authenticates restricted scopes without granting SEND", () => {
  for (const restricted of [
    { ...scope, read_only: true },
    { ...scope, approve_only: true },
    { ...scope, scope: "none", projects: [] },
    { ...scope, scope: "results", projects: [] },
  ]) {
    const ctx = contextId(
      "ses_a",
      restricted.scope,
      restricted.read_only,
      restricted.projects,
      restricted.owner,
      restricted.binding_generation
    );
    const verified = validateRoleAuthority(
      { kind: "session", identity: "ses_a", context_id: ctx },
      { scope: restricted },
      null
    );
    expect(verified.scope).toEqual(restricted);
    expect(roleScopeMaySend(verified.scope)).toBe(false);
  }
  expect(roleScopeMaySend(scope)).toBe(true);
});

test("publisher source rules refuse dispatch on other kinds and publisher sources on all kinds", () => {
  expect(rolePublisherSourceStatus("dispatch", "dispatch")).toBe(0);
  expect(rolePublisherSourceStatus("session", "dispatch")).toBe(403);
  expect(rolePublisherSourceStatus("daemon", "dispatch")).toBe(403);
  for (const kind of ["session", "dispatch", "daemon", "operator"]) {
    expect(rolePublisherSourceStatus(kind, "github")).toBe(400);
    expect(rolePublisherSourceStatus(kind, "legion-daemon")).toBe(400);
    expect(rolePublisherSourceStatus(kind, "agent")).toBe(0);
  }
});
