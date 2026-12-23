import { expect, test } from "bun:test";
import { resolve } from "node:path";
import { openAPISource } from "../scripts/openapi-files";
import { DISPATCH_SETTINGS, dispatchSettingWriteMethods } from "./dispatch-api-core";

// Routes intentionally outside the settings command, and why.
const OMITTED: Record<string, string> = {
  "GET /api/v1/projects/{key}/architecture-source":
    "Compatibility read of the first source; the plural route reads every source.",
  "POST /api/v1/projects/{key}/architecture-source/sync":
    "Compatibility action; dispatch architecture-sync imports sources.",
  "POST /api/v1/projects/{key}/architecture-sources/sync":
    "Import action, not a setting; dispatch architecture-sync sends it.",
  "POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync":
    "Import action, not a setting; dispatch architecture-sync sends it.",
  "GET /api/v1/projects/{key}/controller":
    "Operational controller publication, not configuration; the daemon publishes its current controller.",
  "PUT /api/v1/projects/{key}/controller":
    "Operational publication or manual revocation, not a setting; non-null publication requires the project's daemon.",
  "PUT /api/v1/projects/{key}/gated-steps":
    "The daemon publishes its configured steps at boot; config only reads them.",
  "GET /api/v1/settings/architecture-sources":
    "Cross-project aggregate; config reads each project's sources through the project route.",
  "POST /api/v1/settings/new-issue/_test":
    "Test-only process-local hook, not a production setting write.",
  "GET /api/v1/going/capability":
    "Reports only whether a text model is configured; it does not expose the model's configuration or credentials.",
  "GET /api/v1/credentials/capabilities":
    "Relays the broker's RFC 8414 capabilities, not a setting owned by Dispatch.",
  "GET /api/v1/projects/{key}/access":
    "Who sees the project, the access record its owners and administrators manage; access control, not a setting.",
  "PUT /api/v1/projects/{key}/access":
    "Writes who sees the project, the access record its owners and administrators manage; access control, not a setting.",
  "PUT /api/v1/projects/{key}/access/persons/{email}":
    "Grants one person sight of the project; access control, not a setting.",
  "DELETE /api/v1/projects/{key}/access/persons/{email}":
    "Removes one person's sight of the project; access control, not a setting.",
};

const OMITTED_V2: Record<string, string> = {
  "GET /api/v2/settings/text-model":
    "Reports only whether a text model is configured; it does not expose the model's configuration or credentials.",
  "GET /api/v2/settings/credential-broker":
    "Relays the broker's RFC 8414 capabilities, not a setting owned by Dispatch.",
  "PATCH /api/v2/projects/{key}":
    "Alternative atomic route for some project settings; config writes their individual v1 routes.",
  "PUT /api/v2/projects/{key}/controller":
    "Operational controller publication, not a configuration setting.",
  "POST /api/v2/projects/{key}/architecture-syncs":
    "Imports architecture sources; dispatch architecture-sync sends the equivalent v1 action.",
  "POST /api/v2/projects/{key}/artifacts": "Creates an artifact, not a configuration setting.",
  "POST /api/v2/projects/{key}/delivery-rank":
    "Computes a delivery order without writing a setting.",
  "POST /api/v2/projects/{key}/related-searches":
    "Searches related issues without writing a setting.",
  "POST /api/v2/projects/{key}/legion-outages":
    "The daemon's outage report, an operational publication rather than a setting.",
  "PUT /api/v2/projects/{key}/access":
    "Writes who sees the project, the access record its owners and administrators manage; access control, not a setting.",
  "PUT /api/v2/projects/{key}/access/persons/{email}":
    "Grants one person sight of the project; access control, not a setting.",
  "DELETE /api/v2/projects/{key}/access/persons/{email}":
    "Removes one person's sight of the project; access control, not a setting.",
};

// Project v2 combines these v1 writes; listing with the default-assignee option is its read twin.
const V2_TWINS: Record<string, string> = {
  "GET /api/v1/settings/project-default-assignees": "GET /api/v2/projects",
  "PUT /api/v1/projects/{key}/default-repository": "PATCH /api/v2/projects/{key}",
  "PUT /api/v1/projects/{key}/default-assignee": "PATCH /api/v2/projects/{key}",
  "PUT /api/v1/projects/{key}/proven-sessions": "PATCH /api/v2/projects/{key}",
  "DELETE /api/v1/projects/{key}/proven-sessions": "PATCH /api/v2/projects/{key}",
};

const V1_ONLY: Record<string, string> = {
  "GET /api/v1/projects/{key}/spec-sources": "The server exposes no v2 spec-source list.",
  "PUT /api/v1/projects/{key}/spec-sources/{owner}/{repo}":
    "The server exposes no v2 spec-source write.",
  "DELETE /api/v1/projects/{key}/spec-sources/{owner}/{repo}":
    "The server exposes no v2 spec-source delete.",
};

type OpenApiPaths = Record<string, Record<string, unknown>>;

test("setting declarations hold their validation constraints", () => {
  const issue = DISPATCH_SETTINGS["new-issue"] as Record<string, unknown>;
  expect(issue.requiredStringFields).toEqual(["label", "session"]);
  // The delivery order is one board order across projects: no project setting ranks it.
  expect(Object.keys(DISPATCH_SETTINGS)).not.toContain("delivery-rank-order");
});

function settingOperations(paths?: OpenApiPaths): string[] {
  const catalogue =
    paths ??
    (
      JSON.parse(openAPISource(resolve(import.meta.dir, "../schemas/dispatch-openapi.json"))) as {
        paths: OpenApiPaths;
      }
    ).paths;
  // Every project PUT/DELETE is a candidate, including a new nested family. GET-only project
  // routes are selected for the known settings families; the catalogue also has non-setting reads.
  const projectResource = /^\/api\/v1\/projects\/\{key\}\//;
  const nestedSetting =
    /^\/api\/v1\/projects\/\{key\}\/(?:legion\/daemon|architecture-source|spec-source)/;
  return Object.entries(catalogue).flatMap(([path, methods]) =>
    path.startsWith("/api/v1/settings/") ||
    path === "/api/v1/going/capability" ||
    path === "/api/v1/credentials/capabilities" ||
    nestedSetting.test(path) ||
    (projectResource.test(path) && ("put" in methods || "delete" in methods))
      ? Object.keys(methods).map((method) => `${method.toUpperCase()} ${path}`)
      : []
  );
}

function declaredOperations(
  entries: readonly (typeof DISPATCH_SETTINGS)[keyof typeof DISPATCH_SETTINGS][]
): Set<string> {
  const declared = new Set<string>();
  for (const entry of entries) {
    declared.add(`GET /api/v1${entry.read}`);
    if (entry.shape === "readonly") continue;
    for (const method of dispatchSettingWriteMethods(entry))
      declared.add(`${method} /api/v1${entry.write}`);
  }
  return declared;
}

test("every settings route in the server's OpenAPI catalogue is declared or explicitly omitted", () => {
  const operations = settingOperations();
  expect(operations.length).toBeGreaterThan(20);
  const entries = Object.values(DISPATCH_SETTINGS);
  const declared = declaredOperations(entries);
  expect(operations.filter((operation) => !declared.has(operation) && !OMITTED[operation])).toEqual(
    []
  );
  expect(
    Object.entries(OMITTED).every(
      ([operation, reason]) => operations.includes(operation) && reason.length > 0
    )
  ).toBe(true);
  const withoutDaemon = declaredOperations(
    entries.filter((entry) => entry.read !== "/projects/{key}/legion/daemon")
  );
  expect(
    operations.filter((operation) => !withoutDaemon.has(operation) && !OMITTED[operation])
  ).toContain("PUT /api/v1/projects/{key}/legion/daemon");
});

test("a new project-setting family is detected and an omitted operational route stays excluded", () => {
  const operations = settingOperations({
    "/api/v1/projects/{key}/notification-policy": { put: {} },
    "/api/v1/projects/{key}/notifications/policy": { put: {} },
    "/api/v1/projects/{key}/controller": { put: {} },
  });
  const declared = declaredOperations(Object.values(DISPATCH_SETTINGS));
  expect(operations.filter((operation) => !declared.has(operation) && !OMITTED[operation])).toEqual(
    [
      "PUT /api/v1/projects/{key}/notification-policy",
      "PUT /api/v1/projects/{key}/notifications/policy",
    ]
  );
  expect(operations).toContain("PUT /api/v1/projects/{key}/controller");
  expect(OMITTED["PUT /api/v1/projects/{key}/controller"]).toBeTruthy();
});

function v2Candidates(v2: OpenApiPaths): string[] {
  return Object.entries(v2).flatMap(([path, methods]) =>
    Object.keys(methods)
      .filter(
        (method) =>
          path.startsWith("/api/v2/settings/") ||
          (path.startsWith("/api/v2/projects/{key}") && method !== "get")
      )
      .map((method) => `${method.toUpperCase()} ${path}`)
  );
}

function undeclaredV2Operations(v2: OpenApiPaths): string[] {
  const declared = declaredOperations(Object.values(DISPATCH_SETTINGS));
  return v2Candidates(v2).filter(
    (operation) =>
      !OMITTED_V2[operation] && !declared.has(operation.replace("/api/v2/", "/api/v1/"))
  );
}

test("v2 setting and project write routes have a declared v1 twin or an explicit omission", () => {
  const v2 = (
    JSON.parse(openAPISource(resolve(import.meta.dir, "../schemas/dispatch-openapi-v2.json"))) as {
      paths: OpenApiPaths;
    }
  ).paths;
  const candidates = v2Candidates(v2);
  expect(candidates.length).toBeGreaterThan(10);
  expect(candidates).toContain("GET /api/v2/settings/text-model");
  expect(candidates).toContain("GET /api/v2/settings/credential-broker");
  expect(undeclaredV2Operations(v2)).toEqual([]);
  expect(
    undeclaredV2Operations({
      ...v2,
      "/api/v2/settings/x": { put: {} },
      "/api/v2/projects/{key}/x": { delete: {} },
    })
  ).toEqual(["PUT /api/v2/settings/x", "DELETE /api/v2/projects/{key}/x"]);
  expect(
    Object.entries(OMITTED_V2).every(
      ([operation, reason]) => candidates.includes(operation) && reason.length > 0
    )
  ).toBe(true);
});

test("every declared v1 operation is present in the server catalogue", () => {
  const v1 = (
    JSON.parse(openAPISource(resolve(import.meta.dir, "../schemas/dispatch-openapi.json"))) as {
      paths: OpenApiPaths;
    }
  ).paths;
  const missing = (operations: Iterable<string>) =>
    [...operations].filter((operation) => {
      const [method = "", path = ""] = operation.split(" ");
      return !Object.hasOwn(v1[path] ?? {}, method.toLowerCase());
    });
  const declared = declaredOperations(Object.values(DISPATCH_SETTINGS));
  expect(missing(declared)).toEqual([]);
  expect(missing([...declared, "GET /api/v1/settings/nonexistent"])).toEqual([
    "GET /api/v1/settings/nonexistent",
  ]);
});

test("new-issue write schema requires non-null label and session strings", () => {
  for (const file of ["dispatch-openapi.json", "dispatch-openapi-v2.json"]) {
    const doc = JSON.parse(openAPISource(resolve(import.meta.dir, "../schemas", file))) as {
      components: {
        schemas: Record<
          string,
          { properties: Record<string, { type?: unknown }>; required?: string[] }
        >;
      };
    };
    const schema = doc.components.schemas["PutNewIssueSettingsInput"];
    expect(schema).toBeDefined();
    expect(schema?.required).toContain("label");
    expect(schema?.required).toContain("session");
    expect(schema?.properties["label"]?.type).toBe("string");
    expect(schema?.properties["session"]?.type).toBe("string");
  }
});

type SchemaRef = { $ref?: string; anyOf?: SchemaRef[]; properties?: Record<string, unknown> };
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

/** The member names of a JSON schema reference, or of the first referenced `anyOf` member. */
function schemaMembers(doc: SettingsOpenApi, schema: SchemaRef | undefined, label: string) {
  const ref = schema?.$ref ?? schema?.anyOf?.find((part) => part.$ref)?.$ref;
  expect(ref, `${label}: schema reference`).toBeDefined();
  const resolved = doc.components.schemas[(ref ?? "").replace("#/components/schemas/", "")];
  expect(resolved?.properties, `${label}: schema properties`).toBeDefined();
  return Object.keys(resolved?.properties ?? {});
}

// `dispatch config set` accepts an object setting's read answer, drops its server-owned members,
// and sends only the members its write route declares beside the writer.
test("object settings declare their write and read-only members in v1 and v2", () => {
  for (const [file, prefix] of [
    ["dispatch-openapi.json", "/api/v1"],
    ["dispatch-openapi-v2.json", "/api/v2"],
  ] as const) {
    const doc = JSON.parse(
      openAPISource(resolve(import.meta.dir, "../schemas", file))
    ) as SettingsOpenApi;
    for (const [name, entry] of Object.entries(DISPATCH_SETTINGS)) {
      if (entry.shape !== "object") continue;
      const read =
        doc.paths[`${prefix}${entry.read}`]?.get?.responses?.["200"]?.content?.["application/json"]
          ?.schema;
      const write =
        doc.paths[`${prefix}${entry.write}`]?.put?.requestBody?.content["application/json"]?.schema;
      const writeMembers = schemaMembers(doc, write, `${name} write in ${file}`);
      expect(
        writeMembers.filter((member) => member !== "actor").sort(),
        `${name} write in ${file}`
      ).toEqual([...entry.fields].sort());
      expect(
        schemaMembers(doc, read, `${name} read in ${file}`)
          .filter((member) => !writeMembers.includes(member) && member !== "write_recipients")
          .sort(),
        `${name} read in ${file}`
      ).toEqual([...entry.readOnlyFields].sort());
    }
  }
});

test("each declared setting has its v2 route or an explicit v1-only reason", () => {
  const doc = JSON.parse(
    openAPISource(resolve(import.meta.dir, "../schemas/dispatch-openapi-v2.json"))
  ) as {
    paths: OpenApiPaths;
  };
  const declared = declaredOperations(Object.values(DISPATCH_SETTINGS));
  const missing = (paths: OpenApiPaths) =>
    [...declared].filter((operation) => {
      if (V1_ONLY[operation]) return false;
      const twin = V2_TWINS[operation] ?? operation.replace("/api/v1/", "/api/v2/");
      const [method = "", path = ""] = twin.split(" ");
      return !Object.hasOwn(paths[path] ?? {}, method.toLowerCase());
    });
  expect(missing(doc.paths)).toEqual([]);
  expect(
    Object.entries(V1_ONLY).every(
      ([operation, reason]) => declared.has(operation) && reason.length > 0
    )
  ).toBe(true);
  expect(Object.keys(V2_TWINS).every((operation) => declared.has(operation))).toBe(true);
  for (const operation of Object.keys(V1_ONLY)) {
    const [method = "", path = ""] = operation.replace("/api/v1/", "/api/v2/").split(" ");
    expect(Object.hasOwn(doc.paths[path] ?? {}, method.toLowerCase())).toBe(false);
  }
  const path = "/api/v2/settings/new-issue";
  const broken = { ...doc.paths, [path]: { ...doc.paths[path] } };
  delete broken[path]?.["put"];
  expect(missing(broken)).toContain("PUT /api/v1/settings/new-issue");
  const patchPath = "/api/v2/projects/{key}";
  const withoutPatch = { ...doc.paths, [patchPath]: { ...doc.paths[patchPath] } };
  delete withoutPatch[patchPath]?.["patch"];
  expect(missing(withoutPatch)).toContain("PUT /api/v1/projects/{key}/default-repository");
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

// The members of PATCH /api/v2/projects/{key} that write the declared settings it carries.
const PATCH_SETTING_MEMBERS: Record<string, string> = {
  "PUT /api/v1/projects/{key}/default-assignee": "default_assignee",
  "PUT /api/v1/projects/{key}/default-repository": "default_repository",
  "PUT /api/v1/projects/{key}/proven-sessions": "proven_sessions",
  "DELETE /api/v1/projects/{key}/proven-sessions": "proven_sessions",
};

function scopedOperation(paths: OpenApiPaths, operation: string): ScopedOperation | undefined {
  const [method = "", path = ""] = operation.split(" ");
  return paths[path]?.[method.toLowerCase()] as ScopedOperation | undefined;
}

function routeNeedsSettings(operation: ScopedOperation | undefined): boolean {
  return operation?.["x-oauth-scopes"]?.includes("settings") ?? false;
}

// A rule on the member's presence, with no value, holds every value the member can carry.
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

// Every write of a declared setting, on both versions, and the place each must name the
// `settings` scope: the route's own scopes, or the PATCH member's authority.
function settingsWritesWithoutScope(v1: OpenApiPaths, v2: OpenApiPaths): string[] {
  const missing: string[] = [];
  for (const operation of declaredOperations(Object.values(DISPATCH_SETTINGS))) {
    if (operation.startsWith("GET ")) continue;
    if (!routeNeedsSettings(scopedOperation(v1, operation))) missing.push(operation);
    if (V1_ONLY[operation]) continue;
    const member = PATCH_SETTING_MEMBERS[operation];
    if (member !== undefined) {
      if (!memberNeedsSettings(scopedOperation(v2, "PATCH /api/v2/projects/{key}"), member)) {
        missing.push(`PATCH /api/v2/projects/{key} ${member}`);
      }
      continue;
    }
    const twin = operation.replace("/api/v1/", "/api/v2/");
    if (!routeNeedsSettings(scopedOperation(v2, twin))) missing.push(twin);
  }
  return missing;
}

// The daemon publishes the gated steps at every boot with a credential that holds no scope, so
// neither route that takes them may need `settings`.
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

test("every write of a declared setting needs the settings scope, in v1 and v2, and gated steps do not", () => {
  const read = (file: string) =>
    (
      JSON.parse(openAPISource(resolve(import.meta.dir, "../schemas", file))) as {
        paths: OpenApiPaths;
      }
    ).paths;
  const v1 = read("dispatch-openapi.json");
  const v2 = read("dispatch-openapi-v2.json");
  expect(settingsWritesWithoutScope(v1, v2)).toEqual([]);
  expect(gatedStepsWritesNeedingSettings(v1, v2)).toEqual([]);

  // Controls: the checks see a route that lost the scope, a PATCH member that lost its authority,
  // and a gated-steps write that gained the scope.
  const daemonPath = "/api/v2/projects/{key}/legion/daemon";
  const withoutDaemonScope = {
    ...v2,
    [daemonPath]: {
      ...v2[daemonPath],
      put: { ...scopedOperation(v2, `PUT ${daemonPath}`), "x-oauth-scopes": [] },
    },
  };
  expect(settingsWritesWithoutScope(v1, withoutDaemonScope)).toEqual([`PUT ${daemonPath}`]);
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
  expect(settingsWritesWithoutScope(v1, withoutAssigneeRule)).toEqual([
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

test("the new-issue write route declares INVALID_BODY in v1 and v2", () => {
  for (const [version, file] of [
    ["v1", "dispatch-openapi.json"],
    ["v2", "dispatch-openapi-v2.json"],
  ] as const) {
    const doc = JSON.parse(openAPISource(resolve(import.meta.dir, "../schemas", file))) as {
      paths: Record<
        string,
        {
          put?: {
            description?: string;
            responses?: Record<string, unknown>;
            "x-refusal-codes"?: Record<string, number>;
          };
        }
      >;
    };
    const put = doc.paths[`/api/${version}/settings/new-issue`]?.put;
    if (version === "v1") {
      expect(put?.description).toContain("400 INVALID_BODY");
      expect(put?.responses?.["400"]).toBeDefined();
    } else {
      expect(put?.["x-refusal-codes"]?.["INVALID_BODY"]).toBe(400);
    }
  }
});
