import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { ROLE_SERVICE_REQUEST_MAX_BYTES, type RoleDeliveryMode } from "./envoy-native-role-service";
import {
  agentSend,
  agentSendOutcome,
  roleSend,
  roleSendOutcome,
  type SESSION_SEND_LINES,
  type SessionSend,
  type SessionSender,
  type SessionSendNames,
  type SessionSendOutcome,
  SessionSendRefused,
  type SessionSendReply,
  type SessionSendText,
  sessionSendFits,
  sessionSendLine,
  sessionSendPauseMs,
  teamSend,
} from "./envoy-native-session-send";
import { textBytes } from "./envoy-native-text";

interface SendRow<To> {
  name: string;
  sender: string;
  to: To;
  said: SessionSendText;
  names: SessionSendNames;
  want?: { publication_id: string; subject: string; headers: [string, string][]; body: unknown };
  refused?: string;
}
interface ReplyRow {
  name: string;
  publication_id?: string;
  reply: SessionSendReply;
  want: Omit<SessionSendOutcome, "sequence"> & { sequence?: number };
}

const vectors = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/envoy-native/session-send.json"), "utf8")
) as {
  senders: Record<string, SessionSender>;
  agent: SendRow<{ session: string; project?: string }>[];
  role: SendRow<{ project: string; role: string; delivery_mode?: RoleDeliveryMode }>[];
  team: SendRow<{ topic: string }>[];
  sizes: { kind: "agent" | "role"; unit: string; most: number; bytes: number }[];
  agent_replies: ReplyRow[];
  role_replies: ReplyRow[];
  pauses: { tries: number; after_ms: number; pause_ms: number }[];
  fits: { kept: number; kept_bytes: number; bytes: number; fits: boolean }[];
  lines: { state: keyof typeof SESSION_SEND_LINES; id: string; line: string }[];
};

function senderOf(name: string): SessionSender {
  const sender = vectors.senders[name];
  if (sender === undefined) throw new Error(`no sender ${name}`);
  return sender;
}

function refusalOf(send: () => SessionSend): string {
  try {
    send();
  } catch (error) {
    if (error instanceof SessionSendRefused) return error.reason;
    throw error;
  }
  return "";
}

describe("a message to an agent", () => {
  test.each(vectors.agent)("$name", ({ sender, to, said, names, want, refused }) => {
    const send = () => agentSend(senderOf(sender), to, said, names);
    if (want === undefined) expect(refusalOf(send)).toBe(refused ?? "");
    else expect(send()).toEqual({ id: names.id, ...want } as SessionSend);
  });
});

describe("a message to a team", () => {
  test.each(vectors.team)("$name", ({ sender, to, said, names, want, refused }) => {
    const send = () => teamSend(senderOf(sender), to.topic, said, names);
    if (want === undefined) expect(refusalOf(send)).toBe(refused ?? "");
    else expect(send()).toEqual({ id: names.id, ...want } as SessionSend);
  });
});

describe("a message to a role", () => {
  test.each(vectors.role)("$name", ({ sender, to, said, names, want, refused }) => {
    const send = () => roleSend(senderOf(sender), to, said, names);
    if (want === undefined) {
      expect(refusalOf(send)).toBe(refused ?? "");
      return;
    }
    const { body, ...sent } = send();
    expect({ ...sent, body: JSON.parse(body) }).toEqual({ id: names.id, ...want } as never);
  });
});

describe("the largest message", () => {
  const sender = senderOf("of one project, with an id alone");
  const names = { id: "0123456789abcdef0123456789abcdef", at: 1767322800000 };
  const session = vectors.agent[0]?.to.session ?? "";
  const send = (kind: "agent" | "role", text: string) =>
    kind === "agent"
      ? agentSend(sender, { session }, { text }, names)
      : roleSend(sender, { project: "INFRA", role: "reviewer" }, { text }, names);

  test.each(vectors.sizes)(
    "$most times $unit to a kind of $kind",
    ({ kind, unit, most, bytes }) => {
      const { body } = send(kind, unit.repeat(most));
      expect(textBytes(kind === "agent" ? JSON.stringify(body) : body).length).toBe(bytes);
      expect(bytes).toBeLessThanOrEqual(
        kind === "agent" ? 1_000_000 : ROLE_SERVICE_REQUEST_MAX_BYTES
      );
      expect(refusalOf(() => send(kind, unit.repeat(most + 1)))).toBe("too_large");
    }
  );
});

test.each(["text", "in_reply_to", "supersedes"] as const)(
  "a %s with half a character has no form",
  (field) => {
    const said = { text: "hello", [field]: "half \ud83d" };
    const names = { id: "0123456789abcdef0123456789abcdef", at: 1 };
    const sender = senderOf("of one project");
    expect(refusalOf(() => agentSend(sender, { session: "ses_b" }, said, names))).toBe("message");
  }
);

test("a title with half a character stays out of the message", () => {
  const sender = { ...senderOf("of one project"), title: "half \ud83d" };
  const names = { id: "0123456789abcdef0123456789abcdef", at: 1 };
  const { body } = agentSend(sender, { session: "ses_b" }, { text: "hello" }, names);
  expect(JSON.parse(body).sender).toEqual({
    session_id: sender.session,
    machine: "devbox-1",
    cwd: "/work/legion",
    roles: ["legion-infra-infra-1-implementer"],
  });
});

const wanted = ({ sequence, ...want }: ReplyRow["want"]) =>
  (sequence === undefined ? want : { ...want, sequence: BigInt(sequence) }) as SessionSendOutcome;

describe("what became of a try", () => {
  test.each(vectors.agent_replies)("to an agent: $name", ({ reply, want }) => {
    expect(agentSendOutcome(reply)).toEqual(wanted(want));
  });
  test.each(vectors.role_replies)("to a role: $name", ({ publication_id, reply, want }) => {
    expect(roleSendOutcome(publication_id ?? "", reply)).toEqual(wanted(want));
  });
});

test.each(vectors.pauses)("after $tries tries and $after_ms ms asked for", (row) => {
  expect(sessionSendPauseMs(row.tries, row.after_ms)).toBe(row.pause_ms);
});

test.each(vectors.fits)("$kept messages of $kept_bytes bytes and one of $bytes more", (row) => {
  expect(sessionSendFits(row.kept, row.kept_bytes, row.bytes)).toBe(row.fits);
});

test.each(vectors.lines)("the line of a message that is $state", ({ state, id, line }) => {
  expect(sessionSendLine(state, id)).toBe(line);
});
