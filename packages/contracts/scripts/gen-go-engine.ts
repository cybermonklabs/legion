import { resolve } from "node:path";

interface Node {
  readonly $ref?: string;
  readonly type?: string;
  readonly format?: string;
  readonly properties?: Record<string, Node>;
  readonly required?: readonly string[];
  readonly additionalProperties?: Node | boolean;
  readonly items?: Node;
  readonly const?: string | number | boolean | null;
  readonly enum?: readonly (string | number | boolean | null)[];
  readonly anyOf?: readonly Node[];
  readonly oneOf?: readonly Node[];
}

type Definitions = Record<string, Node>;
type ResolveRef = (ref: string, path: string) => string;

interface SchemaDocument {
  readonly $defs: Definitions;
}

const schemaDir = resolve(import.meta.dir, "../schemas");
const outputDir = resolve(import.meta.dir, "../../envoy/engineevent");
const eventSchema = "engine-events.schema.json";
const requestSchema = "engine-requests.schema.json";
const recordSchema = "engine-records.schema.json";

function isEventType(key: string): boolean {
  return key.includes(".");
}

function goName(identifier: string): string {
  return identifier
    .split(/[._-]/)
    .map((part) => {
      if (!part) throw new Error(`Invalid Go identifier: ${identifier}`);
      if (part === "ids") return "IDs";
      if (["ci", "id", "pr", "uuid", "url"].includes(part)) return part.toUpperCase();
      return part[0].toUpperCase() + part.slice(1);
    })
    .join("");
}

function goTypeName(key: string): string {
  return isEventType(key) ? `${goName(key)}Payload` : goName(key);
}

function schemaRefResolver(file: string, schemas: ReadonlyMap<string, Definitions>): ResolveRef {
  return (ref, path) => {
    const [source, name, ...rest] = ref.split("#/$defs/");
    const definitions = schemas.get(source || file);
    if (!name || rest.length || !definitions || !Object.hasOwn(definitions, name)) {
      throw new Error(`${file}: ${path}: unknown schema reference ${ref}`);
    }
    return goTypeName(name);
  };
}

function scalar(value: unknown): string {
  if (value === null) return "json.RawMessage";
  if (typeof value === "number") return Number.isInteger(value) ? "int64" : "float64";
  if (typeof value === "string") return "string";
  if (typeof value === "boolean") return "bool";
  throw new Error(`Unsupported scalar: ${JSON.stringify(value)}`);
}

function nullableMember(node: Node): Node | undefined {
  const union = node.anyOf ?? node.oneOf;
  if (union?.length === 2 && union.some((member) => member.type === "null")) {
    return union.find((member) => member.type !== "null");
  }
}

function goType(node: Node, path: string, resolveRef: ResolveRef): string {
  if (node.$ref) return resolveRef(node.$ref, path);
  const member = nullableMember(node);
  if (member) {
    const type = goType(member, path, resolveRef);
    return type.startsWith("[]") || type.startsWith("map[") || type === "json.RawMessage"
      ? type
      : `*${type}`;
  }
  if (node.properties) {
    const required = new Set(node.required);
    const fields = Object.entries(node.properties).map(([key, value]) => {
      const optional = !required.has(key);
      let type = goType(value, `${path}.${key}`, resolveRef);
      if (optional && !type.startsWith("*") && !type.startsWith("[]")) type = `*${type}`;
      return `\t${goName(key)} ${type} \`json:"${key}${optional ? ",omitempty" : ""}"\``;
    });
    return fields.length ? `struct {\n${fields.join("\n")}\n}` : "struct{}";
  }
  if (node.items) return `[]${goType(node.items, `${path}[]`, resolveRef)}`;
  if (node.const !== undefined) return scalar(node.const);
  if (node.enum?.length) {
    const types = new Set(node.enum.map(scalar));
    if (types.size === 1) return scalar(node.enum[0]);
    return "json.RawMessage";
  }
  const union = node.anyOf ?? node.oneOf;
  if (union) {
    const types = new Set(union.map((variant) => goType(variant, path, resolveRef)));
    if (types.size === 1) return goType(union[0], path, resolveRef);
    return "json.RawMessage";
  }
  switch (node.type) {
    case "string":
      return "string";
    case "integer":
      return "int64";
    case "number":
      return "float64";
    case "boolean":
      return "bool";
    case "null":
    case undefined:
      return "json.RawMessage";
    default:
      throw new Error(`${path}: unsupported JSON Schema type ${node.type}`);
  }
}

function renderGo(file: string, defs: Definitions, resolveRef: ResolveRef): string {
  const declarations: string[] = [];
  const names = new Set<string>();
  for (const [key, node] of Object.entries(defs)) {
    const name = goTypeName(key);
    if (names.has(name)) throw new Error(`Duplicate Go type ${name} in ${file}`);
    names.add(name);
    const type = goType(node, name, resolveRef);
    const isDefined = type.startsWith("struct {") || type === "struct{}";
    declarations.push(`type ${name}${isDefined ? " " : " = "}${type}`);
  }
  const events = Object.keys(defs).filter(isEventType);
  if (events.length) {
    const constants = events.map((type) => `\tEvent${goName(type)} = ${JSON.stringify(type)}`);
    declarations.push(`const (\n${constants.join("\n")}\n)`);
    const branches = events.map(
      (type) => `\tcase ${JSON.stringify(type)}:\n\t\treturn new(${goTypeName(type)})`
    );
    declarations.push(
      `// NewEventPayload returns an empty payload of the engine event type, or nil for any other type.\nfunc NewEventPayload(eventType string) any {\n\tswitch eventType {\n${branches.join("\n")}\n\tdefault:\n\t\treturn nil\n\t}\n}`
    );
  }
  const body = declarations.join("\n\n");
  const imports = body.includes("json.RawMessage") ? '\n\nimport "encoding/json"' : "";
  return `// Code generated by packages/contracts/scripts/gen-go.ts from schemas/${file}. DO NOT EDIT.\n\npackage engineevent${imports}\n\n${body}\n`;
}

function renderTypeScript(defs: Definitions): string {
  const interfaces = new Map<string, string>();

  function typeOf(node: Node, path: string): string {
    if (node.$ref) {
      const name = node.$ref.slice("#/$defs/".length);
      const target = defs[name];
      if (!node.$ref.startsWith("#/$defs/") || !target) {
        throw new Error(`${path}: an event payload refers outside ${eventSchema}`);
      }
      return target.properties ? declare(goTypeName(name), target) : typeOf(target, path);
    }
    const union = node.anyOf ?? node.oneOf;
    if (union) return union.map((variant) => typeOf(variant, path)).join(" | ");
    if (node.const !== undefined) return JSON.stringify(node.const);
    if (node.enum) return node.enum.map((value) => JSON.stringify(value)).join(" | ");
    if (node.items) return `ReadonlyArray<${typeOf(node.items, `${path}[]`)}>`;
    switch (node.type) {
      case "integer":
      case "number":
        return "number";
      case "string":
      case "boolean":
      case "null":
        return node.type;
      default:
        throw new Error(`${path}: unsupported JSON Schema type ${node.type}`);
    }
  }

  function declare(name: string, node: Node): string {
    if (interfaces.has(name)) return name;
    interfaces.set(name, "");
    const required = new Set(node.required);
    const fields = Object.entries(node.properties ?? {}).map(
      ([key, prop]) =>
        `  readonly ${key}${required.has(key) ? "" : "?"}: ${typeOf(prop, `${name}.${key}`)};`
    );
    interfaces.set(name, `export interface ${name} {\n${fields.join("\n")}\n}`);
    return name;
  }

  const members = Object.entries(defs)
    .filter(([key]) => isEventType(key))
    .map(
      ([type, payload]) =>
        `  | { readonly type: ${JSON.stringify(type)}; readonly payload: ${declare(goTypeName(type), payload)} }`
    );
  return `// Code generated by scripts/gen-go.ts from schemas/${eventSchema}. DO NOT EDIT.\n\n${[...interfaces.values()].join("\n\n")}\n\nexport type EngineEvent =\n${members.join("\n")};\n`;
}

export async function engineGoOutputs() {
  const documents = new Map<string, SchemaDocument>();
  for (const file of [eventSchema, requestSchema, recordSchema]) {
    documents.set(file, (await Bun.file(resolve(schemaDir, file)).json()) as SchemaDocument);
  }
  const schemas = new Map([...documents].map(([file, document]) => [file, document.$defs]));
  const embedded: Record<string, string> = {
    [eventSchema]: "EventJSONSchema",
    [requestSchema]: "RequestJSONSchema",
    [recordSchema]: "RecordJSONSchema",
  };
  const outputs = [...schemas].map(([file, defs]) => {
    const schema = `\nconst ${embedded[file]} = ${JSON.stringify(JSON.stringify(documents.get(file)))}\n`;
    return {
      path: resolve(
        outputDir,
        `${file.replace(/\.schema\.json$/, "").replaceAll("-", "_")}_generated.go`
      ),
      rendered: renderGo(file, defs, schemaRefResolver(file, schemas)) + schema,
      language: "go" as const,
    };
  });
  const events = schemas.get(eventSchema);
  if (!events) throw new Error(`missing ${eventSchema}`);
  return [
    ...outputs,
    {
      path: resolve(import.meta.dir, "../src/dispatch-engine-events.generated.ts"),
      rendered: renderTypeScript(events),
      language: "ts" as const,
    },
  ];
}
