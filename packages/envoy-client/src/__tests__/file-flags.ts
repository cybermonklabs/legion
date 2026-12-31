import { dispatchToolSchema, dispatchToolSpecs } from "@legion/contracts";
import { z } from "zod";
import { commandName } from "../dispatch-command";
import { realZodSchemaApi } from "../zod-schema-api";

export interface FileFlag {
  readonly tool: string;
  readonly words: readonly string[];
  readonly field: string;
  readonly flag: string;
  readonly label: string;
}

interface SchemaNode {
  readonly type?: string;
  readonly anyOf?: readonly SchemaNode[];
  readonly items?: SchemaNode;
  readonly properties?: Readonly<Record<string, SchemaNode>>;
}

interface NamedFileFlags {
  readonly flags: readonly FileFlag[];
  readonly unread: readonly FileFlag[];
}

const SCALAR: Readonly<Record<string, true>> = { number: true, integer: true, boolean: true };

function fileFlagOf(field: string, node: SchemaNode): string | undefined {
  const kept = (node.anyOf ?? [node]).filter((member) => member.type !== "null");
  const only = kept.length === 1 ? kept[0] : undefined;
  const name = field.replaceAll("_", "-");
  if (only?.type === "string") return `--${name}-file`;
  if (SCALAR[only?.type ?? ""]) return undefined;
  const item = only?.type === "array" ? only.items : undefined;
  if (item?.type === "string" || SCALAR[item?.type ?? ""] || item?.anyOf !== undefined) {
    return undefined;
  }
  return `--${name}-json-file`;
}

function namedByTheSchemas(): NamedFileFlags {
  const flags: FileFlag[] = [];
  const unread: FileFlag[] = [];
  for (const spec of dispatchToolSpecs) {
    const words = commandName(spec.name).split(" ");
    const schema = z.toJSONSchema(dispatchToolSchema(spec, realZodSchemaApi)) as SchemaNode;
    for (const [field, node] of Object.entries(schema.properties ?? {})) {
      const flag = fileFlagOf(field, node);
      if (flag === undefined) continue;
      const row = { tool: spec.name, words, field, flag, label: `${words.join(" ")} ${flag}` };
      const takenOtherwise = spec.name === "dispatch_config" || field === "options";
      (takenOtherwise ? unread : flags).push(row);
    }
  }
  return { flags, unread };
}

let named: NamedFileFlags | undefined;

export function schemaFileFlags(): readonly FileFlag[] {
  named ??= namedByTheSchemas();
  return named.flags;
}

export function schemaFlagsWithoutAFile(): readonly FileFlag[] {
  named ??= namedByTheSchemas();
  return named.unread;
}
