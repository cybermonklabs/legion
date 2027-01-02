import { expect, jest, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import * as ts from "typescript";

import {
  ApiError,
  type ArtifactDeleteWireGuard,
  askFollowerRequest,
  commentBodyRequest,
  createApiClient,
  type DispatchApiClient,
  deleteCommentRequest,
  projectAccessPersonRequest,
  projectAccessRequest,
  type WriteBounds,
  WriteRetryCheckError,
} from "../api/client";
import { type DeleteRoute, GONE_ANSWERS } from "../api/delete-routes";
import { FIRST_BACKOFF_MS, writeUnderKey } from "../features/writes/keyed-write";
import { settle } from "./fake-clock";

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
        const checked = [UNREAD, "DELETE"].includes(method) || path.startsWith("/api/v2");
        if (path !== UNREAD && !checked) continue;
        const at = path === UNREAD || method === UNREAD ? ` in ${file}` : "";
        found.push(`${method} ${unnamed(path)}${at}`);
      }
    }
  };
  visit(tree);
  return found;
}

type Send = (api: DispatchApiClient, bounds: WriteBounds) => Promise<unknown>;

const approvedDelete: ArtifactDeleteWireGuard = {
  prepare: async () => () => ({ started() {}, routeNotOffered() {} }),
};

const DELETES: Readonly<Record<DeleteRoute, Send>> = {
  "/api/v1/artifacts/{id}": (api, bounds) =>
    api.send({ method: "DELETE", path: "/api/v1/artifacts/artifact-1" }, bounds),
  "/api/v1/asks/{id}/followers/{session_id}": (api, bounds) =>
    api.send(askFollowerRequest("ask-1", "planner"), bounds),
  "/api/v1/issues/{key}/claim": (api, bounds) => api.releaseIssueClaim("CORE-1", bounds),
  "/api/v1/projects/{key}/legion/daemon": (api, bounds) => api.deleteLegionDaemon("CORE", bounds),
  "/api/v2/artifacts/{id}": (api, bounds) =>
    api.deleteArtifact("artifact-1", bounds, approvedDelete),
  "/api/v2/artifacts/{id}/subscribers/{session_id}": (api, bounds) =>
    api.unsubscribeArtifactSession("artifact-1", "planner", bounds),
  "/api/v2/comments/{id}": (api, bounds) => api.send(deleteCommentRequest("comment-1"), bounds),
  "/api/v2/credential-grants/{id}": (api, bounds) => api.revokeCredentialGrant("grant-1", bounds),
  "/api/v2/issues/{key}/subscribers/{session_id}": (api, bounds) =>
    api.unsubscribeIssueSession("CORE-1", "planner", bounds),
  "/api/v2/machine-logins/{id}": (api, bounds) => api.revokeMachineLogin("login-1", bounds),
  "/api/v2/me/github-account": (api, bounds) => api.disconnectGitHubAccount(bounds),
  "/api/v2/me/push-subscriptions/{id}": (api, bounds) =>
    api.deletePushSubscription("push-1", bounds),
  "/api/v2/me/signins/{id}": (api, bounds) => api.revokeSignIn("signin-1", bounds),
  "/api/v2/projects/{key}/access/persons/{email}": (api, bounds) =>
    api.send(projectAccessPersonRequest("CORE", "bob@example.com", false), bounds),
  "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}": (api, bounds) =>
    api.deleteArchitectureSource("CORE", "acme/infra", bounds),
  "/api/v2/tokens/{id}": (api, bounds) => api.revokeAgentToken("token-1", bounds),
};

const unnamed = (route: string): string => route.replaceAll(/\{[^}]*\}/gu, "{}");

const CHANGES: Readonly<Record<string, Send>> = {
  ...Object.fromEntries(
    Object.entries(DELETES).map(([route, send]) => [`DELETE ${unnamed(route)}`, send])
  ),
  "PUT /api/v2/asks/{}/rewrite": (api, bounds) => api.rewriteAsk("ask-1", bounds),
  "PUT /api/v2/comments/{}/body": (api, bounds) =>
    api.saveCommentBody(commentBodyRequest("comment-1", { body: "Beta" }, '"4"'), bounds),
  "PUT /api/v2/credential-requests/{}/state": (api, bounds) =>
    api.denyCredentialRecord("record-1", { code: "ABCD-1234" }, bounds),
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
};

const REPEATED_FROM_A_KEPT_WRITE_ONLY = ["DELETE /api/v1/artifacts/{}"];

const SENT_ONLY_BY_THE_DOCUMENT_DELETE: readonly string[] = [
  "/api/v1/artifacts/{id}",
  "/api/v2/artifacts/{id}",
];

const PASSED_ON = [
  "? ? in api/client.ts",
  "? ? in api/client.ts",
  "? ? in features/writes/write-storage.ts",
  "? ? in features/writes/write-storage.ts",
  "? ? in features/writes/write-store.ts",
  "? ? in features/writes/write-store.ts",
];

// SLOW(>=2s): it parses each source file of the web app that can write.
test("the calls above are every DELETE, and every PUT to /api/v2, in the web app's source, beside the places that pass on a request built elsewhere", () => {
  const files = readdirSync(WEB_SRC_ROOT, { recursive: true, encoding: "utf8" }).filter(
    (file) =>
      /\.tsx?$/u.test(file) &&
      !/\.test\.tsx?$|(?:^|\/)__tests__\/|(?:-fixtures?|-harness|-rig)\.tsx?$/u.test(file)
  );
  const found = files.flatMap((file) => changesIn(file));
  const unread = found.filter((change) => change.startsWith(`${UNREAD} ${UNREAD} `));
  expect(unread.sort()).toEqual(PASSED_ON);
  const read = new Set(found.filter((change) => !unread.includes(change)));
  expect([...read].sort()).toEqual(
    Object.keys(CHANGES)
      .filter((change) => !REPEATED_FROM_A_KEPT_WRITE_ONLY.includes(change))
      .sort()
  );
});

test("each PUT and DELETE to /api/v2 carries its press's key exactly where the server reads one", async () => {
  const withoutKey: string[] = [];
  const toV2 = Object.entries(CHANGES).filter(([change]) => change.includes(" /api/v2/"));
  for (const [change, send] of toV2) {
    const sent: { key: string | null; method: string; path: string }[] = [];
    const api = createApiClient(async (input, init) => {
      const key = new Headers(init?.headers).get("Idempotency-Key");
      const { pathname } = new URL(String(input), "http://localhost/");
      sent.push({ key, method: init?.method ?? "GET", path: pathname });
      return change === "DELETE /api/v2/artifacts/{}"
        ? new Response(null, { status: 204 })
        : Response.json({});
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
  expect(withoutKey).toEqual([]);
});

test("a DELETE of a document sent as a raw request is refused before it goes out, on either route", async () => {
  let sends = 0;
  const api = createApiClient(async () => {
    sends += 1;
    return new Response(null, { status: 204 });
  });
  await expect(
    DELETES["/api/v1/artifacts/{id}"](api, { key: "press of the v1 route" })
  ).rejects.toBeInstanceOf(WriteRetryCheckError);
  await expect(
    api.send(
      { method: "DELETE", path: "/api/v2/artifacts/artifact-1" },
      { key: "press of the v2 route" }
    )
  ).rejects.toBeInstanceOf(WriteRetryCheckError);
  expect(sends).toBe(0);
});

test.each([
  ["its route's row names", (code: string | null) => code],
  ["its route's row does not name", () => null],
])(
  "a DELETE whose answer was lost and whose repeat is answered a 404 that %s",
  async (_which, named) => {
    jest.useFakeTimers();
    try {
      const ended: Record<string, string> = {};
      const expected: Record<string, string> = {};
      const resent = Object.entries(DELETES).filter(
        ([route]) => !SENT_ONLY_BY_THE_DOCUMENT_DELETE.includes(route)
      );
      for (const [route, send] of resent) {
        const code = named(GONE_ANSWERS[route as DeleteRoute]);
        expected[route] = code === null ? "failed" : "done";
        let sends = 0;
        const api = createApiClient(() => {
          sends += 1;
          return sends === 1
            ? Promise.reject(new TypeError("Failed to fetch"))
            : Promise.resolve(
                Response.json({ code: code ?? "OTHER_NOT_FOUND", error: "gone" }, { status: 404 })
              );
        });
        const ending = writeUnderKey((bounds) => send(api, bounds), `press of ${route}`, {
          carried: null,
        }).then(
          (answer) => (answer === null ? "done" : "answered"),
          (error: unknown) => (error instanceof ApiError && error.status === 404 ? "failed" : error)
        );
        await settle();
        jest.advanceTimersByTime(FIRST_BACKOFF_MS);
        ended[route] = String(await ending);
        expect(sends, route).toBe(2);
      }
      expect(ended).toEqual(expected);
    } finally {
      jest.useRealTimers();
    }
  }
);
