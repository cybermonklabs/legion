import * as fanout from "../src/envoy-native-fanout";
import { goNamedValues } from "./gen-go-words";

export function renderEnvoyNativeFanoutGo(): string {
  const constants = Object.entries(fanout)
    .filter(([name, value]) => /^[A-Z][A-Z0-9_]*$/.test(name) && typeof value === "number")
    .map(
      ([name, value]) =>
        `${name
          .toLowerCase()
          .split("_")
          .map((part) => part[0]!.toUpperCase() + part.slice(1))
          .join("")} = ${value}`
    )
    .join("\n");
  const forms = Object.entries(fanout.FANOUT_WIRE_FORMS)
    .map(([name, fields]) => {
      const required = fields
        .filter((field) => !("optional" in field) && !("copy" in field))
        .map((field) => JSON.stringify(field.name))
        .join(", ");
      const optional = fields
        .filter((field) => "optional" in field || "copy" in field)
        .map((field) => JSON.stringify(field.name))
        .join(", ");
      const read = fields
        .map((field) => {
          const k = JSON.stringify(field.name);
          let expression: string;
          switch (field.kind) {
            case "true":
              expression = `r.boolean(${k})`;
              break;
            case "uint":
              expression = `fanoutDecimal(r, ${k}, false)`;
              break;
            case "time":
              expression = `int64(fanoutDecimal(r, ${k}, true))`;
              break;
            case "stream":
              expression = `r.streamIdentity(${k})`;
              break;
            case "id":
              expression = `r.matching(${k}, isRandomID, "a random id")`;
              break;
            case "prior_id":
              expression = `r.matching(${k}, func(s string) bool { return s == "" || isRandomID(s) }, "a random id or empty")`;
              break;
            case "digest":
              expression = `r.matching(${k}, isDigestHex, "a digest")`;
              break;
            case "message":
              expression = `r.matching(${k}, ValidCopyMessageID, "a copy message id")`;
              break;
            case "process":
              expression = `r.text(${k}, FanoutProcessMaxBytes, true)`;
              break;
            case "list_text":
              expression = `fanoutListText(r, ${k})`;
              break;
            case "behind_reason":
              expression = `r.matching(${k}, func(s string) bool { return slices.Contains(fanoutBehindReasons, s) }, "a behind reason")`;
              break;
            case "steps":
              expression = `fanoutSteps(r, ${k})`;
              break;
            default:
              expression = `read${field.kind}(r.object(${k}, r.fields[${k}]))`;
          }
          const assignment = `v.${field.go} = ${expression}`;
          if ("copy" in field) {
            if (field.copy === "only")
              return `if v.Copy > 0 { ${assignment} } else if r.has(${k}) { var zero string; if !r.decode(${k}, &zero, "zero before the first copy") || zero != ${field.kind === "uint" || field.kind === "time" ? '"0"' : '""'} { r.fail("%s is set before the first copy", ${k}) } }`;
            return `if v.Copy > 0 || r.has(${k}) { ${assignment} }`;
          }
          if (field.kind === "true")
            return `if r.has(${k}) { ${assignment}; if !v.${field.go} { r.fail("%s must be true when present",${k}) } }`;
          if (field.kind === "steps" && name === "FanoutRow")
            return `${assignment}; if v.Copy == 0 && len(v.Steps) != 0 { r.fail("steps are set before the first copy") }`;
          if (field.name === "copy")
            return `${assignment}; if v.Copy > 0 { r.required(${fields
              .filter((part) => "copy" in part)
              .map((part) => JSON.stringify(part.name))
              .join(",")}) }`;
          if ("optional" in field && field.kind === "time")
            return `if r.has(${k}) { v.${field.go} = new(${expression}) }`;
          return "optional" in field ? `if r.has(${k}) { ${assignment} }` : assignment;
        })
        .join("\n");
      const write = fields
        .map((field) => {
          const k = JSON.stringify(field.name);
          let statement: string;
          switch (field.kind) {
            case "true":
              statement = `o.boolean(${k}, v.${field.go})`;
              break;
            case "uint":
              statement = `o.text(${k}, strconv.FormatUint(v.${field.go}, 10))`;
              break;
            case "time":
              statement = `o.text(${k}, strconv.FormatInt(v.${field.go}, 10))`;
              break;
            case "list_text":
              statement = `o.raw(${k}, v.${field.go})`;
              break;
            case "steps":
              statement = `o.raw(${k}, markList(v.${field.go}, func(n uint64) []byte { return appendJSONString(nil, strconv.FormatUint(n, 10)) }))`;
              break;
            case "FanoutListEntry":
            case "FanoutSubagentBeforeList":
              statement = `o.raw(${k}, write${field.kind}(v.${field.go}))`;
              break;
            default:
              statement = `o.text(${k}, v.${field.go})`;
          }
          if ("copy" in field)
            return field.copy === "only"
              ? `if v.Copy > 0 { ${statement} }`
              : `if v.Copy > 0 || v.${field.go} != "" { ${statement} }`;
          if (field.kind === "true") return `if v.${field.go} { ${statement} }`;
          if ("optional" in field && field.kind === "time")
            return `if v.${field.go} != nil { o.text(${k}, strconv.FormatInt(*v.${field.go}, 10)) }`;
          return "optional" in field ? `if v.${field.go} != nil { ${statement} }` : statement;
        })
        .join("\n");
      const root = !["FanoutListEntry", "FanoutSubagentBeforeList"].includes(name);
      return `// ${name} is a fan-out checkpoint value or one of its named parts.
type ${name} struct {
${fields
  .map((field) => {
    const type =
      field.kind === "uint"
        ? "uint64"
        : field.kind === "time"
          ? "optional" in field
            ? "*int64"
            : "int64"
          : field.kind === "steps"
            ? "[]uint64"
            : field.kind === "true"
              ? "bool"
              : field.kind === "list_text"
                ? "json.RawMessage"
                : field.kind.startsWith("Fanout")
                  ? `*${field.kind}`
                  : "string";
    return `${field.go} ${type} \`json:"${field.name}${"optional" in field ? ",omitempty" : ""}"\``;
  })
  .join("\n")}
}

func read${name}(r *recordReader) *${name} {
r.keys([]string{${required}}${optional ? `, ${optional}` : ""})
v := new(${name})
${read}
return v
}

func write${name}(v *${name}) []byte {
o := newMarkObject()
${write}
return o.bytes()
}
${
  root
    ? `
// Decode${name} reads the stored fan-out value.
func Decode${name}(raw []byte) (${name}, error) {
r := readRecord("${name}", raw, ${name}MaxBytes)
v := read${name}(r)
return *v, r.failed()
}

// Encode encodes a fan-out value and refuses an invalid field.
func (v ${name}) Encode() ([]byte, error) {
${name === "FanoutRow" ? `if v.Copy == 0 && (v.StoredAt != 0 || v.LogID != "" || v.LogSeq != 0 || v.MessageID != "" || v.Change != 0 || v.FromChange != 0 || len(v.Steps) != 0) { return nil, fmt.Errorf("native: copy fields are set before the first copy") }` : ""}
return checked(write${name}(&v), Decode${name})
}
`
    : ""
}`;
    })
    .join("\n");
  return `// Code generated by packages/contracts/scripts/gen-go.ts (gen-go-envoy-native-fanout.ts) from
// src/envoy-native-fanout.ts. DO NOT EDIT.

package native

import (
"encoding/json"
"fmt"
"slices"
"strconv"
)

// The byte bounds of fan-out's keys and stored values.
const (
${constants}
)

// The reasons that a session's copies wait.
const (
${goNamedValues("FanoutBehind", fanout.FANOUT_BEHIND_REASONS)}
)
var fanoutBehindReasons = []string{${fanout.FANOUT_BEHIND_REASONS.map((s) => JSON.stringify(s)).join(",")}}
var fanoutLossStores = []string{${fanout.FANOUT_LOSS_STORES.map((s) => JSON.stringify(s)).join(",")}}

// FanoutLossKey names the loss value of the log or mailbox stream.
func FanoutLossKey(store string) (string, error) {
if !slices.Contains(fanoutLossStores,store) { return "",fmt.Errorf("native: fanout loss store must be log or mailboxes") }
return "loss."+store,nil
}

func fanoutKey(prefix string, slice int, session string) (string, error) {
if slice < 0 || slice >= FanoutSlices { return "", fmt.Errorf("native: fanout slice %d is not from 0 to %d", slice, FanoutSlices-1) }
if (prefix == "newest" || prefix == "behind") && !ValidNativeSessionID(session) { return "", fmt.Errorf("native: fanout session is not a native session id") }
key := prefix + "." + strconv.Itoa(slice)
if prefix == "newest" || prefix == "behind" { key += "." + session }
if len(key) > FanoutKeyMaxBytes { return "", fmt.Errorf("native: fanout key is too long") }
return key, nil
}

${[
  ["Row", "newest", true],
  ["Behind", "behind", true],
  ["Place", "place", false],
  ["Owner", "owner", false],
  ["Sign", "sign", false],
]
  .map(
    ([
      kind,
      prefix,
      session,
    ]) => `// Fanout${kind}Key names the ${String(kind).toLowerCase()} value in FanoutBucket.
func Fanout${kind}Key(slice int${session ? ", session string" : ""}) (string, error) { return fanoutKey("${prefix}", slice, ${session ? "session" : '\"\"'}) }`
  )
  .join("\n")}

func fanoutDecimal(r *recordReader, key string, timestamp bool) uint64 {
var text string
if !r.decode(key, &text, "canonical decimal text") { return 0 }
v, ok := ParseSequence(text)
if !ok || timestamp && v > 9223372036854775807 { r.fail("%s is not canonical decimal text", key) }
return v
}

func fanoutListText(r *recordReader, key string) json.RawMessage {
value := r.fields[key]
if !json.Valid(value) { r.fail("list is not valid JSON") }
if len(value) > SessionListMaxBytes { r.fail("list exceeds the stored-list byte limit") }
return value
}

func fanoutSteps(r *recordReader, key string) []uint64 {
items := r.array(key)
if len(items) > FanoutStepsMax { r.fail("steps lists more than %d copies", FanoutStepsMax); return nil }
values := make([]uint64, len(items))
for i, raw := range items {
sub := &recordReader{what:r.what, err:r.err, fields:map[string]json.RawMessage{"step":raw}}
values[i] = fanoutDecimal(sub, "step", false)
}
return values
}

${forms}
`;
}
