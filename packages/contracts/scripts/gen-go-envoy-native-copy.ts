import * as copy from "../src/envoy-native-copy";
import { goImports, renderGoForms } from "./gen-go-envoy-native-forms";
import { checkListed, goConstBlock, goWordList } from "./gen-go-words";

const BOUNDS: Readonly<Record<string, readonly [string, number]>> = {
  COPY_TEXT_MAX_BYTES: ["CopyTextMaxBytes", copy.COPY_TEXT_MAX_BYTES],
  COPY_MENTION_KEYS_MAX_BYTES: ["CopyMentionKeysMaxBytes", copy.COPY_MENTION_KEYS_MAX_BYTES],
  COPY_BODY_MAX_BYTES: ["CopyBodyMaxBytes", copy.COPY_BODY_MAX_BYTES],
  COPY_HEADER_BLOCK_MAX_BYTES: ["CopyHeaderBlockMaxBytes", copy.COPY_HEADER_BLOCK_MAX_BYTES],
  FANOUT_GAP_HEADER_MAX_BYTES: ["FanoutGapHeaderMaxBytes", copy.FANOUT_GAP_HEADER_MAX_BYTES],
  FANOUT_GAP_MAX_BYTES: ["FanoutGapMaxBytes", copy.FANOUT_GAP_MAX_BYTES],
};
const HEADERS: Readonly<Record<string, readonly [string, string]>> = {
  COPY_HEADER_MAILBOX_ID: ["CopyHeaderMailboxID", copy.COPY_HEADER_MAILBOX_ID],
  COPY_HEADER_MAILBOX_BEFORE: ["CopyHeaderMailboxBefore", copy.COPY_HEADER_MAILBOX_BEFORE],
  COPY_HEADER_LOG_SEQ: ["CopyHeaderLogSeq", copy.COPY_HEADER_LOG_SEQ],
  COPY_HEADER_LOG_ID: ["CopyHeaderLogID", copy.COPY_HEADER_LOG_ID],
  COPY_HEADER_LIST_SEQ: ["CopyHeaderListSeq", copy.COPY_HEADER_LIST_SEQ],
  COPY_HEADER_MESSAGE_ID: ["CopyHeaderMessageID", copy.COPY_HEADER_MESSAGE_ID],
  COPY_HEADER_KIND: ["CopyHeaderKind", copy.COPY_HEADER_KIND],
  COPY_HEADER_LOG_TIME: ["CopyHeaderLogTime", copy.COPY_HEADER_LOG_TIME],
  COPY_HEADER_CHANGE: ["CopyHeaderChange", copy.COPY_HEADER_CHANGE],
};
const TABLES = [
  "COPY_KINDS",
  "COPY_PUBLISHERS",
  "FANOUT_GAP_REASONS",
  "COPY_HEADER_FIELDS",
  "COPY_WIRE_FORMS",
];

const DOCS = {
  CopyBody:
    "CopyBody is the body of a stored copy: the fields of a page's copy that no header carries. A project_removed word's body holds FirstAt and OriginProject alone (DecodeCopyBody).",
  FanoutGap:
    "FanoutGap is the body of a gap entry: mail may be missing, and no source copy is named.",
};

type HeaderField = (typeof copy.COPY_HEADER_FIELDS)[number] & { readonly gap?: true };

function headerConstant(field: HeaderField): string {
  const entry = Object.values(HEADERS).find(([, header]) => header === field.header);
  if (entry === undefined) throw new Error(`${field.header} has no Go name`);
  return entry[0];
}

function headerType(field: HeaderField): string {
  return field.kind === "uint" ? "uint64" : field.kind === "time" ? "int64" : "string";
}

function headerText(field: HeaderField): string {
  const value = `h.${field.go}`;
  return field.kind === "uint"
    ? `strconv.FormatUint(${value}, 10)`
    : field.kind === "time"
      ? `strconv.FormatInt(${value}, 10)`
      : value;
}

function headerParse(field: HeaderField): string {
  const name = headerConstant(field);
  const invalid = `return h, fmt.Errorf("native: invalid %s", ${name})`;
  const value = `h.${field.go}`;
  let parse: string;
  switch (field.kind) {
    case "uint":
      parse = `n, ok := ParseSequence(text)\nif !ok { ${invalid} }\n${value} = n`;
      break;
    case "time":
      parse = `n, ok := ParseSequence(text)\nif !ok || n > math.MaxInt64 { ${invalid} }\n${value} = int64(n)`;
      break;
    case "store":
      parse = `if !ValidStoreIdentity(text) { ${invalid} }\n${value} = text`;
      break;
    case "digest":
      parse = `if !isDigestHex(text) { ${invalid} }\n${value} = text`;
      break;
    case "kind":
      parse = `if !slices.Contains(copyKinds, text) { ${invalid} }\n${value} = text`;
      break;
  }
  const read = `text, err := copyHeaderValue(values, ${name})\nif err != nil { return h, err }\n${parse}`;
  return field.gap
    ? `{\n${read}\n}`
    : `if gap {\nif _, ok := values[strings.ToLower(${name})]; ok { return h, fmt.Errorf("native: gap header forbids %s", ${name}) }\n} else {\n${read}\n}`;
}

export function renderEnvoyNativeCopyGo(): string {
  checkListed("src/envoy-native-copy.ts", copy, [
    ...Object.keys(BOUNDS),
    ...Object.keys(HEADERS),
    ...TABLES,
  ]);
  const headers: readonly HeaderField[] = copy.COPY_HEADER_FIELDS;
  const body = `${goConstBlock(
    "// The bounds of a stored copy's text, its mention keys and body, and of a copy's and a gap\n// entry's header block and a gap entry's body, each derived in src/envoy-native-copy.ts.",
    Object.values(BOUNDS)
  )}
${goConstBlock(
  "// The headers of a stored copy. Generated from COPY_HEADER_FIELDS.",
  Object.values(HEADERS)
)}
// The kinds of a stored copy (Envoy-Kind). Generated from COPY_KINDS.
${goWordList("CopyKind", "copyKinds", "kind", "COPY_KINDS", copy.COPY_KINDS)}

// CopyHeader names a stored mailbox copy or a gap entry. A gap entry carries ${headers
    .filter((field) => field.gap)
    .map((field) => field.go)
    .join(", ")} alone, and the others are zero.
type CopyHeader struct {
${headers.map((field) => `\t${field.go} ${headerType(field)}`).join("\n")}
}

// Lines returns the headers of this copy, without transport headers.
func (h CopyHeader) Lines() map[string][]string {
lines := map[string][]string{
${headers
  .filter((field) => field.gap)
  .map((field) => `${headerConstant(field)}: {${headerText(field)}},`)
  .join("\n")}
}
if h.Kind != CopyKindGap {
${headers
  .filter((field) => !field.gap)
  .map((field) => `lines[${headerConstant(field)}] = []string{${headerText(field)}}`)
  .join("\n")}
}
return lines
}

// ParseCopyHeader refuses missing, doubled and malformed copy headers, and a gap entry's header
// that carries a field it does not hold.
func ParseCopyHeader(lines map[string][]string) (CopyHeader, error) {
var h CopyHeader
values, err := copyHeaderValues(lines)
if err != nil { return h, err }
gap := slices.Equal(values[strings.ToLower(CopyHeaderKind)], []string{CopyKindGap})
${headers.map(headerParse).join("\n")}
return h, nil
}

${renderGoForms(copy.COPY_WIRE_FORMS, DOCS, ["FanoutGap"])}
`;
  return `// Code generated by packages/contracts/scripts/gen-go.ts (gen-go-envoy-native-copy.ts) from
// src/envoy-native-copy.ts. DO NOT EDIT.

package native

${goImports(body)}

${body}`;
}
