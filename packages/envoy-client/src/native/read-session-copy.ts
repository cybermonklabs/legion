import {
  agentSubject,
  decodeEnvelope,
  type Envelope,
  legacyAgentSubject,
  perSessionForm,
  UnsupportedEnvelopeFormatError,
} from "@legion/contracts";
import {
  readNativeOrigin,
  type SessionMailCopy,
  type SessionRefuseReason,
} from "@legion/contracts/envoy-native";
import { showsDelivery } from "./read-copy";

export type SessionCopyReading =
  | { readonly kind: "message"; readonly mail: SessionMailCopy; readonly envelope: Envelope }
  | {
      readonly kind: "unreadable";
      readonly messageId: string;
      readonly reason:
        | { readonly kind: "newer_format"; readonly format?: number }
        | { readonly kind: "unreadable" };
    }
  | { readonly kind: "refused"; readonly reason: SessionRefuseReason };

export function readSessionCopy(
  session: string,
  mail: Exclude<SessionMailCopy, { readonly kind: "project_removed" }>,
  capabilities: readonly string[]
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
  let envelope: Envelope;
  try {
    envelope = decodeEnvelope(mail.body);
  } catch (error) {
    return {
      kind: "unreadable",
      messageId: mail.message_id,
      reason:
        error instanceof UnsupportedEnvelopeFormatError
          ? { kind: "newer_format", format: error.format }
          : { kind: "unreadable" },
    };
  }
  const subject = mail.origin_subject;
  const perSession = perSessionForm(subject);
  const direct =
    subject === legacyAgentSubject(session) ||
    subject === agentSubject(mail.origin_project, session) ||
    (perSession?.kind === "dispatch" && perSession.session === session);
  if (direct && !showsDelivery(envelope, capabilities))
    return { kind: "refused", reason: { kind: "host_refused" } };
  return { kind: "message", mail, envelope };
}
