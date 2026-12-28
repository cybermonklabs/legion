import { afterEach, describe, expect, mock, spyOn, test } from "bun:test";
import * as contracts from "@legion/contracts";
import * as native from "@legion/contracts/envoy-native";
import type { Msg, MsgHdrs, NatsConnection } from "@nats-io/nats-core";
import envelopes from "../../../contracts/fixtures/envoy-native/envelope.json";
import heartbeats from "../../../contracts/fixtures/envoy-native/heartbeat.json";
import roleCalls from "../../../contracts/fixtures/envoy-native/role-calls.json";
import leaseReads from "../../../contracts/fixtures/envoy-native/role-lease-read.json";
import pushes from "../../../contracts/fixtures/envoy-native/role-push.json";
import roleService from "../../../contracts/fixtures/envoy-native/role-service.json";
import { envelopeText } from "../../test/native/envelope-text";
import { readRoleCopy } from "../native/read-copy";
import type { RoleAnswer, RoleRequest } from "../native/role";
import { RoleLink } from "../native/role-link";

const SESSION = "01a2a80a-e8ad-7241-9081-1218b905fe00";
const ROLE = { role: "reviewer", project: "ACME" };
const HELD = { ...ROLE, holder_epoch: 7n };
const MAIL = { ...HELD, copy: "c".repeat(64), seq: 3n };
const SWAPPED = "swapped";

const REQUESTS = {
  claim: { verb: "claim", request: { ...ROLE, client_instance_id: "p1", mode: "soft" } },
  read: { verb: "read", request: ROLE },
  catchup: { verb: "catchup", request: { ...HELD, after: 0n } },
  receipt: { verb: "receipt", request: MAIL },
  refuse: { verb: "refuse", request: { ...MAIL, reason: { kind: "host_refused" } } },
  release: { verb: "release", request: { ...HELD, mode: "release" } },
} as const satisfies Record<RoleRequest["verb"], RoleRequest>;

const RIGHTS = {
  scope: "named",
  read_only: false,
  approve_only: false,
  projects: ["ACME"],
  binding_generation: 0,
  on_behalf_of: "person:someone",
} as const;

class Wire {
  readonly sent: { readonly body: string; readonly headers?: MsgHdrs }[] = [];
  readonly pushed: unknown[] = [];
  readonly link: RoleLink;
  readonly #heard = new Map<string, (message: Msg) => void>();
  #reply = "";

  constructor() {
    this.link = new RoleLink({
      connection: {
        publish: (_: string, body: string, options?: { reply: string; headers?: MsgHdrs }) => {
          this.sent.push({ body, headers: options?.headers });
          this.#reply = options?.reply ?? "";
        },
        subscribe: (
          subject: string,
          options: { callback: (error: null, message: Msg) => void }
        ) => {
          this.#heard.set(subject, (message) => options.callback(null, message));
          return { unsubscribe: () => {} };
        },
        status: async function* () {},
      } as unknown as NatsConnection,
      rights: RIGHTS,
      session: SESSION,
      process: "p1",
      presence: () => ({
        presence: {
          protocol: 1,
          session_id: SESSION,
          client_instance_id: "p1",
          instance_missing: false,
          plugin: "test",
          plugin_version: "1.0.0",
          machine_id: "machine",
          host: "host",
          dir: "/",
          title: "a session",
          capabilities: [],
        },
      }),
      up: () => {},
      down: () => {},
      push: (role, epoch) => this.pushed.push([role, epoch]),
      warn: (text) => {
        throw new Error(text);
      },
    });
  }

  answers(address = this.#reply): void {
    this.#deliver(address.replace(/[^.]+$/, "*"), address);
  }

  pushes(): void {
    const live = [...this.#heard.keys()].find((subject) => !subject.endsWith("*")) ?? "";
    this.#deliver(live, live);
  }

  #deliver(heard: string, subject: string): void {
    const take = this.#heard.get(heard);
    if (take === undefined) throw new Error(`nothing listens to ${heard}`);
    take({ subject, data: new TextEncoder().encode("{}") } as Msg);
  }
}

function sends(verb: RoleRequest["verb"]): unknown {
  const wire = new Wire();
  wire.link.send(REQUESTS[verb], () => {});
  return wire.sent[0]?.body;
}

function takes(verb: RoleRequest["verb"]): unknown {
  const wire = new Wire();
  const taken: RoleAnswer[] = [];
  wire.link.send(REQUESTS[verb], (answer) => taken.push(answer));
  wire.answers();
  return taken[0];
}

const writes = (codec: keyof typeof native) => () =>
  spyOn(native, codec as "encodeRoleClaimRequest").mockReturnValue(SWAPPED);
const reads = (codec: keyof typeof native, value: unknown) => () =>
  spyOn(native, codec as "decodeRolePush").mockReturnValue(value as never);

const SWAPS: Record<string, readonly [swap: () => unknown, path: () => unknown, shown: unknown]> = {
  "claim request": [writes("encodeRoleClaimRequest"), () => sends("claim"), SWAPPED],
  "claim answer": [reads("decodeRoleClaimAnswer", SWAPPED), () => takes("claim"), SWAPPED],
  "catchup request": [writes("encodeRoleCatchupRequest"), () => sends("catchup"), SWAPPED],
  "catchup answer": [reads("decodeRoleCatchupAnswer", SWAPPED), () => takes("catchup"), SWAPPED],
  "receipt request": [writes("encodeRoleReceiptRequest"), () => sends("receipt"), SWAPPED],
  "refuse request": [writes("encodeRoleRefuseRequest"), () => sends("refuse"), SWAPPED],
  "release request": [writes("encodeRoleReleaseRequest"), () => sends("release"), SWAPPED],
  "end answer": [
    reads("decodeRoleEndAnswer", SWAPPED),
    () => (["receipt", "refuse", "release"] as const).map(takes),
    [SWAPPED, SWAPPED, SWAPPED],
  ],
  "lease read request": [writes("encodeRoleLeaseReadRequest"), () => sends("read"), SWAPPED],
  "lease read": [reads("decodeRoleLeaseRead", SWAPPED), () => takes("read"), SWAPPED],
  push: [
    reads("decodeRolePush", { role: SWAPPED, holder_epoch: 9 }),
    () => {
      const wire = new Wire();
      wire.pushes();
      return wire.pushed;
    },
    [[SWAPPED, 9n]],
  ],
  "stated rights": [
    writes("encodeRoleRequestAuthority"),
    () => {
      const wire = new Wire();
      for (const request of Object.values(REQUESTS)) wire.link.send(request, () => {});
      return wire.sent.map(({ headers }) => headers?.get(native.ROLE_AUTHORITY_HEADER));
    },
    Object.keys(REQUESTS).map(() => SWAPPED),
  ],
  "heartbeat request": [
    writes("encodeHeartbeatRequest"),
    () => {
      const wire = new Wire();
      wire.link.beat(false, () => {});
      wire.link.beat(true, () => {});
      return wire.sent.map(({ body }) => body);
    },
    [SWAPPED, SWAPPED],
  ],
  "heartbeat answer": [
    () => {},
    () => {
      const wire = new Wire();
      const taken: unknown[] = [];
      wire.link.beat(false, (answer) => taken.push(answer));
      const { request_id } = JSON.parse(wire.sent[0]?.body ?? "");
      reads("decodeHeartbeatAnswer", { request_id, result: { presence: SWAPPED } })();
      const prefix = native.sessionReplyPrefix(
        SESSION,
        native.tokenAnswerContextId(RIGHTS, SESSION)
      );
      wire.answers(`${prefix}.${native.ENVOY_CATCHUP_REPLY_TOKEN}.${request_id}`);
      return taken;
    },
    [{ result: SWAPPED }],
  ],
  envelope: [
    () =>
      spyOn(contracts, "decodeEnvelope").mockImplementation(() => {
        throw new contracts.UnsupportedEnvelopeFormatError(9);
      }),
    () =>
      readRoleCopy(ROLE, {
        copy: MAIL.copy,
        seq: 3n,
        first_at: 1,
        repeat: false,
        publication_digest: MAIL.copy,
        origin_subject: "envoy.roles.v1.send.dispatch.dispatch",
        origin_project: "ACME",
        body: envelopeText("m1"),
      }),
    { newer: 9 },
  ],
};

const OF_DISPATCH = "only Dispatch writes and reads it";
const OF_A_SENDER = "a sender and the service write and read it";
const OF_THE_SERVICE = "only the service reads it";
const NO_FORM = "it is no form of a message";
const FORMS_OF_THE_FILES = [
  [
    roleCalls,
    {
      description: [NO_FORM],
      claim_requests: "claim request",
      claim_answers: "claim answer",
      catchup_requests: "catchup request",
      catchup_answers: "catchup answer",
      page_fits: "catchup answer",
      receipt_requests: "receipt request",
      refuse_requests: "refuse request",
      release_requests: "release request",
      end_answers: "end answer",
      holders_requests: [OF_DISPATCH],
      holders_answers: [OF_DISPATCH],
    },
  ],
  [leaseReads, { requests: "lease read request", reads: "lease read" }],
  [pushes, { description: [NO_FORM], pushes: "push", refusals: "push", session_frames: "push" }],
  [
    roleService,
    {
      description: [NO_FORM],
      accepted: "stated rights",
      refused: "stated rights",
      texts: "stated rights",
      bounds: "stated rights",
      authorities: "stated rights",
      may_send: [OF_A_SENDER],
      subjects: [OF_A_SENDER],
      refused_callers: [OF_A_SENDER],
      refused_subjects: [OF_A_SENDER],
      replies: [NO_FORM],
      listener_contexts: [OF_A_SENDER],
      service_on_behalf_of: [OF_A_SENDER],
    },
  ],
  [
    heartbeats,
    {
      description: [NO_FORM],
      subject: [NO_FORM],
      requests: "heartbeat request",
      answers: "heartbeat answer",
      read_service: [OF_THE_SERVICE],
    },
  ],
  [
    envelopes,
    {
      formats: "envelope",
      sender_base: "envelope",
      senders: "envelope",
      refused_ids: [NO_FORM],
    },
  ],
] as const;

afterEach(() => {
  mock.restore();
});

describe("role mail writes and reads each form by the contract's codec", () => {
  for (const [form, [swap, path, shown]] of Object.entries(SWAPS)) {
    test(form, () => {
      swap();
      expect(path()).toEqual(shown);
    });
  }
});

test("each form of the contract's files has a swap here, or a reason why it is not role mail's", () => {
  for (const [file, forms] of FORMS_OF_THE_FILES) {
    expect(Object.keys(file).sort()).toEqual(Object.keys(forms).sort());
    for (const form of Object.values(forms)) {
      if (typeof form === "string") expect(Object.keys(SWAPS)).toContain(form);
    }
  }
  const { accepted, texts, bounds } = roleService;
  const codecs = new Set([...accepted, ...texts, ...bounds].map(({ codec }) => codec));
  expect([...codecs].sort()).toEqual(["authority", "send_answer", "send_request"]);
});
