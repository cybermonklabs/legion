import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { resolve } from "node:path";

type Schema = boolean | { [key: string]: unknown };
type Located = { schema: Schema; document: string; path: string };
type Field = {
  path: string;
  kind: string;
  go: string;
  required?: boolean;
  identifier?: string;
  element?: string;
  imports?: string[];
  tags?: Record<string, string>;
};
type Model = { document: string; path: string; fields: Record<string, Field> };

const string = (path: string, required = false): Field => ({
  path,
  kind: "string",
  go: "string",
  required,
});
const integer = (path: string, go = "int", required = false): Field => ({
  path,
  kind: "integer",
  go,
  required,
});
const object = (path: string, go: string): Field => ({ path, kind: "object", go });
const strings = (path: string, required = false): Field => ({
  path,
  kind: "array",
  element: "string",
  go: "[]string",
  required,
});
const raw = (path: string, kind: string, go = "json.RawMessage"): Field => ({
  path,
  kind,
  go,
  imports: ["encoding/json"],
});
const timestamp = (path: string, pointer = false): Field => ({
  path,
  kind: "string",
  go: pointer ? "*time.Time" : "time.Time",
  imports: ["time"],
});

const models: Record<string, Model> = {
  State: {
    document: "state",
    path: "",
    fields: {
      issues: { ...object("/issues", "map[string]Issue"), required: true },
      admission: object("/admission", "*Admission"),
      settings: raw("/settings", "object", "map[string]json.RawMessage"),
      daemon: object("/daemon", "*Daemon"),
    },
  },
  Daemon: {
    document: "state",
    path: "/daemon",
    fields: {
      project: string("/project", true),
      schemaVersion: integer("/schemaVersion", "*int64"),
      stateSeq: integer("/stateSeq", "*int64"),
      stateId: { ...string("/stateId"), identifier: "StateID" },
      stateRun: string("/stateRun"),
    },
  },
  Issue: {
    document: "state",
    path: "/issues/*",
    fields: {
      key: string("/key", true),
      phase: string("/phase", true),
      generation: integer("/generation", "int64"),
      stepRole: string("/stepRole"),
      tree: { ...string("/tree"), go: "*string" },
      slot: object("/slot", "*Slot"),
      waitingOn: raw("/waitingOn", "object"),
      architect: object("/architect", "*Claim"),
      workers: object("/workers", "map[string]Worker"),
    },
  },
  Wait: {
    document: "state",
    path: "/issues/*/waitingOn",
    fields: {
      kind: string("/kind", true),
      since: timestamp("/since", true),
      answeredAt: timestamp("/answeredAt", true),
    },
  },
  WaitAnswer: {
    document: "state",
    path: "/issues/*/waitingOn",
    fields: { answeredAt: timestamp("/answeredAt", true) },
  },
  WaitDetail: {
    document: "state",
    path: "/issues/*/waitingOn",
    fields: {
      kind: string("/kind", true),
      ask: string("/ask"),
      artifactId: { ...string("/artifactId"), identifier: "ArtifactID" },
      gateVersion: integer("/gateVersion", "*int"),
      since: timestamp("/since", true),
      answeredAt: timestamp("/answeredAt", true),
      answeredBy: string("/answeredBy"),
    },
  },
  Slot: {
    document: "state",
    path: "/issues/*/slot",
    fields: { index: integer("/index", "int", true) },
  },
  Claim: {
    document: "state",
    path: "/issues/*/architect",
    fields: {
      state: string("/state", true),
      inTurn: { path: "/inTurn", kind: "boolean", go: "*bool" },
    },
  },
  Worker: {
    document: "state",
    path: "/issues/*/workers/*",
    fields: { claim: { ...object("/claim", "Claim"), required: true } },
  },
  Admission: {
    document: "state",
    path: "/admission",
    fields: {
      cap: integer("/cap", "*int"),
      p0Holders: integer("/p0Holders", "*int"),
      active: strings("/active"),
      waiting: strings("/waiting"),
      trees: strings("/trees"),
      blocked: { path: "/blocked", kind: "array", go: "[]BlockedIssue" },
      held: { path: "/held", kind: "array", go: "[]HeldIssue", tags: { jsonschema: "-" } },
      rank: object("/rank", "*AdmissionRank"),
    },
  },
  AdmissionRank: {
    document: "state",
    path: "/admission/rank",
    fields: {
      setting: { ...string("/setting"), tags: { enum: "priority_first,board_rank_alone" } },
      order: { ...strings("/order", true), tags: { nullable: "false" } },
      readAt: { ...timestamp("/readAt", true), required: true },
      unread: { ...object("/unread", "*RankUnread"), required: true },
    },
  },
  RankUnread: {
    document: "state",
    path: "/admission/rank/unread",
    fields: {
      reason: string("/reason", true),
      since: { ...timestamp("/since"), required: true },
    },
  },
  BlockedIssue: {
    document: "state",
    path: "/admission/blocked/[]",
    fields: {
      issue: string("/issue", true),
      blockedBy: strings("/blockedBy"),
    },
  },
  HeldIssue: {
    document: "state",
    path: "/admission/held/[]",
    fields: {
      issue: string("/issue", true),
      reason: string("/reason", true),
    },
  },
  StateMessageHead: {
    document: "state-message",
    path: "",
    fields: { project: string("/project", true) },
  },
  StateMessageWire: {
    document: "state-message",
    path: "",
    fields: {
      project: string("/project", true),
      run: string("/run", true),
      stateId: { ...string("/stateId", true), identifier: "StateID" },
      firstSeq: integer("/firstSeq", "int64", true),
      seq: integer("/seq", "int64", true),
      at: { ...timestamp("/at"), required: true },
      more: { path: "/more", kind: "boolean", go: "bool", required: true },
      events: { ...raw("/events", "array"), identifier: "RawEvents", required: true },
    },
  },
  StateEventWire: {
    document: "state-message",
    path: "/events/[]",
    fields: {
      seq: integer("/seq", "int64", true),
      kind: string("/kind", true),
      issue: string("/issue"),
      changes: { path: "/changes", kind: "array", go: "[]StateChangeWire" },
      admission: object("/admission", "*Admission"),
      settings: raw("/settings", "object", "map[string]json.RawMessage"),
      schemaVersion: integer("/schemaVersion", "int64"),
    },
  },
  StateChangeWire: {
    document: "state-message",
    path: "/events/[]/changes/[]",
    fields: {
      field: string("/field", true),
      role: string("/role"),
      new: { ...raw("/new", "value"), required: true },
    },
  },
};

function schemaObject(location: Located): Record<string, unknown> {
  if (typeof location.schema !== "object") {
    throw new Error(
      `${location.document}.schema.json${location.path}: expected a selected schema object`
    );
  }
  return location.schema;
}

class ProducerSchemas {
  constructor(private readonly documents: Record<string, Schema>) {}

  private expand(location: Located, seen = new Set<string>()): Located[] {
    const schema = schemaObject(location);
    const result: Located[] = [];
    if (typeof schema.$ref === "string") {
      const [file = "", fragment = ""] = schema.$ref.split("#");
      const document =
        file === "" ? location.document : file.replace(/^.*\//, "").replace(/\.schema\.json$/, "");
      const identity = `${document}#${fragment}`;
      if (seen.has(identity))
        throw new Error(
          `${location.document}${location.path}: cyclic selected schema reference ${identity}`
        );
      const nextSeen = new Set(seen).add(identity);
      let target: unknown = this.documents[document];
      for (const key of fragment.split("/").slice(1)) {
        target = (target as Record<string, unknown>)?.[
          decodeURIComponent(key).replace(/~1/g, "/").replace(/~0/g, "~")
        ];
      }
      if (target === undefined)
        throw new Error(
          `${location.document}${location.path}: unresolved producer reference ${schema.$ref}`
        );
      result.push(
        ...this.expand({ schema: target as Schema, document, path: location.path }, nextSeen)
      );
    }
    if (
      schema.type !== undefined ||
      schema.properties !== undefined ||
      schema.additionalProperties !== undefined ||
      schema.items !== undefined ||
      schema.enum !== undefined
    ) {
      result.push(location);
    }
    for (const keyword of ["allOf", "anyOf", "oneOf"] as const) {
      for (const child of (schema[keyword] as Schema[] | undefined) ?? []) {
        if (typeof child === "object")
          result.push(...this.expand({ ...location, schema: child }, seen));
      }
    }
    return result.length === 0 ? [location] : result;
  }

  at(document: string, path: string): Located[] {
    const root = this.documents[document];
    if (root === undefined) throw new Error(`${document}.schema.json: missing producer schema`);
    let locations: Located[] = [{ schema: root, document, path: "" }];
    for (const part of path.split("/").slice(1)) {
      const next: Located[] = [];
      for (const location of locations.flatMap((value) => this.expand(value))) {
        const schema = schemaObject(location);
        const selected =
          part === "*"
            ? schema.additionalProperties
            : part === "[]"
              ? schema.items
              : (schema.properties as Record<string, Schema> | undefined)?.[part];
        if (selected !== undefined && selected !== false) {
          next.push({
            schema: selected as Schema,
            document: location.document,
            path: `${location.path}/${part}`,
          });
        }
      }
      if (next.length === 0)
        throw new Error(
          `${document}.schema.json${path}: missing selected producer path at /${part}`
        );
      locations = next;
    }
    return locations.flatMap((location) => this.expand(location));
  }

  check(document: string, path: string, kind: string): void {
    const locations = this.at(document, path);
    const types = new Set<string>();
    for (const location of locations) {
      const schema = schemaObject(location);
      const declared = schema.type;
      if (typeof declared === "string") types.add(declared);
      else if (Array.isArray(declared)) for (const value of declared) types.add(value as string);
      else if (schema.properties !== undefined || schema.additionalProperties !== undefined)
        types.add("object");
      else if (schema.items !== undefined) types.add("array");
      else if (Array.isArray(schema.enum))
        for (const value of schema.enum) types.add(value === null ? "null" : typeof value);
    }
    if (kind === "value") {
      if (types.size === 0) {
        throw new Error(
          `${document}.schema.json${path}: selected raw value has no producer field/type schema`
        );
      }
      return;
    }
    types.delete("null");
    if (types.size !== 1 || !types.has(kind)) {
      throw new Error(
        `${document}.schema.json${path}: selected producer type changed: expected ${kind}, got ${[...types].sort().join("|") || "untyped"}`
      );
    }
  }
}

export function selectDaemonStateSchema(
  documents: Record<string, Schema>
): Record<string, unknown> {
  const producer = new ProducerSchemas(documents);
  const definitions: Record<string, unknown> = {};
  for (const [title, model] of Object.entries(models)) {
    const properties: Record<string, unknown> = {};
    const required: string[] = [];
    producer.check(model.document, model.path, "object");
    for (const [name, field] of Object.entries(model.fields)) {
      const selectedPath = model.path + field.path;
      producer.check(model.document, selectedPath, field.kind);
      if (field.element !== undefined)
        producer.check(model.document, `${selectedPath}/[]`, field.element);
      if (model.document === "state") {
        producer.check("observed-state", selectedPath, field.kind);
        if (field.element !== undefined)
          producer.check("observed-state", `${selectedPath}/[]`, field.element);
      }
      if (
        ["Admission", "AdmissionRank", "RankUnread", "BlockedIssue", "HeldIssue"].includes(title)
      ) {
        producer.check("state-message", `/events/[]${selectedPath}`, field.kind);
        if (field.element !== undefined)
          producer.check("state-message", `/events/[]${selectedPath}/[]`, field.element);
      }
      if (["Wait", "WaitAnswer", "WaitDetail"].includes(title)) {
        producer.check("state-message", `/events/[]/changes/[]/new${field.path}`, field.kind);
      }
      if (title === "Claim") {
        for (const document of ["state", "observed-state"])
          producer.check(document, `/issues/*/workers/*/claim${field.path}`, field.kind);
      }
      properties[name] = {
        ...(field.kind === "value" ? {} : { type: field.kind }),
        goJSONSchema: {
          type: field.go,
          pointer: false,
          nillable:
            field.go.startsWith("map[") ||
            field.go.startsWith("[]") ||
            field.go.startsWith("*") ||
            field.go === "json.RawMessage",
          ...(field.imports === undefined ? {} : { imports: field.imports }),
          identifier: field.identifier ?? `${name.slice(0, 1).toUpperCase()}${name.slice(1)}`,
          ...(field.tags === undefined ? {} : { extraTags: field.tags }),
        },
      };
      if (field.required) required.push(name);
    }
    definitions[title] = {
      title,
      type: "object",
      properties,
      required,
      additionalProperties: false,
    };
  }
  return { $schema: "https://json-schema.org/draft/2020-12/schema", $defs: definitions };
}

export async function renderDaemonStateGo(): Promise<string> {
  const documents: Record<string, Schema> = {};
  for (const name of ["state", "observed-state", "state-message"]) {
    documents[name] = (await Bun.file(
      resolve(import.meta.dir, `../schemas/daemon-state/${name}.schema.json`)
    ).json()) as Schema;
  }
  const selected = selectDaemonStateSchema(documents);
  const scratch = mkdtempSync(resolve(tmpdir(), "daemon-state-go-"));
  try {
    const schema = resolve(scratch, "dispatch-state.schema.json");
    await Bun.write(schema, `${JSON.stringify(selected, null, 2)}\n`);
    const flags = [
      "--only-models",
      "--package",
      "legion",
      "--tags",
      "json",
      "--capitalization",
      "ID,URL",
      "--disable-custom-types-for-maps",
      "--disable-omitempty",
      "--struct-name-from-title",
    ];
    const configured = process.env.LEGION_GO_JSONSCHEMA;
    const command =
      configured === undefined
        ? [
            "go",
            "-C",
            resolve(import.meta.dir, "../../../tools/pinned/go-jsonschema"),
            "tool",
            "go-jsonschema",
            ...flags,
            schema,
          ]
        : [configured, ...flags, schema];
    const generated = Bun.spawnSync({
      cmd: command,
      cwd: resolve(import.meta.dir, "../../.."),
      env:
        configured === undefined
          ? {
              ...process.env,
              GOWORK: "off",
              GOFLAGS: "-mod=readonly",
              GOOS: undefined,
              GOARCH: undefined,
            }
          : process.env,
      stdout: "pipe",
      stderr: "inherit",
    });
    if (generated.exitCode !== 0)
      throw new Error(`pinned go-jsonschema v0.24.1 failed (${generated.exitCode})`);
    return new TextDecoder().decode(generated.stdout);
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}
