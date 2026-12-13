import {
  type DispatchToolNarrowing,
  type DispatchToolRoute,
  type DispatchToolSpec,
  dispatchToolSpecs,
  personToolSpecs,
} from "../src/dispatch-tools";
import type { SchemaApi, SchemaNode } from "../src/tool-schema";

// The slice of a schema the Go side needs to check a proposed call: what each argument holds,
// whether it is required, the names an enum allows, and the bounds it states. gen-go runs every
// dispatch tool's arguments through a SchemaApi that records these calls instead of building zod,
// so the Go the server validates a call with is the TypeScript declaration itself rather than a
// second copy of it. A bound (min, max) is a text's length in UTF-16 units, as a JavaScript string
// counts it, a list's count of items or a number's value. Most are a route's own: a constant of
// dispatch-api-constants.ts or dispatch-tools-constants.ts that gen-go writes into Go for the
// handler that enforces it and names it in its refusal, or the route's refusal of an empty value.
// A few are the tool's alone, which no route reads: dispatch_issues' priority list of at most 5
// buckets (0 to 3, and null for none), which the route reads as repeated values, and the image
// files of `images`, which the command uploads before it sends anything. The catalogue serves a
// write tool's bounds beside its fields, and the command bar's check of a call holds each one too.
// dispatch-tools.test.ts holds the generated Go to every bound a spec states, and the fields its
// rows name to the constants their routes enforce; the server's test of every write tool's schema
// against its route sends a call at each edge.
type RecordedField = {
  kind: "string" | "number" | "boolean" | "enum" | "array" | "object" | "any";
  optional: boolean;
  nullable: boolean;
  description: string;
  values?: readonly string[];
  min?: number;
  max?: number;
  item?: RecordedField;
  fields?: [string, RecordedField][];
};

// One recorded node. Every modifier answers a new node, as zod's do, so a shared helper's
// `.optional()` never reaches the node another route built from it.
class RecordedNode implements SchemaNode<RecordedNode> {
  constructor(readonly field: RecordedField) {}

  optional() {
    return new RecordedNode({ ...this.field, optional: true });
  }

  nullable() {
    return new RecordedNode({ ...this.field, nullable: true });
  }

  describe(text: string) {
    return new RecordedNode({ ...this.field, description: text });
  }
}

function recordedNode(field: Omit<RecordedField, "optional" | "nullable" | "description">) {
  return new RecordedNode({ optional: false, nullable: false, description: "", ...field });
}

function recordedFields(shape: Record<string, RecordedNode>): [string, RecordedField][] {
  return Object.entries(shape).map(([name, node]) => [name, node.field]);
}

// The facade the tool specs' arguments are written against, recording what each call declares.
// `refineObject` records the object alone: a tool's own cross-field rule (`DispatchToolSpec.
// validation`) is a function no recording can carry, so the generator writes the rule's words
// (`DispatchTool.Validation`) and the server holds each write tool marked so to a Go port of it,
// which its test holds to the marks; an object argument's own rule (`componentsArgument`) is the
// route handler's to enforce.
const recordingApi: SchemaApi<RecordedNode> = {
  string: (opts = {}) => recordedNode({ kind: "string", min: opts.min, max: opts.max }),
  number: (opts = {}) => recordedNode({ kind: "number", min: opts.min, max: opts.max }),
  boolean: () => recordedNode({ kind: "boolean" }),
  enum: (values) => recordedNode({ kind: "enum", values }),
  array: (item, opts = {}) =>
    recordedNode({ kind: "array", item: item.field, min: opts.min, max: opts.max }),
  unknown: () => recordedNode({ kind: "any" }),
  object: (shape) => recordedNode({ kind: "object", fields: recordedFields(shape) }),
  refineObject: (shape) => recordedNode({ kind: "object", fields: recordedFields(shape) }),
};

const toolFieldKinds = {
  string: "ToolFieldString",
  number: "ToolFieldNumber",
  boolean: "ToolFieldBoolean",
  enum: "ToolFieldEnum",
  array: "ToolFieldArray",
  object: "ToolFieldObject",
  any: "ToolFieldAny",
} satisfies Record<RecordedField["kind"], string>;

const toolFieldNarrowings = {
  filter: "ToolFieldNarrowsFilter",
  page: "ToolFieldNarrowsPage",
} satisfies Record<DispatchToolNarrowing, string>;

// A Go string literal of text: JSON's escapes are Go's for every character JSON escapes.
function goString(text: string) {
  return JSON.stringify(text);
}

// One field as a composite literal with its type elided, the form gofmt leaves alone inside a
// []ToolField, with what it narrows of its tool's answer where the spec marks it
// (DispatchToolSpec.narrows). An array's element is rendered with no name, since it is the array's
// shape rather than an argument a call names.
function renderToolField(
  name: string,
  field: RecordedField,
  narrows?: DispatchToolNarrowing
): string {
  const parts = name === "" ? [] : [`Name: ${goString(name)}`];
  parts.push(`Kind: ${toolFieldKinds[field.kind]}`);
  if (!field.optional) parts.push("Required: true");
  if (field.nullable) parts.push("Nullable: true");
  if (field.description !== "") parts.push(`Description: ${goString(field.description)}`);
  if (field.values) parts.push(`Values: []string{${field.values.map(goString).join(", ")}}`);
  if (field.min !== undefined) parts.push(`Min: new(float64(${field.min}))`);
  if (field.max !== undefined) parts.push(`Max: new(float64(${field.max}))`);
  if (narrows !== undefined) parts.push(`Narrows: ${toolFieldNarrowings[narrows]}`);
  if (field.item) parts.push(`Item: &ToolField${renderToolField("", field.item)}`);
  if (field.fields) {
    const nested = field.fields.map(([key, value]) => `${renderToolField(key, value)},`).join("\n");
    parts.push(`Fields: []ToolField{\n${nested}\n}`);
  }
  return `{${parts.join(", ")}}`;
}

// One route binding as a composite literal with its type elided, inside a []ToolRoute. Every
// method but GET sends a JSON body, `{}` where the binding lists no argument for it, so an empty
// list is left out as an absent one is.
function renderToolRoute(route: DispatchToolRoute): string {
  const parts = [`Method: ${goString(route.method)}`, `Pattern: ${goString(route.path)}`];
  const params = Object.entries(route.params ?? {});
  if (params.length > 0) {
    const bound = params.map(([key, value]) => `${goString(key)}: ${goString(value)}`).join(", ");
    parts.push(`Path: map[string]string{${bound}}`);
  }
  if ((route.query ?? []).length > 0) {
    parts.push(`Query: []string{${(route.query ?? []).map(goString).join(", ")}}`);
  }
  if ((route.body ?? []).length > 0) {
    parts.push(`Body: []string{${(route.body ?? []).map(goString).join(", ")}}`);
  }
  return `{${parts.join(", ")}}`;
}

// A tool's label as a composite literal, its count noun left out where the spec states none.
function renderToolLabel(label: DispatchToolSpec["label"]): string {
  const parts = [
    `Kind: ${goString(label.kind)}`,
    `Verb: ${goString(label.verb)}`,
    `Present: ${goString(label.present)}`,
    `Past: ${goString(label.past)}`,
  ];
  if (label.count !== undefined) {
    parts.push(`Count: ${goString(label.count)}`);
  }
  return `ToolLabel{${parts.join(", ")}}`;
}

// The Go the action catalogue is built from: every dispatch tool with its own description, its
// own arguments, cross-field rule, route bindings and label, followed by the person tools the
// command bar alone calls. The server decides which tools its catalogue holds from its route table.
export function renderDispatchTools(
  specs: readonly DispatchToolSpec[] = [...dispatchToolSpecs, ...personToolSpecs]
): Record<string, string> {
  const files: Record<string, string> = {};
  const header = `// Code generated by packages/contracts/scripts/gen-go.ts from
// packages/contracts/src/dispatch-tools.ts. DO NOT EDIT.

package contracts
`;
  for (const [index, spec] of specs.entries()) {
    const recorded = recordedFields(spec.arguments(recordingApi) as Record<string, RecordedNode>);
    const narrows: Readonly<Record<string, DispatchToolNarrowing>> = spec.narrows ?? {};
    for (const name of Object.keys(narrows)) {
      const field = recorded.find(([key]) => key === name)?.[1];
      if (field === undefined || !field.optional || field.kind === "boolean") {
        throw new Error(
          `${spec.name} marks ${name} as narrowing what it answers, which is no argument of the tool a call may leave out that is no boolean`
        );
      }
    }
    const fields = recorded
      .map(([name, field]) => `${renderToolField(name, field, narrows[name])},`)
      .join("\n");
    const parts = [
      `Name: ${goString(spec.name)}`,
      `Description: ${goString(spec.description)}`,
      `Arguments: []ToolField{\n${fields}\n}`,
      `Example: json.RawMessage(${goString(JSON.stringify(spec.example))})`,
    ];
    if (spec.validation !== undefined) {
      parts.push(`Validation: ${goString(spec.validation.message)}`);
    }
    const routes: readonly DispatchToolRoute[] = spec.routes ?? [];
    if (routes.length > 0) {
      parts.push(
        `Routes: []ToolRoute{\n${routes.map((route) => `${renderToolRoute(route)},`).join("\n")}\n}`
      );
    }
    if (spec.printsETag === true) {
      parts.push("PrintsETag: true");
    }
    // Keep labels separate from the descriptions and examples above.
    parts.push(`Label: ${renderToolLabel(spec.label)}`);
    const next = specs[index + 1];
    files[`dispatch_tool_${spec.name}_generated.go`] = `${header}
import "encoding/json"

var tool_${spec.name} = dispatchToolEntry{
  next: ${next ? `&tool_${next.name}` : "nil"},
  tool: DispatchTool{
${parts.join(",\n")},
},
}
`;
  }
  const first = specs[0];
  if (!first) throw new Error("cannot generate an empty Dispatch tool catalogue");
  files["dispatch_tools_head_generated.go"] = `${header}
// DispatchTools is every dispatch tool in spec order, then the person-only tools.
var DispatchTools = collectDispatchTools(&tool_${first.name})
`;
  return files;
}
