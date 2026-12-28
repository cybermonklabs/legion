import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import type { Artifact } from "@legion/contracts";
import ts from "typescript";
import { bearerCredential } from "../bearer";
import { dispatchClientFor } from "../dispatch-commands/context";
import { liveBlocks, resolveArtifact } from "../dispatch-commands/document-targets";
import { type ExecuteDispatchToolInput, executeDispatchTool } from "../dispatch-execute";
import { type DispatchClient, DispatchUnreachableError } from "../dispatch-http";
import { artifactBody } from "./dispatch-command-surface-responses";
import {
  classifyArtifactRequest,
  projectDocumentInventory,
  projectDocumentPage,
  serveFixtureRequest,
} from "./dispatch-document-request";
import { WHOAMI_NO_CUT } from "./whoami-stand-in";

const packages = resolve(import.meta.dir, "../../..");
const transportPath = "envoy-client/src/dispatch-http.ts";
const command = (file: string) => `envoy-client/src/dispatch-commands/${file}.ts`;
const resolver = command("document-targets");
const readCommand = command("read");
const deleteCommand = command("document-delete");
const pictureTools = "envoy-client/src/dispatch-picture-tools.ts";
const piTools = "pi-legion/src/tools.ts";
const piExtension = "pi-legion/extensions/legion.ts";
const sourceExporter = "pi-legion/scripts/skill-scenarios/fetch-spec-sources.ts";
const sourceAdapter = "pi-legion/scripts/skill-scenarios/production-dispatch.ts";
const deletedInventory = "listWithDeleted";
const verifiedId = "VerifiedDocumentId";
const verifiedIdTypes = [verifiedId, "ResolvedIssueDocument"];
const contents = (path: string) => readFileSync(join(packages, path), "utf8");

type Allowance = readonly [scope: string, access: string, ...destination: string[]];

// These calls use the identity returned by the resolver or by another Dispatch read.
const continuations: Readonly<Record<string, readonly Allowance[]>> = {
  [command("answer")]: [["askOwner", "client.getArtifact", "ask.artifact_id"]],
  [command("asks")]: [
    ["replyToAskCandidates", "client.getArtifactAsks", "resolved.artifact.id"],
    ["askCommand", "client.artifactAsk", "resolved.artifact.id"],
    ["editAskCommand", "client.docRead", "block"],
  ],
  [command("conversation")]: [
    ["resolveCommentArgument", "client.getArtifactComments", "artifact.id"],
    ["ownedComment", "client.getArtifactComments", "resolved.artifact.id"],
    ["ownedComment", "client.artifactComment", "resolved.artifact.id"],
    ["suggestCommand", "client.artifactSuggest", "resolved.artifact.id"],
  ],
  [command("decision-blocks")]: [
    ["blockAsks", "client.getArtifactAsks", "resolved.artifact.id"],
    ["refuseOpenDecisionBlocks", "client.artifactBlocks", "artifact.id"],
    ["refuseOpenDecisionBlocks", "client.docRead", "artifact.id", "latest"],
    ["refuseOpenDecisionBlocks.liveText", "client.docRead", "artifact.id"],
    ["refuseRemovingOpenDecisionBlocks", "client.artifactBlocks", "artifact.id"],
  ],
  [deleteCommand]: [
    ["artifactDeleteCommand", "client.deleteArtifact", "artifact.id"],
    [
      "artifactDeleteCommand",
      deletedInventory,
      "client",
      'owner.kind === "project" ? owner : { kind: "issue", issue: resolved.issue?.key ?? owner.issue }',
    ],
    ["artifactDeleteCommand", "client.getArtifact", "artifact.id"],
    ["artifactRestoreCommand", "client.restoreArtifact", "named.artifact.id"],
  ],
  [command("documents")]: [
    ["docEditCommand", "client.docRead", "resolved.artifact.id"],
    ["docEditCommand", "client.docEdit", "resolved.artifact.id"],
    ["docReadCommand", "client.docRead", "resolved.artifact.id", "version", "cut"],
    ["docReadCommand", "client.getArtifact", "resolved.artifact.id", "cut"],
    ["docReadCommand", "client.getArtifact", "resolved.artifact.id", "cut"],
    ["requestApprovalCommand", "client.requestApproval", "resolved.artifact.id"],
    ["planApproveCommand", "client.planApprove", "resolved.artifact.id"],
    ["artifactRenameCommand", "client.renameArtifact", "resolved.artifact.id"],
    ["artifactCommand", "client.getArtifact", "held.id"],
    ["artifactCommand", "client.docRead", "held.id"],
  ],
  [readCommand]: [
    ["readCommand", "client.getArtifactAsks", "await documentIdOf(ref)"],
    ["readCommand", "client.getArtifactComments", "await documentIdOf(ref)"],
  ],
  [command("reasoning")]: [
    ["premortemConvertCommand", "client.convertPremortem", "issueKey", "document.artifact.slug"],
  ],
  [command("render-graph")]: [["typedBlockOf", "client.artifactBlocks", "artifact"]],
  [command("render-item")]: [
    ["openAnchoredThreads", "client.getArtifactAsks", "resolved.artifact.id"],
    ["openAnchoredThreads", "client.getArtifactComments", "resolved.artifact.id"],
  ],
  [command("results")]: [
    ["askOwnerDetails", "client.getArtifact", "ask.artifact_id"],
    ["ownerOfComment", "client.getArtifact", "comment.artifact_id"],
  ],
  [command("reviews")]: [["reviewCommand", "client.reviewArtifact", "artifact.id"]],
  [command("spec-form")]: [
    ["specFormCommand", "client.specForm", "resolved.artifact.id", "version"],
  ],
  [sourceExporter]: [
    ["fetchIssue", "dispatch.artifactText", "issue.primary_artifact_id"],
    ["fetchDocument", "dispatch.artifactText", "artifact.id"],
  ],
  [sourceAdapter]: [
    ["ProductionDispatch.artifactText", "this.#get", '["api", "v1", "artifacts", id, "text"]'],
  ],
};

// An owner's inventory can be rendered without resolving a user-supplied document name.
const inventories: Readonly<Record<string, readonly Allowance[]>> = {
  [readCommand]: [
    ["readCommand", "client.listProjectDocuments", "projectOwner.project"],
    ["readCommand", "client.listProjectArtifacts", "projectOwner.project", "true", "cut"],
  ],
  [command("render-issue")]: [
    ["issueSummary", "issue.artifacts"],
    ["issueSummary", "issue.artifacts"],
  ],
  [command("spec-form")]: [
    ["issueForms", "(await client.getIssue(issue)).artifacts"],
    ["issueTerms", "(await client.getIssue(issue)).artifacts"],
    ["rootForms.walk", "client.listIssueArtifacts", "child.key"],
    ["latestForm", "client.specForm", "artifact.id"],
  ],
};

// These are reads of uploaded media, not document text; picture reads require a pinned version.
const media: Readonly<Record<string, readonly Allowance[]>> = {
  [command("documents")]: [
    ["docReadCommand", "agentArtifact from ownerArguments"],
    [
      "docReadCommand",
      "client.getAgentArtifact",
      "agentArtifact.session",
      "agentArtifact.slug",
      "cut",
    ],
  ],
  [command("uploaded-file")]: [
    ["readUploadedFile", "client.fileVersion", "artifact.id", "number", "read"],
  ],
  [pictureTools]: [
    ["pictureTarget", "client.getAgentArtifact", "agent.session", "agent.slug", "read"],
    ["pictureTarget", "client.getIssueArtifact", "owner.issue", "slug", "read"],
    ["pictureTarget", "client.getProjectArtifact", "owner.project", "slug", "read"],
    ["readPictures", "client.fileVersion", "artifact.id", "target.version", "read"],
  ],
};

// The artifact command checks the held upload name before writing; picture writes send a local file.
const uploads: Readonly<Record<string, readonly Allowance[]>> = {
  [command("documents")]: [
    ["artifactCommand", "client.projectArtifact", "artifactOwner.project", "artifactInput"],
    ["artifactCommand", "client.artifact", "issue()", "artifactInput"],
  ],
  [command("command-context")]: [
    ["commandContext.writePictures", "client.projectArtifact", "to.project", "upload"],
    ["commandContext.writePictures", "client.artifact", "to.issue", "upload"],
  ],
  [command("conversation")]: [
    ["messageCommand", "client.agentArtifact", "hostSession", "upload"],
    ["directReplyCommand", "client.agentArtifact", "hostSession", "upload"],
    ["messageCommand", "client.artifact", "issueKey", "upload"],
  ],
};
const allowances = [continuations, inventories, media, uploads];

function walk(node: ts.Node, visit: (node: ts.Node) => void): void {
  visit(node);
  ts.forEachChild(node, (child) => walk(child, visit));
}

function literal(node: ts.Node | undefined): string | undefined {
  return node !== undefined && ts.isStringLiteralLike(node) ? node.text : undefined;
}

function isArtifactRoute(node: ts.Node): boolean {
  return (
    ts.isArrayLiteralExpression(node) &&
    literal(node.elements[0]) === "api" &&
    /^v\d+$/.test(literal(node.elements[1]) ?? "") &&
    node.elements.some((element) => literal(element) === "artifacts")
  );
}

function staticName(node: ts.Node): string | undefined {
  if (ts.isIdentifier(node) || ts.isPrivateIdentifier(node)) return node.text;
  return literal(ts.isComputedPropertyName(node) ? node.expression : node);
}

function memberName(node: ts.Node): string | undefined {
  if (ts.isPropertyAccessExpression(node)) return node.name.text;
  if (ts.isElementAccessExpression(node)) return literal(node.argumentExpression);
  if (ts.isBindingElement(node) && ts.isObjectBindingPattern(node.parent)) {
    return staticName(node.propertyName ?? node.name);
  }
  return undefined;
}

function artifactRouteMethods(text: string): ReadonlySet<string> {
  const source = ts.createSourceFile(transportPath, text, ts.ScriptTarget.Latest, true);
  const client = source.statements.find(
    (node): node is ts.ClassDeclaration =>
      ts.isClassDeclaration(node) && node.name?.text === "DispatchClient"
  );
  if (client === undefined) throw new Error(`${transportPath}: DispatchClient class is missing`);

  const routed = new Set<string>();
  walk(source, (node) => {
    if (!isArtifactRoute(node)) return;
    const declaration = ts.findAncestor(
      node.parent,
      (parent) =>
        (ts.isMethodDeclaration(parent) && parent.parent === client) ||
        (ts.isFunctionDeclaration(parent) && parent.parent === source)
    );
    const name =
      declaration !== undefined && ts.isFunctionDeclaration(declaration) && declaration.name
        ? `function:${declaration.name.text}`
        : declaration !== undefined && ts.isMethodDeclaration(declaration)
          ? staticName(declaration.name)
          : undefined;
    if (name === undefined) {
      const { line } = source.getLineAndCharacterOfPosition(node.getStart(source));
      throw new Error(`${transportPath}:${line + 1}: unclassified artifact route declaration`);
    }
    routed.add(name);
  });

  const publicMethods = new Set<string>();
  const callers = new Map<string, string[]>();
  function recordCallers(name: string, body: ts.Node): void {
    walk(body, (node) => {
      const callee =
        ts.isCallExpression(node) && ts.isIdentifier(node.expression)
          ? `function:${node.expression.text}`
          : (ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node)) &&
              node.expression.kind === ts.SyntaxKind.ThisKeyword
            ? memberName(node)
            : undefined;
      if (callee === undefined) return;
      const names = callers.get(callee);
      if (names === undefined) callers.set(callee, [name]);
      else names.push(name);
    });
  }
  for (const statement of source.statements) {
    if (ts.isFunctionDeclaration(statement) && statement.name && statement.body) {
      recordCallers(`function:${statement.name.text}`, statement.body);
    }
  }
  for (const method of client.members) {
    if (!ts.isMethodDeclaration(method) || method.body === undefined) continue;
    const name = staticName(method.name);
    if (name === undefined) continue;
    if (
      !ts.isPrivateIdentifier(method.name) &&
      !method.modifiers?.some(
        ({ kind }) =>
          kind === ts.SyntaxKind.PrivateKeyword || kind === ts.SyntaxKind.ProtectedKeyword
      )
    )
      publicMethods.add(name);

    recordCallers(name, method.body);
  }
  // The public wrappers can select the same documents as their private route helpers.
  for (const route of routed) {
    for (const caller of callers.get(route) ?? []) routed.add(caller);
  }
  const publicRoutes = new Set([...routed].filter((name) => publicMethods.has(name)));
  if (publicRoutes.size === 0) throw new Error(`${transportPath}: no artifact routes found`);
  return publicRoutes;
}

function callScope(node: ts.Node): string {
  const names: string[] = [];
  for (let parent = node.parent; parent !== undefined; parent = parent.parent) {
    if ((ts.isFunctionDeclaration(parent) || ts.isFunctionExpression(parent)) && parent.name) {
      names.push(parent.name.text);
    }
    if (
      ts.isArrowFunction(parent) &&
      ts.isVariableDeclaration(parent.parent) &&
      ts.isIdentifier(parent.parent.name)
    )
      names.push(parent.parent.name.text);
    if (ts.isMethodDeclaration(parent) && ts.isClassDeclaration(parent.parent)) {
      const name = staticName(parent.name);
      if (name !== undefined) names.push(name);
      if (parent.parent.name !== undefined) names.push(parent.parent.name.text);
    }
  }
  return names.reverse().join(".");
}

function usesVerifiedRegistration(node: ts.Node, method: "gateRegister" | "planRegister"): boolean {
  const operation = method === "gateRegister" ? "register_gate" : "register_plan";
  const call = node.parent;
  if (
    !ts.isPropertyAccessExpression(node) ||
    !ts.isIdentifier(node.expression) ||
    node.expression.text !== "registrations" ||
    !ts.isCallExpression(call) ||
    call.expression !== node
  )
    return false;

  const callback = call.parent;
  const retry = callback.parent;
  if (
    !ts.isArrowFunction(callback) ||
    callback.body !== call ||
    callback.parameters.length !== 0 ||
    !ts.isCallExpression(retry) ||
    !ts.isIdentifier(retry.expression) ||
    retry.expression.text !== "retryWhileDaemonRestarts" ||
    literal(retry.arguments[0]) !== operation ||
    retry.arguments[1] !== callback
  )
    return false;

  const block = ts.findAncestor(retry, ts.isBlock);
  if (
    block === undefined ||
    !ts.isCaseClause(block.parent) ||
    literal(block.parent.expression) !== operation ||
    callScope(node) !== "createLegionTool"
  )
    return false;

  // Receiver spelling alone does not make the daemon fields checked document IDs.
  const expected = tokens("registrations: DocumentRegistrationClient = client");
  return block.statements.some(
    (statement) =>
      statement.getStart() < retry.getStart() &&
      ts.isVariableStatement(statement) &&
      (statement.declarationList.flags & ts.NodeFlags.Const) !== 0 &&
      statement.declarationList.declarations.some(
        (declaration) => tokens(declaration.getText()) === expected
      )
  );
}

function tokens(text: string): string {
  const scanner = ts.createScanner(ts.ScriptTarget.Latest, true, ts.LanguageVariant.Standard, text);
  const parts: string[] = [];
  while (scanner.scan() !== ts.SyntaxKind.EndOfFileToken) parts.push(scanner.getTokenText());
  return JSON.stringify(parts);
}

function referencesVerifiedId(node: ts.Node, names: ReadonlySet<string>): boolean {
  if (ts.isTypeReferenceNode(node)) {
    const name = ts.isIdentifier(node.typeName) ? node.typeName.text : node.typeName.right.text;
    if (names.has(name)) return true;
  }
  return ts.forEachChild(node, (child) => referencesVerifiedId(child, names) || undefined) ?? false;
}

const productionRoutes = artifactRouteMethods(contents(transportPath));

function selectorBypasses(
  path: string,
  text: string,
  routes: ReadonlySet<string> = productionRoutes
): string[] {
  if (path === resolver) return [];
  const source = ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true);
  const remaining = allowances.flatMap((group) =>
    (group[path] ?? []).map(([scope, access, ...destination]) => ({
      scope,
      access,
      spell: tokens(access),
      destination: destination.map(tokens),
    }))
  );
  const bad: string[] = [];
  const report = (node: ts.Node, name: string) => {
    const { line } = source.getLineAndCharacterOfPosition(node.getStart(source));
    bad.push(`${path}:${line + 1}: ${name}: use the shared document resolver`);
  };
  const verifiedNames = new Set(verifiedIdTypes);
  for (const node of source.statements) {
    if (!ts.isImportDeclaration(node)) continue;
    const imports = node.importClause?.namedBindings;
    if (imports === undefined || !ts.isNamedImports(imports)) continue;
    for (const { name, propertyName } of imports.elements) {
      if (propertyName !== undefined && verifiedIdTypes.includes(propertyName.text))
        verifiedNames.add(name.text);
    }
  }
  const dispatchClients = new Set(["client"]);
  walk(source, (node) => {
    if (
      (ts.isParameter(node) || ts.isVariableDeclaration(node)) &&
      ts.isIdentifier(node.name) &&
      node.type !== undefined &&
      ts.isTypeReferenceNode(node.type) &&
      node.type.typeName.getText(source) === "DispatchClient"
    ) {
      dispatchClients.add(node.name.text);
    }
  });
  walk(source, (node) => {
    if (
      path === piTools &&
      (ts.isTypeAliasDeclaration(node) ||
        ts.isInterfaceDeclaration(node) ||
        ts.isClassDeclaration(node) ||
        ts.isTypeParameterDeclaration(node) ||
        ts.isImportEqualsDeclaration(node)) &&
      node.name?.text === "DocumentRegistrationClient" &&
      !(node.parent === source && ts.isInterfaceDeclaration(node))
    ) {
      const { line } = source.getLineAndCharacterOfPosition(node.getStart(source));
      bad.push(
        `${path}:${line + 1}: DocumentRegistrationClient: use the verified registration client`
      );
    }
    if (
      (ts.isAsExpression(node) || ts.isTypeAssertionExpression(node)) &&
      referencesVerifiedId(node.type, verifiedNames)
    )
      report(node, verifiedId);

    const route = isArtifactRoute(node);
    let name = route ? "artifact route" : memberName(node);
    if (path.startsWith("pi-legion/") && (name === "gateRegister" || name === "planRegister")) {
      if (path !== piTools || !usesVerifiedRegistration(node, name)) {
        const { line } = source.getLineAndCharacterOfPosition(node.getStart(source));
        bad.push(`${path}:${line + 1}: ${name}: use the verified registration client`);
      }
      return;
    }
    if (ts.isIdentifier(node) && node.text === deletedInventory) {
      const parent = node.parent;
      if (ts.isPropertyAccessExpression(parent) && parent.name === node) return;
      if (ts.isBindingElement(parent) && (parent.propertyName ?? parent.name) === node) return;
      if (
        ts.isImportSpecifier(parent) &&
        parent.propertyName === undefined &&
        path === deleteCommand
      ) {
        const declaration = ts.findAncestor(parent, ts.isImportDeclaration);
        if (literal(declaration?.moduleSpecifier) === "./document-targets") return;
      }
      name = node.text;
    }
    if (name === undefined) return;
    if (
      !route &&
      !routes.has(name) &&
      name !== "artifacts" &&
      name !== "artifactText" &&
      name !== deletedInventory
    )
      return;
    const call =
      ts.isCallExpression(node.parent) &&
      (route ? node.parent.arguments[0] === node : node.parent.expression === node)
        ? node.parent
        : undefined;
    // Artifact metadata is data, but a reference to the client's upload method is not.
    if (name === "artifact" && call === undefined) {
      const receiver =
        ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node)
          ? node.expression
          : ts.isBindingElement(node) && ts.isVariableDeclaration(node.parent.parent)
            ? node.parent.parent.initializer
            : undefined;
      if (
        receiver === undefined ||
        !ts.isIdentifier(receiver) ||
        !dispatchClients.has(receiver.text)
      )
        return;
    }
    const scope = callScope(node);
    let spelling = (route ? (call?.expression ?? node) : node).getText(source);
    if (ts.isBindingElement(node) && ts.isVariableDeclaration(node.parent.parent)) {
      const receiver = node.parent.parent.initializer;
      if (receiver !== undefined) spelling += ` from ${receiver.getText(source)}`;
    }
    const access = tokens(spelling);
    const index = remaining.findIndex(
      (held) =>
        held.scope === scope &&
        held.spell === access &&
        (call === undefined) === (held.destination.length === 0) &&
        (name !== "listProjectDocuments" || call?.arguments.length === held.destination.length) &&
        held.destination.every((argument, i) => {
          const actual = call?.arguments[i];
          return actual !== undefined && tokens(actual.getText(source)) === argument;
        })
    );
    if (index < 0) report(node, name);
    else remaining.splice(index, 1);
  });
  for (const { scope, access } of remaining) {
    bad.push(`${path}: ${scope}: stale continuation for ${access}`);
  }
  return bad;
}

function* sourceFiles() {
  const locations = [
    ["envoy-client/src/dispatch-commands", "**/*.ts"],
    ["envoy-client/src", "dispatch-{execute,picture-tools}.ts"],
    ["pi-legion/src", "**/*.ts"],
    ["pi-legion/extensions", "**/*.ts"],
    ["pi-legion/scripts/skill-scenarios", "{fetch-spec-sources,production-dispatch}.ts"],
  ] as const;
  for (const [folder, pattern] of locations) {
    for (const path of new Bun.Glob(pattern).scanSync(join(packages, folder))) {
      if (!/\.(?:test|generated|gen)\.ts$/.test(path) && !path.split("/").includes("generated")) {
        yield `${folder}/${path}`;
      }
    }
  }
}

test("command modules resolve document selectors only through document-targets", () => {
  const paths = [...sourceFiles()].sort();
  expect(paths).toEqual(
    expect.arrayContaining([
      resolver,
      readCommand,
      "envoy-client/src/dispatch-execute.ts",
      piTools,
      piExtension,
      sourceExporter,
      sourceAdapter,
      pictureTools,
      ...allowances.flatMap(Object.keys),
    ])
  );
  expect(paths.flatMap((path) => selectorBypasses(path, contents(path)))).toEqual([]);
});

test("the source exporter cannot pass a raw selector to the text adapter", () => {
  const original = contents(sourceExporter);
  const changed = original.replace(
    "dispatch.artifactText(artifact.id)",
    "dispatch.artifactText(slug)"
  );
  expect(changed).not.toBe(original);
  expect(selectorBypasses(sourceExporter, changed)).toEqual([
    expect.stringContaining(": artifactText: use the shared document resolver"),
    expect.stringContaining("fetchDocument: stale continuation for dispatch.artifactText"),
  ]);
});

test("the source adapter cannot replace the ID in its exact text route", () => {
  const original = contents(sourceAdapter);
  const changed = original.replace(
    '["api", "v1", "artifacts", id, "text"]',
    '["api", "v1", "artifacts", "raw", "text"]'
  );
  expect(changed).not.toBe(original);
  expect(selectorBypasses(sourceAdapter, changed)).toEqual([
    expect.stringContaining(": artifact route: use the shared document resolver"),
    expect.stringContaining("ProductionDispatch.artifactText: stale continuation for this.#get"),
  ]);
});

test.each([
  [
    command("documents"),
    "client.getArtifact(resolved.artifact.id, cut)",
    "client.getArtifact(artifactReference, cut)",
    "docReadCommand",
    "getArtifact",
  ],
  [
    readCommand,
    "client.listProjectDocuments(projectOwner.project)",
    "client.listProjectDocuments(projectOwner.project, { reference: optionalString(args, 'artifact') })",
    "readCommand",
    "listProjectDocuments",
  ],
] as const)(
  "the command boundary rejects a selector at %s",
  (path, originalCall, bypass, scope, route) => {
    const original = contents(path);
    const changed = original.replace(originalCall, bypass);
    expect(changed).not.toBe(original);
    const violations = selectorBypasses(path, changed);
    expect(violations).toContainEqual(
      expect.stringContaining(`: ${route}: use the shared document resolver`)
    );
    expect(violations).toContainEqual(
      expect.stringContaining(`${scope}: stale continuation for client.${route}`)
    );
  }
);

test.each([
  ["getProjectArtifact", 'client.getProjectArtifact("DSP", name)'],
  ["docRead", "client.docRead(name)"],
  ["docReadWithBlocks", "client.docReadWithBlocks(name)"],
  ["fileVersion", "client.fileVersion(name, 1)"],
  ["renameArtifact", 'client.renameArtifact(name, { name: "renamed", actor: {} })'],
  ["artifact", "client.artifact(owner, { name, content })"],
  ["projectArtifact", "client.projectArtifact(owner, { name, content })"],
  ["artifacts", "(await client.getIssue(owner)).artifacts.find((row) => row.slug === name)"],
  ["listWithDeleted", "(await listWithDeleted(client, owner)).find((row) => row.slug === name)"],
  ["artifact route", '["api", "v2", "projects", owner, "artifacts", name]'],
  ["VerifiedDocumentId", "name as VerifiedDocumentId"],
  ["VerifiedDocumentId", "<VerifiedDocumentId>name"],
  ["VerifiedDocumentId", "name as unknown as ResolvedIssueDocument"],
] as const)("the command boundary rejects direct %s access", (name, expression) => {
  const injected = `${contents(readCommand)}\nasync function bypass(client: DispatchClient, name: string) {\n  return ${expression};\n}\n`;
  expect(selectorBypasses(readCommand, injected)).toEqual([
    expect.stringMatching(new RegExp(`read\\.ts:\\d+: ${name}: use the shared document resolver$`)),
  ]);
});

test.each([false, true])("a new DispatchClient route is guarded through a helper: %s", (helper) => {
  const transport = contents(transportPath);
  const segments = '["api", "v2", "issues", "INFRA-1", "artifacts", id, "future"]';
  const declaration = helper ? `function futureSegments(id: string) { return ${segments}; }\n` : "";
  const injectedRoute = transport.replace(
    "export class DispatchClient {",
    `${declaration}export class DispatchClient {
  async checkFutureDocument(id: string) {
    return this.#read(${helper ? "futureSegments(id)" : segments});
  }`
  );
  expect(injectedRoute).not.toBe(transport);
  const injectedCall = `${contents(readCommand)}\nasync function bypass(client: DispatchClient, name: string) {
  return client.checkFutureDocument(name);
}\n`;
  expect(selectorBypasses(readCommand, injectedCall)).toEqual([]);
  expect(selectorBypasses(readCommand, injectedCall, artifactRouteMethods(injectedRoute))).toEqual([
    expect.stringContaining(": checkFutureDocument:"),
  ]);
});

test("the command boundary refuses to pass without enumerated transport routes", () => {
  const transport = contents(transportPath);
  const noRoutes = transport.replaceAll(/(["'])artifacts\1/g, '"not-artifacts"');
  expect(noRoutes).not.toBe(transport);
  expect(() => artifactRouteMethods(noRoutes)).toThrow("no artifact routes found");
});

test("an artifact route declared outside DispatchClient cannot silently escape the inventory", () => {
  const transport = `${contents(transportPath)}\nconst unknown = ["api", "v1", "artifacts", id];\n`;
  expect(() => artifactRouteMethods(transport)).toThrow("unclassified artifact route declaration");
});

test("the command boundary reports a continuation whose call was removed", () => {
  const removed = contents(readCommand).replace(
    "client.listProjectArtifacts(projectOwner.project, true, cut)",
    "[]"
  );
  expect(selectorBypasses(readCommand, removed)).toEqual([
    expect.stringMatching(/stale continuation.*listProjectArtifacts/),
  ]);
});

test("a raw selector cannot replace the resolved rename destination", () => {
  const path = command("documents");
  const changed = contents(path).replace(
    "client.renameArtifact(resolved.artifact.id,",
    'client.renameArtifact(stringArg(args, "artifact"),'
  );
  expect(selectorBypasses(path, changed)).toEqual([
    expect.stringContaining(": renameArtifact: use the shared document resolver"),
    expect.stringContaining("artifactRenameCommand: stale continuation for client.renameArtifact"),
  ]);
});

test("an exact continuation copied into a different function still fails", () => {
  const injected = `${contents(readCommand)}
async function bypass(client: DispatchClient, projectOwner: { project: string }, cut: AsOfRead) {
  return client.listProjectArtifacts(projectOwner.project, true, cut);
}`;
  expect(selectorBypasses(readCommand, injected)).toEqual([
    expect.stringContaining(": listProjectArtifacts: use the shared document resolver"),
  ]);
});

test.each(["gateRegister", "planRegister"])(
  "Pi cannot send %s through the untyped daemon client",
  (method) => {
    const original = contents(piTools);
    const bypass = original.replace(`registrations.${method}({`, `client.${method}({`);
    expect(bypass).not.toBe(original);
    expect(selectorBypasses(piTools, bypass)).toEqual([
      expect.stringMatching(
        new RegExp(`tools\\.ts:\\d+: ${method}: use the verified registration client$`)
      ),
    ]);
  }
);

test("Pi's registration calls require the explicit verified client type", () => {
  const original = contents(piTools);
  const bypass = original.replaceAll(
    "const registrations: DocumentRegistrationClient = client;",
    "const registrations = client;"
  );
  expect(bypass).not.toBe(original);
  expect(selectorBypasses(piTools, bypass)).toEqual([
    expect.stringContaining(": gateRegister: use the verified registration client"),
    expect.stringContaining(": planRegister: use the verified registration client"),
  ]);
});

test("a typed copy outside the registration cases cannot send a daemon request", () => {
  const injected = `${contents(piTools)}
async function bypass(client: LegionDaemonClient, input: Parameters<DocumentRegistrationClient["planRegister"]>[0]) {
  const registrations: DocumentRegistrationClient = client;
  return registrations.planRegister(input);
}`;
  expect(selectorBypasses(piTools, injected)).toEqual([
    expect.stringContaining(": planRegister: use the verified registration client"),
  ]);
});

test("a local type cannot shadow the verified registration client", () => {
  const original = contents(piTools);
  const bypass = original.replace(
    "const registrations: DocumentRegistrationClient = client;",
    "type DocumentRegistrationClient = LegionDaemonClient;\nconst registrations: DocumentRegistrationClient = client;"
  );
  expect(bypass).not.toBe(original);
  expect(selectorBypasses(piTools, bypass)).toEqual([
    expect.stringContaining(": DocumentRegistrationClient: use the verified registration client"),
  ]);
});

test.each([
  "return client.artifact.bind(client);",
  "const upload = board.artifact; return upload;",
  "const { artifact: upload } = client; return upload;",
])("an indirect upload call is guarded: %s", (statement) => {
  const original = contents(readCommand);
  const injected = `${original}
function bypass(client: DispatchClient, board: DispatchClient, resolved: ResolvedArtifact) {
  void resolved.artifact.id;
  ${statement}
}`;
  expect(selectorBypasses(readCommand, injected)).toEqual([
    expect.stringMatching(/read\.ts:\d+: artifact: use the shared document resolver$/),
  ]);
});

const raw = "45679a5e-8008-4fd4-b47a-3c4068255d29";
const otherId = "ca24f538-8c7e-4185-9936-a92b52c92959";
const metadata = `/api/v1/artifacts/${raw}`;
const body = `${metadata}/text`;
const owner = { kind: "project", project: "DSP" } as const;
const document = { ...artifactBody(), id: raw, issue_key: null, ref_key: "DSP/design-md" };
const markdown = "# Document body";
const deleted = { status: 410, code: "ARTIFACT_DELETED", fromDispatch: true };

function markedDeleted() {
  return Response.json(
    { code: deleted.code, error: "This document is marked deleted." },
    { status: deleted.status }
  );
}

function recordedCommand(
  tool: "dispatch_read" | "dispatch_doc_read",
  options: {
    readonly args?: ExecuteDispatchToolInput["args"];
    readonly reply?: (path: string, url: URL) => Response | Promise<Response> | undefined;
    readonly beforeResolve?: (client: DispatchClient, fetchImpl: typeof fetch) => Promise<void>;
    readonly probeRoute?: string;
  } = {}
) {
  let deliveredMetadata = false;
  const served: string[] = [];
  const refused: string[] = [];
  function reply(url: URL, wire: string): Response | Promise<Response> {
    const { pathname } = url;
    const injected = options.reply?.(pathname, url);
    if (injected !== undefined) return injected;
    switch (pathname) {
      case "/api/v1/whoami":
        return Response.json(WHOAMI_NO_CUT);
      case "/api/v1/references":
        return Response.json({ node: {}, edges: [] });
      case metadata:
        return Response.json(document);
      case body:
      case `${metadata}/versions/1`:
        return Response.json({ markdown, version: 1, token: "t", blocks: [] });
      case `${metadata}/asks`:
      case `${metadata}/comments`:
        return Response.json([]);
      default:
        throw new Error(`Unexpected fixture request: ${wire}`);
    }
  }
  async function answer(request: Request): Promise<Response> {
    const url = new URL(request.url);
    const wire = `${request.method} ${url.pathname}${url.search}`;
    const artifact = classifyArtifactRequest(request.method, url);
    if (artifact !== undefined) {
      const { id, metadata } = artifact;
      const allowed = id === undefined ? metadata : id === raw && (metadata || deliveredMetadata);
      if (!allowed) {
        refused.push(wire);
        throw new TypeError(`Unresolved document request: ${wire}`);
      }
      if (id !== undefined) served.push(wire);
    }
    const response = await reply(url, wire);
    if (artifact?.id === raw && artifact.metadata) {
      const candidate = response.ok
        ? ((await response
            .clone()
            .json()
            .catch(() => null)) as Artifact | null)
        : null;
      deliveredMetadata =
        candidate?.id === raw &&
        candidate.project === owner.project &&
        candidate.issue_key === null &&
        candidate.deleted_at === undefined;
    }
    return response;
  }
  const fetchImpl = Object.assign(
    (input: Parameters<typeof fetch>[0], init?: RequestInit) => {
      const request = new Request(input, init);
      const requested = new URL(request.url);
      return serveFixtureRequest(
        options.probeRoute !== undefined && requested.pathname === metadata
          ? new Request(new URL(options.probeRoute, requested), request)
          : request,
        answer
      );
    },
    { preconnect: fetch.preconnect }
  );
  const input: ExecuteDispatchToolInput = {
    tool,
    args: { project: owner.project, artifact: raw, ...options.args },
    cwd: "/",
    host: "omp",
    env: {},
    config: { url: "https://dispatch.test", credential: bearerCredential("secret") },
    fetchImpl,
  };
  const result = (async () => {
    if (options.beforeResolve !== undefined)
      await options.beforeResolve(dispatchClientFor(input), fetchImpl);
    return executeDispatchTool(input);
  })().finally(() => {
    // A command can translate or swallow a fetch error. The request still violated the boundary.
    if (refused.length > 0) {
      throw new Error(`Document selection wire guard refused: ${refused.join(", ")}`);
    }
  });
  return { result, served, refused };
}

test("dispatch read probes the exact ID before returning the owned document summary", async () => {
  const { result, served } = recordedCommand("dispatch_read");
  expect((await result).text).toContain("Document: DSP / design.md");
  expect(served).toEqual([`GET ${metadata}`]);
});

const v2Document = `/api/v2/artifacts/${raw}`;

test.each([
  [v2Document, true],
  [`${v2Document}?as_of=2026-12-13T12:00:00Z`, true],
  [`/api/v2/artifacts/%34${raw.slice(1)}`, true],
  [`${v2Document}?include=text`, false],
  [`${v2Document}?include=blocks`, false],
  [`${v2Document}?include=foo`, false],
  [`/api/v2/%61rtifacts/${raw}?include=foo`, false],
  [`${v2Document}?as_of=2026-12-13T12:00:00Z&as_of=2026-12-13T12:00:00Z`, false],
  [`${v2Document}/versions/2`, false],
  [`${v2Document}//`, false],
  [`/api//v2/artifacts/${raw}?include=text`, false],
  [`/api/v2/artifacts//${raw}/versions/1`, false],
  [`/ws/doc/${raw}`, false],
  [`/ws/%64oc/${raw}`, false],
] as const)("document request classification at a real probe: %s", async (path, safe) => {
  const wire = `GET ${path}`;
  const { result, served, refused } = recordedCommand("dispatch_read", {
    probeRoute: path,
    reply: (route) => (route === path.split("?")[0] ? Response.json(document) : undefined),
  });
  if (safe) {
    expect((await result).text).toContain("Document: DSP / design.md");
    expect(served).toEqual([wire]);
    expect(refused).toEqual([]);
  } else {
    await expect(result).rejects.toThrow(`Document selection wire guard refused: ${wire}`);
    expect(served).toEqual([]);
    expect(refused).toEqual([wire, wire]);
  }
});

test("document request classification allows content for the exact resolved ID", async () => {
  const path = `/api/v2/artifacts/${raw}`;
  const { result, served, refused } = recordedCommand("dispatch_read", {
    reply: (route) => (route === path ? Response.json({ markdown }) : undefined),
    beforeResolve: async (client) => {
      await resolveArtifact(client, owner, raw);
      await client.readRoute(`${path}?include=text`);
    },
  });
  expect((await result).text).toContain("Document: DSP / design.md");
  expect(served).toEqual([`GET ${metadata}`, `GET ${path}?include=text`, `GET ${metadata}`]);
  expect(refused).toEqual([]);
});

test.each([
  "/api/v2/issues/DSP-1/artifacts?include=text",
  "/api/v1/issues/DSP-1/artifacts?include_deleted=true&include_deleted=true",
  "/api/v2/projects/DSP/artifacts?unlinked=true",
  "/api/v2/issues/DSP-1/artifacts/future",
  "/api/v2/projects/DSP/artifacts/future",
  "/api/v2/agents/session-1/artifacts/future",
] as const)("document request classification refuses scoped %s", async (route) => {
  const { result, served, refused } = recordedCommand("dispatch_read", {
    reply: (candidate) => (candidate === route.split("?")[0] ? Response.json([]) : undefined),
    beforeResolve: async (client) => {
      await client.readRoute(route).catch(() => undefined);
    },
  });
  await expect(result).rejects.toThrow(`Document selection wire guard refused: GET ${route}`);
  expect(refused).toEqual([`GET ${route}`, `GET ${route}`]);
  expect(served).toEqual([`GET ${metadata}`]);
});

test("document request classification keeps encoded slashes inside the ID", async () => {
  const path = `/api/v2/artifacts/${raw}%2Fversions%2F1`;
  const { result, refused } = recordedCommand("dispatch_read", {
    beforeResolve: async (client) => {
      await resolveArtifact(client, owner, raw);
      await client.readRoute(path).catch(() => undefined);
    },
  });
  await expect(result).rejects.toThrow(`Document selection wire guard refused: GET ${path}`);
  expect(refused).toEqual([`GET ${path}`, `GET ${path}`]);
});

test("document request classification refuses a followed relative 307 before resolution", async () => {
  const start = "/api/v2/probe/redirect";
  const location = `../artifacts/${raw}?include=text`;
  const { result, refused, served } = recordedCommand("dispatch_read", {
    reply: (path) =>
      path === start
        ? new Response(null, { status: 307, headers: { Location: location } })
        : undefined,
    beforeResolve: async (client, request) => {
      await expect(client.readRoute(start)).rejects.toThrow("which this client does not follow");
      await request(`https://dispatch.test${start}`, { redirect: "follow" }).catch(() => undefined);
    },
  });
  const target = `GET /api/v2/artifacts/${raw}?include=text`;
  await expect(result).rejects.toThrow(`Document selection wire guard refused: ${target}`);
  expect(refused).toEqual([target]);
  expect(served).toEqual([`GET ${metadata}`]);
});

test("document request classification follows a 307 to served metadata only in follow mode", async () => {
  const start = "/api/v1/projects/DSP/redirect";
  const target = "/api/v1/projects/DSP/artifacts";
  const missing = "/api/v1/projects/DSP/missing";
  const { result, refused } = recordedCommand("dispatch_read", {
    reply: (path) => {
      if (path === start || path === missing) {
        return new Response(null, {
          status: 307,
          headers: { Location: path === start ? "artifacts" : "nowhere" },
        });
      }
      if (path === target) return Response.json([document]);
      return undefined;
    },
    beforeResolve: async (client, request) => {
      await expect(client.readRoute(start)).rejects.toThrow("which this client does not follow");
      await expect(
        request(`https://dispatch.test${start}`, { redirect: "error" })
      ).rejects.toThrow();
      const followed = await request(`https://dispatch.test${start}`);
      expect(followed.status).toBe(200);
      expect(await followed.json()).toEqual([document]);
      await expect(request(`https://dispatch.test${missing}`)).rejects.toThrow(
        "Unexpected fixture request: GET /api/v1/projects/DSP/nowhere"
      );
    },
  });
  expect((await result).text).toContain("Document: DSP / design.md");
  expect(refused).toEqual([]);
});

test.each([
  ["live text", {}, body],
  ["a pinned version", { version: 1 }, `${metadata}/versions/1`],
] as const)("dispatch doc-read fetches %s after resolving the exact ID", async (_, args, path) => {
  const requested = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const { result, served, refused } = recordedCommand("dispatch_doc_read", {
    args,
    reply: (route) => {
      if (route !== metadata) return undefined;
      requested.resolve();
      return release.promise.then(() => Response.json(document));
    },
  });
  await Promise.race([
    requested.promise,
    result.then(() => {
      throw new Error("The command returned before requesting metadata.");
    }),
  ]);
  try {
    expect(served).toEqual([`GET ${metadata}`]);
    expect(refused).toEqual([]);
  } finally {
    release.resolve();
  }
  expect((await result).text).toContain(markdown);
  expect(served[0]).toBe(`GET ${metadata}`);
  expect(served.slice(1).sort()).toEqual(
    [`GET ${path}`, `GET ${metadata}/asks`, `GET ${metadata}/comments`].sort()
  );
});

test.each([
  [
    "an unknown ID",
    () => Response.json({ code: "ARTIFACT_NOT_FOUND", error: "Missing." }, { status: 404 }),
  ],
  ["a different returned ID", () => Response.json({ ...document, id: otherId })],
  ["the right ID on a different owner", () => Response.json({ ...document, project: "OTHER" })],
] as const)("dispatch doc-read cannot use %s", async (_, answer) => {
  const { result, served } = recordedCommand("dispatch_doc_read", {
    reply: (path) => (path === metadata ? answer() : undefined),
  });
  await expect(result).rejects.toThrow(`document with ID "${raw}" not found on this project`);
  expect(served).toEqual([`GET ${metadata}`]);
});

test("dispatch doc-read does not resolve an ID before its selectors agree", async () => {
  const { result, served } = recordedCommand("dispatch_doc_read", {
    args: { ref: "dispatch://DSP/artifact/other" },
    reply: (path) =>
      path === "/api/v1/projects/DSP/artifacts/other"
        ? Response.json({ ...document, id: otherId, slug: "other", name: "other.md" })
        : undefined,
  });
  await expect(result).rejects.toThrow("Use only one selector.");
  expect(served).toEqual([`GET ${metadata}`]);
});

test("a typed 410 on the exact-ID probe does not release the document body", async () => {
  const { result, served } = recordedCommand("dispatch_doc_read", {
    reply: (path, url) => {
      if (path === metadata) return markedDeleted();
      if (path + url.search === projectDocumentInventory("DSP", raw)) {
        return projectDocumentPage(url, [
          { ...document, deleted_at: document.created_at, deleted_by: document.created_by },
        ]);
      }
      return undefined;
    },
  });
  await expect(result).rejects.toMatchObject(deleted);
  expect(served).toEqual([`GET ${metadata}`]);
});

test("a typed 410 on the body is a refusal after successful selection", async () => {
  const { result, served } = recordedCommand("dispatch_doc_read", {
    reply: (path) => (path === body ? markedDeleted() : undefined),
  });
  await expect(result).rejects.toMatchObject(deleted);
  expect(served.slice(0, 2)).toEqual([`GET ${metadata}`, `GET ${body}`]);
});

test.each([
  [
    "metadata for a different ID",
    `/api/v1/artifacts/${otherId}`,
    {},
    (client: DispatchClient) => client.getArtifact(otherId),
  ],
  [
    "generic route",
    body,
    {},
    (client: DispatchClient) => client.readRoute(`/api/v1/artifacts/${raw}/text`),
  ],
  [
    "live blocks",
    `${body}?blocks=true`,
    { blocks: true },
    (client: DispatchClient) => liveBlocks(client, { id: raw, name: raw } as Artifact),
  ],
] as const)("the wire guard catches a %s send before resolution", async (_, path, args, send) => {
  let commandError: unknown;
  const { result, served, refused } = recordedCommand("dispatch_doc_read", {
    args,
    beforeResolve: async (client) => {
      await send(client).catch((error: unknown) => {
        commandError = error;
      });
    },
  });
  await expect(result).rejects.toThrow(`Document selection wire guard refused: GET ${path}`);
  expect(refused).toEqual([`GET ${path}`, `GET ${path}`]);
  expect(commandError).toBeInstanceOf(DispatchUnreachableError);
  expect(served[0]).toBe(`GET ${metadata}`);
  expect(served).toContain(`GET ${"blocks" in args ? `${body}?blocks=true` : body}`);
});

test("the wire guard refuses a body request while metadata is held", async () => {
  const requested = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const heldRead = recordedCommand("dispatch_doc_read", {
    reply: (path) => {
      if (path !== metadata) return undefined;
      requested.resolve();
      return release.promise.then(() => Response.json(document));
    },
    beforeResolve: async (client) => {
      const selecting = resolveArtifact(client, owner, raw);
      await Promise.race([
        requested.promise,
        selecting.then(() => {
          throw new Error("Selection returned without requesting metadata.");
        }),
      ]);
      try {
        await expect(client.readRoute(body)).rejects.toBeInstanceOf(DispatchUnreachableError);
      } finally {
        release.resolve();
      }
      await selecting;
    },
  });
  await expect(heldRead.result).rejects.toThrow(
    `Document selection wire guard refused: GET ${body}`
  );
  expect(heldRead.refused).toEqual([`GET ${body}`, `GET ${body}`]);
  expect(heldRead.served.slice(0, 2)).toEqual([`GET ${metadata}`, `GET ${metadata}`]);
  expect(heldRead.served).toContain(`GET ${body}`);
});

test("resolving one ID does not authorize a v2 version request for another ID", async () => {
  const path = `/api/v2/artifacts/${otherId}/versions/1`;
  const { result, refused, served } = recordedCommand("dispatch_doc_read", {
    beforeResolve: async (client) => {
      await resolveArtifact(client, owner, raw);
      await client.readRoute(path).catch(() => undefined);
    },
  });
  await expect(result).rejects.toThrow(`Document selection wire guard refused: GET ${path}`);
  expect(refused).toEqual([`GET ${path}`, `GET ${path}`]);
  expect(served).toContain(`GET ${body}`);
});

test("an exact-ID probe does not authorize a body read or a write", async () => {
  const { result, served, refused } = recordedCommand("dispatch_doc_read", {
    reply: (path, url) => {
      if (path === metadata) return markedDeleted();
      if (path + url.search === projectDocumentInventory("DSP", raw)) {
        return projectDocumentPage(url, []);
      }
      return undefined;
    },
    beforeResolve: async (client) => {
      await expect(resolveArtifact(client, owner, raw)).rejects.toThrow(
        "not found on this project"
      );
      await client.readRoute(body).catch(() => undefined);
      await client.sendRoute("DELETE", metadata).catch(() => undefined);
    },
  });
  await expect(result).rejects.toThrow(
    `Document selection wire guard refused: GET ${body}, GET ${body}, DELETE ${metadata}`
  );
  expect(refused).toEqual([`GET ${body}`, `GET ${body}`, `DELETE ${metadata}`]);
  expect(served).toEqual([`GET ${metadata}`, `GET ${metadata}`]);
});
