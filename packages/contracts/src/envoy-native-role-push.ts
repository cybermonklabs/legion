import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { encodeRecord, RecordReader } from "./envoy-native-record-reader";
import { isRole } from "./envoy-native-subjects";

export const ROLE_PUSH_PROTOCOL = 1;

/**
 * Tells the holder of a role that the role's mailbox holds mail. The holder reads the mailbox and
 * ignores a push for an epoch that it does not hold. A push is the body of a message with no
 * header on the session's live subject, where a frame always has `Nats-Stream`. That header alone
 * tells the two apart: a message that has it is a frame, also where `decodeFrame` refuses it, and
 * never goes to `decodeRolePush`, which sees the body alone and can read a session's mail as a push.
 */
export interface RolePush {
  readonly role: string;
  readonly holder_epoch: number;
}

/** Reads a push and passes over each field that it does not name. */
export function decodeRolePush(body: string | Uint8Array): RolePush {
  const reader = RecordReader.parse("role push", body);
  reader.protocol(ROLE_PUSH_PROTOCOL);
  return {
    role: reader.matching("role", isRole, "a role"),
    holder_epoch: reader.integer("holder_epoch", JSON_SEQUENCE_MAX, 1),
  };
}

export function encodeRolePush(push: RolePush): string {
  const text = encodeRecord({
    protocol: ROLE_PUSH_PROTOCOL,
    role: push.role,
    holder_epoch: push.holder_epoch,
  });
  decodeRolePush(text);
  return text;
}
