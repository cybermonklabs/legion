import { expect, test } from "bun:test";
import {
  agentInputSubject,
  decodeSessionMailAnswer,
  encodeSessionMailAnswer,
  type SessionMessageCopy,
} from "@legion/contracts/envoy-native";
import { envelopeText } from "../../test/native/envelope-text";
import { playSharedEnvelopes } from "../../test/native/shared-envelopes";
import { readSessionCopy } from "../native/read-session-copy";
import { taskSubagentAddress } from "../task-subagent-address";

const session = "01a267a6-17fb-7979-a5bc-036fb89fb69a";
const other = "01a2679b-d3f9-7552-956c-c99340dccb93";
const child = taskSubagentAddress(session, "child");
function copy(
  origin_subject = `notifications.agent.ACME.${session}`,
  payload?: unknown
): SessionMessageCopy {
  return {
    session,
    seq: 1n,
    before: 0n,
    list_seq: 1n,
    log_id: "l1",
    log_seq: 1n,
    message_id: "a".repeat(64),
    kind: "message",
    first_at: 0,
    publication_digest: "b".repeat(64),
    publisher: "publisher",
    mention_dedupe_keys: new Map(),
    origin_subject,
    origin_project: "ACME",
    body:
      payload === undefined
        ? envelopeText("mail")
        : JSON.stringify({ ...JSON.parse(envelopeText("mail")), payload: JSON.stringify(payload) }),
  };
}

const issueCopy = (body: string): SessionMessageCopy => ({
  ...copy("notifications.dispatch.acme.issue.ACME-1"),
  body,
});

playSharedEnvelopes(
  (body) => {
    const read = readSessionCopy(session, issueCopy(body), []);
    if (read.kind === "message") return { known: read.envelope };
    if (read.reason.kind === "newer_format") return { newer: read.reason.format };
    expect(read).toMatchObject({ kind: "unreadable", reason: { kind: "unreadable" } });
    return "unreadable";
  },
  {
    encode: (body) =>
      encodeSessionMailAnswer({
        request_id: "0".repeat(32),
        result: {
          mailbox_id: "m1",
          log_id: "l1",
          through: new Map([[session, { seq: 1n, log_id: "l1", log_seq: 1n }]]),
          copies: [{ ...issueCopy(body), first_at: 1, handled_elsewhere: "no" }],
          gaps: [],
          given_again: [],
          more: false,
        },
      }),
    decode: decodeSessionMailAnswer,
  }
);

test("NF1: a readable envelope reaches the host", () => {
  const mail = copy();
  const read = readSessionCopy(session, mail, []);
  expect(read.kind).toBe("message");
  if (read.kind === "message") expect(read.envelope.payload_summary).toBe("mail");
});

test("NF1: a malformed envelope produces an unreadable notice", () => {
  const mail = { ...copy(), body: "{" };
  expect(readSessionCopy(session, mail, [])).toEqual({
    kind: "unreadable",
    messageId: mail.message_id,
    reason: { kind: "unreadable" },
  });
});

test("NF1: a newer envelope produces a notice with its format number", () => {
  const mail = { ...copy(), body: JSON.stringify({ format: 999 }) };
  expect(readSessionCopy(session, mail, [])).toEqual({
    kind: "unreadable",
    messageId: mail.message_id,
    reason: { kind: "newer_format", format: 999 },
  });
});

test("LV9: an unknown copy kind is a newer-format notice without a number", () => {
  const mail = copy();
  expect(readSessionCopy(session, { ...mail, kind: "newer_format", word: "future" }, [])).toEqual({
    kind: "unreadable",
    messageId: mail.message_id,
    reason: { kind: "newer_format" },
  });
});

test("NF1: a named unreadable copy remains one notice rather than spoiling a page", () => {
  const mail = copy();
  expect(readSessionCopy(session, { ...mail, kind: "unreadable", fault: "bad field" }, [])).toEqual(
    { kind: "unreadable", messageId: mail.message_id, reason: { kind: "unreadable" } }
  );
});

test("NF3: this session's daemon instruction reaches its host", () => {
  const own = copy(agentInputSubject("acme", session, "instruction"));
  expect(readSessionCopy(session, own, []).kind).toBe("message");
});

test.each([
  ["other session", agentInputSubject("acme", other, "instruction"), "other_session"],
  ["other project", agentInputSubject("other", session, "instruction"), "project_mismatch"],
  ["malformed subject", `notifications.legion.acme.input.v1.${session}`, "malformed"],
  [
    "newer version",
    `notifications.legion.acme.input.v2.${session}.instruction`,
    "unsupported_version_or_kind",
  ],
  [
    "newer kind",
    `notifications.legion.acme.input.v1.${session}.future`,
    "unsupported_version_or_kind",
  ],
] as const)(
  "NF3: an instruction for %s is refused without a host message",
  (_name, subject, refusal) => {
    expect(readSessionCopy(session, copy(subject), [])).toEqual({
      kind: "refused",
      reason: { kind: "agent_input_refused", case: refusal },
    });
  }
);

test("NF5: too_large is an ordinary message with fan-out's text", () => {
  const mail = copy();
  const result = readSessionCopy(session, { ...mail, kind: "too_large" }, []);
  expect(result.kind).toBe("message");
  if (result.kind === "message") expect(result.envelope.payload_summary).toBe("mail");
});

test("NF6: own direct subjects alone enforce the presence's delivery capabilities", () => {
  for (const subject of [
    `notifications.agent.${session}`,
    `notifications.agent.ACME.${session}`,
    `notifications.dispatch.agent.ACME.${session}`,
    `notifications.agent.${child}`,
    `notifications.agent.ACME.${child}`,
  ]) {
    expect(
      readSessionCopy(session, copy(subject, { delivery: { mode: "btw" } }), ["steer"])
    ).toEqual({ kind: "refused", reason: { kind: "host_refused" } });
    expect(readSessionCopy(session, copy(subject, { delivery: 3 }), ["steer"])).toEqual({
      kind: "refused",
      reason: { kind: "host_refused" },
    });
    expect(readSessionCopy(session, copy(subject), ["steer"]).kind).toBe("message");
    expect(
      readSessionCopy(session, copy(subject, { delivery: { mode: "steer" } }), ["steer"]).kind
    ).toBe("message");
  }
});

test("NF6: an event's delivery field and another session's subject are not mode requests", () => {
  for (const subject of [
    "notifications.github.owner.repo.event",
    `notifications.agent.${other}`,
    `notifications.agent.${taskSubagentAddress(other, "child")}`,
    `notifications.dispatch.agent.ACME.${session}.extra`,
  ])
    expect(readSessionCopy(session, copy(subject, { delivery: 3 }), []).kind).toBe("message");
});

test("NF6: the direct address without a project enforces them too", () => {
  for (const address of [session, child]) {
    const mail = copy(`notifications.agent._.${address}`, { delivery: 3 });
    expect(readSessionCopy(session, { ...mail, origin_project: "" }, ["steer"])).toEqual({
      kind: "refused",
      reason: { kind: "host_refused" },
    });
  }
});

test("NF1: the host hears the exact number of a newer format, however high", () => {
  for (const format of [2 ** 53 - 1, 2 ** 53, 1e30])
    expect(
      readSessionCopy(session, { ...copy(), body: JSON.stringify({ format }) }, [])
    ).toMatchObject({ kind: "unreadable", reason: { kind: "newer_format", format } });
});
