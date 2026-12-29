import type { FormField, Forms } from "../src/envoy-native-forms";
import { blockComment, goWordList } from "./gen-go-words";

/** The Go codecs of the forms of one table of src/envoy-native-forms.ts: each form's type, reader
 *  and writer, and for each form in `roots` Decode<Form> and an Encode that decodes what it wrote,
 *  with Go constants and lists of every field's words. The readers that the codecs call for each
 *  kind are hand-written in listenerwire/native/forms.go. */
export function renderGoForms(
  forms: Forms,
  docs: Readonly<Record<string, string>>,
  roots: readonly string[]
): string {
  for (const [name, fields] of Object.entries(forms))
    for (const field of fields)
      if (field.kind === "list" && !roots.includes(name))
        fail(`${name}.${field.name} is a list outside a root form, whose Encode checks it`);
  const types = Object.keys(forms).map((name) =>
    [
      goStruct(forms, name, docs[name] ?? fail(`${name} has no doc`)),
      readFunction(forms, name),
      writeFunction(forms, name),
      roots.includes(name) ? rootFunctions(forms, name) : "",
    ].join("\n")
  );
  return [goWords(forms), ...types].join("\n\n");
}

/** The Go constants and list of the words of each word field of `forms`. */
export function goWords(forms: Forms): string {
  const words = new Map<string, string>();
  for (const [name, fields] of Object.entries(forms)) {
    for (const field of fields) {
      if (field.words === undefined) continue;
      const prefix = field.wordPrefix ?? fail(`${name}.${field.name} names no wordPrefix`);
      words.set(
        prefix,
        goWordList(prefix, wordList(prefix), "word", `${name}'s ${field.name}`, field.words)
      );
    }
  }
  return [...words.values()].join("\n\n");
}

/** The packages that generated Go code calls. */
export function goImports(code: string): string {
  const used = [
    ["encoding/json", "json."],
    ["fmt", "fmt."],
    ["math", "math."],
    ["regexp", "regexp."],
    ["slices", "slices."],
    ["strconv", "strconv."],
    ["strings", "strings."],
  ].filter(([, prefix]) => code.includes(prefix as string));
  return `import (\n${used.map(([path]) => `\t${JSON.stringify(path)}`).join("\n")}\n)`;
}

function fail(message: string): never {
  throw new Error(message);
}

function wordList(prefix: string): string {
  return `${prefix[0]?.toLowerCase()}${prefix.slice(1)}Words`;
}

function fieldsOf(forms: Forms, name: string): readonly FormField[] {
  return forms[name] ?? fail(`${name} is no form of its table`);
}

function isForm(forms: Forms, field: FormField): boolean {
  return field.kind in forms;
}

function goType(forms: Forms, field: FormField): string {
  if (isForm(forms, field))
    return field.exactly === undefined ? `*${field.kind}` : `[${field.exactly}]${field.kind}`;
  switch (field.kind) {
    case "uint":
    case "seq":
    case "ms":
      return "uint64";
    case "time":
      return "int64";
    case "true":
      return "bool";
    case "uints":
      return "[]uint64";
    case "list":
      return "json.RawMessage";
    case "mentions":
      return "map[string]string";
    default:
      return "string";
  }
}

function nonZero(forms: Forms, field: FormField): string {
  const value = `v.${field.go}`;
  const type = goType(forms, field);
  if (type === "uint64" || type === "int64") return `${value} != 0`;
  if (type === "string") return `${value} != ""`;
  if (type === "bool") return value;
  if (type.startsWith("*") || type.startsWith("map")) return `${value} != nil`;
  if (type.startsWith("[]") || type === "json.RawMessage") return `len(${value}) != 0`;
  return `${value} != (${type}{})`;
}

function isZero(forms: Forms, field: FormField): string {
  const value = `v.${field.go}`;
  const type = goType(forms, field);
  if (type === "uint64" || type === "int64") return `${value} == 0`;
  if (type === "string") return `${value} == ""`;
  if (type === "bool") return `!${value}`;
  if (type.startsWith("*") || type.startsWith("map")) return `${value} == nil`;
  if (type.startsWith("[]") || type === "json.RawMessage") return `len(${value}) == 0`;
  return `${value} == (${type}{})`;
}

function named(fields: readonly FormField[], name: string): FormField {
  return fields.find((other) => other.name === name) ?? fail(`no field ${name}`);
}

function earlier(fields: readonly FormField[], field: FormField, name: string): FormField {
  const other = named(fields, name);
  if (fields.indexOf(other) >= fields.indexOf(field))
    fail(`${field.name} names ${name}, which does not stand before it`);
  return other;
}

function all(parts: readonly string[]): string {
  return parts.length === 0 ? "true" : parts.join(" && ");
}

function not(condition: string): string {
  return condition.startsWith("!") && !condition.includes("&&")
    ? condition.slice(1)
    : `!(${condition})`;
}

interface Standing {
  readonly allowed: string;
  readonly required: string;
  readonly loose?: string;
}

/** Where a field may stand and where it must, as Go conditions on the fields read before it. The
 *  reader tests a word field that `absentWith` names in the record, which it may not have read
 *  yet; the writer tests it in the value. */
function standing(forms: Forms, name: string, field: FormField, side: "read" | "write"): Standing {
  const fields = fieldsOf(forms, name);
  const open = field.when === undefined ? [] : [`v.${earlier(fields, field, field.when).go} > 0`];
  const unblocked: string[] = [];
  if (field.unless !== undefined)
    unblocked.push(isZero(forms, earlier(fields, field, field.unless)));
  if (field.absentWith !== undefined) {
    const [words, word] = field.absentWith;
    unblocked.push(
      side === "read"
        ? `!r.holds(${JSON.stringify(words)}, ${JSON.stringify(word)})`
        : `v.${named(fields, words).go} != ${JSON.stringify(word)}`
    );
  }
  const flag =
    field.optionalWith === undefined ? undefined : earlier(fields, field, field.optionalWith);
  return {
    allowed: all([...(field.kept ? [] : open), ...unblocked]),
    required: field.optional
      ? "false"
      : all([...open, ...unblocked, ...(flag === undefined ? [] : [isZero(forms, flag)])]),
    loose: flag === undefined ? undefined : nonZero(forms, flag),
  };
}

function isAlways(field: FormField): boolean {
  return (
    !field.optional &&
    field.when === undefined &&
    field.unless === undefined &&
    field.absentWith === undefined
  );
}

function bound(field: FormField): number {
  return field.max ?? fail(`${field.name} names no bound`);
}

function readExpression(field: FormField): string {
  const k = JSON.stringify(field.name);
  switch (field.kind) {
    case "uint":
      return `r.uintText(${k}, math.MaxUint64)`;
    case "seq":
      return `r.uintText(${k}, JSONSequenceMax)`;
    case "time":
      return `r.timeText(${k})`;
    case "ms":
      return `r.integer(${k}, JSONSequenceMax)`;
    case "store":
      return `r.matching(${k}, ValidStoreIdentity, "a store identity")`;
    case "stream":
      return `r.streamIdentity(${k})`;
    case "id":
      return `r.matching(${k}, isRandomID, "a random id")`;
    case "prior_id":
      return `r.matching(${k}, isPriorID, "a random id or empty")`;
    case "digest":
      return `r.digest(${k})`;
    case "text":
      return `r.text(${k}, ${bound(field)}, true)`;
    case "list":
      return `r.listObject(${k}, ${bound(field)})`;
    case "word":
      return `r.word(${k}, ${wordList(field.wordPrefix ?? fail(`${field.name} names no wordPrefix`))})`;
    case "true":
      return `r.boolean(${k})`;
    case "uints":
      return `r.uintTexts(${k}, ${bound(field)})`;
    case "mentions":
      return `r.mentions(${k}, ${bound(field)})`;
    case "subject":
      return `r.matching(${k}, validOriginSubject, "a subject")`;
    case "project":
      return `r.matching(${k}, validOriginProject, "a project key or empty")`;
    case "project_key":
      return `r.matching(${k}, projectKeyPattern.MatchString, "a project key")`;
    case "envelope":
      return `r.envelope(${k}, ${bound(field)})`;
    default:
      return fail(`${field.name} is of kind ${field.kind}, which is no field kind or form`);
  }
}

function readStatement(forms: Forms, name: string, field: FormField): string {
  const fields = fieldsOf(forms, name);
  const k = JSON.stringify(field.name);
  const value = `v.${field.go}`;
  const rules = standing(forms, name, field, "read");
  const checks: string[] = [];
  if (field.kind === "true")
    checks.push(`if !${value} { r.fail("%s must be true when present", ${k}) }`);
  if (field.positive) checks.push(`if ${value} == 0 { r.fail("%s is 0", ${k}) }`);
  if (rules.loose !== undefined)
    checks.push(`if ${rules.loose} && ${value} == 0 { r.fail("%s is 0", ${k}) }`);
  if (field.zeroUnless !== undefined)
    checks.push(
      `if v.${earlier(fields, field, field.zeroUnless).go} == "" && ${value} != 0 { r.fail("%s is not 0 while %s is empty", ${k}, ${JSON.stringify(field.zeroUnless)}) }`
    );
  let assign: string;
  if (isForm(forms, field) && field.exactly !== undefined) {
    assign = `if items := r.array(${k}); len(items) != ${field.exactly} { r.fail("%s is not %d values", ${k}, ${field.exactly}) } else { for i := range ${value} { ${value}[i] = *read${field.kind}(r.object(${k}, items[i])) } }`;
  } else if (isForm(forms, field)) {
    assign = `${value} = read${field.kind}(r.object(${k}, r.fields[${k}]))`;
  } else {
    assign = `${value} = ${readExpression(field)}`;
  }
  const read = [assign, ...checks].join("\n");
  if (isAlways(field)) return read;
  const refuse =
    rules.allowed === "true"
      ? ""
      : `if ${not(rules.allowed)} { r.fail("%s is not held here", ${k}) }\n`;
  const require = rules.required === "false" ? "" : `if ${rules.required} { r.required(${k}) }\n`;
  return `${require}if r.has(${k}) {\n${refuse}${read}\n}`;
}

/** The function that reads form `name` from a record reader, field by field. */
export function readFunction(forms: Forms, name: string): string {
  const fields = fieldsOf(forms, name);
  const always = fields.filter(isAlways);
  const others = fields.filter((field) => !always.includes(field));
  return `func read${name}(r *recordReader) *${name} {
r.keys([]string{${always.map((field) => JSON.stringify(field.name)).join(", ")}}${others
    .map((field) => `, ${JSON.stringify(field.name)}`)
    .join("")})
v := new(${name})
${fields.map((field) => readStatement(forms, name, field)).join("\n")}
return v
}
`;
}

/** The Go text of a field whose kind writes one string with nothing to escape, held in `value`. */
export function goPlainText(field: FormField, value: string): string {
  switch (field.kind) {
    case "uint":
    case "seq":
      return `strconv.FormatUint(${value}, 10)`;
    case "time":
      return `strconv.FormatInt(${value}, 10)`;
    case "store":
    case "stream":
    case "id":
    case "prior_id":
    case "digest":
    case "word":
    case "project":
    case "project_key":
      return value;
    default:
      return fail(`${field.name} of kind ${field.kind} is not plain text`);
  }
}

/** The condition under which a writer writes a field: always, where the field is not zero, or
 *  also where it must stand, so that the decode after the write refuses what does not hold. */
export function writeCondition(forms: Forms, name: string, field: FormField): string {
  if (isAlways(field)) return "true";
  const { required } = standing(forms, name, field, "write");
  if (required === "false") return nonZero(forms, field);
  return `${required.includes("&&") ? `(${required})` : required} || ${nonZero(forms, field)}`;
}

function writeStatement(forms: Forms, name: string, field: FormField): string {
  const k = JSON.stringify(field.name);
  const value = `v.${field.go}`;
  let write: string;
  if (isForm(forms, field) && field.exactly !== undefined) {
    write = `o.raw(${k}, markList(${value}[:], func(item ${field.kind}) []byte { return write${field.kind}(&item) }))`;
  } else if (isForm(forms, field)) {
    write = `o.raw(${k}, write${field.kind}(${value}))`;
  } else {
    switch (field.kind) {
      case "ms":
        write = `o.number(${k}, ${value})`;
        break;
      case "true":
        write = `o.boolean(${k}, true)`;
        break;
      case "uints":
        write = `o.raw(${k}, writeUintTexts(${value}))`;
        break;
      case "list":
        write = `o.raw(${k}, ${value})`;
        break;
      case "mentions":
        write = `o.raw(${k}, writeMentions(${value}))`;
        break;
      case "text":
      case "subject":
      case "envelope":
        write = `o.text(${k}, ${value})`;
        break;
      default:
        write = `o.text(${k}, ${goPlainText(field, value)})`;
    }
  }
  const condition = writeCondition(forms, name, field);
  return condition === "true" ? write : `if ${condition} { ${write} }`;
}

function writeFunction(forms: Forms, name: string): string {
  const fields = fieldsOf(forms, name);
  return `func write${name}(v *${name}) []byte {
o := newMarkObject()
${fields.map((field) => writeStatement(forms, name, field)).join("\n")}
return o.bytes()
}
`;
}

function listGuards(forms: Forms, name: string): string {
  return fieldsOf(forms, name)
    .filter((field) => field.kind === "list")
    .map(
      (field) =>
        `if err := checkListObject(v.${field.go}, ${bound(field)}); err != nil { return nil, fmt.Errorf("native: ${name}: %s: %w", ${JSON.stringify(field.name)}, err) }\n`
    )
    .join("");
}

function rootFunctions(forms: Forms, name: string): string {
  return `// Decode${name} reads a stored ${name} and refuses what its form does not hold.
func Decode${name}(raw []byte) (${name}, error) {
r := readRecord(${JSON.stringify(name)}, raw, ${name}MaxBytes)
r.refuseRepeatedMember(raw)
v := read${name}(r)
return *v, r.failed()
}

// Encode writes v in the one text that Decode${name} reads back to it, and refuses what it refuses.
func (v ${name}) Encode() ([]byte, error) {
${listGuards(forms, name)}return checked(write${name}(&v), Decode${name})
}
`;
}

/** The Go type of form `name`, with a doc comment for each field. */
export function goStruct(forms: Forms, name: string, doc: string): string {
  return `${blockComment(doc, "// ").join("\n")}
type ${name} struct {
${fieldsOf(forms, name)
  .map(
    (field) =>
      `${blockComment(field.doc, "\t// ").join("\n")}\n\t${field.go} ${goType(forms, field)}`
  )
  .join("\n")}
}
`;
}
