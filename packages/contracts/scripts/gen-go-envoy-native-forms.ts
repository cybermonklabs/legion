import type { FormField, Forms } from "../src/envoy-native-forms";
import { blockComment, goWordList } from "./gen-go-words";

/** The Go codecs of the forms of one table of src/envoy-native-forms.ts: each form's type, its
 *  reader, writer and the check its encoder makes, and for each form in `roots` Decode<Form> and
 *  Encode, with Go constants and lists of every field's words. The readers that the codecs call
 *  for each kind are hand-written in listenerwire/native/forms.go. */
export function renderGoForms(
  forms: Forms,
  docs: Readonly<Record<string, string>>,
  roots: readonly string[]
): string {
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
  const types = Object.keys(forms).map((name) => {
    const doc = docs[name] ?? fail(`${name} has no doc`);
    return [
      blockComment(doc, "// ").join("\n"),
      goStruct(forms, name),
      readFunction(forms, name),
      writeFunction(forms, name),
      needsCheck(forms, name) ? checkFunction(forms, name) : "",
      roots.includes(name) ? rootFunctions(forms, name) : "",
    ].join("\n");
  });
  return [...words.values(), ...types].join("\n\n");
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

function isForm(forms: Forms, field: FormField): boolean {
  return field.kind in forms;
}

function hasRemoval(forms: Forms, name: string): boolean {
  return (forms[name] ?? []).some((field) => field.messageOnly);
}

function goType(forms: Forms, field: FormField): string {
  if (isForm(forms, field))
    return field.exactly === undefined ? `*${field.kind}` : `[${field.exactly}]${field.kind}`;
  switch (field.kind) {
    case "uint":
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

function goOf(fields: readonly FormField[], field: FormField, name: string): string {
  const index = fields.findIndex((other) => other.name === name);
  if (index < 0 || index >= fields.indexOf(field))
    fail(`${field.name} names ${name}, which does not stand before it`);
  return (fields[index] as FormField).go;
}

function condition(fields: readonly FormField[], field: FormField): string {
  if (field.when === undefined) return "true";
  const unless = field.unless === undefined ? "" : ` && !v.${goOf(fields, field, field.unless)}`;
  return `v.${goOf(fields, field, field.when)} > 0${unless}`;
}

function bound(field: FormField): number {
  return field.max ?? fail(`${field.name} names no bound`);
}

function readExpression(field: FormField): string {
  const k = JSON.stringify(field.name);
  switch (field.kind) {
    case "uint":
      return `r.uintText(${k})`;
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
      return `r.matching(${k}, isDigestHex, "a digest")`;
    case "text":
      return `r.text(${k}, ${bound(field)}, true)`;
    case "list":
      return `r.listObject(${k}, ${bound(field)})`;
    case "word": {
      const list = wordList(field.wordPrefix ?? fail(`${field.name} names no wordPrefix`));
      return `r.matching(${k}, func(s string) bool { return slices.Contains(${list}, s) }, "a word of ${list}")`;
    }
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
    case "envelope":
      return `r.envelope(${k}, ${bound(field)})`;
    default:
      return fail(`${field.name} has no Go reader for kind ${field.kind}`);
  }
}

function readStatement(forms: Forms, name: string, field: FormField): string {
  const fields = forms[name] ?? [];
  const k = JSON.stringify(field.name);
  const value = `v.${field.go}`;
  const checks: string[] = [];
  if (field.kind === "true")
    checks.push(`if !${value} { r.fail("%s must be true when present", ${k}) }`);
  if (field.positive) checks.push(`if ${value} == 0 { r.fail("%s is 0", ${k}) }`);
  if (field.zeroUnless !== undefined)
    checks.push(
      `if v.${goOf(fields, field, field.zeroUnless)} == "" && ${value} != 0 { r.fail("%s is not 0 while %s is empty", ${k}, ${JSON.stringify(field.zeroUnless)}) }`
    );
  if (field.absentWith !== undefined)
    checks.push(
      `if v.${goOf(fields, field, field.absentWith[0])} == ${JSON.stringify(field.absentWith[1])} { r.fail("%s does not stand beside %s %s", ${k}, ${JSON.stringify(field.absentWith[0])}, ${JSON.stringify(field.absentWith[1])}) }`
    );
  if (field.kind === "project" && hasRemoval(forms, name))
    checks.push(`if removal && ${value} == "" { r.fail("%s names no project", ${k}) }`);
  let assign: string;
  if (isForm(forms, field) && field.exactly !== undefined) {
    assign = `if items := r.array(${k}); len(items) != ${field.exactly} { r.fail("%s is not %d values", ${k}, ${field.exactly}) } else { for i := range ${value} { ${value}[i] = *read${field.kind}(r.object(${k}, items[i])) } }`;
  } else if (isForm(forms, field)) {
    assign = `${value} = read${field.kind}(r.object(${k}, r.fields[${k}]))`;
  } else {
    assign = `${value} = ${readExpression(field)}`;
  }
  const read = [assign, ...checks].join("\n");
  const held = condition(fields, field);
  let statement: string;
  if (field.when === undefined) {
    statement = field.optional ? `if r.has(${k}) {\n${read}\n}` : read;
  } else if (field.optional) {
    statement = `if r.has(${k}) {\nif !(${held}) { r.fail("%s is not held here", ${k}) }\n${read}\n}`;
  } else if (field.kept) {
    statement = `if ${held} { r.required(${k}) }\nif r.has(${k}) {\n${read}\n}`;
  } else {
    statement = `if ${held} {\nr.required(${k})\n${read}\n} else if r.has(${k}) { r.fail("%s is not held here", ${k}) }`;
  }
  return field.messageOnly ? `if !removal {\n${statement}\n}` : statement;
}

function keysCall(fields: readonly FormField[]): string {
  const always = fields.filter((field) => !field.optional && field.when === undefined);
  const others = fields.filter((field) => !always.includes(field));
  return `r.keys([]string{${always.map((field) => JSON.stringify(field.name)).join(", ")}}${others
    .map((field) => `, ${JSON.stringify(field.name)}`)
    .join("")})`;
}

function readFunction(forms: Forms, name: string): string {
  const fields = forms[name] ?? [];
  const removal = hasRemoval(forms, name);
  const keys = removal
    ? `if removal { ${keysCall(fields.filter((field) => !field.messageOnly))} } else { ${keysCall(fields)} }`
    : keysCall(fields);
  return `func read${name}(r *recordReader${removal ? ", removal bool" : ""}) *${name} {
${keys}
v := new(${name})
${fields.map((field) => readStatement(forms, name, field)).join("\n")}
return v
}
`;
}

function writeStatement(forms: Forms, name: string, field: FormField): string {
  const fields = forms[name] ?? [];
  const k = JSON.stringify(field.name);
  const value = `v.${field.go}`;
  let write: string;
  if (isForm(forms, field) && field.exactly !== undefined) {
    write = `o.raw(${k}, markList(${value}[:], func(item ${field.kind}) []byte { return write${field.kind}(&item) }))`;
  } else if (isForm(forms, field)) {
    write = `o.raw(${k}, write${field.kind}(${value}))`;
  } else {
    switch (field.kind) {
      case "uint":
        write = `o.text(${k}, strconv.FormatUint(${value}, 10))`;
        break;
      case "time":
        write = `o.text(${k}, strconv.FormatInt(${value}, 10))`;
        break;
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
      default:
        write = `o.text(${k}, ${value})`;
    }
  }
  let statement: string;
  if (field.when === undefined) {
    statement = field.optional ? `if ${nonZero(forms, field)} { ${write} }` : write;
  } else if (field.optional) {
    statement = `if ${nonZero(forms, field)} { ${write} }`;
  } else if (field.kept) {
    statement = `if ${condition(fields, field)} || ${nonZero(forms, field)} { ${write} }`;
  } else {
    statement = `if ${condition(fields, field)} { ${write} }`;
  }
  return field.messageOnly ? `if !removal { ${statement} }` : statement;
}

function writeFunction(forms: Forms, name: string): string {
  const fields = forms[name] ?? [];
  return `func write${name}(v *${name}${hasRemoval(forms, name) ? ", removal bool" : ""}) []byte {
o := newMarkObject()
${fields.map((field) => writeStatement(forms, name, field)).join("\n")}
return o.bytes()
}
`;
}

function needsCheck(forms: Forms, name: string): boolean {
  return (forms[name] ?? []).some(
    (field) =>
      (field.when !== undefined && !field.kept) ||
      field.kind === "list" ||
      field.messageOnly ||
      field.absentWith !== undefined ||
      (isForm(forms, field) && needsCheck(forms, field.kind))
  );
}

function checkFunction(forms: Forms, name: string): string {
  const fields = forms[name] ?? [];
  const removal = hasRemoval(forms, name);
  const refuse = (k: string, why: string) =>
    `return fmt.Errorf("native: ${name}: %s ${why}", ${k})`;
  const checks = fields.flatMap((field) => {
    const k = JSON.stringify(field.name);
    const value = `v.${field.go}`;
    const out: string[] = [];
    if (field.when !== undefined && !field.kept)
      out.push(
        `if !(${condition(fields, field)}) && ${nonZero(forms, field)} { ${refuse(k, "is not held here")} }`
      );
    if (field.absentWith !== undefined)
      out.push(
        `if v.${goOf(fields, field, field.absentWith[0])} == ${JSON.stringify(field.absentWith[1])} && ${nonZero(forms, field)} { ${refuse(k, `does not stand beside ${field.absentWith[0]} ${field.absentWith[1]}`)} }`
      );
    if (field.messageOnly)
      out.push(
        `if removal && ${nonZero(forms, field)} { ${refuse(k, "does not stand in a project_removed body")} }`
      );
    if (field.kind === "list")
      out.push(
        `if err := checkListObject(${value}, ${bound(field)}); err != nil { return fmt.Errorf("native: ${name}: %s: %w", ${k}, err) }`
      );
    if (isForm(forms, field) && needsCheck(forms, field.kind))
      out.push(
        field.exactly === undefined
          ? `if ${value} != nil { if err := check${field.kind}(${value}); err != nil { return err } }`
          : `for i := range ${value} { if err := check${field.kind}(&${value}[i]); err != nil { return err } }`
      );
    return out;
  });
  return `func check${name}(v *${name}${removal ? ", removal bool" : ""}) error {
${checks.join("\n")}
return nil
}
`;
}

function rootFunctions(forms: Forms, name: string): string {
  const check = needsCheck(forms, name)
    ? `if err := check${name}(&v); err != nil { return nil, err }\n`
    : "";
  return `// Decode${name} reads a stored ${name} and refuses what its form does not hold.
func Decode${name}(raw []byte) (${name}, error) {
r := readRecord(${JSON.stringify(name)}, raw, ${name}MaxBytes)
v := read${name}(r)
return *v, r.failed()
}

// Encode writes v in the one text that Decode${name} reads back to it, and refuses what it refuses.
func (v ${name}) Encode() ([]byte, error) {
${check}return checked(write${name}(&v), Decode${name})
}
`;
}

function goStruct(forms: Forms, name: string): string {
  const fields = forms[name] ?? [];
  return `type ${name} struct {
${fields
  .map(
    (field) =>
      `${blockComment(field.doc, "\t// ").join("\n")}\n\t${field.go} ${goType(forms, field)}`
  )
  .join("\n")}
}
`;
}
