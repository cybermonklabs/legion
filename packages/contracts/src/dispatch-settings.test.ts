import { expect, test } from "bun:test";
import { resolve } from "node:path";
import { openAPISource } from "../scripts/openapi-files";
import { DISPATCH_SETTINGS } from "./dispatch-api-core";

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
  "GET /api/v1/settings/architecture-sources":
    "Cross-project aggregate; config reads each project's sources through the project route.",
  "POST /api/v1/settings/new-issue/_test":
    "Test-only process-local hook, not a production setting write.",
};

function settingOperations(): string[] {
  const document = JSON.parse(
    openAPISource(resolve(import.meta.dir, "../schemas/dispatch-openapi.json"))
  ) as { paths: Record<string, Record<string, unknown>> };
  const projectSetting =
    /^\/api\/v1\/projects\/\{key\}\/(?:controller|default-|gated-steps|proven-sessions|legion\/daemon|architecture-source|spec-source)/;
  return Object.entries(document.paths).flatMap(([path, methods]) =>
    path.startsWith("/api/v1/settings/") || projectSetting.test(path)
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
    if (entry.shape !== "readonly") declared.add(`PUT /api/v1${entry.write}`);
    if (entry.unset === "delete" || entry.unset === "source")
      declared.add(`DELETE /api/v1${entry.write}`);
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
