import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import * as ts from "typescript";

import {
  commentBodyRequest,
  createApiClient,
  type DispatchApiClient,
  projectAccessPersonRequest,
  projectAccessRequest,
  type WriteBounds,
} from "../api/client";
import { unsubscribeWrite } from "../features/issue/unsubscribe-write";

const WEB_SRC_ROOT = join(import.meta.dir, "..");
const V2_PATHS = join(import.meta.dir, "../../../../contracts/schemas/dispatch-openapi-v2/paths");

const UNREAD = "?";
const CLIENT_HELPERS = new Set(["patch", "post", "put", "remove", "writeRequest"]);
const REQUEST_SENDERS = /(?:^|\.)(?:exchange|fetch|json|response)$/u;

interface Operation {
  readonly parameters?: readonly { readonly in: string; readonly name: string }[];
}

const OPERATIONS = readdirSync(V2_PATHS).map((file) => ({
  operations: JSON.parse(readFileSync(join(V2_PATHS, file), "utf8")) as Record<string, Operation>,
  segments: decodeURIComponent(file.slice(0, -".json".length)).split("/"),
}));

function declaresKey(method: string, path: string): boolean {
  const sent = path.split("/");
  const literals = (segments: readonly string[]) =>
    segments.filter((segment) => !segment.startsWith("{")).length;
  const [route] = OPERATIONS.filter(
    ({ operations, segments }) =>
      method.toLowerCase() in operations &&
      segments.length === sent.length &&
      segments.every((segment, at) => segment.startsWith("{") || segment === sent[at])
  ).sort((a, b) => literals(b.segments) - literals(a.segments));
  if (route === undefined) throw new Error(`no document has ${method} ${path}`);
  return (route.operations[method.toLowerCase()]?.parameters ?? []).some(
    (parameter) => parameter.in === "header" && parameter.name === "Idempotency-Key"
  );
}

function initializerOf(name: ts.Identifier): ts.Expression | undefined {
  for (let around: ts.Node = name.parent; around !== undefined; around = around.parent) {
    if (!ts.isBlock(around) && !ts.isSourceFile(around)) continue;
    for (const statement of around.statements) {
      if (!ts.isVariableStatement(statement)) continue;
      for (const { initializer, name: declared } of statement.declarationList.declarations) {
        if (ts.isIdentifier(declared) && declared.text === name.text) return initializer;
      }
    }
  }
  return undefined;
}

function textsOf(node: ts.Expression | undefined): readonly string[] | undefined {
  if (node === undefined) return undefined;
  if (ts.isStringLiteralLike(node)) return [node.text];
  if (ts.isTemplateExpression(node)) {
    return [node.head.text + node.templateSpans.map(({ literal }) => `{}${literal.text}`).join("")];
  }
  if (ts.isConditionalExpression(node)) {
    const whenTrue = textsOf(node.whenTrue);
    const whenFalse = textsOf(node.whenFalse);
    return whenTrue === undefined || whenFalse === undefined
      ? undefined
      : [...whenTrue, ...whenFalse];
  }
  if (ts.isIdentifier(node)) return textsOf(initializerOf(node));
  if (ts.isCallExpression(node) && node.expression.getText() === "routeUrl") {
    return textsOf(node.arguments[0]);
  }
  return undefined;
}

function memberOf(object: ts.ObjectLiteralExpression, name: string): ts.Expression | undefined {
  for (const property of object.properties) {
    if (property.name === undefined || property.name.getText() !== name) continue;
    if (ts.isPropertyAssignment(property)) return property.initializer;
    if (ts.isShorthandPropertyAssignment(property)) return property.name;
  }
  return undefined;
}

function insideAClientHelper(node: ts.Node): boolean {
  for (let around = node.parent; around !== undefined; around = around.parent) {
    if (ts.isMethodDeclaration(around) || ts.isFunctionDeclaration(around)) {
      return CLIENT_HELPERS.has(around.name?.getText() ?? "");
    }
  }
  return false;
}

function requestAt(
  node: ts.Node
): { method: ts.Expression | string; path: ts.Expression | undefined } | undefined {
  if (ts.isCallExpression(node)) {
    const callee = node.expression.getText();
    if (callee === "writeRequest" && node.arguments[0] !== undefined) {
      return { method: node.arguments[0], path: node.arguments[1] };
    }
    const method = callee === "this.put" ? "PUT" : callee === "this.remove" ? "DELETE" : undefined;
    return method === undefined ? undefined : { method, path: node.arguments[0] };
  }
  if (!ts.isObjectLiteralExpression(node)) return undefined;
  const method = memberOf(node, "method");
  const path = memberOf(node, "path");
  if (method === undefined) return undefined;
  const sent =
    ts.isCallExpression(node.parent) && REQUEST_SENDERS.test(node.parent.expression.getText());
  return path !== undefined || sent || memberOf(node, "headers") !== undefined
    ? { method, path }
    : undefined;
}

function changesIn(file: string): readonly string[] {
  const source = readFileSync(join(WEB_SRC_ROOT, file), "utf8");
  if (!/\bmethod\b|\bwriteRequest\b|this\.(?:put|remove)\(/u.test(source)) return [];
  const tree = ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true);
  const found: string[] = [];
  const visit = (node: ts.Node): void => {
    ts.forEachChild(node, visit);
    const request = requestAt(node);
    if (request === undefined || insideAClientHelper(node)) return;
    const methods =
      typeof request.method === "string"
        ? [request.method]
        : (textsOf(request.method) ?? [UNREAD]).map((method) => method.toUpperCase());
    const paths = textsOf(request.path) ?? [UNREAD];
    for (const method of methods.filter((each) => !["GET", "PATCH", "POST"].includes(each))) {
      for (const path of paths) {
        if (path !== UNREAD && !path.startsWith("/api/v2")) continue;
        const at = path === UNREAD || method === UNREAD ? ` in ${file}` : "";
        found.push(`${method} ${path.replaceAll(/\{[^}]*\}/gu, "{}")}${at}`);
      }
    }
  };
  visit(tree);
  return found;
}

const keptByAnEarlierPage = {
  carried: "DELETE",
  detail: null,
  key: "press-1",
  keyed: false,
  kind: "write",
  label: "Planner unsubscribed from CORE-1",
  login: "alice",
  made: "saved",
  presentation: "indicator",
  pressedAt: 1_700_000_000_000,
  request: { method: "DELETE", path: "/api/v1/issues/CORE-1/subscribers/planner" },
  sent: true,
  state: { status: "sending" },
  target: null,
} as const;

const CHANGES: Readonly<
  Record<string, (api: DispatchApiClient, bounds: WriteBounds) => Promise<unknown>>
> = {
  "DELETE /api/v2/artifacts/{}/subscribers/{}": (api, bounds) =>
    api.unsubscribeArtifactSession("artifact-1", "planner", bounds),
  "DELETE /api/v2/comments/{}": (api, bounds) =>
    api.send({ body: {}, method: "DELETE", path: "/api/v2/comments/comment-1" }, bounds),
  "DELETE /api/v2/issues/{}/subscribers/{}": (api, bounds) =>
    api.unsubscribeIssueSession("CORE-1", "planner", bounds),
  "DELETE /api/v2/me/agent-tokens/{}": (api, bounds) => api.revokeAgentToken("token-1", bounds),
  "DELETE /api/v2/me/github-account": (api, bounds) => api.disconnectGitHubAccount(bounds),
  "DELETE /api/v2/me/push-subscriptions/{}": (api, bounds) =>
    api.deletePushSubscription("push-1", bounds),
  "DELETE /api/v2/projects/{}/access/persons/{}": (api, bounds) =>
    api.send(projectAccessPersonRequest("CORE", "bob@example.com", false), bounds),
  "DELETE /api/v2/projects/{}/architecture-sources/{}/{}": (api, bounds) =>
    api.deleteArchitectureSource("CORE", "acme/infra", bounds),
  "DELETE /api/v2{}": (api, bounds) => {
    const request = unsubscribeWrite.kind.adopts?.(keptByAnEarlierPage)?.request;
    if (request == null) throw new Error("the earlier unsubscribe was not adopted");
    return api.send(request, bounds);
  },
  "PUT /api/v2/comments/{}/body": (api, bounds) =>
    api.saveCommentBody(commentBodyRequest("comment-1", { body: "Beta" }, '"4"'), bounds),
  "PUT /api/v2/going-requests/{}/cancellation": (api, bounds) =>
    api.cancelGoingRequest("going-1", "stopped", bounds),
  "PUT /api/v2/members/{}": (api, bounds) =>
    api.putMember("bob@example.com", { member_kind: "full" }, bounds),
  "PUT /api/v2/projects/{}/access": (api, bounds) =>
    api.send(projectAccessRequest("CORE", { visibility: "public" }), bounds),
  "PUT /api/v2/projects/{}/access/persons/{}": (api, bounds) =>
    api.send(projectAccessPersonRequest("CORE", "bob@example.com", true), bounds),
  "PUT /api/v2/projects/{}/architecture-sources/{}/{}": (api, bounds) =>
    api.putArchitectureSource("CORE", "acme/infra", { branch: "main" }, bounds),
  "PUT /api/v2/settings/delivery": (api, bounds) =>
    api.putDeliverySettings(
      {
        deploy_repo: "acme/widgets",
        deploy_workflow_path: "deploy.yml",
        population_authors: ["octocat"],
        pr_checks_workflow_path: "checks.yml",
        production_job_names: ["release"],
      },
      bounds
    ),
};

const PASSED_ON = [
  "? ? in api/client.ts",
  "? ? in api/client.ts",
  "? ? in features/writes/write-storage.ts",
  "? ? in features/writes/write-storage.ts",
  "? ? in features/writes/write-store.ts",
];

// SLOW(>=2s): it parses each source file of the web app that can write.
test("the calls above are every PUT and DELETE to /api/v2 in the web app's source, beside the places that pass on a request built elsewhere", () => {
  const files = readdirSync(WEB_SRC_ROOT, { recursive: true, encoding: "utf8" }).filter(
    (file) =>
      /\.tsx?$/u.test(file) &&
      !/\.test\.tsx?$|(?:^|\/)__tests__\/|(?:-fixtures?|-harness|-rig)\.tsx?$/u.test(file)
  );
  const found = files.flatMap((file) => changesIn(file));
  const unread = found.filter((change) => change.startsWith(`${UNREAD} ${UNREAD} `));
  expect(unread.sort()).toEqual(PASSED_ON);
  const read = new Set(found.filter((change) => !unread.includes(change)));
  expect([...read].sort()).toEqual(Object.keys(CHANGES).sort());
});

test("each PUT and DELETE to /api/v2 carries its press's key exactly where the server reads one", async () => {
  const withoutKey: string[] = [];
  for (const [change, send] of Object.entries(CHANGES)) {
    const sent: { key: string | null; method: string; path: string }[] = [];
    const api = createApiClient(async (input, init) => {
      const key = new Headers(init?.headers).get("Idempotency-Key");
      sent.push({ key, method: init?.method ?? "GET", path: String(input) });
      return Response.json({});
    });
    await send(api, { key: `press of ${change}` });
    const [method = "", path = ""] = change.split(" ");
    expect(sent, change).toHaveLength(1);
    const [request] = sent;
    if (request === undefined) return;
    const spelled = new RegExp(`^${path.replaceAll("{}", ".+")}$`, "u");
    expect({ method: request.method, spelled: spelled.test(request.path) }, change).toEqual({
      method,
      spelled: true,
    });
    const reads = declaresKey(request.method, request.path);
    expect(request.key, change).toBe(reads ? `press of ${change}` : null);
    if (!reads) withoutKey.push(change);
  }
  expect(withoutKey).toEqual(["PUT /api/v2/settings/delivery"]);
});
