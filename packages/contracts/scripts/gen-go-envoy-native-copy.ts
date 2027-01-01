import * as copy from "../src/envoy-native-copy";
import { LOGIN_PROJECTS_PREFIX } from "../src/envoy-native-forms";
import {
  goImports,
  goPlainText,
  goStruct,
  readFunction,
  renderGoForms,
  wordGuards,
  writeCondition,
} from "./gen-go-envoy-native-forms";
import { SESSION_HEADER_NAMES } from "./gen-go-envoy-native-session-mail";
import { checkListed, goConstBlock } from "./gen-go-words";

const BOUNDS: Readonly<Record<string, readonly [string, number]>> = {
  COPY_TEXT_MAX_BYTES: ["CopyTextMaxBytes", copy.COPY_TEXT_MAX_BYTES],
  COPY_MENTION_KEYS_MAX_BYTES: ["CopyMentionKeysMaxBytes", copy.COPY_MENTION_KEYS_MAX_BYTES],
  COPY_PROTECTED_PROJECTS_MAX: ["CopyProtectedProjectsMax", copy.COPY_PROTECTED_PROJECTS_MAX],
  COPY_SOURCE_PROJECTS_MAX: ["CopySourceProjectsMax", copy.COPY_SOURCE_PROJECTS_MAX],
  COPY_BODY_MAX_BYTES: ["CopyBodyMaxBytes", copy.COPY_BODY_MAX_BYTES],
  REMOVAL_BODY_MAX_BYTES: ["RemovalBodyMaxBytes", copy.REMOVAL_BODY_MAX_BYTES],
  COPY_HEADER_BLOCK_MAX_BYTES: ["CopyHeaderBlockMaxBytes", copy.COPY_HEADER_BLOCK_MAX_BYTES],
  FANOUT_GAP_HEADER_MAX_BYTES: ["FanoutGapHeaderMaxBytes", copy.FANOUT_GAP_HEADER_MAX_BYTES],
  FANOUT_GAP_MAX_BYTES: ["FanoutGapMaxBytes", copy.FANOUT_GAP_MAX_BYTES],
};
const TABLES = [
  "COPY_KINDS",
  "COPY_PUBLISHERS",
  "FANOUT_GAP_REASONS",
  "COPY_HEADER_FIELDS",
  "COPY_WIRE_FORMS",
];
const HEADER_FORMS = { CopyHeader: copy.COPY_HEADER_FIELDS };

const DOCS = {
  CopyBody:
    "CopyBody is the body of a stored copy of a message or of fan-out's too_large word: the fields of a page's copy that no header carries, and two lists of projects that no page shows: those that protect the message's item, and those that the text speaks of without their names. A project_removed word's body is a RemovalBody, and a gap entry's a FanoutGap (DecodeCopyBody).",
  RemovalBody:
    "RemovalBody is the body of a project_removed word: the project that the session lost.",
  FanoutGap:
    "FanoutGap is the body of a gap entry: mail may be missing, and no source copy is named.",
};

export function renderEnvoyNativeCopyGo(): string {
  checkListed("src/envoy-native-copy.ts", copy, [
    ...Object.keys(BOUNDS),
    ...TABLES,
    "FIRST_SUBJECT_UNKNOWN",
  ]);
  const headers = copy.COPY_HEADER_FIELDS;
  const live: Readonly<Record<string, string>> = SESSION_HEADER_NAMES;
  const constant = (field: (typeof headers)[number]) => live[field.name] ?? `Header${field.go}`;
  const sources = headers.filter((field) => "absentWith" in field).map((field) => field.go);
  const body = `${goConstBlock(
    "// The bounds of a stored copy's text, its mention keys, the number of its protecting projects and of\n// those that its text speaks of without their names, its body, of a project_removed word's body, and of a copy's and a gap entry's header block and a gap\n// entry's body, each derived in src/envoy-native-copy.ts.",
    Object.values(BOUNDS)
  )}
${goConstBlock(
  "// CopyLoginProjectsPrefix begins the entry of protected_projects that asks for projects of the\n// receiver's login.",
  [["CopyLoginProjectsPrefix", LOGIN_PROJECTS_PREFIX]]
)}
${goConstBlock(
  "// The headers of a stored copy beside those of a live copy (HeaderMailboxID and the names after it).\n// Generated from COPY_HEADER_FIELDS.",
  headers.filter((field) => !(field.name in live)).map((field) => [constant(field), field.header])
)}
${goConstBlock(
  "// FirstSubjectUnknown stands in Envoy-First-Subject where a message was handed over and its first\n// subject is not known.",
  [["FirstSubjectUnknown", copy.FIRST_SUBJECT_UNKNOWN]]
)}
// copyKindWords is every kind that fan-out writes, in COPY_KINDS's order.
var copyKindWords = []string{${copy.COPY_KINDS.map((kind) => JSON.stringify(kind)).join(", ")}}

${goStruct(
  HEADER_FORMS,
  "CopyHeader",
  `CopyHeader names a stored mailbox copy or a gap entry. A gap entry names no source message: its ${sources.slice(0, -1).join(", ")} and ${sources.at(-1)} are zero.`
)}
${readFunction(HEADER_FORMS, "CopyHeader")}
var copyHeaderFields = [][2]string{${headers
    .map((field) => `{${constant(field)}, ${JSON.stringify(field.name)}}`)
    .join(", ")}}

// ParseCopyHeader reads the headers of a stored copy or a gap entry, and refuses a missing, doubled
// or malformed one, one that the entry does not hold, and a transport header. It takes a kind that
// fan-out does not list, as a newer release writes, where the kind is a session word.
func ParseCopyHeader(lines map[string][]string) (CopyHeader, error) {
r := readHeaderRecord("copy header", lines, copyHeaderFields)
v := readCopyHeader(r)
return *v, r.failed()
}

// Encode writes the headers that v holds, without transport headers, and refuses what
// ParseCopyHeader refuses and a kind that fan-out does not list.
func (v CopyHeader) Encode() (map[string][]string, error) {
${wordGuards(HEADER_FORMS, "CopyHeader")}lines := make(map[string][]string, ${headers.length})
${headers
  .map((field) => {
    const write = `lines[${constant(field)}] = []string{${goPlainText(field, `v.${field.go}`)}}`;
    const condition = writeCondition(HEADER_FORMS, "CopyHeader", field);
    return condition === "true" ? write : `if ${condition} { ${write} }`;
  })
  .join("\n")}
if _, err := ParseCopyHeader(lines); err != nil { return nil, err }
return lines, nil
}

${renderGoForms(copy.COPY_WIRE_FORMS, DOCS, {
  RemovalBody: "exported",
  FanoutGap: "exported",
  CopyBody: "hidden",
})}
`;
  return `// Code generated by packages/contracts/scripts/gen-go.ts (gen-go-envoy-native-copy.ts) from
// src/envoy-native-copy.ts. DO NOT EDIT.

package native

${goImports(body)}

${body}`;
}
