import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { DISPATCH_SETTINGS, dispatchSettingWriteMethods } from "./dispatch-api-core";

const OMITTED: Record<string, string> = {
  "GET /api/v2/settings/new-issue":
    "The address of an earlier release; dispatch config reads new_issue of /api/v2/settings.",
  "PUT /api/v2/settings/new-issue":
    "The address of an earlier release; dispatch config writes new_issue of /api/v2/settings.",
  "DELETE /api/v2/settings/new-issue":
    "The address of an earlier release; dispatch config writes new_issue of /api/v2/settings.",
  "PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo}":
    "The address of an earlier release; dispatch config writes the source at /api/v2/projects/{key}/sources/{owner}/{repo}.",
  "DELETE /api/v2/projects/{key}/architecture-sources/{owner}/{repo}":
    "The address of an earlier release; dispatch config writes the source at /api/v2/projects/{key}/sources/{owner}/{repo}.",
  "PUT /api/v2/projects/{key}/spec-sources/{owner}/{repo}":
    "The address of an earlier release; dispatch config writes the source at /api/v2/projects/{key}/sources/{owner}/{repo}.",
  "DELETE /api/v2/projects/{key}/spec-sources/{owner}/{repo}":
    "The address of an earlier release; dispatch config writes the source at /api/v2/projects/{key}/sources/{owner}/{repo}.",
  "PUT /api/v2/projects/{key}/legion/daemon":
    "The address of an earlier release; dispatch config writes daemon of /api/v2/projects/{key}.",
  "DELETE /api/v2/projects/{key}/legion/daemon":
    "The address of an earlier release; dispatch config writes daemon of /api/v2/projects/{key}.",
  "GET /api/v2/settings/delivery":
    "No command and no page reads these settings; the route answers those of an earlier release.",
  "PUT /api/v2/settings/delivery":
    "No command and no page writes these settings; the route answers those of an earlier release.",
  "GET /api/v2/settings/text-model":
    "Reports only whether a text model is configured; it does not expose the model's configuration or credentials.",
  "GET /api/v2/settings/credential-broker":
    "Relays the broker's RFC 8414 capabilities, not a setting owned by Dispatch.",
  "PUT /api/v2/projects/{key}/controller":
    "Operational controller publication, not a configuration setting.",
  "POST /api/v2/projects/{key}/architecture-syncs":
    "Imports architecture sources, not a setting; dispatch architecture-sync imports them.",
  "POST /api/v2/projects/{key}/artifacts": "Creates an artifact, not a configuration setting.",
  "POST /api/v2/projects/{key}/delivery-rank":
    "Computes a delivery order without writing a setting.",
  "POST /api/v2/projects/{key}/related-searches":
    "Searches related issues without writing a setting.",
  "POST /api/v2/projects/{key}/spec-check-results":
    "Records a CI job's result of a spec file's check, not a configuration setting.",
  "POST /api/v2/projects/{key}/legion-outages":
    "The daemon's outage report, an operational publication rather than a setting.",
  "PUT /api/v2/projects/{key}/legion/fence":
    "The daemon raises its writer fence, an operational publication rather than a setting.",
  "PUT /api/v2/projects/{key}/access":
    "Writes who sees the project, the access record its owners and administrators manage; access control, not a setting.",
  "PUT /api/v2/projects/{key}/access/persons/{email}":
    "Grants one person sight of the project; access control, not a setting.",
  "DELETE /api/v2/projects/{key}/access/persons/{email}":
    "Removes one person's sight of the project; access control, not a setting.",
  "PUT /api/v2/projects/{key}/people/{email}":
    "Names one person on the project's list; access control, not a setting.",
  "DELETE /api/v2/projects/{key}/people/{email}":
    "Takes one person off the project's list; access control, not a setting.",
  "PUT /api/v2/projects/{key}/privacy-state/acks/{store}":
    "A listed store's acknowledgement of the project's open privacy revision, an operational publication rather than a setting.",
};

type OpenApiPaths = Record<string, Record<string, unknown>>;

const documents = new Map<string, unknown>();

function readOpenAPI(file: string): unknown {
  if (!documents.has(file)) {
    documents.set(
      file,
      JSON.parse(readFileSync(resolve(import.meta.dir, "../schemas", file), "utf8"))
    );
  }
  return documents.get(file);
}

function readPaths(file: string): OpenApiPaths {
  const document = readOpenAPI(file);
  if (
    typeof document !== "object" ||
    document === null ||
    !("paths" in document) ||
    typeof document.paths !== "object" ||
    document.paths === null ||
    Array.isArray(document.paths)
  ) {
    throw new Error(`${file}: paths must be an object`);
  }
  return document.paths as OpenApiPaths;
}

test("setting declarations hold their validation constraints", () => {
  const issue = DISPATCH_SETTINGS["new-issue"] as Record<string, unknown>;
  expect(issue.requiredStringFields).toEqual(["label", "session"]);
  expect(Object.keys(DISPATCH_SETTINGS)).not.toContain("delivery-rank-order");
});

function declaredOperations(
  entries: readonly (typeof DISPATCH_SETTINGS)[keyof typeof DISPATCH_SETTINGS][] = Object.values(
    DISPATCH_SETTINGS
  )
): Set<string> {
  const declared = new Set<string>();
  for (const entry of entries) {
    declared.add(`GET ${entry.read.split("?")[0]}`);
    if (entry.shape === "readonly") continue;
    for (const method of dispatchSettingWriteMethods(entry))
      declared.add(`${method} ${entry.write}`);
  }
  return declared;
}

function settingOperations(paths: OpenApiPaths): string[] {
  return Object.entries(paths).flatMap(([path, methods]) =>
    Object.keys(methods)
      .filter(
        (method) =>
          path === "/api/v2/settings" ||
          path.startsWith("/api/v2/settings/") ||
          (path.startsWith("/api/v2/projects/{key}") && method !== "get")
      )
      .map((method) => `${method.toUpperCase()} ${path}`)
  );
}

function undeclaredOperations(paths: OpenApiPaths, declared = declaredOperations()): string[] {
  return settingOperations(paths).filter(
    (operation) => !OMITTED[operation] && !declared.has(operation)
  );
}

test("every v2 setting route and project write is declared or explicitly omitted", () => {
  const v2 = readPaths("dispatch-openapi-v2.json");
  const operations = settingOperations(v2);
  expect(operations.length).toBeGreaterThan(10);
  expect(operations).toContain("GET /api/v2/settings/text-model");
  expect(operations).toContain("GET /api/v2/settings/credential-broker");
  expect(undeclaredOperations(v2)).toEqual([]);
  expect(
    undeclaredOperations({
      ...v2,
      "/api/v2/settings/x": { put: {} },
      "/api/v2/projects/{key}/x": { delete: {} },
    })
  ).toEqual(["PUT /api/v2/settings/x", "DELETE /api/v2/projects/{key}/x"]);
  const withoutSources = Object.values(DISPATCH_SETTINGS).filter(({ shape }) => shape !== "source");
  expect(undeclaredOperations(v2, declaredOperations(withoutSources)).sort()).toEqual([
    "DELETE /api/v2/projects/{key}/sources/{owner}/{repo}",
    "PUT /api/v2/projects/{key}/sources/{owner}/{repo}",
  ]);
  expect(
    Object.entries(OMITTED).every(
      ([operation, reason]) => operations.includes(operation) && reason.length > 0
    )
  ).toBe(true);
});

test("every declared operation is present in the server catalogue", () => {
  const paths = {
    ...readPaths("dispatch-openapi.json"),
    ...readPaths("dispatch-openapi-v2.json"),
  };
  const missing = (operations: Iterable<string>) =>
    [...operations].filter((operation) => {
      const [method = "", path = ""] = operation.split(" ");
      return !Object.hasOwn(paths[path] ?? {}, method.toLowerCase());
    });
  expect(missing(declaredOperations())).toEqual([]);
  expect(missing(["GET /api/v2/settings/nonexistent"])).toEqual([
    "GET /api/v2/settings/nonexistent",
  ]);
});

type SchemaRef = {
  $ref?: string;
  anyOf?: SchemaRef[];
  properties?: Record<string, SchemaRef>;
  required?: string[];
  type?: unknown;
};
type SettingsOpenApi = {
  paths: Record<
    string,
    Record<
      string,
      {
        responses?: Record<string, { content?: Record<string, { schema: SchemaRef }> }>;
        requestBody?: { content: Record<string, { schema: SchemaRef }> };
      }
    >
  >;
  components: { schemas: Record<string, SchemaRef> };
};

function schemaProperties(
  doc: SettingsOpenApi,
  schema: SchemaRef | undefined,
  label: string
): Record<string, SchemaRef> {
  return resolvedSchema(doc, schema, label).properties ?? {};
}

function resolvedSchema(
  doc: SettingsOpenApi,
  schema: SchemaRef | undefined,
  label: string
): SchemaRef {
  const ref = schema?.$ref ?? schema?.anyOf?.find((part) => part.$ref)?.$ref;
  expect(ref, `${label}: schema reference`).toBeDefined();
  const resolved = doc.components.schemas[(ref ?? "").replace("#/components/schemas/", "")];
  expect(resolved?.properties, `${label}: schema properties`).toBeDefined();
  return resolved ?? {};
}

test("object settings declare the members their routes write and read", () => {
  const doc = readOpenAPI("dispatch-openapi-v2.json") as SettingsOpenApi;
  for (const [name, entry] of Object.entries(DISPATCH_SETTINGS)) {
    if (entry.shape !== "object") continue;
    const read =
      doc.paths[entry.read]?.get?.responses?.["200"]?.content?.["application/json"]?.schema;
    const write = doc.paths[entry.write]?.patch?.requestBody?.content["application/json"]?.schema;
    for (const [label, schema] of [
      [`${name} write`, write],
      [`${name} read`, read],
    ] as const) {
      const part = schemaProperties(doc, schema, label)[entry.field];
      expect(Object.keys(schemaProperties(doc, part, `${label} ${entry.field}`)).sort()).toEqual(
        [...entry.fields].sort()
      );
    }
  }
});

test("the write schema of an object setting requires non-null strings", () => {
  const doc = readOpenAPI("dispatch-openapi-v2.json") as SettingsOpenApi;
  const entry = DISPATCH_SETTINGS["new-issue"];
  const body = doc.paths[entry.write]?.patch?.requestBody?.content["application/json"]?.schema;
  const change = schemaProperties(doc, body, "write")[entry.field];
  const { properties = {}, required } = resolvedSchema(doc, change, "change");
  expect(required?.sort()).toEqual([...entry.requiredStringFields].sort());
  for (const field of entry.requiredStringFields) expect(properties[field]?.type).toBe("string");
});

interface ScopedOperation {
  readonly "x-oauth-scopes"?: readonly string[];
  readonly "x-authorities"?: readonly {
    readonly in: string;
    readonly name: string;
    readonly value?: string;
    readonly scopes: readonly string[];
  }[];
}

function scopedOperation(paths: OpenApiPaths, operation: string): ScopedOperation | undefined {
  const [method = "", path = ""] = operation.split(" ");
  return paths[path]?.[method.toLowerCase()] as ScopedOperation | undefined;
}

function routeNeedsSettings(operation: ScopedOperation | undefined): boolean {
  return operation?.["x-oauth-scopes"]?.includes("settings") ?? false;
}

function memberNeedsSettings(operation: ScopedOperation | undefined, member: string): boolean {
  return (
    operation?.["x-authorities"]?.some(
      (rule) =>
        rule.in === "body" &&
        rule.name === member &&
        rule.value === undefined &&
        rule.scopes.includes("settings")
    ) ?? false
  );
}

function settingsWritesWithoutScope(paths: OpenApiPaths): string[] {
  const missing: string[] = [];
  for (const entry of Object.values(DISPATCH_SETTINGS)) {
    if (entry.shape === "readonly") continue;
    for (const method of dispatchSettingWriteMethods(entry)) {
      const operation = scopedOperation(paths, `${method} ${entry.write}`);
      if (entry.write === "/api/v2/projects/{key}") {
        if (!memberNeedsSettings(operation, entry.field))
          missing.push(`${method} ${entry.write} ${entry.field}`);
      } else if (!routeNeedsSettings(operation)) missing.push(`${method} ${entry.write}`);
    }
  }
  return missing;
}

function gatedStepsWritesNeedingSettings(v1: OpenApiPaths, v2: OpenApiPaths): string[] {
  const needing: string[] = [];
  const put = "PUT /api/v1/projects/{key}/gated-steps";
  if (routeNeedsSettings(scopedOperation(v1, put))) needing.push(put);
  const patch = scopedOperation(v2, "PATCH /api/v2/projects/{key}");
  if (
    routeNeedsSettings(patch) ||
    patch?.["x-authorities"]?.some(
      (rule) => rule.name === "gated_steps" && rule.scopes.includes("settings")
    )
  ) {
    needing.push("PATCH /api/v2/projects/{key} gated_steps");
  }
  return needing;
}

test("every write of a declared setting needs the settings scope, and gated steps do not", () => {
  const v1 = readPaths("dispatch-openapi.json");
  const v2 = readPaths("dispatch-openapi-v2.json");
  expect(settingsWritesWithoutScope({ ...v1, ...v2 })).toEqual([]);
  expect(gatedStepsWritesNeedingSettings(v1, v2)).toEqual([]);

  const settingsPath = "/api/v2/settings";
  const withoutSettingsScope = {
    ...v2,
    [settingsPath]: {
      ...v2[settingsPath],
      patch: { ...scopedOperation(v2, `PATCH ${settingsPath}`), "x-oauth-scopes": [] },
    },
  };
  expect(settingsWritesWithoutScope({ ...v1, ...withoutSettingsScope })).toEqual([
    `PATCH ${settingsPath}`,
  ]);
  const patchPath = "/api/v2/projects/{key}";
  const patch = scopedOperation(v2, `PATCH ${patchPath}`);
  const withoutAssigneeRule = {
    ...v2,
    [patchPath]: {
      ...v2[patchPath],
      patch: {
        ...patch,
        "x-authorities": patch?.["x-authorities"]?.filter(
          (rule) => rule.name !== "default_assignee"
        ),
      },
    },
  };
  expect(settingsWritesWithoutScope({ ...v1, ...withoutAssigneeRule })).toEqual([
    "PATCH /api/v2/projects/{key} default_assignee",
  ]);
  const gatingSteps = {
    ...v2,
    [patchPath]: {
      ...v2[patchPath],
      patch: {
        ...patch,
        "x-authorities": [
          ...(patch?.["x-authorities"] ?? []),
          { in: "body", name: "gated_steps", scopes: ["settings"] },
        ],
      },
    },
  };
  expect(gatedStepsWritesNeedingSettings(v1, gatingSteps)).toEqual([
    "PATCH /api/v2/projects/{key} gated_steps",
  ]);
});

test("the settings write route declares INVALID_INPUT", () => {
  const doc = readOpenAPI("dispatch-openapi-v2.json") as {
    paths: Record<string, { patch?: { "x-refusal-codes"?: Record<string, number> } }>;
  };
  const patch = doc.paths["/api/v2/settings"]?.patch;
  expect(patch?.["x-refusal-codes"]?.["INVALID_INPUT"]).toBe(400);
});
