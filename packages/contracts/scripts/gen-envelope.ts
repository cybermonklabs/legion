import { goBlankPattern } from "../src/go-blank";

type OldForm = { form: string | null; read?: string | boolean };

type Property = {
  $ref?: string;
  type?: string;
  enum?: (string | boolean)[];
  minimum?: number;
  maximum?: number;
  minLength?: number;
  pattern?: string;
  required?: string[];
  properties?: Record<string, Property>;
  items?: Property;
  additionalProperties?: Property | boolean;
  not?: Pick<Property, "required">;
  "x-go-type"?: string;
  "x-old-forms"?: OldForm[];
  "x-time"?: string;
};

const TEXT_PATTERN = goBlankPattern.source.replace(/^\^\[(.+)\]\*\$$/u, "[^$1]");

/** The schema with each `$ref` to its `$defs` written out, so a renderer reads one shape. */
export function readEnvelopeSchema(
  schema: Property & { $defs?: Record<string, Property> }
): Property {
  const { $defs = {}, ...root } = schema;
  const read = (prop: Property): Property => {
    const { $ref, ...own } = prop;
    const shared = $ref === undefined ? {} : $defs[$ref.replace("#/$defs/", "")];
    if (!shared) throw new Error(`the envelope schema defines no ${$ref}`);
    const all: Property = { ...shared, ...own };
    if (all.pattern !== undefined && all.pattern !== TEXT_PATTERN) {
      throw new Error(
        `an envelope pattern is not the one of text that is not blank: ${TEXT_PATTERN}`
      );
    }
    if (all.properties) {
      all.properties = Object.fromEntries(
        Object.entries(all.properties).map(([key, child]) => [key, read(child)])
      );
    }
    if (all.items) all.items = read(all.items);
    if (typeof all.additionalProperties === "object") {
      all.additionalProperties = read(all.additionalProperties);
    }
    return all;
  };
  return read(root);
}

function integerBounds(prop: Property): { minimum: number; maximum: number } {
  const { minimum, maximum } = prop;
  if (minimum === undefined || maximum === undefined) {
    throw new Error(`an envelope integer states no bounds: ${JSON.stringify(prop)}`);
  }
  return { minimum, maximum };
}

export function integerRule(prop: Pick<Property, "minimum" | "maximum" | "x-time">): string {
  const unit = prop["x-time"] === undefined ? "" : ` of ${prop["x-time"]},`;
  return `must be a whole number${unit} from ${prop.minimum} to ${prop.maximum}`;
}

function zodFormat(prop: Property): string {
  return `z.number().refine(Number.isInteger).min(${prop.minimum})`;
}

function zodString(prop: Property): string {
  const { minLength = 0, pattern } = prop;
  if (pattern === undefined && minLength > 0) throw new Error("an envelope text has no pattern");
  return `z.string()${pattern === undefined ? "" : ".regex(TEXT)"}${
    minLength > 1 ? `.regex(/^.{${minLength}}/su)` : ""
  }`;
}

function zodEnum(prop: Property, values: (string | boolean)[]): string {
  const oldForms = prop["x-old-forms"] ?? [];
  if (values.every((item) => typeof item === "string") && !oldForms.length) {
    return `z.enum(${JSON.stringify(values)})`;
  }
  const taken = `z.literal(${JSON.stringify([...values, ...oldForms.map(({ form }) => form)])})`;
  if (!oldForms.length) return taken;
  const reads = oldForms
    .map(
      ({ form, read }) =>
        `value === ${JSON.stringify(form)} ? ${read === undefined ? "undefined" : JSON.stringify(read)} : `
    )
    .join("");
  return `${taken}.transform((value) => ${reads}value)`;
}

function zod(prop: Property, root = false): string {
  if (prop.enum) return zodEnum(prop, prop.enum);
  if (prop.type === "object") {
    if (prop.properties) {
      const required = new Set(prop.required);
      return `z.object({${Object.entries(prop.properties)
        .map(
          ([key, child]) =>
            `${key}: ${root && key === "format" ? zodFormat(child) : zod(child)}${required.has(key) ? "" : ".optional()"}`
        )
        .join(",\n")}})`;
    }
    if (typeof prop.additionalProperties === "object") {
      return `z.record(z.string(), ${zod(prop.additionalProperties)})`;
    }
    throw new Error("envelope object has no shape");
  }
  if (prop.type === "array" && prop.items) return `z.array(${zod(prop.items)})`;
  if (prop.type === "string") return zodString(prop);
  if (prop.type === "integer") {
    const { minimum, maximum } = integerBounds(prop);
    if (prop["x-time"] === undefined) return `z.number().int().min(${minimum}).max(${maximum})`;
    const why = JSON.stringify(integerRule(prop));
    return `z.number().int(${why}).min(${minimum}, ${why}).max(${maximum}, ${why})`;
  }
  throw new Error(`unsupported envelope property ${JSON.stringify(prop)}`);
}

export function renderEnvelopeTypescript(schema: Property): string {
  const absent = Object.entries(schema.properties ?? {})
    .filter(([, prop]) => prop["x-old-forms"]?.some(({ read }) => read === undefined))
    .map(([key]) => `  if (envelope.${key} === undefined) delete envelope.${key};\n`)
    .join("");
  const exclusive = schema.not?.required ?? [];
  const conflict =
    exclusive.length === 0
      ? ""
      : `  if (${exclusive.map((key) => `envelope.${key} !== undefined`).join(" && ")}) throw new TypeError(${JSON.stringify("cannot combine " + exclusive.join(" and "))});\n`;
  return `// Code generated by scripts/gen-go.ts from schemas/envelope.schema.json. DO NOT EDIT.
// biome-ignore-all format: Schema expressions retain their source order.
import { z } from "zod";
import { checkGoDepth } from "./envoy-native-text";
import { lazySchema } from "./lazy-schema";

const TEXT = /${TEXT_PATTERN}/u;
export const EXPECTS_REPLY_VALUES = ${JSON.stringify(schema.properties?.expects_reply?.enum)} as const;
export const ENVELOPE_SOURCES = ${JSON.stringify(schema.properties?.source?.enum)} as const;
export const ENVELOPE_URGENCIES = ${JSON.stringify(schema.properties?.urgency?.enum)} as const;
export const EnvelopeSchema = /* @__PURE__ */ lazySchema("EnvelopeSchema", () => ${zod(schema, true)});
export type Envelope = z.infer<typeof EnvelopeSchema>;

export class UnsupportedEnvelopeFormatError extends Error {
  constructor(readonly format: number) {
    super(\`unsupported envelope format \${format}\`);
    this.name = "UnsupportedEnvelopeFormatError";
  }
}

export function decodeEnvelope(body: string): Envelope & { format: number } {
  checkGoDepth(body);
  const value: unknown = JSON.parse(body);
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    throw new TypeError("envelope must be an object");
  }
  const format = "format" in value ? value.format : 1;
  if (typeof format !== "number" || !Number.isInteger(format) || format < 1) {
    throw new TypeError("envelope format must be a JSON integer of at least 1");
  }
  if (format > 1) throw new UnsupportedEnvelopeFormatError(format);
  const envelope = { ...EnvelopeSchema.parse(value), format };
${conflict}${absent}  return envelope;
}
`;
}

function goShape(prop: Property, key?: string, required = false): string {
  const fields: string[] = [];
  if (key !== undefined) fields.push(`key: ${JSON.stringify(key)}`);
  if (required) fields.push("required: true");
  fields.push(`kind: ${JSON.stringify(prop.type ?? "enum")}`);
  if (prop.pattern !== undefined) fields.push("text: true");
  if ((prop.minLength ?? 0) > 1) fields.push(`minLength: ${prop.minLength}`);
  if (prop.type === "integer") {
    const { minimum, maximum } = integerBounds(prop);
    fields.push(
      `minimum: ${minimum}, maximum: ${maximum}, rule: ${JSON.stringify(integerRule(prop))}`
    );
  }
  if (prop.enum) {
    fields.push(
      `values: []string{${prop.enum.map((value) => JSON.stringify(JSON.stringify(value))).join(",")}}`
    );
  }
  if (prop["x-old-forms"]) {
    fields.push(
      `oldForms: map[string]string{${prop["x-old-forms"]
        .map(
          ({ form, read }) =>
            `${JSON.stringify(JSON.stringify(form))}: ${JSON.stringify(read === undefined ? "" : JSON.stringify(read))}`
        )
        .join(",")}}`
    );
  }
  if (prop.properties) {
    const needed = new Set(prop.required);
    fields.push(
      `fields: []envelopeShape{\n${Object.entries(prop.properties)
        .filter(([name]) => key !== undefined || name !== "format")
        .map(([name, child]) => `{${goShape(child, name, needed.has(name))}},`)
        .join("\n")}\n}`
    );
  }
  if (prop.items) fields.push(`items: &envelopeShape{${goShape(prop.items)}}`);
  if (typeof prop.additionalProperties === "object") {
    fields.push(`items: &envelopeShape{${goShape(prop.additionalProperties)}}`);
  }
  return fields.join(", ");
}

export function renderEnvelopeDecoderGo(schema: Property): string {
  const sources = (schema.properties?.source?.enum ?? []).map((source) => JSON.stringify(source));
  if (sources.length === 0) throw new Error("the envelope schema names no source");
  return `
// EnvelopeSources is every source an envelope may carry, as the envelope's schema lists them.
func EnvelopeSources() []string {
 return []string{${sources.join(", ")}}
}

// ErrEnvelopeFormat is the refusal of a format that is no JSON integer of at least one. It names no value.
var ErrEnvelopeFormat = errors.New("envelope format must be a JSON integer of at least 1")

// EnvelopeFormat is a JSON integer of at least one; zero represents an omitted field in a typed envelope.
type EnvelopeFormat float64

func (f EnvelopeFormat) Validate() error {
 if f != 0 && (f < 1 || math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) || math.Trunc(float64(f)) != float64(f)) {
  return ErrEnvelopeFormat
 }
 return nil
}

func (f *EnvelopeFormat) UnmarshalJSON(raw []byte) error {
 var value float64
 if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &value) != nil || value < 1 || math.Trunc(value) != value {
  return ErrEnvelopeFormat
 }
 *f = EnvelopeFormat(value)
 return nil
}

// encoding/json chooses the first case-insensitive match when there is no exact match.
// This zero-sized sink precedes fields that require exact spelling without giving Envelope a
// UnmarshalJSON method that would also take over its embedding response types.
type ignoredEnvelopeField struct{}

func (*ignoredEnvelopeField) UnmarshalJSON([]byte) error { return nil }

// UnsupportedEnvelopeFormatError means the body waits for a reader of Format, not a dead letter.
type UnsupportedEnvelopeFormatError = native.UnsupportedEnvelopeFormatError

// DecodeEnvelope is the envelope whose fields native.ReadEnvelope reads from body, so a stored
// message means the same to it, to StatedSender and to the TypeScript readers.
func DecodeEnvelope(body []byte) (Envelope, error) {
 fields, err := native.ReadEnvelope(body)
 if err != nil { return Envelope{}, err }
 item := Envelope{Format: 1}
 for key, raw := range fields {
  if err := json.Unmarshal(raw, item.field(key)); err != nil { return Envelope{}, fmt.Errorf("envelope %s: %w", key, err) }
 }
 return item, nil
}
`;
}

export function renderEnvelopeReaderGo(schema: Property): string {
  const exclusive = schema.not?.required ?? [];
  const conflict =
    exclusive.length === 0
      ? ""
      : ` if ${exclusive.map((key) => `fields[${JSON.stringify(key)}] != nil`).join(" && ")} { return nil, errors.New(${JSON.stringify("malformed envelope: cannot combine " + exclusive.join(" and "))}) }\n`;
  return `// Code generated by packages/contracts/scripts/gen-go.ts (gen-envelope.ts) from
// schemas/envelope.schema.json. DO NOT EDIT.

package native

import (
 "bytes"
 "encoding/json"
 "errors"
 "fmt"
 "maps"
 "math"
 "math/bits"
 "slices"
 "strconv"
 "strings"
 "unicode/utf16"
 "unicode/utf8"
)

type envelopeShape struct {
 key string
 required bool
 kind string
 text bool
 minLength int
 minimum, maximum float64
 rule string
 values []string
 oldForms map[string]string
 fields []envelopeShape
 items *envelopeShape
}

var envelopeWireShape = envelopeShape{${goShape(schema)}}

// UnsupportedEnvelopeFormatError means the body waits for a reader of Format, not a dead letter.
type UnsupportedEnvelopeFormatError struct { Format float64 }

func (e *UnsupportedEnvelopeFormatError) Error() string { return fmt.Sprintf("unsupported envelope format %v", e.Format) }

// ReadEnvelope is the declared fields of body, an envelope of format 1, by their exact keys, the last
// of a repeated key counting. Each value is in the one form a sender writes: an integer in plain
// decimal, an old form as the value it stands for, and an object without the keys its schema does
// not declare. It reads and refuses what the TypeScript decodeEnvelope reads. It judges format first,
// so a body of a higher format is an UnsupportedEnvelopeFormatError whatever else it holds.
func ReadEnvelope(body []byte) (map[string]json.RawMessage, error) {
 if !utf8.Valid(body) { return nil, errors.New("malformed envelope: it is not UTF-8") }
 if !json.Valid(body) { return nil, errors.New("malformed envelope: it is not JSON") }
 members, ok := jsObjectMembers(body)
 if !ok { return nil, errors.New("malformed envelope: it is no JSON object") }
 if raw, present := members["format"]; present {
  format, ok := jsNumber(raw.value)
  if !ok || format < 1 || math.Trunc(format) != format {
   return nil, errors.New("malformed envelope: format is no whole number of at least 1")
  }
  if format > 1 { return nil, &UnsupportedEnvelopeFormatError{Format: format} }
 }
 fields, problem := envelopeWireShape.readFields(members)
 if problem != "" { return nil, fmt.Errorf("malformed envelope: %s", problem) }
${conflict} return fields, nil
}

func (s envelopeShape) readFields(members map[string]jsMember) (map[string]json.RawMessage, string) {
 fields := make(map[string]json.RawMessage, len(members))
 for _, field := range s.fields {
  member, present := members[field.key]
  if !present {
   if field.required { return nil, field.key + " is missing" }
   continue
  }
  value, problem := field.read(member.value)
  if problem != "" { return nil, field.key + problem }
  if len(value) > 0 { fields[field.key] = value }
 }
 return fields, ""
}

func (s envelopeShape) read(raw json.RawMessage) (json.RawMessage, string) {
 raw = bytes.TrimSpace(raw)
 if s.kind == "enum" || s.kind == "boolean" && len(s.values) != 0 { return s.readWord(raw) }
 if string(raw) == "null" { return nil, " is null" }
 switch s.kind {
 case "string":
  var value string
  if json.Unmarshal(raw, &value) != nil { return nil, " is no string" }
  if s.text && strings.TrimSpace(value) == "" { return nil, " is blank" }
  if utf8.RuneCountInString(value) < s.minLength { return nil, " is shorter than " + strconv.Itoa(s.minLength) + " characters" }
  if len(s.values) > 0 { return s.readWord(raw) }
  return raw, ""
 case "integer":
  value, ok := jsNumber(raw)
  if !ok || math.Trunc(value) != value || value < s.minimum || value > s.maximum {
   return nil, " " + s.rule
  }
  return strconv.AppendInt(nil, int64(value), 10), ""
 case "array":
  var values []json.RawMessage
  if json.Unmarshal(raw, &values) != nil { return nil, " is no list" }
  for i, value := range values {
   read, problem := s.items.read(value)
   if problem != "" { return nil, "[" + strconv.Itoa(i) + "]" + problem }
   values[i] = read
  }
  return joinJSON('[', values, ']'), ""
 }
 members, ok := jsObjectMembers(raw)
 if !ok { return nil, " is no object" }
 if s.items != nil { return s.readRecord(members) }
 fields, problem := s.readFields(members)
 if problem != "" { return nil, "." + problem }
 pairs := make([]json.RawMessage, 0, len(fields))
 for _, field := range s.fields {
  if value, present := fields[field.key]; present { pairs = append(pairs, slices.Concat(strconv.AppendQuote(nil, field.key), []byte{':'}, value)) }
 }
 return joinJSON('{', pairs, '}'), ""
}

func (s envelopeShape) readWord(raw json.RawMessage) (json.RawMessage, string) {
 word := string(raw)
 if len(raw) > 0 && raw[0] == '"' { word = strconv.Quote(jsString(raw)) }
 if slices.Contains(s.values, word) { return json.RawMessage(word), "" }
 if read, old := s.oldForms[word]; old { return json.RawMessage(read), "" }
 return nil, " is none of " + strings.Join(s.values, ", ")
}

func (s envelopeShape) readRecord(members map[string]jsMember) (json.RawMessage, string) {
 pairs := make([]json.RawMessage, 0, len(members))
 for _, key := range slices.Sorted(maps.Keys(members)) {
  if key == "__proto__" { continue }
  value, problem := s.items.read(members[key].value)
  if problem != "" { return nil, " holds a value that" + problem }
  pairs = append(pairs, slices.Concat(members[key].key, []byte{':'}, value))
 }
 return joinJSON('{', pairs, '}'), ""
}

func joinJSON(first byte, parts []json.RawMessage, last byte) json.RawMessage {
 joined := json.RawMessage{first}
 for i, part := range parts {
  if i > 0 { joined = append(joined, ',') }
  joined = append(joined, part...)
 }
 return append(joined, last)
}

type jsMember struct { key, value json.RawMessage }

// jsObjectMembers is the JSON object raw's members as JSON.parse keeps them: the last value of each
// key, a key being its UTF-16 text (jsString). A map that encoding/json fills would merge two keys
// that differ only in a lone surrogate, which it reads as U+FFFD, where a record that zod reads
// checks both.
func jsObjectMembers(raw json.RawMessage) (map[string]jsMember, bool) {
 decoder := json.NewDecoder(bytes.NewReader(raw))
 if token, err := decoder.Token(); err != nil || token != json.Delim('{') { return nil, false }
 members := map[string]jsMember{}
 for decoder.More() {
  start := decoder.InputOffset()
  if _, err := decoder.Token(); err != nil { return nil, false }
  key := raw[start:decoder.InputOffset()]
  key = key[bytes.IndexByte(key, '"'):]
  var value json.RawMessage
  if decoder.Decode(&value) != nil { return nil, false }
  members[jsString(key)] = jsMember{key: key, value: value}
 }
 return members, true
}

func jsNumber(raw json.RawMessage) (float64, bool) {
 if len(raw) == 0 || raw[0] != '-' && (raw[0] < '0' || raw[0] > '9') { return 0, false }
 number, exponent, _ := strings.Cut(strings.ToLower(string(raw)), "e")
 unsigned := strings.TrimPrefix(number, "-")
 whole, fraction, _ := strings.Cut(unsigned, ".")
 digits := strings.TrimLeft(whole+fraction, "0")
 shift := decimalShift(len(digits), len(fraction), exponent)
 value, err := strconv.ParseFloat(number[:len(number)-len(unsigned)]+"0."+digits+"e"+strconv.Itoa(shift), 64)
 return value, err == nil
}

func decimalShift(digits, fraction int, exponent string) int {
 const pastEveryDouble = 400
 right, left := uint64(digits), uint64(fraction)
 if stated, negative := strings.CutPrefix(exponent, "-"); negative {
  left = addExponent(left, stated)
 } else {
  right = addExponent(right, strings.TrimPrefix(stated, "+"))
 }
 shift := int(min(max(right, left)-min(right, left), pastEveryDouble))
 if right < left { return -shift }
 return shift
}

func addExponent(length uint64, stated string) uint64 {
 exponent, _ := strconv.ParseUint(stated, 10, 64)
 sum, carry := bits.Add64(length, exponent, 0)
 if carry != 0 { return math.MaxUint64 }
 return sum
}

// jsString is the JSON string token as JSON.parse reads it, written as WTF-8: a lone surrogate
// keeps three bytes of its own, which no UTF-8 text holds, where encoding/json writes U+FFFD.
func jsString(token []byte) string {
 text := make([]byte, 0, len(token))
 for i := 1; i < len(token)-1; i++ {
  unit, escaped := escapedUnit(token, i)
  switch {
  case escaped:
   i += 5
   if low, ok := escapedUnit(token, i+1); ok && unit >= 0xd800 && unit <= 0xdbff && low >= 0xdc00 && low <= 0xdfff {
    unit = utf16.DecodeRune(unit, low)
    i += 6
   }
   if unit >= 0xd800 && unit <= 0xdfff {
    text = append(text, 0xe0|byte(unit>>12), 0x80|byte(unit>>6)&0x3f, 0x80|byte(unit)&0x3f)
   } else {
    text = utf8.AppendRune(text, unit)
   }
  case token[i] == '\\\\':
   i++
   switch token[i] {
   case 'b': text = append(text, '\\b')
   case 'f': text = append(text, '\\f')
   case 'n': text = append(text, '\\n')
   case 'r': text = append(text, '\\r')
   case 't': text = append(text, '\\t')
   default: text = append(text, token[i])
   }
  default:
   text = append(text, token[i])
  }
 }
 return string(text)
}
`;
}
