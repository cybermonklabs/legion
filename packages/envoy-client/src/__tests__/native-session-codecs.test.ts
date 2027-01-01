import { expect, test } from "bun:test";
import {
  agentInputSubject,
  type HeartbeatMailRequest,
  type SessionMessageCopy,
  sessionLiveSubject,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import { headers } from "@nats-io/nats-core";
import agentInput from "../../../contracts/fixtures/envoy-native/agent-input.json";
import envelope from "../../../contracts/fixtures/envoy-native/envelope.json";
import heartbeat from "../../../contracts/fixtures/envoy-native/heartbeat.json";
import sessionList from "../../../contracts/fixtures/envoy-native/session-list.json";
import sessionMail from "../../../contracts/fixtures/envoy-native/session-mail.json";
import {
  formsIn,
  MUTANT,
  playSwaps,
  reader,
  type Swap,
  writer,
} from "../../test/native/codec-swaps";
import { envelopeText } from "../../test/native/envelope-text";
import { SESSION } from "../../test/native/hub-bench";
import { linked, SESSION_CALLS } from "../../test/native/mail-link-bench";
import { readSessionCopy } from "../native/read-session-copy";

type Rig = ReturnType<typeof linked>;
type Send = (rig: Rig, take: (answer: unknown) => void) => void;

const MAIL: HeartbeatMailRequest = {};
const COPY: SessionMessageCopy = {
  session: SESSION,
  seq: 1n,
  before: 0n,
  list_seq: 1n,
  log_id: "l1",
  log_seq: 1n,
  message_id: "a".repeat(64),
  kind: "message",
  first_at: 0,
  publication_digest: "b".repeat(64),
  publisher: "legion",
  mention_dedupe_keys: new Map(),
  origin_subject: agentInputSubject("acme", SESSION, "instruction"),
  origin_project: "ACME",
  body: envelopeText("a message"),
};

const asks =
  (verb: keyof typeof SESSION_CALLS): Send =>
  ({ link }, take) =>
    link.ask(SESSION_CALLS[verb], take, () => {});
const beats: Send = ({ link }, take) => link.beat(false, take, MAIL);

const textOf = (data?: Uint8Array) => new TextDecoder().decode(data);

const written = (send: Send) => () => {
  const rig = linked();
  send(rig, () => {});
  return textOf(rig.hub.published[0]?.data);
};

function answers(form: string, codec: string, send: Send, example = "", result: unknown = MUTANT) {
  const { request_id: id } = JSON.parse(example);
  return {
    form,
    codec,
    mutant: (body: Uint8Array) => ({ request_id: JSON.parse(textOf(body)).request_id, result }),
    path: async () => {
      const rig = linked();
      const taken: unknown[] = [];
      send(rig, (one) => taken.push(one));
      const { request_id } = JSON.parse(textOf(rig.hub.published[0]?.data));
      rig.reply(0, example.replace(id, request_id));
      await rig.clock.runUntil(20);
      return taken;
    },
    shows: [expect.objectContaining(result === MUTANT ? { result } : { mail: MUTANT })],
  } satisfies Swap;
}

async function hearsLive() {
  const { connection, context, clock, live } = linked();
  const [example] = sessionMail.live_copies;
  const made = headers();
  for (const [key = "", value = ""] of example?.headers ?? []) made.set(key, value);
  made.set("Nats-Stream", "ENVOY_MAILBOXES");
  made.set("Nats-Subject", sessionMailboxSubject(SESSION, context));
  connection.publish(sessionLiveSubject(SESSION, context), example?.body ?? "", { headers: made });
  await clock.runUntil(10);
  return live[0];
}

const reads = () => readSessionCopy(SESSION, COPY, []);

const SWAPS: readonly Swap[] = [
  writer("session-list list_requests", "encodeSessionListRequest", written(asks("list"))),
  writer("session-mail mail_requests", "encodeSessionMailRequest", written(asks("mail"))),
  writer("session-mail receipt_requests", "encodeSessionReceiptRequest", written(asks("receipt"))),
  writer("session-mail refuse_requests", "encodeSessionRefuseRequest", written(asks("refuse"))),
  writer("heartbeat requests", "encodeHeartbeatRequest", written(beats)),
  answers(
    "session-list list_answers",
    "decodeSessionListAnswer",
    asks("list"),
    sessionList.list_answers[0]?.body
  ),
  answers(
    "session-mail mail_answers",
    "decodeSessionMailAnswer",
    asks("mail"),
    sessionMail.mail_answers[0]?.body
  ),
  answers(
    "session-mail receipt_answers",
    "decodeSessionReceiptAnswer",
    asks("receipt"),
    sessionMail.receipt_answers[0]?.body
  ),
  answers(
    "session-mail refuse_answers",
    "decodeSessionRefuseAnswer",
    asks("refuse"),
    sessionMail.refuse_answers[0]?.body
  ),
  answers("heartbeat answers", "decodeHeartbeatAnswer", beats, heartbeat.answers.valid[0]?.value, {
    presence: "stands",
    mail: MUTANT,
  }),
  reader("session-mail live_copies", "decodeSessionLiveCopy", MUTANT, hearsLive, {
    kind: "live",
    own: true,
    live: MUTANT,
  }),
  reader("envelope formats", "decodeEnvelope", MUTANT, reads, {
    kind: "message",
    mail: COPY,
    envelope: MUTANT,
  }),
  reader(
    "agent-input origin",
    "readNativeOrigin",
    { refused: { reason: "agent_input_refused", case: MUTANT } },
    reads,
    { kind: "refused", reason: { kind: "agent_input_refused", case: MUTANT } }
  ),
];

const OF_OTHERS = new Set([
  "heartbeat subject",
  "heartbeat read_service",
  "envelope sender_base",
  "envelope senders",
  "envelope refused_ids",
  "agent-input build",
  "agent-input parse",
]);

test("each form that a session writes or reads in its own mail has a mutant below", () => {
  const files = { "session-list": sessionList, "session-mail": sessionMail };
  const ours = formsIn({ ...files, heartbeat, envelope, "agent-input": agentInput });
  expect(new Set(SWAPS.map(({ form }) => form))).toEqual(
    new Set(ours.filter((form) => !OF_OTHERS.has(form)))
  );
});

playSwaps(SWAPS);
