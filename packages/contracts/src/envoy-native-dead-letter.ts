import { utf8Bytes } from "./dispatch-text-rules";
import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { encodeRecord, RecordReader } from "./envoy-native-record-reader";
import {
  AGENT_INPUT_REFUSAL_CASES,
  AGENT_INPUT_REFUSED,
  type AgentInputRefusalCase,
  deadLetterSubject,
  ENVOY_ROLE_MAILBOX_PREFIX,
  isContextId,
  isSubjectToken,
  parseSessionMailboxSubject,
  roleDeadLetterSubject,
} from "./envoy-native-subjects";
import { SUBJECT_MAX_BYTES } from "./subject";

export const DEAD_LETTER_FORMS = ["session", "role", "inherited"] as const;

interface DeadLetterFields {
  identity: { context?: string; mailbox_subject: string; mailbox_seq: number };
  mailbox_stream_id: string;
  reason: { kind: string; case?: AgentInputRefusalCase };
  sender_routing: { session_id: string; subject: string };
}

/** The role lease's holder and epoch pair whose refusal a role-form record records, under the
 *  names a role frame's request gives them (`RoleFrameRequest`). No other form carries it. */
interface DeadLetterHolder {
  holder: string;
  holder_generation: number;
  holder_epoch: number;
}

export type DeadLetter =
  | (DeadLetterFields & {
      form: "session" | "inherited";
      recipient: { session_id: string; context: string };
    })
  | (DeadLetterFields &
      DeadLetterHolder & { form: "role"; recipient: { project: string; role: string } });

const DEAD_LETTER = "dead letter";
const DEAD_LETTER_KEYS = [
  "form",
  "identity",
  "recipient",
  "mailbox_stream_id",
  "reason",
  "sender_routing",
] as const;
const HOLDER_KEYS = ["holder", "holder_generation", "holder_epoch"] as const;

function isNonEmpty(value: string): boolean {
  return value !== "";
}

/** Whether `value` is a subject a copy came from or a sender is told on: tokens of
 *  `isSubjectToken`, of at most SUBJECT_MAX_BYTES. */
function isOriginSubject(value: string): boolean {
  return utf8Bytes(value) <= SUBJECT_MAX_BYTES && value.split(".").every(isSubjectToken);
}

/** Decodes a dead letter from its bytes or its text, refusing an incomplete routing or copy
 *  identity before a position may advance. */
export function decodeDeadLetter(body: string | Uint8Array): DeadLetter {
  const reader = RecordReader.parse(DEAD_LETTER, body).keys(DEAD_LETTER_KEYS, HOLDER_KEYS);
  const form = reader.oneOf("form", DEAD_LETTER_FORMS);
  reader.keys(form === "role" ? [...DEAD_LETTER_KEYS, ...HOLDER_KEYS] : DEAD_LETTER_KEYS);
  const identityReader = reader.object("identity");
  if (form === "role") identityReader.keys(["mailbox_subject", "mailbox_seq"]);
  else identityReader.keys(["context", "mailbox_subject", "mailbox_seq"]);
  const identity = {
    ...(form === "role"
      ? {}
      : { context: identityReader.matching("context", isContextId, "a context id") }),
    mailbox_subject: identityReader.matching(
      "mailbox_subject",
      isOriginSubject,
      "a mailbox subject"
    ),
    mailbox_seq: identityReader.integer("mailbox_seq", JSON_SEQUENCE_MAX, 1),
  };
  const recipientReader = reader.object("recipient");
  const reasonReader = reader.object("reason").keys(["kind"], ["case"]);
  const reason = {
    kind: reasonReader.matching("kind", isNonEmpty, "a refusal reason"),
    ...(reasonReader.has("case")
      ? { case: reasonReader.oneOf("case", AGENT_INPUT_REFUSAL_CASES) }
      : {}),
  };
  if ((reason.kind === AGENT_INPUT_REFUSED) !== (reason.case !== undefined)) {
    reader.fail("agent_input_refused requires its case, and other reasons carry none");
  }
  const routingReader = reader.object("sender_routing").keys(["session_id", "subject"]);
  const fields = {
    identity,
    mailbox_stream_id: reader.streamIdentity("mailbox_stream_id"),
    reason,
    sender_routing: {
      session_id: routingReader.matching("session_id", isNonEmpty, "a sender session id"),
      subject: routingReader.matching("subject", isOriginSubject, "a sender routing subject"),
    },
  };
  if (form === "role") {
    recipientReader.keys(["project", "role"]);
    const recipient = {
      project: recipientReader.string("project"),
      role: recipientReader.string("role"),
    };
    try {
      roleDeadLetterSubject(recipient.project, recipient.role);
    } catch {
      reader.fail("recipient names no role's dead-letter subject");
    }
    // roleDeadLetterSubject holds the recipient to the role mailbox's grammar, and its prefix is as
    // long as ENVOY_ROLE_MAILBOX_PREFIX, so the recipient's mailbox subject needs no rule of its own.
    if (
      identity.mailbox_subject !==
      `${ENVOY_ROLE_MAILBOX_PREFIX}${recipient.project}.${recipient.role}`
    ) {
      reader.fail("role identity does not name its recipient's mailbox");
    }
    return {
      form,
      ...fields,
      recipient,
      holder: reader.session("holder"),
      holder_generation: reader.integer("holder_generation"),
      holder_epoch: reader.integer("holder_epoch"),
    };
  }
  recipientReader.keys(["session_id", "context"]);
  const recipient = {
    session_id: recipientReader.session("session_id"),
    context: recipientReader.matching("context", isContextId, "a context id"),
  };
  try {
    deadLetterSubject(recipient.session_id, recipient.context);
  } catch (error) {
    reader.fail((error as Error).message);
  }
  if (identity.context !== recipient.context) {
    reader.fail("identity does not name the refusing context");
  }
  const mailbox = parseSessionMailboxSubject(identity.mailbox_subject);
  if (
    mailbox === undefined ||
    (form === "session"
      ? mailbox.sid !== recipient.session_id
      : mailbox.sid === recipient.session_id)
  ) {
    reader.fail("copy mailbox does not match the dead-letter form");
  }
  return { form, ...fields, recipient };
}

/** Rebuilds the wire object so an extra host field cannot retain the refused payload, and refuses
 *  what decodeDeadLetter refuses. */
export function encodeDeadLetter(value: DeadLetter): string {
  const text = encodeRecord({
    form: value.form,
    identity: {
      ...(value.identity.context === undefined ? {} : { context: value.identity.context }),
      mailbox_subject: value.identity.mailbox_subject,
      mailbox_seq: value.identity.mailbox_seq,
    },
    recipient:
      value.form === "role"
        ? { project: value.recipient.project, role: value.recipient.role }
        : { session_id: value.recipient.session_id, context: value.recipient.context },
    ...(value.form === "role"
      ? {
          holder: value.holder,
          holder_generation: value.holder_generation,
          holder_epoch: value.holder_epoch,
        }
      : {}),
    mailbox_stream_id: value.mailbox_stream_id,
    reason: {
      kind: value.reason.kind,
      ...(value.reason.case === undefined ? {} : { case: value.reason.case }),
    },
    sender_routing: {
      session_id: value.sender_routing.session_id,
      subject: value.sender_routing.subject,
    },
  });
  decodeDeadLetter(text);
  return text;
}

/**
 * The copy a record refused, so a repeated report names the same record. A session or inherited
 * form's is the refusing context with the copy's mailbox subject and sequence, so copies from two
 * predecessors' mailboxes at one sequence are two. A role form's is the mailbox stream identity
 * with the mailbox subject and sequence, and no part of the holder pair: a record a replica stores
 * after a holder change names the first writer's copy, and a reused subject and sequence under
 * another stream identity is another copy.
 */
export function deadLetterIdentity(value: DeadLetter): string {
  const decoded = decodeDeadLetter(encodeDeadLetter(value));
  return JSON.stringify(
    decoded.form === "role"
      ? {
          mailbox_stream_id: decoded.mailbox_stream_id,
          mailbox_subject: decoded.identity.mailbox_subject,
          mailbox_seq: decoded.identity.mailbox_seq,
        }
      : decoded.identity
  );
}
