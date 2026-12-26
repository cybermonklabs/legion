import {
  FANOUT_AUTHORITY_STATE_MAX_BYTES,
  FANOUT_CHECKPOINT_CODEC_VERSION,
  FANOUT_CHECKPOINT_MAX_BYTES,
  FANOUT_CLOSED_LISTS,
  FANOUT_CONTEXT_STATE_MAX_BYTES,
  FANOUT_FENCE_MAX_BYTES,
  FANOUT_HOLDER_PATTERN,
  FANOUT_LIMITS,
  FANOUT_LIVENESS_MAX_BYTES,
  FANOUT_MARKER_KINDS,
  FANOUT_MAX_PARTITIONS,
  FANOUT_NONCE_MAX_BYTES,
  FANOUT_OWNER_MAX_BYTES,
  FANOUT_SHAPES,
  FANOUT_STANDING_MARK_OLDEST_AGE_SERIES,
  FANOUT_STANDING_MARKS_SERIES,
  FANOUT_WAKE_MAX_BYTES,
  FANOUT_WIRE_TYPES,
  type FanoutClosedListName,
  type FanoutField,
  type FanoutFieldType,
  type FanoutShape,
  WAKE_REPORT_FIELDS,
  WAKE_REPORT_KINDS,
} from "../src/envoy-fanout";
import { goNamedValues, goRegexp, goWord } from "./gen-go-words";

// gen-go's output packages/envoy/listenerwire/fanout_generated.go: fan-out's closed lists, bounds
// and encoded maxima, the struct type of every record and the field tables listenerwire/fanout.go
// decodes and encodes them by, the marker kinds, and the wake report, all from src/envoy-fanout.ts.

/** The Go type and constant prefix of each closed list, what its words are, and the Go name of each
 *  word whose goWord spelling would not read as one (goNames). */
const LISTS: Record<
  FanoutClosedListName,
  { type: string; all: string; doc: string; goNames?: Readonly<Record<string, string>> }
> = {
  phase: {
    type: "FanoutPhase",
    all: "AllFanoutPhases",
    doc: "FanoutPhase is a partition owner's phase: acquiring from its owner-key write until both of its fences are installed, then active, the only phase in which it processes sources; damaged once the owner stopped at damage, which its owner key's damaged record names (FanoutDamage). A replica that takes a slot in phase damaged reads the phase from the key rather than stopping afresh: each of its owner-key writes, its fence installs included, keeps damaged and the same record, and it copies nothing until a read finds the damage ended; with its fences installed, it then writes active by compare-and-set on the key's revision. A reader whose list lacks damaged refuses such a record as a phase outside its closed list, so a replica of a release before it takes no damaged slot and writes nothing to its owner key. Generated from FANOUT_PHASES.",
  },
  context_status: {
    type: "FanoutContextStatus",
    all: "AllFanoutContextStatuses",
    doc: "FanoutContextStatus is what the head in force says of a context: registered, so fan-out copies to its mailbox; retired, so it copies nothing more there; or unknown, a head in force that carries a loss mark, so it copies nothing there until a registration ends the loss. A context with no head in force has no state at all. Generated from FANOUT_CONTEXT_STATUSES.",
  },
  damage_kind: {
    type: "FanoutDamageKind",
    all: "AllFanoutDamageKinds",
    doc: "FanoutDamageKind is what an owner stopped at damage at: skipped_sequence, a sequence of ENVOY_NOTIFICATIONS its durable skipped that two message gets and two deleted-list reads at least 30 seconds apart found neither stored nor deleted. A broken lead is no kind of it: that stop is not kept in the owner key. Generated from FANOUT_DAMAGE_KINDS.",
  },
  damage_stream: {
    type: "FanoutDamageStream",
    all: "AllFanoutDamageStreams",
    doc: "FanoutDamageStream is a stream an owner stops at damage in: ENVOY_NOTIFICATIONS, for a skipped sequence. Generated from FANOUT_DAMAGE_STREAMS.",
    goNames: { ENVOY_NOTIFICATIONS: "Notifications" },
  },
  wake_kind: {
    type: "FanoutWakeKind",
    all: "AllFanoutWakeKinds",
    doc: "FanoutWakeKind is the kind of a wake a wake key keeps owed (FanoutOwedWake): followed_topic for a copy of a topic a session follows, and agent_message for a copy of a message sent to the session. Generated from FANOUT_WAKE_KINDS.",
  },
  rebuild_gap_kind: {
    type: "FanoutRebuildGapKind",
    all: "AllFanoutRebuildGapKinds",
    doc: "FanoutRebuildGapKind is the kind of a gap marker a rebuild owes before any later copy (FanoutRebuildGap): stream_replaced, naming an identity of ENVOY_MAILBOXES a restore gave or one of ENVOY_NOTIFICATIONS a restore replaced, and retention, at the first source after the checkpoint that the stream no longer holds. Generated from FANOUT_REBUILD_GAP_KINDS.",
  },
  cursor_phase: {
    type: "FanoutCursorPhase",
    all: "AllFanoutCursorPhases",
    doc: "FanoutCursorPhase is the phase of a source's mailbox writes that the checkpoint's cursor names (FanoutCheckpoint.CursorPhase): copy, the source's copies and the withheld markers in their place, then each kind of marker the source owes, registration, rebuild_complete and term, and each gap marker by its gap kind. Generated from FANOUT_CURSOR_PHASES.",
  },
  project_visibility: {
    type: "FanoutProjectVisibility",
    all: "AllFanoutProjectVisibilities",
    doc: "FanoutProjectVisibility is the visibility of a project's line in an authority pass record: public or private. A partition's authority state keeps the newest trusted pass line's as the project's visibility in force (FanoutAuthorityState.PassVisibility), and partition 0's floor keeps its highest line's (FanoutAuthorityState.FloorVisibility). Generated from PROJECT_VISIBILITIES.",
  },
  writer_kind: {
    type: "FanoutWriterKind",
    all: "AllFanoutWriterKinds",
    doc: "FanoutWriterKind is the writer a context's writer record names (FanoutContextState.WriterKind): drain, its held session's writes again from the hold position, or backfill, a registration's copies of the sources before it. Generated from FANOUT_WRITER_KINDS.",
  },
};

/** The Go name of each fan-out bound; a bound added in TypeScript fails here until it has one. */
const LIMIT_NAMES = {
  holder_bytes: "FanoutHolderMaxBytes",
  recovery_id_bytes: "FanoutRecoveryIDMaxBytes",
  context_topics: "FanoutContextTopicsMax",
  wake_projects: "FanoutWakeProjectsMax",
  rebuild_restores: "FanoutRebuildRestoresMax",
  rebuild_gaps: "FanoutRebuildGapsMax",
} as const satisfies Record<keyof typeof FANOUT_LIMITS, string>;

/** The Go identifier of each field kind of fanout.go. */
const KINDS: Record<FanoutFieldType["of"], string> = {
  seq: "fanoutSeq",
  holder: "fanoutHolder",
  stream_id: "fanoutStreamID",
  session: "fanoutSession",
  text: "fanoutText",
  time: "fanoutTime",
  digest: "fanoutDigest",
  project: "fanoutProject",
  authority_key: "fanoutAuthorityKey",
  random_id: "fanoutRandomID",
  enum: "fanoutEnum",
  object: "fanoutObject",
  list: "fanoutList",
};

const COMPATIBILITY: Record<FanoutShape["kind"], string> = {
  record:
    "Compatibility: a field added later is optional; a reader keeps each field it does not know in Unknown and writes it back unchanged after its own fields when it writes the record again, and refuses a record that lacks a required field.",
  record_part:
    "Compatibility: that of the record that holds it, which keeps a field it does not know.",
};

const shapes = FANOUT_SHAPES as Record<string, FanoutShape>;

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

function goType(type: FanoutFieldType, optional: boolean): string {
  switch (type.of) {
    case "seq":
      return optional ? "*uint64" : "uint64";
    case "time":
      return "time.Time";
    case "enum":
      return LISTS[type.list].type;
    case "object":
      return optional ? `*${type.shape}` : type.shape;
    case "list":
      return `[]${goType(type.item, false)}`;
    default:
      return "string";
  }
}

function jsonTag(field: FanoutField): string {
  if (!field.optional) return field.name;
  return `${field.name},${field.type.of === "time" ? "omitzero" : "omitempty"}`;
}

function renderStruct(name: string, shape: FanoutShape): string {
  const fields = shape.fields
    .map(
      (field) =>
        `${comment(field.doc, "\t")}\n\t${field.go} ${goType(field.type, field.optional === true)} \`json:"${jsonTag(field)}"\``
    )
    .join("\n");
  const doc = shape.doc.charAt(0).toLowerCase() + shape.doc.slice(1);
  return `${comment(`${name} is ${doc} ${COMPATIBILITY[shape.kind]}`)}
type ${name} struct {
${fields}
\t// Unknown is each field the value holds that this release does not know, kept.
\tUnknown FanoutUnknown \`json:"-"\`
}`;
}

function renderFieldType(type: FanoutFieldType): string {
  const parts = [`kind: ${KINDS[type.of]}`];
  switch (type.of) {
    case "seq":
      parts.push(`min: ${type.min}`);
      if (type.max !== undefined) parts.push(`max: ${type.max}`);
      break;
    case "text":
      parts.push(`maxBytes: ${type.maxBytes}`);
      break;
    case "enum":
      parts.push(`list: ${JSON.stringify(type.list)}`);
      break;
    case "object":
      parts.push(`shape: ${JSON.stringify(type.shape)}`);
      break;
    case "list":
      parts.push(`item: &fanoutField{${renderFieldType(type.item)}}`, `minItems: ${type.minItems}`);
      if (type.maxItems !== undefined) parts.push(`maxItems: ${type.maxItems}`);
      if (type.sorted) parts.push("sorted: true");
      if (type.by !== undefined) parts.push(`by: ${goStrings(type.by)}`);
      break;
  }
  return parts.join(", ");
}

function goStrings(words: readonly string[]): string {
  return `[]string{${words.map((word) => JSON.stringify(word)).join(", ")}}`;
}

function renderShapeTable(name: string, shape: FanoutShape): string {
  const head: string[] = [];
  if (shape.maxBytes !== undefined) head.push(`maxBytes: ${shape.maxBytes}`);
  if (shape.together !== undefined) {
    const groups = shape.together.map(
      (group) => `{${group.map((name) => JSON.stringify(name)).join(", ")}}`
    );
    head.push(`together: [][]string{${groups.join(", ")}}`);
  }
  if (shape.heldWhen !== undefined) {
    const rules = shape.heldWhen.map(
      (rule) =>
        `{field: ${JSON.stringify(rule.field)}, word: ${JSON.stringify(rule.word)}, fields: ${goStrings(rule.fields)}}`
    );
    head.push(`heldWhen: []fanoutHeldWhen{${rules.join(", ")}}`);
  }
<<<<<<< ours
=======
  if (shape.onlyWith !== undefined) {
    const rules = shape.onlyWith.map(
      (rule) => `{field: ${JSON.stringify(rule.field)}, fields: ${goStrings(rule.fields)}}`
    );
    head.push(`onlyWith: []fanoutOnlyWith{${rules.join(", ")}}`);
  }
  if (shape.onlyWhen !== undefined) {
    const rules = shape.onlyWhen.map(
      (rule) =>
        `{field: ${JSON.stringify(rule.field)}, word: ${JSON.stringify(rule.word)}, fields: ${goStrings(rule.fields)}}`
    );
    head.push(`onlyWhen: []fanoutOnlyWhen{${rules.join(", ")}}`);
  }
>>>>>>> theirs
  if (shape.ordered !== undefined) {
    const pairs = shape.ordered.map(
      ([low, high]) => `{${JSON.stringify(low)}, ${JSON.stringify(high)}}`
    );
    head.push(`ordered: [][2]string{${pairs.join(", ")}}`);
  }
  if (shape.requiredUnless !== undefined) {
    const rules = shape.requiredUnless.map(
      (rule) =>
        `{held: ${JSON.stringify(rule.held)}, lacks: ${JSON.stringify(rule.lacks)}, fields: ${goStrings(rule.fields)}}`
    );
    head.push(`requiredUnless: []fanoutRequiredUnless{${rules.join(", ")}}`);
  }
  const fields = shape.fields
    .map((field) => {
      const optional = field.optional ? ", optional: true" : "";
      return `\t\t{json: ${JSON.stringify(field.name)}, goName: ${JSON.stringify(field.go)}, ${renderFieldType(field.type)}${optional}},`;
    })
    .join("\n");
  return `\t${JSON.stringify(name)}: {${[...head, ""].join(", ")}fields: []fanoutField{\n${fields}\n\t}},`;
}

function renderList(name: FanoutClosedListName): string {
  const list = LISTS[name];
  const words = FANOUT_CLOSED_LISTS[name];
  const goNames = words.map((word) => `${list.type}${list.goNames?.[word] ?? goWord(word)}`);
  const constants = words
    .map((word, i) => `\t${goNames[i]} ${list.type} = ${JSON.stringify(word)}`)
    .join("\n");
  return `${comment(list.doc)}
type ${list.type} string

const (
${constants}
)

// ${list.all} is every ${list.type}, in its list's order.
var ${list.all} = []${list.type}{${goNames.join(", ")}}`;
}

function renderWakeReport(): string {
  const fields = WAKE_REPORT_FIELDS.map((field) => {
    const type = { text: "string", millis: "int64", flag: "bool" }[field.type];
    const tag = field.optional ? `${field.name},omitempty` : field.name;
    return `${comment(field.doc, "\t")}\n\t${field.go} ${type} \`json:"${tag}"\``;
  }).join("\n");
  return `// The kinds of wake report on notifications.legion.wake, which the Legion daemon decodes,
// taking a kind it does not know as no fact. Generated from WAKE_REPORT_KINDS, whose comment says
// what each reports.
const (
${goNamedValues("WakeKind", WAKE_REPORT_KINDS)}
)

// WakeReportKinds is every wake report kind, in its list's order.
var WakeReportKinds = ${goStrings(WAKE_REPORT_KINDS)}

// WakeReport is a wake report on notifications.legion.wake, the one shape the listener and
// fan-out publish and the daemon's decoder reads, in an envelope whose payload is its JSON as
// encoding/json writes it: its fields in this order, each optional one left out when empty.
// Compatibility: a field added later is optional, and the daemon ignores a field it does not know.
// Generated from WAKE_REPORT_FIELDS.
type WakeReport struct {
${fields}
}`;
}

export function renderEnvoyFanoutGo(): string {
  for (const [name, shape] of Object.entries(shapes)) {
    for (const field of shape.fields) {
      const type = field.type.of === "list" ? field.type.item : field.type;
      if (type.of === "object" && shapes[type.shape] === undefined) {
        throw new Error(`${name}.${field.name} names no shape ${type.shape}`);
      }
      if (field.name === "unknown" || field.go === "Unknown") {
        throw new Error(`${name}.${field.name} takes the name of the kept fields`);
      }
    }
  }
  const closedLists = (Object.keys(LISTS) as FanoutClosedListName[])
    .map((name) => `\t${JSON.stringify(name)}: ${goStrings(FANOUT_CLOSED_LISTS[name])},`)
    .join("\n");
  return `// Code generated by packages/contracts/scripts/gen-go.ts (gen-go-envoy-fanout.ts) from
// src/envoy-fanout.ts. DO NOT EDIT.

package listenerwire

import (
	"regexp"
	"time"
)

${(Object.keys(LISTS) as FanoutClosedListName[]).map(renderList).join("\n\n")}

// FanoutMarkerKinds is every kind of marker fan-out writes into a session mailbox: the frame
// contract's registration, rebuild_complete and term markers, and a gap marker of each session gap
// kind, which a gap marker carries in Envoy-Gap-Kind. Generated from FANOUT_MARKER_KINDS.
var FanoutMarkerKinds = ${goStrings(FANOUT_MARKER_KINDS)}

// The bound of each fan-out field. Generated from FANOUT_LIMITS, whose comments say what each
// bounds. FanoutContextTopicsMax is the catch-up wire's CatchupTopicsMax, which waits on a person's
// decision: the most topic digests a context state's accepted set, and its followed one, hold.
const (
${Object.entries(LIMIT_NAMES)
  .map(([key, name]) => `\t${name} = ${FANOUT_LIMITS[key as keyof typeof FANOUT_LIMITS]}`)
  .join("\n")}
)

// FanoutMaxPartitions is the largest partition count fan-out runs and its readiness and checkpoints
// name. Generated from FANOUT_MAX_PARTITIONS.
const FanoutMaxPartitions = ${FANOUT_MAX_PARTITIONS}

// The encoded maximum of each record. Generated from FANOUT_OWNER_MAX_BYTES and the constants beside
// it, whose comments give each derivation; fanout_live_test.go measures each. Each counts the
// record's own fields. FanoutContextStateMaxBytes holds topic digests, never a topic's text, and
// is far below envoy_fanout's largest value, the authority state.
// FanoutAuthorityStateMaxBytes bounds one project's authority state by its encoding rather than by
// a count, and the encoder and the decoder refuse a longer one.
const (
	FanoutOwnerMaxBytes          = ${FANOUT_OWNER_MAX_BYTES}
	FanoutFenceMaxBytes          = ${FANOUT_FENCE_MAX_BYTES}
	FanoutLivenessMaxBytes       = ${FANOUT_LIVENESS_MAX_BYTES}
	FanoutCheckpointMaxBytes     = ${FANOUT_CHECKPOINT_MAX_BYTES}
	FanoutNonceMaxBytes          = ${FANOUT_NONCE_MAX_BYTES}
	FanoutContextStateMaxBytes   = ${FANOUT_CONTEXT_STATE_MAX_BYTES}
	FanoutAuthorityStateMaxBytes = ${FANOUT_AUTHORITY_STATE_MAX_BYTES}
	FanoutWakeMaxBytes           = ${FANOUT_WAKE_MAX_BYTES}
)

// FanoutCheckpointCodecVersion is the version of FanoutCheckpoint's codec, which
// fanoutread.CopiedThrough reads beside fan-out: 1, the first that ships, and each later change of
// the codec raises it by one. Generated from FANOUT_CHECKPOINT_CODEC_VERSION.
const FanoutCheckpointCodecVersion = ${FANOUT_CHECKPOINT_CODEC_VERSION}

// The standing-mark series each replica exports from its standing-mark reader: the count of
// standing marks, and now less the oldest marked_at. Generated from FANOUT_STANDING_MARKS_SERIES and
// FANOUT_STANDING_MARK_OLDEST_AGE_SERIES.
const (
	FanoutStandingMarksSeries         = ${JSON.stringify(FANOUT_STANDING_MARKS_SERIES)}
	FanoutStandingMarkOldestAgeSeries = ${JSON.stringify(FANOUT_STANDING_MARK_OLDEST_AGE_SERIES)}
)

${renderWakeReport()}

${Object.entries(shapes)
  .map(([name, shape]) => renderStruct(name, shape))
  .join("\n\n")}

// AllFanoutWireTypes is every fan-out record stored on its own, each with its committed vector
// testdata/fanout/<type>.json. Generated from FANOUT_WIRE_TYPES.
var AllFanoutWireTypes = ${goStrings(FANOUT_WIRE_TYPES)}

// FanoutWireType is every fan-out record, which DecodeFanout and EncodeFanout take.
type FanoutWireType interface {
\t${FANOUT_WIRE_TYPES.join(" | ")}
}

// fanoutClosedLists is the words of each closed list a field names.
var fanoutClosedLists = map[string][]string{
${closedLists}
}

// fanoutHolderPattern is FANOUT_HOLDER_PATTERN of src/envoy-fanout.ts.
var fanoutHolderPattern = ${goRegexp(FANOUT_HOLDER_PATTERN)}

// fanoutShapes is the field table of each shape, by its type's name. Generated from FANOUT_SHAPES.
var fanoutShapes = map[string]fanoutShape{
${Object.entries(shapes)
  .map(([name, shape]) => renderShapeTable(name, shape))
  .join("\n")}
}
`;
}
