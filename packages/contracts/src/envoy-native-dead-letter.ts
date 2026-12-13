import { z } from "zod";
import { isStreamId, JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import {
  AGENT_INPUT_REFUSAL_CASES,
  AGENT_INPUT_REFUSED,
  deadLetterSubject,
  isContextId,
  isNativeSessionId,
  isSubjectToken,
  parseSessionMailboxSubject,
  roleMailboxSubject,
  sessionMailboxSubject,
} from "./envoy-native-subjects";
import { isWellFormedText, readNativeJson, textBytes } from "./envoy-native-text";
import { SUBJECT_MAX_BYTES } from "./subject";

export const DEAD_LETTER_FORMS = ["session", "role", "inherited"] as const;

const text = z.string().min(1).refine(isWellFormedText);
const context = text.refine(isContextId);
const session = text.refine(isNativeSessionId);
const subject = text.refine(
  (value) => textBytes(value).length <= SUBJECT_MAX_BYTES && value.split(".").every(isSubjectToken)
);
const identity = z.strictObject({
  context: context.optional(),
  mailbox_subject: subject,
  mailbox_seq: z.number().int().min(1).max(JSON_SEQUENCE_MAX),
});
const reason = z
  .strictObject({
    kind: text,
    case: z.literal(AGENT_INPUT_REFUSAL_CASES).optional(),
  })
  .refine((value) =>
    value.kind === AGENT_INPUT_REFUSED ? value.case !== undefined : value.case === undefined
  );
const senderRouting = z.strictObject({ session_id: text, subject });
const common = {
  identity,
  mailbox_stream_id: text.refine(isStreamId),
  reason,
  sender_routing: senderRouting,
};
const schema = z
  .discriminatedUnion("form", [
    z.strictObject({
      form: z.literal(DEAD_LETTER_FORMS[0]),
      ...common,
      recipient: z.strictObject({ session_id: session, context }),
    }),
    z.strictObject({
      form: z.literal(DEAD_LETTER_FORMS[1]),
      ...common,
      recipient: z.strictObject({ project: text, role: text }),
    }),
    z.strictObject({
      form: z.literal(DEAD_LETTER_FORMS[2]),
      ...common,
      recipient: z.strictObject({ session_id: session, context }),
    }),
  ])
  .superRefine((value, ctx) => {
    if (value.form === "role") {
      if (
        value.identity.context !== undefined ||
        value.identity.mailbox_subject !==
          roleMailboxSubject(value.recipient.project, value.recipient.role)
      ) {
        ctx.addIssue({
          code: "custom",
          message: "role identity does not name its recipient's mailbox",
        });
      }
    } else {
      deadLetterSubject(value.recipient.session_id, value.recipient.context);
      if (value.identity.context !== value.recipient.context) {
        ctx.addIssue({ code: "custom", message: "identity does not name the refusing context" });
      }
      const mailbox = parseSessionMailboxSubject(value.identity.mailbox_subject);
      const ownMailbox = sessionMailboxSubject(value.recipient.session_id, value.recipient.context);
      if (
        value.form === "session"
          ? value.identity.mailbox_subject !== ownMailbox
          : mailbox === undefined || mailbox.sid === value.recipient.session_id
      ) {
        ctx.addIssue({
          code: "custom",
          message: "copy mailbox does not match the dead-letter form",
        });
      }
    }
  });

export type DeadLetter = z.infer<typeof schema>;

export function decodeDeadLetter(body: string): DeadLetter {
  return schema.parse(readNativeJson(body));
}

/** Rebuilds the wire object so an extra host field cannot retain the refused payload. */
export function encodeDeadLetter(value: DeadLetter): string {
  const wire = {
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
    mailbox_stream_id: value.mailbox_stream_id,
    reason: {
      kind: value.reason.kind,
      ...(value.reason.case === undefined ? {} : { case: value.reason.case }),
    },
    sender_routing: {
      session_id: value.sender_routing.session_id,
      subject: value.sender_routing.subject,
    },
  };
  schema.parse(wire);
  return JSON.stringify(wire).replace(/[\u2028\u2029]/g, (value) =>
    value === "\u2028" ? "\\u2028" : "\\u2029"
  );
}

/** The refusing context and source mailbox position make a repeated inherited report idempotent. */
export function deadLetterIdentity(value: DeadLetter): string {
  const decoded = decodeDeadLetter(encodeDeadLetter(value));
  return JSON.stringify(decoded.identity);
}
