import { expect, test } from "bun:test";
import { newDpopKey } from "@legion/cipher-client/dpop";
import type { CanonicalScope } from "@legion/contracts/envoy-native";
import envelope from "../../../contracts/fixtures/envoy-native/envelope.json";
import heartbeat from "../../../contracts/fixtures/envoy-native/heartbeat.json";
import roleCalls from "../../../contracts/fixtures/envoy-native/role-calls.json";
import leaseRead from "../../../contracts/fixtures/envoy-native/role-lease-read.json";
import rolePush from "../../../contracts/fixtures/envoy-native/role-push.json";
import roleService from "../../../contracts/fixtures/envoy-native/role-service.json";
import {
  formsIn,
  MUTANT,
  playSwaps,
  REAL,
  reader,
  type Swap,
  writer,
} from "../../test/native/codec-swaps";
import { REVIEWER, rightsTo, SESSION } from "../../test/native/hub-bench";
import { MemoryHub } from "../../test/native/memory-nats";
import { HUB_PRESENCE } from "../../test/native/role-link-cases";
import { Timeline } from "../../test/native/role-mail-runs/timeline";
import { brokerSignIn } from "../native/broker-sign-in";
import { MailLink } from "../native/mail-link";
import { readRoleCopy } from "../native/read-copy";
import type { RoleRequest } from "../native/role";
import type { NatsToken } from "../nats-credential";

const RIGHTS = rightsTo("ACME");
const CONTEXT = REAL.tokenAnswerContextId(RIGHTS, SESSION);
const HOLD = { ...REVIEWER, holder_epoch: 7n };
const key = await newDpopKey();

const REQUESTS = {
  claim: { ...REVIEWER, client_instance_id: "p1", mode: "soft" },
  read: REVIEWER,
  catchup: { ...HOLD, after: 0n },
  receipt: { ...HOLD, copy: "1".repeat(64), seq: 1n },
  refuse: { ...HOLD, copy: "1".repeat(64), seq: 1n, reason: { kind: "host_refused" } },
  release: { ...HOLD, mode: "release" },
} as const;

type Verb = keyof typeof REQUESTS;

function linked() {
  const clock = new Timeline(1_800_000_000_000, 20);
  const hub = new MemoryHub(clock);
  const pushes: unknown[] = [];
  const link = new MailLink({
    connection: hub.connect(),
    rights: RIGHTS,
    session: SESSION,
    process: "p1",
    presence: () => ({ presence: HUB_PRESENCE }),
    written: () => {},
    up: () => {},
    down: () => {},
    push: (role, epoch) => pushes.push([role, epoch]),
    warn: () => {},
  });
  const said = async (subject: string | undefined, body: string) => {
    if (subject === undefined) throw new Error("the library asked for no answer");
    hub.deliver(subject, new TextEncoder().encode(body));
    await clock.runUntil(clock.now() + 100);
  };
  return { hub, link, pushes, said };
}

const requestOf = (verb: Verb) => ({ verb, request: REQUESTS[verb] }) as unknown as RoleRequest;

function writes(verb: Verb) {
  return () => {
    const { hub, link } = linked();
    link.send(requestOf(verb), () => {});
    return new TextDecoder().decode(hub.published[0]?.data);
  };
}

function takes(verb: Verb, answer: string) {
  return async () => {
    const { hub, link, said } = linked();
    const taken: unknown[] = [];
    link.send(requestOf(verb), (one) => taken.push(one));
    await said(hub.published[0]?.reply, answer);
    return taken[0];
  };
}

async function signsIn(): Promise<CanonicalScope | undefined> {
  const token: NatsToken = {
    token: {
      accessToken: "token",
      tokenType: "DPoP",
      expiresAt: new Date(Date.now() + 3_600_000),
      credentialId: "test",
      credentialExpiresAt: null,
      scope: "read",
      approveRequest: null,
      path: "",
      pathPlace: null,
      pathProblem: "",
      listDiffers: "",
      sends: "",
      authority: RIGHTS,
    },
    key,
    session: SESSION,
  };
  const clock = new Timeline(1_800_000_000_000, 20);
  const { rights } = await brokerSignIn({
    env: {},
    session: SESSION,
    tokens: { trade: async () => token, held: () => token, drop: () => {} },
    servers: { urls: ["nats://unused"], setting: "ENVOY_NATIVE_NATS_URL" },
    connectionName: "host",
    warn: () => {},
    clock,
    dial: async () => new MemoryHub(clock).connect(),
  })();
  return rights;
}

const NO_LEASE = '{"protocol":1,"result":"no_lease"}';
const DONE = '{"protocol":1,"result":"done"}';
const MARK = { result: MUTANT };

const SWAPS: readonly Swap[] = [
  writer("role-calls claim_requests", "encodeRoleClaimRequest", writes("claim")),
  writer("role-lease-read requests", "encodeRoleLeaseReadRequest", writes("read")),
  writer("role-calls catchup_requests", "encodeRoleCatchupRequest", writes("catchup")),
  writer("role-calls receipt_requests", "encodeRoleReceiptRequest", writes("receipt")),
  writer("role-calls refuse_requests", "encodeRoleRefuseRequest", writes("refuse")),
  writer("role-calls release_requests", "encodeRoleReleaseRequest", writes("release")),
  reader(
    "role-calls claim_answers",
    "decodeRoleClaimAnswer",
    MARK,
    takes("claim", '{"protocol":1,"result":"held","holder_epoch":7}')
  ),
  reader("role-lease-read reads", "decodeRoleLeaseRead", MARK, takes("read", NO_LEASE)),
  reader(
    "role-calls catchup_answers",
    "decodeRoleCatchupAnswer",
    MARK,
    takes("catchup", '{"protocol":1,"result":"superseded"}')
  ),
  ...(["receipt", "refuse", "release"] as const).map((verb) =>
    reader("role-calls end_answers", "decodeRoleEndAnswer", MARK, takes(verb, DONE))
  ),
  reader(
    "role-push pushes",
    "decodeRolePush",
    { role: MUTANT, holder_epoch: 9 },
    async () => {
      const { pushes, said } = linked();
      await said(
        REAL.sessionLiveSubject(SESSION, CONTEXT),
        REAL.encodeRolePush({ role: "reviewer", holder_epoch: 7 })
      );
      return pushes[0];
    },
    [MUTANT, 9n]
  ),
  writer("role-service authority", "encodeRoleRequestAuthority", () => {
    const { hub, link } = linked();
    link.send(requestOf("claim"), () => {});
    return hub.published[0]?.headers?.get(REAL.ROLE_AUTHORITY_HEADER);
  }),
  reader(
    "role-service authority",
    "decodeRoleRequestAuthority",
    { scope: rightsTo("MUTANT") },
    signsIn,
    rightsTo("MUTANT")
  ),
  writer("heartbeat requests", "encodeHeartbeatRequest", () => {
    const { hub, link } = linked();
    link.beat(false, () => {});
    return new TextDecoder().decode(hub.published[0]?.data);
  }),
  {
    form: "heartbeat answers",
    codec: "decodeHeartbeatAnswer",
    mutant: (body: Uint8Array) => ({
      ...REAL.decodeHeartbeatAnswer(body),
      result: { presence: MUTANT },
    }),
    path: async () => {
      const { hub, link, said } = linked();
      const taken: unknown[] = [];
      link.beat(false, (one) => taken.push(one));
      const { request_id } = JSON.parse(new TextDecoder().decode(hub.published[0]?.data));
      await said(
        `${REAL.sessionServiceReplyPrefix(SESSION, CONTEXT)}.${request_id}`,
        REAL.encodeHeartbeatAnswer({ request_id, result: { presence: "stands" } })
      );
      return taken[0];
    },
    shows: { result: MUTANT },
  },
  reader(
    "envelope formats",
    "decodeEnvelope",
    { payload_summary: MUTANT },
    () =>
      readRoleCopy(REVIEWER, {
        copy: "1".repeat(64),
        seq: 1n,
        first_at: 0,
        repeat: false,
        publication_digest: "1".repeat(64),
        origin_subject: "envoy.roles.v1.send.dispatch.dispatch",
        origin_project: "ACME",
        body: envelope.formats[0]?.body ?? "",
      }),
    { known: { payload_summary: MUTANT } }
  ),
];

const OF_OTHERS = new Set([
  "role-calls holders_requests",
  "role-calls holders_answers",
  "role-calls page_fits",
  "role-push refusals",
  "role-push session_frames",
  "heartbeat subject",
  "heartbeat read_service",
  "envelope sender_base",
  "envelope senders",
  "envelope refused_ids",
]);

test("each form that a session writes or reads in role mail has a mutant below", () => {
  const files = { "role-calls": roleCalls, "role-lease-read": leaseRead, "role-push": rolePush };
  const ours = formsIn({ ...files, heartbeat, envelope }).filter((form) => !OF_OTHERS.has(form));
  expect(roleService.accepted.some(({ codec }) => codec === "authority")).toBe(true);
  expect(new Set(SWAPS.map(({ form }) => form))).toEqual(
    new Set([...ours, "role-service authority"])
  );
});

playSwaps(SWAPS);
