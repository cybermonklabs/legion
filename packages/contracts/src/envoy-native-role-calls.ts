import { utf8Bytes } from "./dispatch-text-rules";
import { readDeadLetterReason } from "./envoy-native-dead-letter";
import { isOriginProject, isOriginSubject, JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { RecordReader } from "./envoy-native-record-reader";
import { ENVOY_PRESENCE_LIMITS } from "./envoy-native-records";
import {
  type RoleLeaseHolder,
  readRoleLeaseHolder,
  roleLeaseHolderText,
} from "./envoy-native-roles";
import { roleMailboxSubject } from "./envoy-native-subjects";
import {
  checked,
  compareUtf8,
  DIGEST_HEX_LENGTH,
  isDigestHex,
  number,
  objectText,
  pageTake,
  quoted,
} from "./envoy-native-text";
import { SUBJECT_MAX_BYTES } from "./subject";

/**
 * The calls of a role holder on `envoy.roles.v1.<verb>.session.<session>.<context>`
 * (`roleCallSubject`), and the read of the holders (`roleHoldersSubject` for Dispatch): one request and
 * one answer each, as one JSON object. The Go twin is `role_calls.go` of
 * `packages/envoy/listenerwire/native`, and both run `fixtures/envoy-native/role-calls.json`.
 *
 * Every decoder refuses a field it does not know. Every encoder writes the fields of its request or
 * of its result alone, in one order, each text as `JSON.stringify` writes it, and refuses a value
 * that its decoder refuses.
 */
export const ROLE_CALL_PROTOCOL = 1;
export const ROLE_CLAIM_MODES = ["soft", "hard"] as const;
export type RoleClaimMode = (typeof ROLE_CLAIM_MODES)[number];
export const ROLE_CLAIM_RESULTS = ["held", "refused", "unavailable"] as const;
export const ROLE_CLAIM_REFUSALS = ["held_by_other", "not_allowed"] as const;
export const ROLE_CATCHUP_RESULTS = [
  "page",
  "claim_again",
  "superseded",
  "not_allowed",
  "unavailable",
] as const;
/** The results of a receipt, a refusal and a release. */
export const ROLE_END_RESULTS = ["done", "claim_again", "superseded", "unavailable"] as const;
export const ROLE_RELEASE_MODES = ["release", "hand_back"] as const;
export type RoleReleaseMode = (typeof ROLE_RELEASE_MODES)[number];
export const ROLE_HOLDERS_RESULTS = ["page", "unavailable"] as const;
export const ROLE_GROUP_SIDES = ["listener", "moving", "service"] as const;
export type RoleGroupSide = (typeof ROLE_GROUP_SIDES)[number];
/** The most copies of one page. */
export const ROLE_PAGE_MAX_COPIES = 100;
/** The most roles that a page of holders names as unreadable. */
export const ROLE_HOLDERS_MAX_UNREADABLE = 100;

export interface RoleName {
  readonly role: string;
  readonly project: string;
}

export interface HeldRole extends RoleName {
  readonly holder_epoch: bigint;
}

/** Any call's answer while the service cannot decide: the caller repeats the call after the wait. */
export interface RoleCallUnavailable {
  readonly result: "unavailable";
  readonly retry_after_ms: number;
}

/** `if_epoch` is a hard claim's alone: the epoch that the caller saw. */
export interface RoleClaimRequest extends RoleName {
  readonly client_instance_id: string;
  readonly mode: RoleClaimMode;
  readonly previous_session_id?: string;
  readonly if_epoch?: bigint;
}

/** `holder` is absent where the caller may not see the session that holds the role. */
export type RoleClaimAnswer =
  | { readonly result: "held"; readonly holder_epoch: bigint }
  | {
      readonly result: "refused";
      readonly reason: "held_by_other";
      readonly holder?: RoleLeaseHolder;
    }
  | { readonly result: "refused"; readonly reason: "not_allowed" }
  | RoleCallUnavailable;

/**
 * `after` is 0 for a read from the start, else the `next` of the page before. `limit` is the most
 * copies that the page looks at, those that it passes over among them.
 */
export interface RoleCatchupRequest extends HeldRole {
  readonly after: bigint;
  readonly limit?: number;
}

/** One copy of a role's mailbox. `first_at` is in milliseconds, and `body` is the stored text. */
export interface RoleMailCopy {
  readonly copy: string;
  readonly seq: bigint;
  readonly first_at: number;
  readonly repeat: boolean;
  readonly publication_digest: string;
  readonly origin_subject: string;
  readonly origin_project: string;
  readonly body: string;
}

/**
 * `next` is the `after` of the next request, and lies above this request's while `more` is true. It
 * can lie above the last copy, and a page can be empty: the service passes over a copy that the
 * caller may not see, and over one that it cannot write in this form.
 */
export type RoleCatchupAnswer =
  | {
      readonly result: "page";
      readonly next: bigint;
      readonly more: boolean;
      readonly gap_at: number | null;
      readonly copies: readonly RoleMailCopy[];
    }
  | { readonly result: "claim_again" | "superseded" | "not_allowed" }
  | RoleCallUnavailable;

export interface RoleReceiptRequest extends HeldRole {
  readonly copy: string;
  readonly seq: bigint;
}

/** `reason` has the form of a dead letter's. */
export interface RoleRefuseRequest extends RoleReceiptRequest {
  readonly reason: { readonly kind: string; readonly case?: string };
}

export interface RoleReleaseRequest extends HeldRole {
  readonly mode: RoleReleaseMode;
}

export type RoleEndAnswer =
  | { readonly result: "done" | "claim_again" | "superseded" }
  | RoleCallUnavailable;

/** `after` is null for the first page, else the `next` of the page before. */
export interface RoleHoldersRequest {
  readonly after: string | null;
}

export interface RoleHeldBy extends HeldRole {
  readonly session: string;
  readonly client_instance_id: string;
}

export interface RoleGroupState {
  readonly side: RoleGroupSide;
  readonly number: number;
}

/**
 * `holders` stand in the order of their projects and then of their roles, by their bytes. `next` is
 * null on the last page. They are the roles of the groups that the service serves and of a group that
 * moves away from it: the listener lists the roles of its own groups, so a reader joins the two lists.
 * A listener of some projects gets the roles of those projects alone. `groups` says who
 * serves each group of roles, and the number of the record that says so, by which a reader tells two
 * pages of different states apart. `listener_serves_all` is true while the listener serves both
 * groups, and false from the first moment of a move of either.
 *
 * `unreadable` names, in the same order and on each page, every role of these groups and projects whose
 * lease the service cannot read, so nothing says who holds it. Its lease can have a holder, so a reader
 * keeps what it last knew of such a role, and never takes it for free. It is absent where there is none,
 * and above `ROLE_HOLDERS_MAX_UNREADABLE` of them the answer is `unavailable`.
 */
export type RoleHoldersAnswer =
  | {
      readonly result: "page";
      readonly next: string | null;
      readonly listener_serves_all: boolean;
      readonly groups: { readonly small: RoleGroupState; readonly rest: RoleGroupState };
      readonly holders: readonly RoleHeldBy[];
      readonly unreadable?: readonly RoleName[];
    }
  | RoleCallUnavailable;

const ANSWER_FIELDS = ["protocol", "result"] as const;
const HOLDERS_FIELDS = ["next", "listener_serves_all", "groups", "holders"] as const;
const NAME_FIELDS = ["role", "project"] as const;
const HELD_FIELDS = [...NAME_FIELDS, "holder_epoch"] as const;
const COPY_FIELDS = [
  "copy",
  "seq",
  "first_at",
  "repeat",
  "publication_digest",
  "origin_subject",
  "origin_project",
  "body",
] as const;
const PAGE_FIELDS = ["next", "more", "gap_at", "copies"] as const;
const HOLDER_FIELDS = ["project", "role", "session", "client_instance_id", "holder_epoch"] as const;
const DIGEST = `${DIGEST_HEX_LENGTH} lowercase hexadecimal characters`;

const PROTOCOL = ["protocol", String(ROLE_CALL_PROTOCOL)] as const;

function nameTexts(name: RoleName) {
  return [
    ["role", quoted(name.role)],
    ["project", quoted(name.project)],
  ] as const;
}

function heldTexts(held: HeldRole) {
  return [...nameTexts(held), ["holder_epoch", number(held.holder_epoch)]] as const;
}

function resultTexts(result: string) {
  return [PROTOCOL, ["result", quoted(result)]] as const;
}

function unavailableText(answer: RoleCallUnavailable): string {
  return objectText([
    ...resultTexts(answer.result),
    ["retry_after_ms", number(answer.retry_after_ms)],
  ]);
}

function readRequest(
  what: string,
  body: string | Uint8Array,
  required: readonly string[],
  optional: readonly string[] = []
): RecordReader {
  const reader = RecordReader.parse(what, body).keys(["protocol", ...required], optional);
  reader.protocol(ROLE_CALL_PROTOCOL);
  return reader;
}

function readAnswer<T extends string>(
  what: string,
  body: string | Uint8Array,
  results: readonly T[]
): { readonly reader: RecordReader; readonly result: T } {
  const reader = RecordReader.parse(what, body);
  reader.protocol(ROLE_CALL_PROTOCOL);
  return { reader, result: reader.oneOf("result", results) };
}

function answerKeys(reader: RecordReader, ...fields: readonly string[]): RecordReader {
  return reader.keys([...ANSWER_FIELDS, ...fields]);
}

function readUnavailable(reader: RecordReader): RoleCallUnavailable {
  answerKeys(reader, "retry_after_ms");
  return {
    result: "unavailable",
    retry_after_ms: reader.integer("retry_after_ms", JSON_SEQUENCE_MAX, 1),
  };
}

function positive(reader: RecordReader, key: string): bigint {
  return BigInt(reader.integer(key, JSON_SEQUENCE_MAX, 1));
}

export function readRoleName(reader: RecordReader): RoleName {
  const name = { role: reader.string("role"), project: reader.string("project") };
  try {
    roleMailboxSubject(name.project, name.role);
  } catch (error) {
    reader.fail(`names no role mailbox: ${(error as Error).message}`);
  }
  return name;
}

export function readHeldRole(reader: RecordReader): HeldRole {
  return { ...readRoleName(reader), holder_epoch: positive(reader, "holder_epoch") };
}

function readInstance(reader: RecordReader): string {
  return reader.text("client_instance_id", ENVOY_PRESENCE_LIMITS.client_instance_id);
}

export function decodeRoleClaimRequest(body: string | Uint8Array): RoleClaimRequest {
  const reader = readRequest(
    "role claim",
    body,
    [...NAME_FIELDS, "client_instance_id", "mode"],
    ["previous_session_id", "if_epoch"]
  );
  const mode = reader.oneOf("mode", ROLE_CLAIM_MODES);
  if (mode === "soft" && reader.has("if_epoch")) reader.fail("a soft claim carries if_epoch");
  return {
    ...readRoleName(reader),
    client_instance_id: readInstance(reader),
    mode,
    ...(reader.has("previous_session_id")
      ? { previous_session_id: reader.session("previous_session_id") }
      : {}),
    ...(reader.has("if_epoch") ? { if_epoch: positive(reader, "if_epoch") } : {}),
  };
}

export function encodeRoleClaimRequest(request: RoleClaimRequest): string {
  const { previous_session_id: previous, if_epoch: epoch } = request;
  const text = objectText([
    PROTOCOL,
    ...nameTexts(request),
    ["client_instance_id", quoted(request.client_instance_id)],
    ["mode", quoted(request.mode)],
    ...(previous === undefined ? [] : [["previous_session_id", quoted(previous)] as const]),
    ...(epoch === undefined ? [] : [["if_epoch", number(epoch)] as const]),
  ]);
  return checked(text, decodeRoleClaimRequest);
}

export function decodeRoleClaimAnswer(body: string | Uint8Array): RoleClaimAnswer {
  const { reader, result } = readAnswer("role claim answer", body, ROLE_CLAIM_RESULTS);
  switch (result) {
    case "held":
      answerKeys(reader, "holder_epoch");
      return { result, holder_epoch: positive(reader, "holder_epoch") };
    case "refused": {
      reader.keys(["protocol", "result", "reason"], ["holder"]);
      const reason = reader.oneOf("reason", ROLE_CLAIM_REFUSALS);
      if (reason === "not_allowed") {
        answerKeys(reader, "reason");
        return { result, reason };
      }
      return reader.has("holder")
        ? { result, reason, holder: readRoleLeaseHolder(reader.object("holder")) }
        : { result, reason };
    }
    case "unavailable":
      return readUnavailable(reader);
  }
}

export function encodeRoleClaimAnswer(answer: RoleClaimAnswer): string {
  if (answer.result === "unavailable")
    return checked(unavailableText(answer), decodeRoleClaimAnswer);
  const fields: [string, string][] =
    answer.result === "held"
      ? [["holder_epoch", number(answer.holder_epoch)]]
      : [["reason", quoted(answer.reason)]];
  if (answer.result === "refused" && "holder" in answer && answer.holder !== undefined) {
    fields.push(["holder", roleLeaseHolderText(answer.holder)]);
  }
  return checked(objectText([...resultTexts(answer.result), ...fields]), decodeRoleClaimAnswer);
}

export function decodeRoleCatchupRequest(body: string | Uint8Array): RoleCatchupRequest {
  const reader = readRequest("role catch-up", body, [...HELD_FIELDS, "after"], ["limit"]);
  return {
    ...readHeldRole(reader),
    after: BigInt(reader.integer("after")),
    ...(reader.has("limit") ? { limit: reader.integer("limit", ROLE_PAGE_MAX_COPIES, 1) } : {}),
  };
}

export function encodeRoleCatchupRequest(request: RoleCatchupRequest): string {
  const { after, limit } = request;
  const text = objectText([
    PROTOCOL,
    ...heldTexts(request),
    ["after", number(after)],
    ...(limit === undefined ? [] : [["limit", number(limit)] as const]),
  ]);
  return checked(text, decodeRoleCatchupRequest);
}

function readCopy(reader: RecordReader): RoleMailCopy {
  reader.keys(COPY_FIELDS);
  return {
    copy: reader.matching("copy", isDigestHex, DIGEST),
    seq: positive(reader, "seq"),
    first_at: reader.integer("first_at", JSON_SEQUENCE_MAX, 1),
    repeat: reader.boolean("repeat"),
    publication_digest: reader.matching("publication_digest", isDigestHex, DIGEST),
    origin_subject: reader.matching("origin_subject", isOriginSubject, "a subject"),
    origin_project: reader.matching("origin_project", isOriginProject, "a project key or empty"),
    body: reader.string("body"),
  };
}

function copyText(copy: RoleMailCopy): string {
  return objectText([
    ["copy", quoted(copy.copy)],
    ["seq", number(copy.seq)],
    ["first_at", number(copy.first_at)],
    ["repeat", String(copy.repeat)],
    ["publication_digest", quoted(copy.publication_digest)],
    ["origin_subject", quoted(copy.origin_subject)],
    ["origin_project", quoted(copy.origin_project)],
    ["body", quoted(copy.body)],
  ]);
}

export function decodeRoleCatchupAnswer(body: string | Uint8Array): RoleCatchupAnswer {
  const what = "role catch-up answer";
  const { reader, result } = readAnswer(what, body, ROLE_CATCHUP_RESULTS);
  if (result === "unavailable") return readUnavailable(reader);
  if (result !== "page") {
    answerKeys(reader);
    return { result };
  }
  answerKeys(reader, ...PAGE_FIELDS);
  const next = BigInt(reader.integer("next"));
  const more = reader.boolean("more");
  const gapAt = reader.isNull("gap_at") ? null : reader.integer("gap_at", JSON_SEQUENCE_MAX, 1);
  const values = reader.array("copies");
  if (values.length > ROLE_PAGE_MAX_COPIES) {
    reader.fail(`${values.length} copies, more than ${ROLE_PAGE_MAX_COPIES}`);
  }
  const copies = values.map((value, i) => readCopy(RecordReader.of(`${what} copy ${i}`, value)));
  let last = 0n;
  copies.forEach((copy, i) => {
    if (copy.seq <= last) reader.fail(`copy ${i} is not above the copy before it`);
    last = copy.seq;
  });
  if (next < last) reader.fail(`next ${next} is below the last copy ${last}`);
  if (more && next === 0n) reader.fail("more beside a next of 0");
  return { result, next, more, gap_at: gapAt, copies };
}

function pageText(page: Extract<RoleCatchupAnswer, { result: "page" }>): string {
  return objectText([
    ...resultTexts(page.result),
    ["next", number(page.next)],
    ["more", String(page.more)],
    ["gap_at", page.gap_at === null ? "null" : number(page.gap_at)],
    ["copies", `[${page.copies.map(copyText).join(",")}]`],
  ]);
}

export function encodeRoleCatchupAnswer(answer: RoleCatchupAnswer): string {
  const text =
    answer.result === "page"
      ? pageText(answer)
      : answer.result === "unavailable"
        ? unavailableText(answer)
        : objectText(resultTexts(answer.result));
  return checked(text, decodeRoleCatchupAnswer);
}

const LONGEST = { seq: BigInt(JSON_SEQUENCE_MAX), first_at: JSON_SEQUENCE_MAX, repeat: false };

/** The most bytes that a page holds besides its copies and the commas between them. */
export const ROLE_PAGE_METADATA_MAX_BYTES = pageText({
  result: "page",
  next: LONGEST.seq,
  more: false,
  gap_at: LONGEST.first_at,
  copies: [],
}).length;

/**
 * How many of `copies`, from the first, one page of at most `maxPayload` bytes holds. Each copy
 * counts at the longest text of its `seq`, `first_at` and `repeat`, so a copy that fits alone before
 * it is stored fits alone in every later page.
 */
export function rolePageTake(copies: readonly RoleMailCopy[], maxPayload: number): number {
  return pageTake(
    copies
      .slice(0, ROLE_PAGE_MAX_COPIES)
      .map((copy) => utf8Bytes(copyText({ ...copy, ...LONGEST }))),
    ROLE_PAGE_METADATA_MAX_BYTES,
    maxPayload
  );
}

/** Whether `copy` fits alone into a page of at most `maxPayload` bytes. */
export function roleCopyFitsPage(copy: RoleMailCopy, maxPayload: number): boolean {
  return rolePageTake([copy], maxPayload) === 1;
}

const RECEIPT_FIELDS = [...HELD_FIELDS, "copy", "seq"] as const;

function readReceipt(reader: RecordReader): RoleReceiptRequest {
  return {
    ...readHeldRole(reader),
    copy: reader.matching("copy", isDigestHex, DIGEST),
    seq: positive(reader, "seq"),
  };
}

function receiptTexts(receipt: RoleReceiptRequest) {
  return [
    PROTOCOL,
    ...heldTexts(receipt),
    ["copy", quoted(receipt.copy)],
    ["seq", number(receipt.seq)],
  ] as const;
}

export function decodeRoleReceiptRequest(body: string | Uint8Array): RoleReceiptRequest {
  return readReceipt(readRequest("role receipt", body, RECEIPT_FIELDS));
}

export function encodeRoleReceiptRequest(request: RoleReceiptRequest): string {
  return checked(objectText(receiptTexts(request)), decodeRoleReceiptRequest);
}

export function decodeRoleRefuseRequest(body: string | Uint8Array): RoleRefuseRequest {
  const reader = readRequest("role refusal", body, [...RECEIPT_FIELDS, "reason"]);
  return { ...readReceipt(reader), reason: readDeadLetterReason(reader.object("reason")) };
}

export function encodeRoleRefuseRequest(request: RoleRefuseRequest): string {
  const { kind, case: refusalCase } = request.reason;
  const reason = objectText([
    ["kind", quoted(kind)],
    ...(refusalCase === undefined ? [] : [["case", quoted(refusalCase)] as const]),
  ]);
  return checked(
    objectText([...receiptTexts(request), ["reason", reason]]),
    decodeRoleRefuseRequest
  );
}

export function decodeRoleReleaseRequest(body: string | Uint8Array): RoleReleaseRequest {
  const reader = readRequest("role release", body, [...HELD_FIELDS, "mode"]);
  return { ...readHeldRole(reader), mode: reader.oneOf("mode", ROLE_RELEASE_MODES) };
}

export function encodeRoleReleaseRequest(request: RoleReleaseRequest): string {
  const text = objectText([PROTOCOL, ...heldTexts(request), ["mode", quoted(request.mode)]]);
  return checked(text, decodeRoleReleaseRequest);
}

/** Reads the answer of a receipt, a refusal or a release. */
export function decodeRoleEndAnswer(body: string | Uint8Array): RoleEndAnswer {
  const { reader, result } = readAnswer("role end answer", body, ROLE_END_RESULTS);
  if (result === "unavailable") return readUnavailable(reader);
  answerKeys(reader);
  return { result };
}

export function encodeRoleEndAnswer(answer: RoleEndAnswer): string {
  const text =
    answer.result === "unavailable"
      ? unavailableText(answer)
      : objectText(resultTexts(answer.result));
  return checked(text, decodeRoleEndAnswer);
}

function readCursor(reader: RecordReader, key: string): string | null {
  return reader.isNull(key) ? null : reader.text(key, SUBJECT_MAX_BYTES, true);
}

export function decodeRoleHoldersRequest(body: string | Uint8Array): RoleHoldersRequest {
  return { after: readCursor(readRequest("role holders", body, ["after"]), "after") };
}

export function encodeRoleHoldersRequest(request: RoleHoldersRequest): string {
  const after = request.after === null ? "null" : quoted(request.after);
  return checked(objectText([PROTOCOL, ["after", after]]), decodeRoleHoldersRequest);
}

function readHeldBy(reader: RecordReader): RoleHeldBy {
  reader.keys(HOLDER_FIELDS);
  return {
    ...readHeldRole(reader),
    session: reader.session("session"),
    client_instance_id: readInstance(reader),
  };
}

function compareNames(a: RoleName, b: RoleName): number {
  return compareUtf8(a.project, b.project) || compareUtf8(a.role, b.role);
}

function heldByText(held: RoleHeldBy): string {
  return objectText([
    ["project", quoted(held.project)],
    ["role", quoted(held.role)],
    ["session", quoted(held.session)],
    ["client_instance_id", quoted(held.client_instance_id)],
    ["holder_epoch", number(held.holder_epoch)],
  ]);
}

function readGroupState(reader: RecordReader): RoleGroupState {
  reader.keys(["side", "number"]);
  return { side: reader.oneOf("side", ROLE_GROUP_SIDES), number: reader.integer("number") };
}

function groupStateText(state: RoleGroupState): string {
  return objectText([
    ["side", quoted(state.side)],
    ["number", number(state.number)],
  ]);
}

export function decodeRoleHoldersAnswer(body: string | Uint8Array): RoleHoldersAnswer {
  const what = "role holders answer";
  const { reader, result } = readAnswer(what, body, ROLE_HOLDERS_RESULTS);
  if (result === "unavailable") return readUnavailable(reader);
  reader.keys([...ANSWER_FIELDS, ...HOLDERS_FIELDS], ["unreadable"]);
  const next = readCursor(reader, "next");
  const listenerServesAll = reader.boolean("listener_serves_all");
  const groupsReader = reader.object("groups").keys(["small", "rest"]);
  const groups = {
    small: readGroupState(groupsReader.object("small")),
    rest: readGroupState(groupsReader.object("rest")),
  };
  if (listenerServesAll !== (groups.small.side === "listener" && groups.rest.side === "listener")) {
    reader.fail("listener_serves_all is not what the groups say");
  }
  const holders = reader
    .array("holders")
    .map((value, i) => readHeldBy(RecordReader.of(`${what} holder ${i}`, value)));
  holders.forEach((held, i) => {
    const before = holders[i - 1];
    if (before !== undefined && compareNames(before, held) >= 0) {
      reader.fail(`holder ${i} is not after the holder before it`);
    }
  });
  if (next !== null && holders.length === 0) reader.fail("a next beside no holder");
  const page = { result, next, listener_serves_all: listenerServesAll, groups, holders };
  return reader.has("unreadable") ? { ...page, unreadable: readUnreadable(reader, holders) } : page;
}

function readUnreadable(reader: RecordReader, holders: readonly RoleName[]): readonly RoleName[] {
  const values = reader.array("unreadable");
  if (values.length === 0) reader.fail("unreadable names no role");
  if (values.length > ROLE_HOLDERS_MAX_UNREADABLE) {
    reader.fail(`${values.length} unreadable roles, more than ${ROLE_HOLDERS_MAX_UNREADABLE}`);
  }
  const roles = values.map((value, i) =>
    readRoleName(RecordReader.of(`${reader.what} unreadable role ${i}`, value).keys(NAME_FIELDS))
  );
  roles.forEach((role, i) => {
    const before = roles[i - 1];
    if (before !== undefined && compareNames(before, role) >= 0) {
      reader.fail(`unreadable role ${i} is not after the one before it`);
    }
    if (holders.some((held) => compareNames(held, role) === 0)) {
      reader.fail(`unreadable role ${i} has a holder`);
    }
  });
  return roles;
}

export function encodeRoleHoldersAnswer(answer: RoleHoldersAnswer): string {
  if (answer.result === "unavailable") {
    return checked(unavailableText(answer), decodeRoleHoldersAnswer);
  }
  const unreadable = answer.unreadable?.map(({ project, role }) =>
    objectText([
      ["project", quoted(project)],
      ["role", quoted(role)],
    ])
  );
  const text = objectText([
    ...resultTexts(answer.result),
    ["next", answer.next === null ? "null" : quoted(answer.next)],
    ["listener_serves_all", String(answer.listener_serves_all)],
    [
      "groups",
      objectText([
        ["small", groupStateText(answer.groups.small)],
        ["rest", groupStateText(answer.groups.rest)],
      ]),
    ],
    ["holders", `[${answer.holders.map(heldByText).join(",")}]`],
    ...(unreadable === undefined ? [] : ([["unreadable", `[${unreadable.join(",")}]`]] as const)),
  ]);
  return checked(text, decodeRoleHoldersAnswer);
}
