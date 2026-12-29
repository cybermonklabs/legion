import { blockComment, goWord } from "./gen-go-words";

interface Definition {
  readonly description?: string;
  readonly $ref?: string;
  readonly const?: string | number | boolean;
  readonly enum?: readonly string[];
  readonly oneOf?: readonly Definition[];
  readonly type?: "object" | "array" | "string" | "integer" | "number" | "boolean";
  readonly format?: "date-time";
  readonly minimum?: number;
  readonly items?: Definition;
  readonly required?: readonly string[];
  readonly properties?: Readonly<Record<string, Definition>>;
  readonly additionalProperties?: boolean;
  readonly "x-go-type"?: string;
}

interface LauncherSchema {
  readonly description: string;
  readonly $defs: Readonly<Record<string, Definition>>;
}

interface Named {
  readonly name: string;
  readonly definition: Definition;
}

function follow(schema: LauncherSchema, ref: string): Named {
  const name = ref.slice("#/$defs/".length);
  const definition = schema.$defs[name];
  if (definition === undefined) throw new Error(`the launcher schema has no ${ref}`);
  return { name, definition };
}

function resolved(schema: LauncherSchema, prop: Definition): Definition {
  return prop.$ref === undefined ? prop : follow(schema, prop.$ref).definition;
}

function membersOf(schema: LauncherSchema, union: Definition): Named[] {
  return (union.oneOf ?? []).map(({ $ref }) => follow(schema, $ref ?? ""));
}

function fieldsOf({ properties, required }: Definition) {
  return Object.entries(properties ?? {}).map(([key, prop]) => ({
    key,
    prop,
    required: required?.includes(key) === true,
  }));
}

function unsupported(what: string, definition: Definition): never {
  throw new Error(`the launcher schema has an unsupported ${what}: ${JSON.stringify(definition)}`);
}

function comment(text: string, prefix: string): string {
  return text
    .split("\n\n")
    .map((paragraph) => blockComment(paragraph, prefix).join("\n"))
    .join(`\n${prefix.trimEnd()}\n`);
}

function documented({ description }: Definition, prefix: string): string {
  return description === undefined ? "" : `${comment(description, prefix)}\n`;
}

function goConstant(name: string, definition: Definition): string {
  const value = JSON.stringify(definition.const);
  const milliseconds = name.endsWith("Ms");
  return `${documented(definition, "// ")}const ${milliseconds ? name.slice(0, -"Ms".length) : name} = ${value}${milliseconds ? " * time.Millisecond" : ""}`;
}

function goEnum(name: string, definition: Definition): string {
  const values = (definition.enum ?? []).map(
    (value) => `\t${name}${goWord(value)} ${name} = ${JSON.stringify(value)}`
  );
  return `${documented(definition, "// ")}type ${name} string

const (
${values.join("\n")}
)`;
}

function goType(schema: LauncherSchema, prop: Definition, required: boolean): string {
  if (prop.$ref !== undefined) {
    const { name, definition } = follow(schema, prop.$ref);
    const type = definition["x-go-type"] ?? name;
    return required || definition.type !== "object" ? type : `*${type}`;
  }
  if (typeof prop.const === "boolean" || (prop.type === "boolean" && required)) return "bool";
  if (prop.type === "array" && prop.items) return `[]${goType(schema, prop.items, true)}`;
  if (prop.type === "integer") return prop.minimum === undefined ? "int" : "uint64";
  if (prop.type === "string") return prop.format === "date-time" ? "time.Time" : "string";
  return unsupported("field", prop);
}

function goValue(value: string | number | boolean): string {
  return typeof value === "number" ? `float64(${value})` : JSON.stringify(value);
}

function goStruct(schema: LauncherSchema, name: string, definition: Definition): string {
  const fields = fieldsOf(definition);
  const fixed = fields.filter(
    ({ prop, required }) => required && resolved(schema, prop).const !== undefined
  );
  const members = fields.map(({ key, prop, required }) => {
    const { const: only, enum: words, minimum } = resolved(schema, prop);
    const values = only === undefined ? words : [only];
    return `\t{${[
      `key: ${JSON.stringify(key)}`,
      ...(required ? ["required: true"] : []),
      ...(minimum === undefined ? [] : [`least: ${minimum}`]),
      ...(values === undefined ? [] : [`values: []any{${values.map(goValue).join(", ")}}`]),
    ].join(", ")}},`;
  });
  const variable = `${name.charAt(0).toLowerCase()}${name.slice(1)}Members`;
  const parts = [
    `${documented(definition, "// ")}type ${name} struct {
${fields
  .filter((field) => !fixed.includes(field))
  .map(
    ({ key, prop, required }) =>
      `${documented(prop, "\t// ")}\t${goWord(key)} ${goType(schema, prop, required)} \`json:"${key}${required ? "" : ",omitempty"}"\``
  )
  .join("\n")}
}`,
    `var ${variable} = []member{
${members.join("\n")}
}`,
    `// UnmarshalJSON refuses an object that lacks a required field, or has a value that the contract
// does not have. It ignores a field that it does not know.
func (v *${name}) UnmarshalJSON(data []byte) error {
	type fields ${name}
	return readObject(${JSON.stringify(name)}, data, ${variable}, (*fields)(v))
}`,
  ];
  if (fixed.length > 0) {
    const values = fixed.map(({ prop }) => JSON.stringify(resolved(schema, prop).const));
    parts.push(`// MarshalJSON adds the fields that every ${name} has with the same value.
func (v ${name}) MarshalJSON() ([]byte, error) {
	type fields ${name}
	return json.Marshal(struct {
${fixed
  .map(
    ({ key, prop }) =>
      `\t\t${goWord(key)} ${typeof resolved(schema, prop).const === "number" ? "int" : "string"} \`json:"${key}"\``
  )
  .join("\n")}
		fields
	}{${[...values, "fields(v)"].join(", ")}})
}`);
  }
  return parts.join("\n\n");
}

function article(name: string): string {
  return /^[AEIOU]/.test(name) ? "an" : "a";
}

function goUnion(schema: LauncherSchema, name: string, definition: Definition): string {
  const members = membersOf(schema, definition);
  const fixed = members.flatMap((member) =>
    fieldsOf(member.definition).filter(({ prop }) => resolved(schema, prop).const !== undefined)
  );
  const version = fixed.find(({ key }) => key === "v");
  const keys = new Set(
    fixed.filter(({ key, required }) => required && key !== "v").map(({ key }) => key)
  );
  const names = members.map((member) => member.name);
  const listed = `${names.slice(0, -1).join(", ")} or ${names.at(-1)}`;
  return `${comment(`${definition.description}\n\nEach ${name} is ${article(names[0] ?? "")} ${listed}.`, "// ")}
type ${name} interface{ is${name}() }

${names.map((member) => `func (${member}) is${name}() {}`).join("\n")}

// Decode${name} reads ${article(name)} ${name}.${version === undefined ? "" : " Its error is an *UnsupportedVersionError where the version is\n// one that this build does not know."}
func Decode${name}(data []byte) (${name}, error) {
	return readOneOf(${JSON.stringify(name)}, data, ${version === undefined ? "0" : follow(schema, version.prop.$ref ?? "").name}, []string{${[...keys].map((key) => JSON.stringify(key)).join(", ")}},
${names.map((member) => `\t\tchoice[${name}]{${member.charAt(0).toLowerCase()}${member.slice(1)}Members, readAs[${name}, ${member}]},`).join("\n")}
	)
}`;
}

export function renderLauncherGo(schema: LauncherSchema): string {
  const definitions = Object.entries(schema.$defs)
    .filter(([, definition]) => definition["x-go-type"] === undefined)
    .map(([name, definition]) => {
      if (definition.const !== undefined) return goConstant(name, definition);
      if (definition.enum !== undefined) return goEnum(name, definition);
      if (definition.oneOf !== undefined) return goUnion(schema, name, definition);
      if (definition.type === "object") return goStruct(schema, name, definition);
      return unsupported("definition", definition);
    });
  return `// Code generated by packages/contracts/scripts/gen-go.ts (gen-go-launcher.ts) from
// packages/contracts/schemas/launcher.schema.json. DO NOT EDIT.

${comment(`Package launcherwire is the Go side of the launcher's contract.\n\n${schema.description}`, "// ")}
package launcherwire

import (
	"encoding/json"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

${definitions.join("\n\n")}
`;
}

function tsName(name: string, definition: Definition): string {
  if (definition.const !== undefined) {
    return `LAUNCHER_${name.replace(/(?<=[a-z])(?=[A-Z])/g, "_").toUpperCase()}`;
  }
  return `${definition["x-go-type"] === undefined ? "Launcher" : "Acp"}${name}`;
}

function tsDoc({ description }: Definition): string {
  if (description === undefined) return "";
  const lines = comment(description, " * ");
  return lines.includes("\n") ? `/**\n${lines}\n */\n` : `/** ${description} */\n`;
}

function zodOf(schema: LauncherSchema, prop: Definition): string {
  if (prop.$ref !== undefined) {
    const { name, definition } = follow(schema, prop.$ref);
    const target = tsName(name, definition);
    return definition.const === undefined ? `${target}Schema` : `z.literal(${target})`;
  }
  if (prop.const !== undefined) return `z.literal(${JSON.stringify(prop.const)})`;
  if (prop.enum !== undefined) return `z.enum(${JSON.stringify(prop.enum)})`;
  if (prop.oneOf !== undefined) {
    return `z.union([${prop.oneOf.map((member) => zodOf(schema, member)).join(", ")}])`;
  }
  switch (prop.type) {
    case "object":
      if (prop.properties === undefined) return "z.record(z.string(), z.unknown())";
      return `z.object({
${fieldsOf(prop)
  .map(({ key, prop: field, required }) =>
    `${tsDoc(field)}${key}: ${zodOf(schema, field)}${required ? "" : ".optional()"},`.replace(
      /^/gm,
      "  "
    )
  )
  .join("\n")}
})`;
    case "array":
      return prop.items === undefined
        ? unsupported("array", prop)
        : `z.array(${zodOf(schema, prop.items)})`;
    case "string":
      return prop.format === "date-time"
        ? "z.iso.datetime({ offset: true }).regex(/T\\d{2}:\\d{2}:\\d{2}/)"
        : "z.string()";
    case "number":
      return "z.number()";
    case "boolean":
      return "z.boolean()";
    case "integer":
      return `z.number().int()${prop.minimum === undefined ? "" : `.min(${prop.minimum})`}`;
    default:
      return unsupported("definition", prop);
  }
}

export function renderLauncherTypescript(schema: LauncherSchema): string {
  const definitions = Object.entries(schema.$defs).map(([name, definition]) => {
    const target = tsName(name, definition);
    if (definition.const !== undefined) {
      return `${tsDoc(definition)}export const ${target} = ${JSON.stringify(definition.const)};`;
    }
    return `${tsDoc(definition)}export const ${target}Schema = /* @__PURE__ */ lazySchema("${target}Schema", () =>
  ${zodOf(schema, definition).replaceAll("\n", "\n  ")}
);
export type ${target} = z.infer<typeof ${target}Schema>;`;
  });
  return `// Code generated by scripts/gen-go.ts from schemas/launcher.schema.json. DO NOT EDIT.
// biome-ignore-all format: Schema expressions retain their source order.
import { z } from "zod";
import { lazySchema } from "./lazy-schema";

${comment(schema.description, "// ")}

${definitions.join("\n\n")}
`;
}
