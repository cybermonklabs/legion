import {
  type FormField,
  type Forms,
  numberRange,
  type Standing,
  standingsOf,
  standsAlways,
} from "../src/envoy-native-forms";
import { blockComment, goWordList } from "./gen-go-words";

export type Root = "exported" | "hidden" | "message";

export function renderGoForms(
  forms: Forms,
  docs: Readonly<Record<string, string>>,
  roots: Readonly<Record<string, Root>>
): string {
  for (const [name, fields] of Object.entries(forms))
    for (const field of fields)
      if (
        (field.kind === "list" ||
          field.openWords !== undefined ||
          field.readOptional !== undefined) &&
        roots[name] === undefined
      )
        fail(`${name}.${field.name} stands outside a root form, whose Encode checks it`);
  const types = Object.keys(forms).map((name) => {
    const root = roots[name];
    return [
      goStruct(forms, name, docs[name] ?? fail(`${name} has no doc`)),
      readFunction(forms, name),
      writeFunction(forms, name),
      root === undefined ? "" : rootFunctions(forms, name, root),
    ].join("\n");
  });
  return [goWords(forms), ...types].join("\n\n");
}

function goWords(forms: Forms): string {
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

export function goImports(code: string): string {
  const used = [
    ["encoding/json", "json."],
    ["fmt", "fmt."],
    ["slices", "slices."],
    ["strconv", "strconv."],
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
  if (field.many !== undefined) return `[]${goItemType(forms, field)}`;
  if (isForm(forms, field)) {
    if (field.exactly !== undefined) return `[${field.exactly}]${field.kind}`;
    return standsAlways(field) ? field.kind : `*${field.kind}`;
  }
  switch (field.kind) {
    case "uint":
    case "int":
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
    case "project_keys":
      return "[]string";
    case "protected_projects":
      return "ProtectedProjects";
    default:
      return "string";
  }
}

function goItemType(forms: Forms, { many: _, ...one }: FormField): string {
  return isForm(forms, one) ? one.kind : goType(forms, one);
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

function all(parts: readonly string[]): string {
  return parts.length === 0 ? "true" : parts.join(" && ");
}

function not(condition: string): string {
  return condition.startsWith("!") && !condition.includes("&&")
    ? condition.slice(1)
    : `!(${condition})`;
}

function conditions(
  forms: Forms,
  standing: Standing,
  side: "read" | "write"
): { readonly allowed: string; readonly required: string } {
  const { field, gate, beside, unless, optionalWith, absentWith, onlyWith } = standing;
  const open = [
    ...(gate === undefined ? [] : [`v.${gate.go} > 0`]),
    ...(beside === undefined ? [] : [nonZero(forms, beside)]),
  ];
  const unblocked = unless.map((other) => isZero(forms, other));
  const holds = (word: FormField, holding: string, not: boolean): string =>
    side === "read"
      ? `${not ? "!" : ""}r.holds(${JSON.stringify(word.name)}, ${JSON.stringify(holding)})`
      : `v.${word.go} ${not ? "!=" : "=="} ${JSON.stringify(holding)}`;
  if (absentWith !== undefined)
    unblocked.push(...absentWith[1].map((word) => holds(absentWith[0], word, true)));
  if (onlyWith !== undefined)
    unblocked.push(...onlyWith[1].map((word) => holds(onlyWith[0], word, false)));
  return {
    allowed: all([...(field.kept ? [] : open), ...unblocked]),
    required: field.optional
      ? "false"
      : all([
          ...open,
          ...unblocked,
          ...(optionalWith === undefined ? [] : [isZero(forms, optionalWith)]),
        ]),
  };
}

function bound(field: FormField): number {
  return field.max ?? fail(`${field.name} names no bound`);
}

function least(field: FormField): bigint {
  return (numberRange(field) ?? fail(`${field.name} is no number`)).least;
}

function readExpression(field: FormField): string {
  const k = JSON.stringify(field.name);
  switch (field.kind) {
    case "uint":
      return `r.uintText(${k}, ${least(field)})`;
    case "time":
      return `r.timeText(${k}, ${least(field)})`;
    case "int":
      return `r.integerWithin(${k}, ${least(field)}, ${field.max ?? "JSONSequenceMax"})`;
    case "store":
      return `r.storeID(${k})`;
    case "stream":
      return `r.streamIdentity(${k})`;
    case "id":
      return `r.matching(${k}, isRandomID, "a random id")`;
    case "prior_id":
      return `r.matching(${k}, isPriorID, "a random id or empty")`;
    case "digest":
      return `r.digest(${k})`;
    case "checksum":
      return `r.matching(${k}, isChecksum, "a checksum")`;
    case "text":
      return `r.text(${k}, ${bound(field)}, true)`;
    case "session":
      return `r.session(${k})`;
    case "list":
      return `r.listObject(${k}, ${bound(field)})`;
    case "word": {
      const prefix = field.wordPrefix ?? fail(`${field.name} names no wordPrefix`);
      return field.openWords === undefined
        ? `r.word(${k}, ${wordList(prefix)})`
        : `r.sessionWord(${k})`;
    }
    case "true":
      return `r.boolean(${k})`;
    case "uints":
      return `r.uintTexts(${k}, ${bound(field)}, ${least(field)})`;
    case "mentions":
      return `r.mentions(${k}, ${bound(field)})`;
    case "subject":
      return `r.matching(${k}, validOriginSubject, "a subject")`;
    case "project":
      return `r.matching(${k}, validOriginProject, "a project key or empty")`;
    case "project_key":
      return `r.matching(${k}, projectKeyPattern().MatchString, "a project key")`;
    case "project_keys":
      return `readProjects(r, ${k}, ${bound(field)})`;
    case "protected_projects":
      return `readProtectedProjects(r, ${k}, ${bound(field)})`;
    case "envelope":
      return `r.envelope(${k}, ${bound(field)})`;
    default:
      return fail(`${field.name} is of kind ${field.kind}, which is no field kind or form`);
  }
}

function readStatement(forms: Forms, standing: Standing): string {
  const { field } = standing;
  const k = JSON.stringify(field.name);
  const value = `v.${field.go}`;
  if (field.readOptional !== undefined) return `${value} = readKnown(r, ${k}, read${field.kind})`;
  const checks: string[] = [];
  if (field.kind === "true")
    checks.push(`if !${value} { r.fail("%s must be true when present", ${k}) }`);
  if (field.kind === "project_keys" || field.many === "some")
    checks.push(`if len(${value}) == 0 { r.fail("%s is empty", ${k}) }`);
  if (standing.notAbove !== undefined)
    checks.push(
      `if ${value} > v.${standing.notAbove.go} { r.fail("%s is above %s", ${k}, ${JSON.stringify(standing.notAbove.name)}) }`
    );
  let assign: string;
  if (field.many !== undefined) {
    const item = isForm(forms, field)
      ? `*read${field.kind}(r.object(${k}, r.fields[${k}]))`
      : readExpression(field);
    assign = `${value} = readMany(r, ${k}, func(r *recordReader) ${goItemType(forms, field)} { return ${item} })`;
  } else if (isForm(forms, field) && field.exactly !== undefined) {
    assign = `if items := r.array(${k}); len(items) != ${field.exactly} { r.fail("%s is not %d values", ${k}, ${field.exactly}) } else { for i := range ${value} { ${value}[i] = *read${field.kind}(r.object(${k}, items[i])) } }`;
  } else if (isForm(forms, field)) {
    assign = `${value} = ${standsAlways(field) ? "*" : ""}read${field.kind}(r.object(${k}, r.fields[${k}]))`;
  } else {
    assign = `${value} = ${readExpression(field)}`;
  }
  const read = [assign, ...checks].join("\n");
  if (standing.always) return read;
  const { allowed, required } = conditions(forms, standing, "read");
  const refuse =
    allowed === "true" ? "" : `if ${not(allowed)} { r.fail("%s is not held here", ${k}) }\n`;
  const require = required === "false" ? "" : `if ${required} { r.required(${k}) }\n`;
  return `${require}if r.has(${k}) {\n${refuse}${read}\n}`;
}

export function readFunction(forms: Forms, name: string): string {
  const standings = standingsOf(forms, name);
  const always = standings.filter((s) => s.always).map((s) => JSON.stringify(s.field.name));
  const others = standings.filter((s) => !s.always).map((s) => `, ${JSON.stringify(s.field.name)}`);
  return `func read${name}(r *recordReader) *${name} {
r.keys([]string{${always.join(", ")}}${others.join("")})
v := new(${name})
${standings.map((s) => readStatement(forms, s)).join("\n")}
return v
}
`;
}

export function goPlainText(field: FormField, value: string): string {
  switch (field.kind) {
    case "uint":
      return `strconv.FormatUint(${value}, 10)`;
    case "time":
      return `strconv.FormatInt(${value}, 10)`;
    case "store":
    case "stream":
    case "id":
    case "prior_id":
    case "digest":
    case "checksum":
    case "session":
    case "word":
    case "subject":
    case "project":
    case "project_key":
      return value;
    default:
      return fail(`${field.name} of kind ${field.kind} is not plain text`);
  }
}

export function writeCondition(forms: Forms, name: string, field: FormField): string {
  const standing =
    standingsOf(forms, name).find((s) => s.field === field) ??
    fail(`${field.name} is no field of ${name}`);
  if (standing.always) return "true";
  if (field.readOptional !== undefined) return nonZero(forms, field);
  const { required } = conditions(forms, standing, "write");
  if (required === "false") return nonZero(forms, field);
  return `${required.includes("&&") ? `(${required})` : required} || ${nonZero(forms, field)}`;
}

function writeStatement(forms: Forms, name: string, field: FormField): string {
  const k = JSON.stringify(field.name);
  const value = `v.${field.go}`;
  let write: string;
  if (field.many !== undefined) {
    const item = isForm(forms, field)
      ? `write${field.kind}(&item)`
      : `appendJSONString(nil, ${field.kind === "text" ? "item" : goPlainText(field, "item")})`;
    write = `o.raw(${k}, markList(${value}, func(item ${goItemType(forms, field)}) []byte { return ${item} }))`;
  } else if (isForm(forms, field) && field.exactly !== undefined) {
    write = `o.raw(${k}, markList(${value}[:], func(item ${field.kind}) []byte { return write${field.kind}(&item) }))`;
  } else if (isForm(forms, field)) {
    write = `o.raw(${k}, write${field.kind}(${standsAlways(field) ? "&" : ""}${value}))`;
  } else {
    switch (field.kind) {
      case "int":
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
      case "project_keys":
        write = `o.texts(${k}, ${value})`;
        break;
      case "protected_projects":
        write = `o.texts(${k}, ${value}.entries())`;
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

export function wordGuards(forms: Forms, name: string): string {
  return fieldsOf(forms, name)
    .filter((field) => field.openWords !== undefined)
    .map((field) => {
      const words = wordList(field.wordPrefix ?? fail(`${field.name} names no wordPrefix`));
      return `if !slices.Contains(${words}, v.${field.go}) { return nil, fmt.Errorf("native: ${name}: %s %q is no word of its list", ${JSON.stringify(field.name)}, v.${field.go}) }\n`;
    })
    .join("");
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

function knownChecks(forms: Forms, name: string): string {
  return fieldsOf(forms, name)
    .filter((field) => field.readOptional !== undefined)
    .map(
      (field) =>
        `if err == nil && back.${field.go} == nil { err = fmt.Errorf("native: ${name}: %s is missing or malformed", ${JSON.stringify(field.name)}) }\n`
    )
    .join("");
}

function rootFunctions(forms: Forms, name: string, root: Root): string {
  const exported = root !== "hidden";
  const decode = `${exported ? "D" : "d"}ecode${name}`;
  const encode = exported ? "Encode" : "encode";
  const known = knownChecks(forms, name);
  const optional = fieldsOf(forms, name).filter((field) => field.readOptional !== undefined);
  const reads = [
    `${decode} reads a ${root === "message" ? "" : "stored "}${name} and refuses what its form does not hold.`,
    ...optional.map(
      (field) => `It leaves ${field.go} nil where the stored ${field.name} is absent or malformed.`
    ),
  ].join(" ");
  const back =
    known === ""
      ? decode
      : `func(raw []byte) (${name}, error) {\nback, err := ${decode}(raw)\n${known}return back, err\n}`;
  return `${exported ? `${blockComment(reads, "// ").join("\n")}\n` : ""}func ${decode}(raw []byte) (${name}, error) {
r := readRecord(${JSON.stringify(name)}, raw, ${root === "message" ? 0 : `${name}MaxBytes`})
r.refuseRepeatedMember(raw${optional.map((field) => `, ${JSON.stringify(field.name)}`).join("")})
v := read${name}(r)
return *v, r.failed()
}

${exported ? `// Encode writes v in the one text that ${decode} reads back to it, and refuses what it refuses${known === "" ? "" : " or\n// reads as not known"}.\n` : ""}func (v ${name}) ${encode}() ([]byte, error) {
${listGuards(forms, name)}${wordGuards(forms, name)}return checked(write${name}(&v), ${back})
}
`;
}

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
