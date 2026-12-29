import { decodeEnvelope, type Envelope, UnsupportedEnvelopeFormatError } from "@legion/contracts";
import {
  frameDeliveryMode,
  type RoleMailCopy,
  readNativeOrigin,
  roleMailboxSubject,
} from "@legion/contracts/envoy-native";
import type { CopyReading } from "./hand-over";
import type { RoleName } from "./host";

export function readRoleCopy({ role, project }: RoleName, mail: RoleMailCopy): CopyReading {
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
    return { known: decodeEnvelope(mail.body) };
  } catch (error) {
    if (error instanceof UnsupportedEnvelopeFormatError) return { newer: error.format };
    return { never: { kind: "unreadable" } };
  }
}

export function showsDelivery({ payload }: Envelope, capabilities: readonly string[]): boolean {
  try {
    const mode = frameDeliveryMode(payload);
    return mode === "" || capabilities.includes(mode);
  } catch {
    return false;
  }
}
