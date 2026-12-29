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
  readNativeOrigin,
  type SessionMailCopy,
  type SessionRefuseReason,
} from "@legion/contracts/envoy-native";
import { taskSubagentOwner } from "../task-subagent-address";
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

/** The reason as a request can carry it. A format above the range of a request has no number there; the host hears it exactly. */
export function refusalOf(
  reason: Extract<SessionCopyReading, { readonly kind: "unreadable" }>["reason"]
): SessionRefuseReason {
  return "format" in reason && !Number.isSafeInteger(reason.format) ? { kind: reason.kind } : reason;
}

/** Mail to the session's own name, or to the name of one of its subagents. */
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
  if (
    isDirect(mail.origin_subject, mail.origin_project, session) &&
    !showsDelivery(envelope, capabilities)
  )
    return { kind: "refused", reason: { kind: "host_refused" } };
  return { kind: "message", mail, envelope };
}
