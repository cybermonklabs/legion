import {
  agentSubject,
  decodeEnvelope,
  type Envelope,
  legacyAgentSubject,
  NO_PROJECT,
  perSessionForm,
  UnsupportedEnvelopeFormatError,
} from "@legion/contracts";
import {
  type CiReference,
  decodeCiReference,
  readNativeOrigin,
  type SessionMailCopy,
  type SessionRefuseReason,
} from "@legion/contracts/envoy-native";
import { taskSubagentOwner } from "../task-subagent-address";
import { showsDelivery } from "./read-copy";
import type { SessionItem } from "./session-state";

interface ReadMessage {
  readonly kind: "message";
  readonly mail: SessionMailCopy;
  readonly envelope: Envelope;
  /** @internal The message is only the reference of a CI event. */
  readonly reference?: CiReference;
}

type Unreadable = Extract<SessionItem, { readonly kind: "unreadable" }>;

export type SessionCopyReading =
  | ReadMessage
  | Unreadable
  | { readonly kind: "refused"; readonly reason: SessionRefuseReason };

function isDirect(subject: string, project: string, session: string): boolean {
  const address = subject.slice(subject.lastIndexOf(".") + 1);
  const perSession = perSessionForm(subject);
  return (
    (perSession?.kind === "dispatch" && perSession.session === session) ||
    ((address === session || taskSubagentOwner(address) === session) &&
      (subject === legacyAgentSubject(address) ||
        subject === agentSubject(project === "" ? NO_PROJECT : project, address)))
  );
}

/** @internal What the host hears beside a message that lay in the mailbox of a replaced session. */
export function messageItem(
  session: string,
  { mail, envelope }: ReadMessage
): Extract<SessionItem, { readonly kind: "message" }> {
  const { handled_elsewhere: word = "no" } = "handled_elsewhere" in mail ? mail : {};
  return {
    kind: "message",
    mail,
    envelope,
    ...(mail.session === session ? {} : { from: mail.session }),
    ...(word === "no" ? {} : { handledElsewhere: word }),
  };
}

/** @internal The message `mail` with this text in the place of its own. */
export function readText(
  mail: SessionMailCopy,
  text: { readonly body: string }
): ReadMessage | Unreadable {
  try {
    return { kind: "message", mail: { ...mail, ...text }, envelope: decodeEnvelope(text.body) };
  } catch (error) {
    const reason =
      error instanceof UnsupportedEnvelopeFormatError
        ? ({ kind: "newer_format", format: error.format } as const)
        : ({ kind: "unreadable" } as const);
    return { kind: "unreadable", messageId: mail.message_id, reason };
  }
}

export function readSessionCopy(
  session: string,
  mail: Exclude<SessionMailCopy, { readonly kind: "project_removed" }>,
  capabilities: readonly string[] | "any"
): SessionCopyReading {
  if (mail.kind === "newer_format")
    return { kind: "unreadable", messageId: mail.message_id, reason: { kind: "newer_format" } };
  if (mail.kind === "unreadable")
    return { kind: "unreadable", messageId: mail.message_id, reason: { kind: "unreadable" } };
  const origin = readNativeOrigin({
    mailboxSubject: "",
    originSubject: mail.origin_subject,
    originProject: mail.origin_project,
    session,
  });
  if ("refused" in origin)
    return { kind: "refused", reason: { kind: origin.refused.reason, case: origin.refused.case } };
  const read = readText(mail, { body: mail.body });
  if (read.kind === "unreadable") return read;
  if (
    capabilities !== "any" &&
    isDirect(mail.origin_subject, mail.origin_project, session) &&
    !showsDelivery(read.envelope, capabilities)
  )
    return { kind: "refused", reason: { kind: "host_refused" } };
  if (mail.kind !== "message") return read;
  try {
    const reference = decodeCiReference(mail.origin_subject, mail.body);
    return reference === undefined ? read : { ...read, reference };
  } catch {
    return { kind: "unreadable", messageId: mail.message_id, reason: { kind: "unreadable" } };
  }
}
