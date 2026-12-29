import { decodeEnvelope, UnsupportedEnvelopeFormatError } from "@legion/contracts";
import {
  frameDeliveryMode,
  type RoleMailCopy,
  readNativeOrigin,
  roleMailboxSubject,
} from "@legion/contracts/envoy-native";
import type { CopyReading } from "./hand-over";
import type { RoleName } from "./host";

export function readRoleCopy(
  { role, project }: RoleName,
  mail: RoleMailCopy,
  capabilities: readonly string[] = []
): CopyReading {
  const read = readNativeOrigin({
    mailboxSubject: roleMailboxSubject(project, role),
    originSubject: mail.origin_subject,
    originProject: mail.origin_project,
    session: "",
  });
  if ("refused" in read) {
    return { never: { kind: read.refused.reason, case: read.refused.case } };
  }
  try {
    const known = decodeEnvelope(mail.body);
    let mode: string;
    try {
      mode = frameDeliveryMode(known.payload);
    } catch {
      return { never: { kind: "host_refused" } };
    }
    if (mode !== "" && !capabilities.includes(mode)) return { never: { kind: "host_refused" } };
    return { known };
  } catch (error) {
    if (error instanceof UnsupportedEnvelopeFormatError) return { newer: error.format };
    return { never: { kind: "unreadable" } };
  }
}
