import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import ts from "typescript";

const packages = resolve(import.meta.dir, "../../..");
const transportPath = "envoy-client/src/dispatch-http.ts";
const command = (file: string) => `envoy-client/src/dispatch-commands/${file}.ts`;
const resolver = command("document-targets");
const readCommand = command("read");
const deleteCommand = command("document-delete");
const pictureTools = "envoy-client/src/dispatch-picture-tools.ts";
const piTools = "pi-legion/src/tools.ts";
const piExtension = "pi-legion/extensions/legion.ts";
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
    ["commentCommand", "client.getArtifactComments", "resolved.artifact.id"],
    ["commentCommand", "client.artifactComment", "resolved.artifact.id"],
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
    ["requestApprovalCommand", "client.requestApproval", "resolved.artifact.id"],
    ["planApproveCommand", "client.planApprove", "resolved.artifact.id"],
    ["artifactRenameCommand", "client.renameArtifact", "resolved.artifact.id"],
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
    ["commentOwnerResult", "client.getArtifact", "comment.artifact_id"],
  ],
  [command("reviews")]: [["reviewCommand", "client.reviewArtifact", "artifact.id"]],
  [command("spec-form")]: [
    ["specFormCommand", "client.specForm", "resolved.artifact.id", "version"],
  ],
};

// An owner's inventory can be rendered without resolving a user-supplied document name.
const inventories: Readonly<Record<string, readonly Allowance[]>> = {
  [readCommand]: [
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
    ["commandContext.writePictures", "client.projectArtifact", "project", "upload"],
    ["commandContext.writePictures", "client.artifact", "issueKey", "upload"],
  ],
  [command("conversation")]: [
    ["messageCommand", "client.agentArtifact", "hostSession", "upload"],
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
    const method = ts.findAncestor(node.parent, ts.isMethodDeclaration);
    const name = method?.parent === client ? staticName(method.name) : undefined;
    if (name === undefined) {
      const { line } = source.getLineAndCharacterOfPosition(node.getStart(source));
      throw new Error(`${transportPath}:${line + 1}: unclassified artifact route declaration`);
    }
    routed.add(name);
  });

  const publicMethods = new Set<string>();
  const callers = new Map<string, string[]>();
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

    walk(method.body, (node) => {
      if (
        !(ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node)) ||
        node.expression.kind !== ts.SyntaxKind.ThisKeyword
      )
        return;
      const callee = memberName(node);
      if (callee === undefined) return;
      const names = callers.get(callee);
      if (names === undefined) callers.set(callee, [name]);
      else names.push(name);
    });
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
    if (isArtifactRoute(node)) report(node, "artifact route");
    if (
      (ts.isAsExpression(node) || ts.isTypeAssertionExpression(node)) &&
      referencesVerifiedId(node.type, verifiedNames)
    )
      report(node, verifiedId);

    let name = memberName(node);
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
    if (
      name === undefined ||
      !(routes.has(name) || name === "artifacts" || name === deletedInventory)
    )
      return;
    const call =
      ts.isCallExpression(node.parent) && node.parent.expression === node ? node.parent : undefined;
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
    let spelling = node.getText(source);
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
      pictureTools,
      ...allowances.flatMap(Object.keys),
    ])
  );
  expect(paths.flatMap((path) => selectorBypasses(path, contents(path)))).toEqual([]);
});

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

test("a new DispatchClient route is guarded without listing its method by name", () => {
  const transport = contents(transportPath);
  const injectedRoute = transport.replace(
    "export class DispatchClient {",
    `export class DispatchClient {
  async checkFutureDocument(id: string) {
    return this.#read(["api", "v2", "issues", "INFRA-1", "artifacts", id, "future"]);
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
