import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { encodeRecord, RecordReader, readBody } from "./envoy-native-record-reader";
import {
  type HeldRole,
  type RoleName,
  readHeldRole,
  readRoleName,
} from "./envoy-native-role-calls";
import {
  ROLE_UNVERIFIED,
  readRoleDelegated,
  type VerifiedDelegatedCaller,
} from "./envoy-native-role-service";
import { number, objectText, quoted, wholeNumberText } from "./envoy-native-text";

export const ROLE_PASS_READ_SUBJECT = "envoy.roles.v1.pass.read";
export const ROLE_PASS_MAIL_SUBJECT = "envoy.roles.v1.pass.mail";
export const ROLE_GROUP_NUMBER_HEADER = "Envoy-Role-Group-Number";
export const ROLE_SIDE_CHANGED_HEADER = "Envoy-Role-Side-Changed";
export const ROLE_MOVE_HEADER = "Envoy-Role-Move";

const ROLE_PASS_PROTOCOL = 1;
const ROLE_PASS_READ = "role pass read";
const ROLE_PASS_MAIL = "role pass mail";
const GROUP_NUMBER = /^(?:0|[1-9][0-9]{0,15})$/;

export interface RolePassRead extends RoleName {
  readonly caller: VerifiedDelegatedCaller;
}

export function decodeRolePassRead(body: string | Uint8Array): RolePassRead {
  const reader = RecordReader.of(ROLE_PASS_READ, readBody(ROLE_PASS_READ, body), true);
  reader.protocol(ROLE_PASS_PROTOCOL);
  reader.keys(["role", "project", "caller"]);
  const name = readRoleName(reader);
  const caller = readRoleDelegated(reader.object("caller"));
  if (caller.kind === "unnamed" || caller.scope.on_behalf_of === ROLE_UNVERIFIED) {
    reader.fail("caller is nobody whom the role service verified");
  }
  return { ...name, caller };
}

export function encodeRolePassRead(question: RolePassRead): string {
  const { role, project, caller } = question;
  const text = encodeRecord({ protocol: ROLE_PASS_PROTOCOL, role, project, caller });
  decodeRolePassRead(text);
  return text;
}

export interface RolePassMail extends HeldRole {
  readonly session: string;
}

export function decodeRolePassMail(body: string | Uint8Array): RolePassMail {
  const reader = RecordReader.of(ROLE_PASS_MAIL, readBody(ROLE_PASS_MAIL, body), true);
  reader.protocol(ROLE_PASS_PROTOCOL);
  reader.keys(["role", "project", "holder_epoch", "session"]);
  return { ...readHeldRole(reader), session: reader.session("session") };
}

export function encodeRolePassMail(mail: RolePassMail): string {
  const { role, project, holder_epoch: epoch, session } = mail;
  const text = objectText([
    ["protocol", String(ROLE_PASS_PROTOCOL)],
    ["role", quoted(role)],
    ["project", quoted(project)],
    ["holder_epoch", number(epoch)],
    ["session", quoted(session)],
  ]);
  decodeRolePassMail(text);
  return text;
}

export function roleGroupNumberText(number: number): string {
  return wholeNumberText(number, JSON_SEQUENCE_MAX);
}

export function parseRoleGroupNumber(text: string): number | undefined {
  const number = GROUP_NUMBER.test(text) ? Number(text) : Number.NaN;
  return number <= JSON_SEQUENCE_MAX ? number : undefined;
}
