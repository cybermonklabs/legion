import { expect, test } from "bun:test";
import vectors from "../fixtures/envoy-native/role-service.json";
import { contextId } from "./envoy-native-context";
import {
  decodeRoleCompletionRequest,
  decodeRoleExecuteRequest,
  decodeRoleRequestAuthority,
  decodeRoleSendAnswer,
  decodeRoleSendRequest,
  encodeRoleCompletionRequest,
  encodeRoleExecuteRequest,
  encodeRoleRequestAuthority,
  encodeRoleSendAnswer,
  encodeRoleSendRequest,
  listenerContextId,
  parseRoleServiceSubject,
  roleServiceReplyPrefix,
  roleServiceSubject,
  rolePublisherSourceStatus,
  roleScopeMaySend,
  validateRoleAuthority,
  validRoleServiceReply,
  type CanonicalScope,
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

const scope: CanonicalScope = {
  scope: "named", read_only: false, approve_only: false, projects: ["INFRA"], owner: "", binding_generation: 0,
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
  expect(() => validateRoleAuthority(parsed.caller, { scope: { ...scope, owner: "other" } }, null)).toThrow();
});

test("listener ceiling cannot delegate above its verified project authority", () => {
  const ceiling = { ...scope, projects: ["INFRA", "LEGION"] };
  const cctx = listenerContextId("edge-a", ceiling);
  expect(cctx).toMatch(/^[0-9a-f]{64}$/);
  expect(cctx).toBe(vectors.listener_context);
  for (const word of vectors.account_words) expect(cctx).not.toBe(word);
  const caller = { kind: "listener", identity: "edge-a", context_id: cctx };
  const delegated = { kind: "session", identity: "ses_a", session: "ses_a", process: "", scope };
  expect(validateRoleAuthority(caller, { ceiling, delegated }, null).scope.projects).toEqual(["INFRA"]);
  expect(() => validateRoleAuthority(caller, { ceiling, delegated: { ...delegated, scope: { ...scope, projects: ["OTHER"] } } }, null)).toThrow();
  expect(() => validateRoleAuthority(caller, { ceiling, delegated: { ...delegated, kind: "listener" } }, null)).toThrow();
  expect(() => decodeRoleRequestAuthority(JSON.stringify({ ceiling, delegated: { ...delegated, caller: {} } }))).toThrow();
});

test("trusted service scope is configured rather than asserted by the request", () => {
  const caller = { kind: "dispatch", identity: "dispatch-a", context_id: "" };
  expect(() => validateRoleAuthority(caller, { scope }, null)).toThrow();
  expect(validateRoleAuthority(caller, { scope }, scope).scope.projects).toEqual(["INFRA"]);
  expect(() => validateRoleAuthority(caller, { scope: { ...scope, projects: ["OTHER"] } }, scope)).toThrow();
});

test("strict codecs reject unknown fields at every action boundary", () => {
  for (const row of vectors.codecs.filter((row) => !row.refused)) {
    const [decode] = codecs[row.codec as keyof typeof codecs];
    expect(() => decode(JSON.stringify({ ...JSON.parse(row.body), unexpected: true }))).toThrow();
  }
});

test("send request preserves the original envelope and refuses malformed nested input", () => {
  const request = { publication_id: "publication-a", role: "controller", project: "INFRA", envelope: vectors.envelope, delivery_mode: "ordinary", authority: { scope } };
  expect(decodeRoleSendRequest(encodeRoleSendRequest(request))).toEqual(request);
  for (const invalid of [{ ...request, envelope: "{}" }, { ...request, delivery_mode: "unknown" }, { ...request, project: "infra" }, { ...request, publication_id: "" }]) {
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
    { outcome: "binding", binding: JSON.stringify({ digest: action.publication_digest, kind: "repeat", copy: { ...vectors.copy, stored_at: "2026-12-26T00:00:01.000000000Z", keep_until: "2026-12-29T00:00:01.000000000Z" } }) },
    { outcome: "preempt", nonce: "0123456789abcdef0123456789abcdef" },
    { outcome: "uncertain" },
    { outcome: "not_sent" },
    { outcome: "no_responders" },
    { outcome: "uncaptured_subject" },
    { outcome: "turn_refused" },
  ]) {
    const completion = { action, authority, ...evidence };
    expect(decodeRoleCompletionRequest(encodeRoleCompletionRequest(completion))).toEqual(completion);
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
  ]) expect(() => decodeRoleExecuteRequest(JSON.stringify(changed))).toThrow();
  for (const valid of [
    { ...vectors.action, role: "legion-infra-controller", project: "INFRA" },
    { ...vectors.action, role: "controller", project: "_" },
  ]) expect(decodeRoleExecuteRequest(JSON.stringify(valid)).role).toBe(valid.role);
  expect(() => encodeRoleCompletionRequest({ action, authority, outcome: "uncertain", copy: vectors.copy })).toThrow();
  expect(() => encodeRoleCompletionRequest({ action, authority, outcome: "preempt", nonce: "short" })).toThrow();
  expect(() => encodeRoleCompletionRequest({ action, authority, outcome: "binding", binding: JSON.stringify({ digest: "0".repeat(64) }) })).toThrow();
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
    const ctx = contextId("ses_a", restricted.scope, restricted.read_only, restricted.projects, restricted.owner, restricted.binding_generation);
    const verified = validateRoleAuthority({ kind: "session", identity: "ses_a", context_id: ctx }, { scope: restricted }, null);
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
