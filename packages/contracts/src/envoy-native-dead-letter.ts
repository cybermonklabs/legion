import { isOriginSubject, JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { encodeRecord, RecordReader } from "./envoy-native-record-reader";
import { word } from "./envoy-native-session-call";
import {
  AGENT_INPUT_REFUSED,
  deadLetterSubject,
  ENVOY_ROLE_MAILBOX_PREFIX,
  isContextId,
  parseSessionMailboxSubject,
  roleDeadLetterSubject,
} from "./envoy-native-subjects";

export const DEAD_LETTER_FORMS = ["session", "role", "inherited"] as const;

interface DeadLetterFields {
  identity: { context?: string; mailbox_subject: string; mailbox_seq: number };
  mailbox_stream_id: string;
  reason: { kind: string; case?: string };
  /** Absent where no session has sent the message. */
  sender_routing?: { session_id: string; subject: string };
}

interface DeadLetterHolder {
  holder: string;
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
const DEAD_LETTER_KEYS = ["form", "identity", "recipient", "mailbox_stream_id", "reason"] as const;
const HOLDER_KEYS = ["holder", "holder_epoch"] as const;
const SENDER_KEYS = ["sender_routing"] as const;

function isNonEmpty(value: string): boolean {
  return value !== "";
}

/**
 * Reads the reason for which a recipient refuses a message for good. `kind`, and `case` beside
 * `AGENT_INPUT_REFUSED`, can each be a word of a later release.
 */
export function readDeadLetterReason(reader: RecordReader): DeadLetterFields["reason"] {
  reader.keys(["kind"], ["case"]);
  const reason = {
    kind: word(reader, "kind"),
    ...(reader.has("case") ? { case: word(reader, "case") } : {}),
  };
  if ((reason.kind === AGENT_INPUT_REFUSED) !== (reason.case !== undefined)) {
    reader.fail("agent_input_refused requires its case, and other reasons carry none");
  }
  return reason;
}

export function decodeDeadLetter(body: string | Uint8Array): DeadLetter {
  const reader = RecordReader.parse(DEAD_LETTER, body).keys(DEAD_LETTER_KEYS, [
    ...HOLDER_KEYS,
    ...SENDER_KEYS,
  ]);
  const form = reader.oneOf("form", DEAD_LETTER_FORMS);
  reader.keys(
    form === "role" ? [...DEAD_LETTER_KEYS, ...HOLDER_KEYS] : DEAD_LETTER_KEYS,
    SENDER_KEYS
  );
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
  const reason = readDeadLetterReason(reader.object("reason"));
  const fields = {
    identity,
    mailbox_stream_id: reader.streamIdentity("mailbox_stream_id"),
    reason,
    ...(reader.has("sender_routing")
      ? { sender_routing: readSenderRouting(reader.object("sender_routing")) }
      : {}),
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

function readSenderRouting(reader: RecordReader): NonNullable<DeadLetterFields["sender_routing"]> {
  reader.keys(["session_id", "subject"]);
  return {
    session_id: reader.matching("session_id", isNonEmpty, "a sender session id"),
    subject: reader.matching("subject", isOriginSubject, "a sender routing subject"),
  };
}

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
          holder_epoch: value.holder_epoch,
        }
      : {}),
    mailbox_stream_id: value.mailbox_stream_id,
    reason: {
      kind: value.reason.kind,
      ...(value.reason.case === undefined ? {} : { case: value.reason.case }),
    },
    ...(value.sender_routing === undefined
      ? {}
      : {
          sender_routing: {
            session_id: value.sender_routing.session_id,
            subject: value.sender_routing.subject,
          },
        }),
  });
  decodeDeadLetter(text);
  return text;
}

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
