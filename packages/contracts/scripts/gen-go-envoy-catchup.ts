import { PROJECT_KEY_PATTERN } from "../src/dispatch-tools-constants";
import {
  CATCHUP_AUTHORITY_INDEX_KEYS_MAX,
  CATCHUP_AUTHORITY_PART_MAX_BYTES,
  CATCHUP_AUTHORITY_PROJECTS_MAX,
  CATCHUP_AUTHORITY_REPOSITORIES_MAX,
  CATCHUP_AUTHORITY_VALIDATION_HEADER,
  CATCHUP_BUCKET_RECOVERY_RECORD_MAX_BYTES,
  CATCHUP_BUDGET_ENTRIES_MAX,
  CATCHUP_BUDGET_ENTRY_MAX_BYTES,
  CATCHUP_BUDGET_KEY_DIGEST_TAG,
  CATCHUP_BUDGET_RECORD_FIELDS_MAX_BYTES,
  CATCHUP_BUDGET_RECORD_MAX_BYTES,
  CATCHUP_BUDGET_RECORD_VERSION,
  CATCHUP_CLOSING_RECORD_MAX_BYTES,
  CATCHUP_CONFIRMATION_RECORD_FORM,
  CATCHUP_CONTEXT_CHANGE_KINDS,
  CATCHUP_CONTEXT_CREATION_MAX_BYTES,
  CATCHUP_CONTEXT_HEAD_MAX_BYTES,
  CATCHUP_CONTEXT_LOSS_MARKS,
  CATCHUP_CONTEXT_RECORD_KINDS,
  CATCHUP_CONTEXT_STATUSES,
  CATCHUP_CONTEXT_SYNC_MAX_BYTES,
  CATCHUP_CONTEXT_VALUE_VERSION,
  CATCHUP_DAEMON_READ_KIND,
  CATCHUP_DEAD_LETTER_DEDUPE_PREFIX,
  CATCHUP_DEAD_LETTER_NOTICE_ENVELOPE_MAX_BYTES,
  CATCHUP_DEAD_LETTER_NOTICE_MAX_BYTES,
  CATCHUP_DEAD_LETTER_NOTICE_SOURCE,
  CATCHUP_DEAD_LETTER_RECORD_MAX_BYTES,
  CATCHUP_DEAD_LETTER_SOURCE_EVENT_ID_MAX_BYTES,
  CATCHUP_DISPATCH_ASKER_KINDS,
  CATCHUP_DISPATCH_FOLLOWS_ANSWER_MAX_BYTES,
  CATCHUP_DISPATCH_FOLLOWS_FORMS_MAX,
  CATCHUP_DISPATCH_FOLLOWS_TOPICS_MAX,
  CATCHUP_DISPATCH_FOLLOWS_VERB,
  CATCHUP_DISPATCH_INBOX_PREFIX,
  CATCHUP_DISPATCH_KIND,
  CATCHUP_DISPATCH_PERSON_ID_MAX_BYTES,
  CATCHUP_DISPATCH_UNFOLLOW_CHANGE_TAG,
  CATCHUP_DISPATCH_UNFOLLOW_REFUSAL_ANSWER_MAX_BYTES,
  CATCHUP_DISPATCH_UNFOLLOW_REQUEST_MAX_BYTES,
  CATCHUP_DISPATCH_UNFOLLOW_RESULT_ANSWER_MAX_BYTES,
  CATCHUP_DISPATCH_UNFOLLOW_TOPICS_MAX,
  CATCHUP_FOLLOWER_INDEX_KEY_TOKEN,
  CATCHUP_FOLLOWER_INDEX_MAX_BYTES,
  CATCHUP_GENERATION_KEY_TOKEN,
  CATCHUP_IMPORT_REPLY_PREFIX,
  CATCHUP_INDEX_VALUE_SEPARATOR,
  CATCHUP_LIMITS,
  CATCHUP_OPERATOR_KIND,
  CATCHUP_OWNER_RETIREMENT_REQUEST_MAX_BYTES,
  CATCHUP_PASS_OUTCOMES,
  CATCHUP_PATTERN_INDEX_KEY_TOKEN,
  CATCHUP_PATTERN_INDEX_MAX_BYTES,
  CATCHUP_PREDECESSOR_PROGRESS_MAX_BYTES,
  CATCHUP_PREDECESSOR_PROGRESS_UNSENT_MAX,
  CATCHUP_QUEUED_REQUEST_MAX_BYTES,
  CATCHUP_RECORD_PROTOCOL,
  CATCHUP_RECOVERY_ID_MAX_BYTES,
  CATCHUP_RECOVERY_METADATA_PREFIX,
  CATCHUP_RECOVERY_RECORD_MAX_BYTES,
  CATCHUP_REFUSAL_CODES,
  CATCHUP_REFUSAL_REASONS,
  CATCHUP_REPLAY_HEADER,
  CATCHUP_REPLAY_VERB,
  CATCHUP_REPOSITORY_NAME_PATTERN,
  CATCHUP_REPOSITORY_OWNER_PATTERN,
  CATCHUP_REQUEST_MAX_BYTES,
  CATCHUP_RESOLUTION_OUTCOMES,
  CATCHUP_RESPONSE_THRESHOLD_DEFAULT_MS,
  CATCHUP_RESPONSE_THRESHOLD_SETTING,
  CATCHUP_RETRY_REFUSALS,
  CATCHUP_SENDER_BURST_MAX,
  CATCHUP_SERVED_KEY,
  CATCHUP_SERVED_MARKER_MAX_BYTES,
  CATCHUP_SESSION_EXPORTS,
  CATCHUP_SESSION_STREAM_EXPORTS,
  CATCHUP_SETTLE_OUTCOMES,
  CATCHUP_SLOT_ENTRY_MAX_BYTES,
  CATCHUP_SLOT_LATCH_MAX_BYTES,
  CATCHUP_SLOT_RECORD_MAX_BYTES,
  CATCHUP_SLOT_RECORD_VERSION,
  CATCHUP_SLOTS_MAX,
  CATCHUP_STORED_READ_KINDS,
  CATCHUP_TAIL_CHALLENGE_MAX_BYTES,
  CATCHUP_TAIL_REGISTRATION_MAX_BYTES,
  CATCHUP_TAIL_REGISTRATION_SET_MAX_BYTES,
  CATCHUP_TEXTS_DIGESTS_MAX,
  CATCHUP_TOPIC_REFUSALS,
  CATCHUP_UNAVAILABLE_RETRY_AFTER_MS,
  CATCHUP_VERBS,
} from "../src/envoy-catchup";
import { CATCHUP_CLOSED_LISTS, encodeCatchup } from "../src/envoy-catchup-codec";
import {
  CATCHUP_SHAPES,
  CATCHUP_VERB_TYPES,
  CATCHUP_WIRE_TYPES,
  type CatchupClosedListName,
  type CatchupField,
  type CatchupFieldType,
  type CatchupFlatPiece,
  type CatchupNativePiece,
  type CatchupShape,
} from "../src/envoy-catchup-shapes";
import {
  CATCHUP_RESOLUTION_REFUSALS,
  CATCHUP_RESOLUTION_VECTORS,
  type CatchupResolutionJson,
} from "../src/envoy-catchup-vectors.test-support";

// gen-go's output packages/envoy/listenerwire/catchup_generated.go: the catch-up wire's closed
// lists, bounds, export list, the struct type of every body and record and the field tables
// listenerwire/catchup.go decodes and encodes them by, all from src/envoy-catchup.ts and
// src/envoy-catchup-shapes.ts.

/**
 * The Go type of each closed list, which a field of that list holds: a type generated here, with
 * its constant prefix, the name of its list of every word and its comment, or native's type of the
 * same words.
 */
const LISTS: Record<
  CatchupClosedListName,
  | { type: string; prefix: string; all: string; words: readonly string[]; doc: string }
  | { native: string }
> = {
  verb: {
    type: "CatchupVerb",
    prefix: "CatchupVerb",
    all: "AllCatchupVerbs",
    words: CATCHUP_VERBS,
    doc: "CatchupVerb is a verb of envoy.catchup.v1.<verb>.session.<sid>.<ctx>, each a session operation. Generated from CATCHUP_VERBS.",
  },
  refusal_code: {
    type: "CatchupRefusalCode",
    prefix: "CatchupRefusal",
    all: "AllCatchupRefusalCodes",
    words: CATCHUP_REFUSAL_CODES,
    doc: "CatchupRefusalCode is why the service refuses a request, each cause once; CATCHUP_REFUSAL_CODES's comment gives each one's cause. Generated from CATCHUP_REFUSAL_CODES.",
  },
  refusal_reason: {
    type: "CatchupRefusalReason",
    prefix: "CatchupReason",
    all: "AllCatchupRefusalReasons",
    words: CATCHUP_REFUSAL_REASONS,
    doc: "CatchupRefusalReason is why an unavailable refusal is answered, where a word names its cause: the refusal's reason, which only unavailable carries; CATCHUP_REFUSAL_REASONS's comment gives each one's cause. Generated from CATCHUP_REFUSAL_REASONS.",
  },
  context_record_kind: {
    type: "CatchupContextRecordKind",
    prefix: "CatchupContext",
    all: "AllCatchupContextRecordKinds",
    words: CATCHUP_CONTEXT_RECORD_KINDS,
    doc: "CatchupContextRecordKind is the operation that stored a context record: the catch-up service's registration, follow, unfollow and retirement, and fan-out's owner retirement. Generated from CATCHUP_CONTEXT_RECORD_KINDS.",
  },
  stored_read_kind: {
    type: "CatchupStoredReadKind",
    prefix: "CatchupStoredRead",
    all: "AllCatchupStoredReadKinds",
    words: CATCHUP_STORED_READ_KINDS,
    doc: "CatchupStoredReadKind is a caller kind of envoy.catchup.v1.read.<kind>.<caller>; a Legion daemon's trusted read is the exception, CatchupDaemonReadKind. Generated from CATCHUP_STORED_READ_KINDS.",
  },
  settle_outcome: {
    type: "CatchupSettleOutcome",
    prefix: "CatchupSettle",
    all: "AllCatchupSettleOutcomes",
    words: CATCHUP_SETTLE_OUTCOMES,
    doc: "CatchupSettleOutcome is what a settle reports of its publish: stored and uncertain keep the charge, refused, not_captured and duplicate give it back. Generated from CATCHUP_SETTLE_OUTCOMES.",
  },
  pass_outcome: {
    type: "CatchupPassOutcome",
    prefix: "CatchupPass",
    all: "AllCatchupPassOutcomes",
    words: CATCHUP_PASS_OUTCOMES,
    doc: "CatchupPassOutcome is how a project's read of one authority pass ended. Generated from CATCHUP_PASS_OUTCOMES.",
  },
  project_visibility: {
    native: "native.ProjectVisibility",
  },
  context_status: {
    type: "CatchupContextStatus",
    prefix: "CatchupStatus",
    all: "AllCatchupContextStatuses",
    words: CATCHUP_CONTEXT_STATUSES,
    doc: "CatchupContextStatus is a context's registration status, which a head holds after its record and just before it: registered, retired, and unknown, a context with no head, only as the status before a registration. Generated from CATCHUP_CONTEXT_STATUSES.",
  },
  context_change_kind: {
    type: "CatchupContextChangeKind",
    prefix: "CatchupChange",
    all: "AllCatchupContextChangeKinds",
    words: CATCHUP_CONTEXT_CHANGE_KINDS,
    doc: "CatchupContextChangeKind is the kind of a context's change, the newest of which its head holds. Generated from CATCHUP_CONTEXT_CHANGE_KINDS.",
  },
  context_loss_mark: {
    type: "CatchupContextLossMark",
    prefix: "CatchupLost",
    all: "AllCatchupContextLossMarks",
    words: CATCHUP_CONTEXT_LOSS_MARKS,
    doc: "CatchupContextLossMark is the lost member of a head that a restore of envoy_context_records did not prove unchanged: kept, the replaced bucket's head, or stale, the restored head. Generated from CATCHUP_CONTEXT_LOSS_MARKS.",
  },
  resolution_outcome: {
    type: "CatchupResolutionOutcome",
    prefix: "CatchupResolution",
    all: "AllCatchupResolutionOutcomes",
    words: CATCHUP_RESOLUTION_OUTCOMES,
    doc: "CatchupResolutionOutcome is what ResolveRegistration gives for a registration: a pair, its position; unknown, which a complete and consistent read proves no position can decide; or unavailable. Generated from CATCHUP_RESOLUTION_OUTCOMES.",
  },
  dispatch_asker_kind: {
    type: "CatchupDispatchAskerKind",
    prefix: "CatchupAsker",
    all: "AllCatchupDispatchAskerKinds",
    words: CATCHUP_DISPATCH_ASKER_KINDS,
    doc: "CatchupDispatchAskerKind is who asked Dispatch to remove a session's follow: a person, or the session itself, whose request's credential proves it. Generated from CATCHUP_DISPATCH_ASKER_KINDS.",
  },
};

/** The Go name of each catch-up bound; a bound added in TypeScript fails here until it has one. */
const LIMIT_NAMES = {
  topics: "CatchupTopicsMax",
  topic_bytes: "CatchupTopicMaxBytes",
  reason_bytes: "CatchupReasonMaxBytes",
  detail_bytes: "CatchupDetailMaxBytes",
  source_bytes: "CatchupSourceMaxBytes",
} as const satisfies Record<keyof typeof CATCHUP_LIMITS, string>;

/** The Go identifier of each field kind of catchup.go. */
const KINDS: Record<CatchupFieldType["of"], string> = {
  random_id: "catchupRandomID",
  nonce64: "catchupNonce64",
  digest: "catchupDigest",
  session: "catchupSession",
  dispatch_session: "catchupDispatchSession",
  context: "catchupContext",
  stream_id: "catchupStreamID",
  recovery_id: "catchupRecoveryID",
  count: "catchupCount",
  integer: "catchupInteger",
  bool: "catchupBool",
  time: "catchupTime",
  text: "catchupText",
  word: "catchupWord",
  segment: "catchupSegment",
  project: "catchupProject",
  repository_owner: "catchupRepositoryOwner",
  repository_name: "catchupRepositoryName",
  subject: "catchupSubject",
  topic: "catchupTopic",
  enum: "catchupEnum",
  object: "catchupObject",
  list: "catchupList",
  gap: "catchupGap",
  page: "catchupPage",
  commit: "catchupCommit",
  binding: "catchupBinding",
  challenge: "catchupChallenge",
  pair: "catchupPair",
};

const SHAPE_KINDS: Record<CatchupShape["kind"], string> = {
  body: "catchupBody",
  record: "catchupRecord",
  context_value: "catchupContextValue",
  budget_record: "catchupBudgetRecord",
  slot_record: "catchupSlotRecord",
  confirmation_record: "catchupConfirmationRecord",
  record_part: "catchupRecordPart",
  recovery_record: "catchupRecoveryRecord",
  native: "catchupNative",
};

/** A word's Go name: each part between underscores capitalized, and deadletter as two words. */
function goWord(word: string): string {
  if (word === "deadletter") return "DeadLetter";
  return word
    .split("_")
    .map((part) => part.charAt(0).toUpperCase() + part.slice(1))
    .join("");
}

/** text as Go comment lines of at most 100 columns, each opened by indent and `// `. */
function comment(text: string, indent = ""): string {
  const width = 100 - indent.length - 3;
  const lines: string[] = [];
  let line = "";
  for (const word of text.split(" ")) {
    if (line !== "" && line.length + 1 + word.length > width) {
      lines.push(line);
      line = word;
    } else {
      line = line === "" ? word : `${line} ${word}`;
    }
  }
  if (line !== "") lines.push(line);
  return lines.map((l) => `${indent}// ${l}`).join("\n");
}

const COMPATIBILITY: Record<CatchupShape["kind"], string> = {
  body: "Compatibility: a field added later is optional, and a decoder ignores a field it does not know, as native's receipt answer and catch-up gap decoders do, so a client already deployed reads a later service's body.",
  record:
    "Compatibility: it carries protocol, CatchupRecordProtocol or the protocol its shape names, and a decoder refuses another protocol and a field it does not know, as native's presence, position and transfer decoders do; a record that gains a field takes a new protocol version, which may require that field, since a decoder of an earlier protocol refuses the record.",
  context_value:
    "Compatibility: it carries v, CatchupContextValueVersion, first, and a decoder refuses another v and a field it does not know; a field added before the first context value is stored in production stays in v 2, whose readers merge before or with its writers, and after that first value a value that gains a field, which is optional, takes a new v.",
  budget_record:
    "Compatibility: it carries v, CatchupBudgetRecordVersion, first, and a decoder refuses another v and a field it does not know; a field added before the first budget record is stored in production stays in v 1, whose readers merge before or with its writers, and after that first record a record that gains a field, which is optional, takes a new v.",
  slot_record:
    "Compatibility: it carries v, CatchupSlotRecordVersion, first, and a decoder refuses another v and a field it does not know; a record that gains a field, which is optional, takes a new v.",
  confirmation_record:
    "Compatibility: it carries form, CatchupConfirmationRecordForm, first; a decoder reads the form before any other check, its byte bound included, refuses another form with ErrCatchupUnknownForm, and refuses a field it does not know; a record that gains a field takes a new form.",
  record_part:
    "Compatibility: that of the record, context value, budget record or slot record that holds it, which refuses a field it does not know.",
  recovery_record:
    "Compatibility: unversioned JSON, with unknown fields ignored as the existing recovery reader does. Only the context bucket's record may carry epoch and sync_completed.",
  native:
    "Compatibility: that of the native piece it is, whose own codec reads and writes it whole.",
};

const STRICT_COMPATIBILITY =
  "Compatibility: a decoder refuses a field it does not know, in it and in every object it holds, as a record's does, so a decoder already deployed refuses a field a later build adds.";

/** The Go type of each piece of native's catch-up codec a native shape is. */
const NATIVE_GO_TYPES: Record<CatchupNativePiece, string> = {
  progress_report: "native.ProgressReport",
  predecessor_mail: "native.PredecessorMail",
  inherited_request: "native.InheritedReadRequest",
  inherited_answer: "native.InheritedReadAnswer",
};

/** The Go type of each native piece a shape holds flat, embedded in the shape's struct, and the
 *  Go names of the piece's fields, each of which that shape's table names once. */
const FLAT_PIECES: Record<
  CatchupFlatPiece,
  { readonly type: string; readonly fields: readonly string[] }
> = {
  retirement_pair: { type: "ContextRetirementPair", fields: ["Seq", "Stream"] },
  watermark: { type: "ContextWatermark", fields: ["Seq", "At"] },
  manifest_topic: { type: "ContextManifestTopic", fields: ["Digest", "Follows"] },
};

/** Refuses a shape whose fields of a flat piece are not each of the piece's fields once, all
 *  required and all nullable or none, so that its struct can embed the piece in their place. */
function checkFlatPieces(name: string, shape: CatchupShape): void {
  for (const piece of Object.keys(FLAT_PIECES) as CatchupFlatPiece[]) {
    const held = shape.fields.filter((field) => field.piece === piece);
    if (held.length === 0) continue;
    const names = held.map((field) => field.go).sort();
    if (names.join() !== [...FLAT_PIECES[piece].fields].sort().join()) {
      throw new Error(`${name} holds ${names.join(", ")} of ${piece}, not each of its fields once`);
    }
    if (held.some((field) => field.optional || field.nullable !== held[0]?.nullable)) {
      throw new Error(`${name}'s fields of ${piece} are optional or not all nullable alike`);
    }
  }
}

/** Refuses a field that holds its absence as 0 (zeroWhenAbsent) but is no optional, non-nullable
 *  count whose least value is above 0, where a 0 would read back as no field. */
function checkZeroWhenAbsent(name: string, shape: CatchupShape): void {
  for (const field of shape.fields) {
    if (field.zeroWhenAbsent === undefined) continue;
    if (!field.optional || field.nullable || field.type.of !== "count" || field.type.min < 1) {
      throw new Error(
        `${name}.${field.name} reads its absence as 0 but is no optional count above 0`
      );
    }
  }
}

/** The native piece `shape`, a native shape, is. */
function nativePiece(name: string, shape: CatchupShape): CatchupNativePiece {
  if (shape.native === undefined) throw new Error(`the native shape ${name} names no piece`);
  return shape.native;
}

const shapes = CATCHUP_SHAPES as Record<string, CatchupShape>;

// An optional time is Go's zero time where absent (omitzero), so only a nullable one is a pointer:
// the time rule refuses the zero time, which then names no value.
function goType(type: CatchupFieldType, optional: boolean, nullable = false): string {
  switch (type.of) {
    case "random_id":
      return optional && type.allowEmpty ? "*string" : "string";
    case "count":
      return optional ? "*uint64" : "uint64";
    case "integer":
      return optional ? "*int64" : "int64";
    case "bool":
      return optional ? "*bool" : "bool";
    case "time":
      return nullable ? "*time.Time" : "time.Time";
    case "enum": {
      const list = LISTS[type.list];
      return "native" in list ? list.native : list.type;
    }
    case "object":
      return optional ? `*${type.shape}` : type.shape;
    case "list":
      return `[]${goType(type.item, false)}`;
    case "gap":
      return "*native.CatchupGap";
    case "page":
      return optional ? "*native.StoredReadPage" : "native.StoredReadPage";
    case "commit":
      return optional ? "*native.ContextCommitAnswer" : "native.ContextCommitAnswer";
    case "binding":
      return optional ? "*native.ContextBinding" : "native.ContextBinding";
    case "challenge":
      return optional ? "*native.ContextChallenge" : "native.ContextChallenge";
    case "pair":
      return optional ? "*native.ContextRetirementPair" : "native.ContextRetirementPair";
    default:
      return "string";
  }
}

function jsonTag(field: CatchupField): string {
  if (!field.optional) return field.name;
  return `${field.name},${field.type.of === "time" ? "omitzero" : "omitempty"}`;
}

function renderStruct(name: string, shape: CatchupShape): string {
  const compatibility = shape.strict ? STRICT_COMPATIBILITY : COMPATIBILITY[shape.kind];
  const doc = comment(`${name} is ${lowerFirst(shape.doc)} ${compatibility}`);
  if (shape.kind === "native") {
    return `${doc}\ntype ${name} ${NATIVE_GO_TYPES[nativePiece(name, shape)]}`;
  }
  const embedded = new Set<CatchupFlatPiece>();
  const fields = shape.fields
    .flatMap((field) => {
      if (field.piece === undefined) {
        return [
          `${comment(field.doc, "\t")}\n\t${field.go} ${goType(field.type, (field.optional === true && field.zeroWhenAbsent !== true) || field.nullable === true, field.nullable === true)} \`json:"${jsonTag(field)}"\``,
        ];
      }
      if (embedded.has(field.piece)) return [];
      embedded.add(field.piece);
      const held = shape.fields.filter((other) => other.piece === field.piece);
      const type = `native.${FLAT_PIECES[field.piece].type}`;
      const doc = `The fields ${held.map((other) => other.name).join(" and ")}, held flat as ${type}${field.nullable ? ", nil where they are null" : ""}. ${held.map((other) => `${other.name}: ${other.doc}`).join(" ")}`;
      return [`${comment(doc, "\t")}\n\t${field.nullable ? "*" : ""}${type}`];
    })
    .join("\n");
  return `${doc}
type ${name} struct {
${shape.base === "context_challenge" ? "\tnative.ContextChallenge\n" : ""}${fields}
}`;
}

function lowerFirst(text: string): string {
  return text.charAt(0).toLowerCase() + text.slice(1);
}

function renderFieldType(type: CatchupFieldType): string {
  const parts = [`kind: ${KINDS[type.of]}`];
  switch (type.of) {
    case "random_id":
    case "stream_id":
      if (type.allowEmpty) parts.push("allowEmpty: true");
      break;
    case "count":
      parts.push(`min: ${type.min}`, `max: ${type.max}`);
      break;
    case "integer":
      parts.push(`signedMin: ${type.min}`, `signedMax: ${type.max}`);
      break;
    case "text":
    case "word":
    case "recovery_id":
      if (type.maxBytes !== undefined) parts.push(`maxBytes: ${type.maxBytes}`);
      break;
    case "enum":
      parts.push(`list: ${JSON.stringify(type.list)}`);
      break;
    case "object":
      parts.push(`shape: ${JSON.stringify(type.shape)}`);
      break;
    case "list":
      parts.push(
        `item: &catchupField{${renderFieldType(type.item)}}`,
        `minItems: ${type.minItems}`
      );
      if (type.maxItems !== undefined) parts.push(`maxItems: ${type.maxItems}`);
      if (type.unique) parts.push("unique: true");
      if (type.sorted) parts.push("sorted: true");
      if (type.by !== undefined) parts.push(`by: ${JSON.stringify(type.by)}`);
      break;
    case "pair":
      if (type.landed) parts.push("landed: true");
      break;
  }
  return parts.join(", ");
}

function renderShapeTable(name: string, shape: CatchupShape): string {
  const head = [`kind: ${SHAPE_KINDS[shape.kind]}`];
  if (shape.kind === "native") {
    head.push(`native: ${JSON.stringify(nativePiece(name, shape))}`);
    return `\t${JSON.stringify(name)}: {${head.join(", ")}},`;
  }
  if (shape.protocol !== undefined) head.push(`protocol: ${shape.protocol}`);
  if (shape.base !== undefined) head.push(`base: ${JSON.stringify(shape.base)}`);
  if (shape.strict) head.push("strict: true");
  if (shape.answer) head.push("answer: true");
  if (shape.maxBytes !== undefined) head.push(`maxBytes: ${shape.maxBytes}`);
  if (shape.refusalMaxBytes !== undefined) {
    head.push(`refusalMaxBytes: ${shape.refusalMaxBytes}`);
  }
  const fields = shape.fields
    .map((field) => {
      const optional = field.optional ? ", optional: true" : "";
      const nullable = field.nullable ? ", nullable: true" : "";
      const embedded =
        field.piece === undefined
          ? ""
          : `, embedded: ${JSON.stringify(FLAT_PIECES[field.piece].type)}`;
      return `\t\t{json: ${JSON.stringify(field.name)}, goName: ${JSON.stringify(field.go)}, ${renderFieldType(field.type)}${optional}${nullable}${embedded}},`;
    })
    .join("\n");
  return `\t${JSON.stringify(name)}: {${head.join(", ")}, fields: []catchupField{\n${fields}\n\t}},`;
}

/** The closed list `name`, whose Go type is generated here rather than native's. */
function generatedList(name: CatchupClosedListName) {
  const list = LISTS[name];
  if ("native" in list) throw new Error(`the closed list ${name} is ${list.native}`);
  return list;
}

function renderList(name: CatchupClosedListName): string {
  const list = generatedList(name);
  const constants = list.words
    .map((word) => `\t${list.prefix}${goWord(word)} ${list.type} = ${JSON.stringify(word)}`)
    .join("\n");
  return `${comment(list.doc)}
type ${list.type} string

const (
${constants}
)

// ${list.all} is every ${list.type}, in its list's order.
var ${list.all} = []${list.type}{${list.words.map((word) => `${list.prefix}${goWord(word)}`).join(", ")}}`;
}

function goStrings(words: readonly string[]): string {
  return `[]string{${words.map((word) => JSON.stringify(word)).join(", ")}}`;
}

export function renderEnvoyCatchupGo(): string {
  for (const [name, shape] of Object.entries(shapes)) {
    checkFlatPieces(name, shape);
    checkZeroWhenAbsent(name, shape);
    if (
      shape.base !== undefined &&
      (shape.base !== "context_challenge" ||
        shape.kind !== "body" ||
        shape.strict === true ||
        shape.fields.some((field) =>
          ["v", "change", "challenge", "generation_seen"].includes(field.name)
        ))
    ) {
      throw new Error(`${name} has an invalid context challenge base`);
    }
    if (shape.strict && shape.kind !== "body") {
      throw new Error(`${name} is strict, which only a body may be`);
    }
    for (const field of shape.fields) {
      const type = field.type.of === "list" ? field.type.item : field.type;
      if (type.of === "object" && shapes[type.shape] === undefined) {
        throw new Error(`${name}.${field.name} names no shape ${type.shape}`);
      }
    }
  }
  const verbTypes = Object.entries(CATCHUP_VERB_TYPES)
    .map(
      ([verb, types]) =>
        `\t${generatedList("verb").prefix}${goWord(verb)}: {${types.map((name) => JSON.stringify(name)).join(", ")}},`
    )
    .join("\n");
  const exports = CATCHUP_SESSION_EXPORTS.map(
    (entry) =>
      `\t{Subject: ${JSON.stringify(entry.subject)}, ResponseThresholdSetting: ${JSON.stringify(entry.response_threshold_setting)}},`
  ).join("\n");
  const closedLists = (Object.keys(LISTS) as CatchupClosedListName[])
    .map((name) => `\t${JSON.stringify(name)}: ${goStrings(CATCHUP_CLOSED_LISTS[name])},`)
    .join("\n");
  return `// Code generated by packages/contracts/scripts/gen-go.ts (gen-go-envoy-catchup.ts) from
// src/envoy-catchup.ts and src/envoy-catchup-shapes.ts. DO NOT EDIT.

package listenerwire

import (
	"regexp"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

${(Object.keys(LISTS) as CatchupClosedListName[])
  .filter((name) => !("native" in LISTS[name]))
  .map(renderList)
  .join("\n\n")}

// The caller kind of a Legion daemon's trusted read, and the verb and caller kind of the
// operator's replay, which the session export covers neither of. Generated from
// CATCHUP_DAEMON_READ_KIND, CATCHUP_REPLAY_VERB and CATCHUP_OPERATOR_KIND.
const (
	CatchupDaemonReadKind = ${JSON.stringify(CATCHUP_DAEMON_READ_KIND)}
	CatchupReplayVerb     = ${JSON.stringify(CATCHUP_REPLAY_VERB)}
	CatchupOperatorKind   = ${JSON.stringify(CATCHUP_OPERATOR_KIND)}
)

// The caller kind of Dispatch's requests, which serves unfollow and follows alone and which the
// session export does not cover; the verb of Dispatch's read of a topic's native followers, which
// is no session verb; the start of Dispatch's reply family under the reply root
// (CatchupDispatchReplyPrefix); the reply family of the session account's import, through which a
// session reaches the service; and the domain tag of CatchupDispatchUnfollowChangeID. Generated from
// CATCHUP_DISPATCH_KIND, CATCHUP_DISPATCH_FOLLOWS_VERB, CATCHUP_DISPATCH_INBOX_PREFIX,
// CATCHUP_IMPORT_REPLY_PREFIX and CATCHUP_DISPATCH_UNFOLLOW_CHANGE_TAG.
const (
	CatchupDispatchKind              = ${JSON.stringify(CATCHUP_DISPATCH_KIND)}
	CatchupDispatchFollowsVerb       = ${JSON.stringify(CATCHUP_DISPATCH_FOLLOWS_VERB)}
	CatchupDispatchInboxPrefix       = ${JSON.stringify(CATCHUP_DISPATCH_INBOX_PREFIX)}
	CatchupImportReplyPrefix         = ${JSON.stringify(CATCHUP_IMPORT_REPLY_PREFIX)}
	CatchupDispatchUnfollowChangeTag = ${JSON.stringify(CATCHUP_DISPATCH_UNFOLLOW_CHANGE_TAG)}
)

// CatchupRecordProtocol is the protocol version every versioned catch-up record carries,
// CatchupContextValueVersion the v every value of a context's records carries,
// CatchupBudgetRecordVersion the v a sender's budget record carries, CatchupSlotRecordVersion the
// v a session's slot record carries, CatchupConfirmationRecordForm the form catch-up's confirmation
// record carries, and CatchupUnavailableRetryAfterMs the retry_after_ms the endpoint answers
// unavailable with. Generated from CATCHUP_RECORD_PROTOCOL, CATCHUP_CONTEXT_VALUE_VERSION,
// CATCHUP_BUDGET_RECORD_VERSION, CATCHUP_SLOT_RECORD_VERSION, CATCHUP_CONFIRMATION_RECORD_FORM and
// CATCHUP_UNAVAILABLE_RETRY_AFTER_MS.
const (
	CatchupRecordProtocol          = ${CATCHUP_RECORD_PROTOCOL}
	CatchupContextValueVersion     = ${CATCHUP_CONTEXT_VALUE_VERSION}
	CatchupBudgetRecordVersion     = ${CATCHUP_BUDGET_RECORD_VERSION}
	CatchupSlotRecordVersion       = ${CATCHUP_SLOT_RECORD_VERSION}
	CatchupConfirmationRecordForm  = ${CATCHUP_CONFIRMATION_RECORD_FORM}
	CatchupUnavailableRetryAfterMs = ${CATCHUP_UNAVAILABLE_RETRY_AFTER_MS}
)

// The bound of each catch-up field. Generated from CATCHUP_LIMITS, whose comments say what each
// bounds. The token answer's scope and projects state no bound of their own.
const (
${Object.entries(LIMIT_NAMES)
  .map(([key, name]) => `\t${name} = ${CATCHUP_LIMITS[key as keyof typeof CATCHUP_LIMITS]}`)
  .join("\n")}
)

// The encoded maxima of the budget record and of a queued request. Generated from
// CATCHUP_BUDGET_RECORD_MAX_BYTES and CATCHUP_QUEUED_REQUEST_MAX_BYTES, whose comments give each
// derivation; catchup_live_test.go measures each. The context record states none.
const (
	CatchupBudgetRecordMaxBytes  = ${CATCHUP_BUDGET_RECORD_MAX_BYTES}
	CatchupQueuedRequestMaxBytes = ${CATCHUP_QUEUED_REQUEST_MAX_BYTES}
)

// The bounds of Dispatch's removal: the most topics it names, the most UTF-8 bytes of a person
// asker's id, and the encoded maxima of its request, its success answer and its refusal answer; the
// request's decoder refuses an encoding past the first, and the answer's one past the second, or
// past the third when it carries a refusal. Generated from CATCHUP_DISPATCH_UNFOLLOW_TOPICS_MAX,
// CATCHUP_DISPATCH_PERSON_ID_MAX_BYTES, CATCHUP_DISPATCH_UNFOLLOW_REQUEST_MAX_BYTES,
// CATCHUP_DISPATCH_UNFOLLOW_RESULT_ANSWER_MAX_BYTES and
// CATCHUP_DISPATCH_UNFOLLOW_REFUSAL_ANSWER_MAX_BYTES, whose comment gives each derivation;
// catchup_live_test.go builds the largest legal value of each.
const (
	CatchupDispatchUnfollowTopicsMax             = ${CATCHUP_DISPATCH_UNFOLLOW_TOPICS_MAX}
	CatchupDispatchPersonIDMaxBytes              = ${CATCHUP_DISPATCH_PERSON_ID_MAX_BYTES}
	CatchupDispatchUnfollowRequestMaxBytes       = ${CATCHUP_DISPATCH_UNFOLLOW_REQUEST_MAX_BYTES}
	CatchupDispatchUnfollowResultAnswerMaxBytes  = ${CATCHUP_DISPATCH_UNFOLLOW_RESULT_ANSWER_MAX_BYTES}
	CatchupDispatchUnfollowRefusalAnswerMaxBytes = ${CATCHUP_DISPATCH_UNFOLLOW_REFUSAL_ANSWER_MAX_BYTES}
)

// The bounds of Dispatch's read of a topic's native followers: the most forms its request names,
// the most topics one follower lists before the count of the rest, and the encoded maximum of its
// answer, one page, past which the answer's decoder refuses. Generated from
// CATCHUP_DISPATCH_FOLLOWS_FORMS_MAX, CATCHUP_DISPATCH_FOLLOWS_TOPICS_MAX and
// CATCHUP_DISPATCH_FOLLOWS_ANSWER_MAX_BYTES, whose comment gives each reason; catchup_live_test.go
// builds the largest page.
const (
	CatchupDispatchFollowsFormsMax       = ${CATCHUP_DISPATCH_FOLLOWS_FORMS_MAX}
	CatchupDispatchFollowsTopicsMax      = ${CATCHUP_DISPATCH_FOLLOWS_TOPICS_MAX}
	CatchupDispatchFollowsAnswerMaxBytes = ${CATCHUP_DISPATCH_FOLLOWS_ANSWER_MAX_BYTES}
)

// The sender budget's bounds: the largest effective burst, which every writer refuses a setting
// past at start; the most entries a budget record holds; the bytes one entry and the record's own
// fields encode in at most, from which CatchupBudgetRecordMaxBytes is stated; and the domain tag
// of CatchupBudgetKeyDigest. Generated from CATCHUP_SENDER_BURST_MAX, CATCHUP_BUDGET_ENTRIES_MAX,
// CATCHUP_BUDGET_ENTRY_MAX_BYTES, CATCHUP_BUDGET_RECORD_FIELDS_MAX_BYTES and
// CATCHUP_BUDGET_KEY_DIGEST_TAG, whose comments give each derivation.
const (
	CatchupSenderBurstMax             = ${CATCHUP_SENDER_BURST_MAX}
	CatchupBudgetEntriesMax           = ${CATCHUP_BUDGET_ENTRIES_MAX}
	CatchupBudgetEntryMaxBytes        = ${CATCHUP_BUDGET_ENTRY_MAX_BYTES}
	CatchupBudgetRecordFieldsMaxBytes = ${CATCHUP_BUDGET_RECORD_FIELDS_MAX_BYTES}
	CatchupBudgetKeyDigestTag         = ${JSON.stringify(CATCHUP_BUDGET_KEY_DIGEST_TAG)}
)

// The restore metadata prefix, recovery-id UTF-8 bound and largest canonical encodings of the
// declared fields. Recovery records are unversioned and keep unknown-field compatibility, so
// these encoded maxima are not limits on input JSON including whitespace or future fields.
// Generated from CATCHUP_RECOVERY_METADATA_PREFIX, CATCHUP_RECOVERY_ID_MAX_BYTES,
// CATCHUP_RECOVERY_RECORD_MAX_BYTES and CATCHUP_BUCKET_RECOVERY_RECORD_MAX_BYTES.
const (
	CatchupRecoveryMetadataPrefix = ${JSON.stringify(CATCHUP_RECOVERY_METADATA_PREFIX)}
	CatchupRecoveryIDMaxBytes = ${CATCHUP_RECOVERY_ID_MAX_BYTES}
	CatchupRecoveryRecordMaxBytes = ${CATCHUP_RECOVERY_RECORD_MAX_BYTES}
	CatchupBucketRecoveryRecordMaxBytes = ${CATCHUP_BUCKET_RECOVERY_RECORD_MAX_BYTES}
)

// The bounds of p.<pred>'s value (CatchupPredecessorProgress): the most ranges of unsent
// sequences it holds, and its largest encoding, past which a decoder refuses. Generated from
// CATCHUP_PREDECESSOR_PROGRESS_UNSENT_MAX and CATCHUP_PREDECESSOR_PROGRESS_MAX_BYTES, whose comment
// gives the derivation; catchup_live_test.go builds the largest legal value.
const (
	CatchupPredecessorProgressUnsentMax = ${CATCHUP_PREDECESSOR_PROGRESS_UNSENT_MAX}
	CatchupPredecessorProgressMaxBytes  = ${CATCHUP_PREDECESSOR_PROGRESS_MAX_BYTES}
)

// CatchupGenerationKeyToken is the first token of a generation key, g.<generation> of
// envoy_context_records (CatchupGenerationKey), which holds an empty body once for each logical
// generation of the bucket. Generated from CATCHUP_GENERATION_KEY_TOKEN.
const CatchupGenerationKeyToken = ${JSON.stringify(CATCHUP_GENERATION_KEY_TOKEN)}

// CatchupServedKey is the key of catch-up's marker (CatchupServedMarker) in envoy_context_records
// (native.ContextRecordsBucket), which each replica stores, expecting it empty, before it serves.
// Generated from CATCHUP_SERVED_KEY.
const CatchupServedKey = ${JSON.stringify(CATCHUP_SERVED_KEY)}

// CatchupServedMarkerMaxBytes is the longest encoding of catch-up's marker on the served key
// (CatchupServedMarker), past which a decoder refuses. Generated from
// CATCHUP_SERVED_MARKER_MAX_BYTES; catchup_live_test.go builds the longest.
const CatchupServedMarkerMaxBytes = ${CATCHUP_SERVED_MARKER_MAX_BYTES}

// The bounds of a session's slot record (CatchupSlotRecord): the most entries it holds, the largest
// context cap envoy-catchup takes; the bytes one entry and the latch encode in at most; and its
// encoded maximum, past which a decoder refuses. Generated from CATCHUP_SLOTS_MAX,
// CATCHUP_SLOT_ENTRY_MAX_BYTES, CATCHUP_SLOT_LATCH_MAX_BYTES and CATCHUP_SLOT_RECORD_MAX_BYTES, whose
// comment gives the derivation; catchup_live_test.go builds the largest record.
const (
	CatchupSlotsMax           = ${CATCHUP_SLOTS_MAX}
	CatchupSlotEntryMaxBytes  = ${CATCHUP_SLOT_ENTRY_MAX_BYTES}
	CatchupSlotLatchMaxBytes  = ${CATCHUP_SLOT_LATCH_MAX_BYTES}
	CatchupSlotRecordMaxBytes = ${CATCHUP_SLOT_RECORD_MAX_BYTES}
)

// The index keys of a topic text, each 131 bytes: the first token of its follower index key,
// f.<topic>.<ckey> (CatchupFollowerIndexKey), and of its pattern index key, w.<ckey>.<topic>
// (CatchupPatternIndexKey); the byte between the fields of an index key's value; and the encoded
// maxima of a follower value and of a pattern value. Generated from
// CATCHUP_FOLLOWER_INDEX_KEY_TOKEN, CATCHUP_PATTERN_INDEX_KEY_TOKEN, CATCHUP_INDEX_VALUE_SEPARATOR,
// CATCHUP_FOLLOWER_INDEX_MAX_BYTES and CATCHUP_PATTERN_INDEX_MAX_BYTES, whose comments give each
// derivation; catchup_live_test.go builds the largest value of each.
const (
	CatchupFollowerIndexKeyToken = ${JSON.stringify(CATCHUP_FOLLOWER_INDEX_KEY_TOKEN)}
	CatchupPatternIndexKeyToken  = ${JSON.stringify(CATCHUP_PATTERN_INDEX_KEY_TOKEN)}
	CatchupIndexValueSeparator   = ${JSON.stringify(CATCHUP_INDEX_VALUE_SEPARATOR)}
	CatchupFollowerIndexMaxBytes = ${CATCHUP_FOLLOWER_INDEX_MAX_BYTES}
	CatchupPatternIndexMaxBytes  = ${CATCHUP_PATTERN_INDEX_MAX_BYTES}
)

// CatchupClosingRecordMaxBytes is the most bytes catch-up's confirmation record
// (CatchupVisibilityConfirmation) and its witness (CatchupWitness) each encode in, past which each
// decoder refuses. Generated from CATCHUP_CLOSING_RECORD_MAX_BYTES, whose comment gives its reason;
// catchup_live_test.go builds the longest of each.
const CatchupClosingRecordMaxBytes = ${CATCHUP_CLOSING_RECORD_MAX_BYTES}

// The encoded maxima of the values of a context's records, each at or above the encoding of its
// largest legal value, past which a decoder refuses, and the bytes of one authority part.
// Generated from CATCHUP_CONTEXT_HEAD_MAX_BYTES, CATCHUP_CONTEXT_CREATION_MAX_BYTES,
// CATCHUP_CONTEXT_SYNC_MAX_BYTES, CATCHUP_OWNER_RETIREMENT_REQUEST_MAX_BYTES and
// CATCHUP_AUTHORITY_PART_MAX_BYTES, whose comments give each derivation; catchup_live_test.go
// builds the largest legal value of each. A topic text is at most CatchupTopicMaxBytes.
const (
	CatchupContextHeadMaxBytes            = ${CATCHUP_CONTEXT_HEAD_MAX_BYTES}
	CatchupContextCreationMaxBytes        = ${CATCHUP_CONTEXT_CREATION_MAX_BYTES}
	CatchupContextSyncMaxBytes            = ${CATCHUP_CONTEXT_SYNC_MAX_BYTES}
	CatchupOwnerRetirementRequestMaxBytes = ${CATCHUP_OWNER_RETIREMENT_REQUEST_MAX_BYTES}
	CatchupAuthorityPartMaxBytes          = ${CATCHUP_AUTHORITY_PART_MAX_BYTES}
)

// The bounds of a repository authority record and of the authority index: the most repositories a
// record lists, the most projects they name in all, and the most keys the index lists. Generated from
// CATCHUP_AUTHORITY_REPOSITORIES_MAX, CATCHUP_AUTHORITY_PROJECTS_MAX and
// CATCHUP_AUTHORITY_INDEX_KEYS_MAX, whose comment gives each reason; catchup_live_test.go builds
// the largest legal record and index.
const (
	CatchupAuthorityRepositoriesMax = ${CATCHUP_AUTHORITY_REPOSITORIES_MAX}
	CatchupAuthorityProjectsMax     = ${CATCHUP_AUTHORITY_PROJECTS_MAX}
	CatchupAuthorityIndexKeysMax    = ${CATCHUP_AUTHORITY_INDEX_KEYS_MAX}
)

// CatchupTailRegistrationMaxBytes is the most bytes a tail result's registration member adds to
// it, its key included. Generated from CATCHUP_TAIL_REGISTRATION_MAX_BYTES, whose comment gives the
// size of its largest legal value; catchup_live_test.go measures it.
const CatchupTailRegistrationMaxBytes = ${CATCHUP_TAIL_REGISTRATION_MAX_BYTES}

// CatchupTailRegistrationSetMaxBytes bounds a tail registration including its requested set and
// session activation latch. CatchupTextsDigestsMax bounds one texts request and answer.
const CatchupTailRegistrationSetMaxBytes = ${CATCHUP_TAIL_REGISTRATION_SET_MAX_BYTES}
const CatchupTailChallengeMaxBytes = ${CATCHUP_TAIL_CHALLENGE_MAX_BYTES}
const CatchupTextsDigestsMax = ${CATCHUP_TEXTS_DIGESTS_MAX}

// CatchupRequestMaxBytes is the encoding of a registration whose topics are at their bounds,
// CatchupTopicsMax topics of CatchupTopicMaxBytes each, with its token answer's fields at the size
// its committed vector uses and acknowledges at the largest native binding. Generated from
// CATCHUP_REQUEST_MAX_BYTES, whose comment gives its derivation; catchup_live_test.go measures it.
const CatchupRequestMaxBytes = ${CATCHUP_REQUEST_MAX_BYTES}

// CatchupResponseThresholdSetting is the setting whose value is the session export's response
// threshold R, and CatchupResponseThresholdDefaultMs its default. Generated from
// CATCHUP_RESPONSE_THRESHOLD_SETTING and CATCHUP_RESPONSE_THRESHOLD_DEFAULT_MS.
const (
	CatchupResponseThresholdSetting   = ${JSON.stringify(CATCHUP_RESPONSE_THRESHOLD_SETTING)}
	CatchupResponseThresholdDefaultMs = ${CATCHUP_RESPONSE_THRESHOLD_DEFAULT_MS}
)

// CatchupReplayHeader is the header each replay frame carries beside the frame headers, whose
// value is the operator identity the replay subject names. Generated from CATCHUP_REPLAY_HEADER.
const CatchupReplayHeader = ${JSON.stringify(CATCHUP_REPLAY_HEADER)}

// CatchupAuthorityValidationHeader is the header of a validation record, a message with an empty
// body on a repository key's authority subject or on the pass subject that fan-out's owner of
// partition 0 stores in each owner term before its first record there: its one value is the
// subject's last sequence the owner read and expected, as native.FormatSequence writes it, 0 where
// the subject held no message. DecodeCatchupChained reads it. Generated from
// CATCHUP_AUTHORITY_VALIDATION_HEADER, whose comment gives the record whole.
const CatchupAuthorityValidationHeader = ${JSON.stringify(CATCHUP_AUTHORITY_VALIDATION_HEADER)}

// CatchupDeadLetterNoticeSource is the envelope source of a dead letter's notice to its sender,
// and CatchupDeadLetterDedupePrefix the prefix of its dedupe key (CatchupDeadLetterDedupeKey).
// Generated from CATCHUP_DEAD_LETTER_NOTICE_SOURCE and CATCHUP_DEAD_LETTER_DEDUPE_PREFIX.
const (
	CatchupDeadLetterNoticeSource = ${JSON.stringify(CATCHUP_DEAD_LETTER_NOTICE_SOURCE)}
	CatchupDeadLetterDedupePrefix = ${JSON.stringify(CATCHUP_DEAD_LETTER_DEDUPE_PREFIX)}
)

// The encoded maxima of a dead letter's record, of its notice's payload and of the notice's whole
// envelope as json.Marshal writes it, past which catch-up refuses to send either; the record's and
// the payload's decoders refuse an encoding past theirs. CatchupDeadLetterSourceEventIDMaxBytes is
// the most UTF-8 bytes of a refused copy's event_id that the notice names as its source_event_id,
// a longer one giving way to the copy's publication digest; the envelope's maximum counts that
// field at six bytes for each, the escape json.Marshal writes for a control character. Generated
// from CATCHUP_DEAD_LETTER_RECORD_MAX_BYTES, CATCHUP_DEAD_LETTER_NOTICE_MAX_BYTES,
// CATCHUP_DEAD_LETTER_NOTICE_ENVELOPE_MAX_BYTES and CATCHUP_DEAD_LETTER_SOURCE_EVENT_ID_MAX_BYTES,
// whose comments give each derivation; catchup_live_test.go builds the largest of each.
const (
	CatchupDeadLetterRecordMaxBytes         = ${CATCHUP_DEAD_LETTER_RECORD_MAX_BYTES}
	CatchupDeadLetterNoticeMaxBytes         = ${CATCHUP_DEAD_LETTER_NOTICE_MAX_BYTES}
	CatchupDeadLetterNoticeEnvelopeMaxBytes = ${CATCHUP_DEAD_LETTER_NOTICE_ENVELOPE_MAX_BYTES}
	CatchupDeadLetterSourceEventIDMaxBytes  = ${CATCHUP_DEAD_LETTER_SOURCE_EVENT_ID_MAX_BYTES}
)

// CatchupExport is one service export of the store account: its subject and the setting that
// gives its response threshold.
type CatchupExport struct {
	Subject                  string \`json:"subject"\`
	ResponseThresholdSetting string \`json:"response_threshold_setting"\`
}

// CatchupSessionExports is every service export the session account imports from the store
// account, each as a same-name wildcard import: the session verbs alone, never the daemon's read or
// the operator's replay. Generated from CATCHUP_SESSION_EXPORTS.
var CatchupSessionExports = []CatchupExport{
${exports}
}

// CatchupSessionStreamExports is every stream export the session account imports from the store
// account, each as a same-name stream import: the live subjects, which carry catch-up's frames.
// Generated from CATCHUP_SESSION_STREAM_EXPORTS.
var CatchupSessionStreamExports = ${goStrings(CATCHUP_SESSION_STREAM_EXPORTS)}

// CatchupVerbTypes omits the context-change answers, whose codec is listenerwire/native's.
var CatchupVerbTypes = map[CatchupVerb][]string{
${verbTypes}
}

${Object.entries(shapes)
  .map(([name, shape]) => renderStruct(name, shape))
  .join("\n\n")}

// AllCatchupWireTypes is every catch-up wire type, each sent or stored on its own and each with its
// committed vector testdata/catchup/<type>.json. Generated from CATCHUP_WIRE_TYPES.
var AllCatchupWireTypes = ${goStrings(CATCHUP_WIRE_TYPES)}

// AllCatchupContextValueTypes is every shape of kind context_value, each a wire type that carries
// v, CatchupContextValueVersion, first. Generated from CATCHUP_SHAPES.
var AllCatchupContextValueTypes = ${goStrings(
    Object.entries(shapes)
      .filter(([, shape]) => shape.kind === "context_value")
      .map(([name]) => name)
  )}

// CatchupWireType is every catch-up wire type, which DecodeCatchup and EncodeCatchup take.
type CatchupWireType interface {
\t${CATCHUP_WIRE_TYPES.join(" | ")}
}

// catchupClosedLists is the words of each closed list a field names.
var catchupClosedLists = map[string][]string{
${closedLists}
}

// catchupRetryRefusals carry retry_after_ms and catchupTopicRefusals may name their topic.
// Generated from CATCHUP_RETRY_REFUSALS and CATCHUP_TOPIC_REFUSALS.
var (
	catchupRetryRefusals = ${goStrings(CATCHUP_RETRY_REFUSALS)}
	catchupTopicRefusals = ${goStrings(CATCHUP_TOPIC_REFUSALS)}
)

// catchupProjectKeyPattern is PROJECT_KEY_PATTERN of src/dispatch-tools-constants.ts.
var catchupProjectKeyPattern = regexp.MustCompile(\`${PROJECT_KEY_PATTERN.source}\`)

// catchupRepositoryOwnerPattern and catchupRepositoryNamePattern are
// CATCHUP_REPOSITORY_OWNER_PATTERN and CATCHUP_REPOSITORY_NAME_PATTERN of src/envoy-catchup.ts.
var (
	catchupRepositoryOwnerPattern = regexp.MustCompile(\`${CATCHUP_REPOSITORY_OWNER_PATTERN.source}\`)
	catchupRepositoryNamePattern  = regexp.MustCompile(\`${CATCHUP_REPOSITORY_NAME_PATTERN.source}\`)
)

// catchupShapes is the field table of each shape, by its type's name. Generated from
// CATCHUP_SHAPES.
var catchupShapes = map[string]catchupShape{
${Object.entries(shapes)
  .map(([name, shape]) => renderShapeTable(name, shape))
  .join("\n")}
}
`;
}

/**
 * listenerwire/testdata/catchup/CatchupResolutionVector.json, the committed vector file of the
 * resolver's form in the round-trip form of every catch-up wire type: each of
 * CATCHUP_RESOLUTION_VECTORS as its canonical encoding, and each of CATCHUP_RESOLUTION_REFUSALS as
 * its change of the first vector's encoding.
 */
export function renderCatchupResolutionVectors(): string {
  const valid = CATCHUP_RESOLUTION_VECTORS.map((vector) => ({
    name: vector.name,
    value: encodeCatchup("CatchupResolutionVector", vector),
  }));
  const first = valid[0];
  if (first === undefined) throw new Error("CATCHUP_RESOLUTION_VECTORS holds no vector");
  const refused = CATCHUP_RESOLUTION_REFUSALS.map(({ name, change }) => {
    const vector = JSON.parse(first.value) as CatchupResolutionJson;
    change(vector);
    return { name, value: JSON.stringify(vector) };
  });
  const description =
    "ResolveRegistration's shared vectors, generated by packages/contracts/scripts/gen-go.ts from CATCHUP_RESOLUTION_VECTORS and CATCHUP_RESOLUTION_REFUSALS: each a descriptor, its accepted identity, the evidence and the result the resolver gives. Only tests read this file.";
  return `${JSON.stringify({ description, type: "CatchupResolutionVector", valid, refused }, null, 2)}\n`;
}
