import { describe, expect, test } from "bun:test";
import vectors from "../fixtures/envoy-native/role-service.json";
import {
  type CanonicalScope,
  decodeRoleRequestAuthority,
  decodeRoleSendAnswer,
  decodeRoleSendRequest,
  encodeRoleRequestAuthority,
  encodeRoleSendAnswer,
  encodeRoleSendRequest,
  listenerContextId,
  parseRoleServiceSubject,
  ROLE_AUTHORITY_MAX_BYTES,
  ROLE_SERVICE_ANSWER_MAX_BYTES,
  ROLE_SERVICE_REQUEST_MAX_BYTES,
  type RoleRequestAuthority,
  type RoleSendRequest,
  type RoleServiceCaller,
  roleScopeMaySend,
  roleSendSubject,
  roleServiceOnBehalfOf,
  roleServiceReplyPrefix,
  roleServiceSubject,
  type VerifiedDelegatedCaller,
  validateRoleAuthority,
  validRoleServiceReply,
} from "./envoy-native-role-service";

interface Codec {
  readonly decode: (body: string | Uint8Array) => unknown;
  readonly rewrite: (body: string) => string;
}

function codecOf<T>(decode: (body: string | Uint8Array) => T, encode: (value: T) => string): Codec {
  return { decode, rewrite: (body) => encode(decode(body)) };
}

const codecs: Readonly<Record<string, Codec>> = {
  authority: codecOf(decodeRoleRequestAuthority, encodeRoleRequestAuthority),
  send_request: codecOf(decodeRoleSendRequest, encodeRoleSendRequest),
  send_answer: codecOf(decodeRoleSendAnswer, encodeRoleSendAnswer),
};

const boundsOf: Readonly<Record<string, number>> = {
  authority: ROLE_AUTHORITY_MAX_BYTES,
  send_request: ROLE_SERVICE_REQUEST_MAX_BYTES,
  send_answer: ROLE_SERVICE_ANSWER_MAX_BYTES,
};

function codec(name: string): Codec {
  const found = codecs[name];
  if (found === undefined) throw new Error(`no codec is named ${name}`);
  return found;
}

type Row = Record<string, unknown>;

interface Refusal {
  readonly name: string;
  readonly from: string;
  readonly set?: Readonly<Row>;
  readonly unset?: readonly string[];
  readonly refusal: string;
}

function changed(body: object, { set = {}, unset = [] }: Refusal): string {
  const record = structuredClone(body) as Row;
  const parent = (path: string): [Row, string] => {
    const tokens = path.split(".");
    const key = tokens.pop() as string;
    return [tokens.reduce((at, token) => at[token] as Row, record), key];
  };
  for (const [path, value] of Object.entries(set)) {
    const [at, key] = parent(path);
    at[key] = value;
  }
  for (const path of unset) {
    const [at, key] = parent(path);
    expect(at).toHaveProperty(key);
    delete at[key];
  }
  return JSON.stringify(record);
}

describe("a role service body", () => {
  for (const row of vectors.accepted) {
    test(`is taken and written again: ${row.name}`, () => {
      const { decode, rewrite } = codec(row.codec);
      const body = JSON.stringify(row.body);
      const decoded = decode(body);
      expect(decoded).toEqual(row.body);
      expect(decode(new TextEncoder().encode(body))).toEqual(decoded);
      if ("decode_only" in row) {
        expect(() => rewrite(body)).toThrow();
      } else {
        expect(JSON.parse(rewrite(body))).toEqual(row.body);
      }
    });
  }

  for (const row of vectors.refused as readonly Refusal[]) {
    test(`is refused for its reason: ${row.name}`, () => {
      const from = vectors.accepted.find(({ name }) => name === row.from);
      if (from === undefined) throw new Error(`no accepted body is named ${row.from}`);
      expect(() => codec(from.codec).decode(changed(from.body, row))).toThrow(row.refusal);
    });
  }

  for (const row of vectors.texts) {
    test(`is refused: ${row.codec} of ${row.name}`, () => {
      expect(() => codec(row.codec).decode(row.text)).toThrow(row.refusal);
    });
  }

  test("is a send in one text whatever the order of the stated members", () => {
    const { decode, rewrite } = codec("send_request");
    const text = rewrite(
      JSON.stringify(vectors.accepted.find(({ name }) => name === "a send")?.body)
    );
    const send = decode(text) as RoleSendRequest & { authority: { scope: CanonicalScope } };
    const { scope } = send.authority;
    const turned = Object.fromEntries(Object.entries(scope).reverse()) as unknown as CanonicalScope;
    expect(Object.keys(turned)).not.toEqual(Object.keys(scope));
    expect(encodeRoleSendRequest({ ...send, authority: { scope: turned } })).toBe(text);
  });

  test("is refused for an authority past its bound before the authority is read", () => {
    const body = vectors.accepted.find(({ name }) => name === "a send")?.body as RoleSendRequest;
    const { scope } = body.authority as { scope: CanonicalScope };
    const projects = Array.from({ length: 2000 }, (_, i) => `P${String(i).padStart(5, "0")}`);
    const long = (keys: readonly string[]) =>
      JSON.stringify({ ...body, authority: { scope: { ...scope, projects: keys } } });
    for (const keys of [projects, [...projects, "no key"]]) {
      expect(() => decodeRoleSendRequest(long(keys))).toThrow(
        `authority is longer than ${ROLE_AUTHORITY_MAX_BYTES} bytes`
      );
    }
  });

  for (const bound of vectors.bounds) {
    test(`is read up to its bound: ${bound.name}`, () => {
      const row = vectors.accepted.find((accepted) => accepted.codec === bound.codec);
      const { decode } = codec(bound.codec);
      const padded = JSON.stringify(row?.body).padEnd(bound.bytes);
      expect(boundsOf[bound.codec]).toBe(bound.bytes);
      expect(decode(padded)).toEqual(row?.body);
      expect(() => decode(`${padded} `)).toThrow("an encoding");
    });
  }
});

describe("a caller's authority", () => {
  for (const row of vectors.authorities) {
    test(row.verified === null ? `is refused: ${row.name}` : `is proved: ${row.name}`, () => {
      const validate = () =>
        validateRoleAuthority(
          row.caller as RoleServiceCaller,
          row.authority as RoleRequestAuthority,
          "trusted_scope" in row ? (row.trusted_scope as CanonicalScope) : null
        );
      if (row.verified === null) {
        expect(validate).toThrow();
      } else {
        expect(validate()).toEqual(row.verified as VerifiedDelegatedCaller);
      }
    });
  }

  test("a listener's context id is its vector's", () => {
    for (const row of vectors.listener_contexts) {
      expect(listenerContextId(row.identity, row.ceiling as CanonicalScope)).toBe(row.context_id);
    }
    const ceiling = vectors.listener_contexts[0]?.ceiling as CanonicalScope;
    expect(() => listenerContextId("edge.a", ceiling)).toThrow();
    expect(() => listenerContextId("edge-a", { ...ceiling, member: "full" })).toThrow();
  });

  for (const row of vectors.refused_listener_contexts) {
    test(`a listener's context id is refused: ${row.name}`, () => {
      const projects = Array.from(
        { length: row.generated_projects },
        (_, i) => `PROJ${String(i).padStart(4, "0")}`
      );
      const ceiling = { ...row.ceiling, projects } as CanonicalScope;
      expect(() => listenerContextId(row.identity, ceiling)).toThrow(row.refusal);
    });
  }

  test("a service's and a listener's on_behalf_of is its vector's", () => {
    for (const row of vectors.service_on_behalf_of) {
      const kind = row.kind as Parameters<typeof roleServiceOnBehalfOf>[0];
      expect(roleServiceOnBehalfOf(kind, row.identity)).toBe(row.on_behalf_of);
    }
  });

  test("a scope permits a send only where its vector says so", () => {
    for (const row of vectors.may_send) {
      expect(roleScopeMaySend(row.scope as CanonicalScope)).toBe(row.may_send);
    }
  });
});

describe("a caller's subjects", () => {
  test("are its vector's, and its send subject names it alone", () => {
    for (const { caller, send, reply_prefix } of vectors.subjects) {
      const { kind, identity, context_id } = caller as RoleServiceCaller;
      expect(roleSendSubject(kind, identity, context_id)).toBe(send);
      expect(parseRoleServiceSubject(send)).toEqual({
        verb: "send",
        caller: caller as RoleServiceCaller,
      });
      expect(roleServiceReplyPrefix(kind, identity, context_id)).toBe(reply_prefix);
    }
  });

  test("are refused for no caller and for no verb", () => {
    for (const { kind, identity, context_id } of vectors.refused_callers) {
      expect(() => roleSendSubject(kind, identity, context_id)).toThrow();
      expect(() => roleServiceReplyPrefix(kind, identity, context_id)).toThrow();
    }
    for (const verb of ["", "Send", "send.all", "*"]) {
      expect(() => roleServiceSubject(verb, "dispatch", "dispatch-a", "")).toThrow();
    }
  });

  test("a subject of no caller does not parse", () => {
    for (const subject of vectors.refused_subjects) {
      expect(parseRoleServiceSubject(subject)).toBeUndefined();
    }
  });

  test("a reply is a caller's own only under its prefix", () => {
    const caller = vectors.subjects[0]?.caller as RoleServiceCaller;
    for (const { reply, valid } of vectors.replies) {
      expect({ reply, valid: validRoleServiceReply(reply, caller) }).toEqual({ reply, valid });
    }
  });
});
