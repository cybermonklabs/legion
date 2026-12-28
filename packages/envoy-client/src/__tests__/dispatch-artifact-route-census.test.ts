import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { readdirSync, readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import ts from "typescript";

const packages = resolve(import.meta.dir, "../../..");
const packageNames = ["envoy-client", "pi-legion"];
const censusTest = "envoy-client/src/__tests__/dispatch-artifact-route-census.test.ts";
const transportPath = "envoy-client/src/dispatch-http.ts";
const transportAndResolver = [
  transportPath,
  "envoy-client/src/dispatch-commands/document-targets.ts",
];

const script = /\.(?:[cm]?[jt]s|[jt]sx)$/;
const otherSource = /\.(?:sh|py|go)$/;
const excludedDirectories = [
  ".cache",
  ".git",
  "__generated__",
  "coverage",
  "dist",
  "dist-cli",
  "generated",
  "node_modules",
];
const scenarioData = ["worlds", "controls", "rubrics"].map(
  (name) => `pi-legion/scripts/skill-scenarios/${name}`
);
const generatedFile = /\.(?:generated|gen|d)\.(?:[cm]?[jt]s|[jt]sx)$/;
const testFile = /(?:\.(?:test|spec)|[-.]fixtures?)\.(?:[cm]?[jt]s|[jt]sx)$/;
const liveTest = /\.live\.test\.(?:[cm]?[jt]s|[jt]sx)$/;
const standIn = "envoy-client/src/__tests__/as-of-stand-in.ts";

// Bazel copies the same source population into the test's overlay.
function* sourceFiles(directory: string): Generator<string> {
  for (const entry of readdirSync(join(packages, directory), { withFileTypes: true })) {
    const file = `${directory}/${entry.name}`;
    if (entry.isDirectory()) {
      if (!excludedDirectories.includes(entry.name) && !scenarioData.includes(file)) {
        yield* sourceFiles(file);
      }
    } else if (
      (entry.isFile() || entry.isSymbolicLink()) &&
      (script.test(entry.name) || otherSource.test(entry.name)) &&
      !generatedFile.test(entry.name) &&
      file !== censusTest
    ) {
      yield file;
    }
  }
}

const artifactSegment = /(?:\/artifacts(?=$|[/?#\s])|^artifacts[/?#])/;
const scriptArtifactSegment = /(?:\/artifacts(?=$|[/?#\s"'`])|["'`]artifacts\/)/;
const unknown = "?";

function unwrap(node: ts.Expression): ts.Expression {
  while (
    ts.isParenthesizedExpression(node) ||
    ts.isAsExpression(node) ||
    ts.isSatisfiesExpression(node) ||
    ts.isNonNullExpression(node) ||
    ts.isTypeAssertionExpression(node)
  ) {
    node = node.expression;
  }
  return node;
}

type Value = string | string[] | ts.ObjectLiteralExpression;

// Follow constants and straight-through route factories, not arbitrary function bodies.
function routeValue(
  node: ts.Expression,
  checker: ts.TypeChecker,
  visiting = new Set<ts.Node>()
): Value {
  const value = unwrap(node);
  if (ts.isStringLiteralLike(value)) return value.text;
  if (ts.isObjectLiteralExpression(value)) return value;
  if (ts.isPropertyAccessExpression(value) || ts.isElementAccessExpression(value)) {
    const object = routeValue(value.expression, checker, visiting);
    if (typeof object === "string" || Array.isArray(object)) return unknown;
    const key = ts.isPropertyAccessExpression(value)
      ? value.name.text
      : stringValue(value.argumentExpression, checker, visiting);
    if (key === unknown) return unknown;
    for (let i = object.properties.length - 1; i >= 0; i--) {
      const property = object.properties[i];
      if (property === undefined || ts.isSpreadAssignment(property)) return unknown;
      const name = property.name;
      const propertyKey = ts.isComputedPropertyName(name)
        ? stringValue(name.expression, checker, visiting)
        : ts.isIdentifier(name) || ts.isStringLiteralLike(name) || ts.isNumericLiteral(name)
          ? name.text
          : unknown;
      if (propertyKey === unknown) return unknown;
      if (propertyKey !== key) continue;
      if (!ts.isPropertyAssignment(property) || visiting.has(property)) return unknown;
      visiting.add(property);
      const result = routeValue(property.initializer, checker, visiting);
      visiting.delete(property);
      return result;
    }
    return unknown;
  }
  const reference = ts.isCallExpression(value) ? value.expression : value;
  if (ts.isIdentifier(reference)) {
    const symbol = checker.getSymbolAtLocation(reference);
    const declaration = (
      symbol !== undefined && (symbol.flags & ts.SymbolFlags.Alias) !== 0
        ? checker.getAliasedSymbol(symbol)
        : symbol
    )?.valueDeclaration;
    if (declaration !== undefined && !visiting.has(declaration)) {
      let expression: ts.Expression | undefined;
      if (
        ts.isVariableDeclaration(declaration) &&
        (declaration.parent.flags & ts.NodeFlags.Const) !== 0 &&
        declaration.initializer !== undefined
      ) {
        const initializer = unwrap(declaration.initializer);
        if (reference === value) expression = initializer;
        else if (ts.isArrowFunction(initializer) && !ts.isBlock(initializer.body))
          expression = initializer.body;
      } else if (reference !== value && ts.isFunctionDeclaration(declaration)) {
        const statements = declaration.body?.statements;
        const returned = statements?.length === 1 ? statements[0] : undefined;
        if (returned !== undefined && ts.isReturnStatement(returned))
          expression = returned.expression;
      }
      if (expression !== undefined) {
        visiting.add(declaration);
        const result = routeValue(expression, checker, visiting);
        visiting.delete(declaration);
        return result;
      }
    }
  }
  if (ts.isTemplateExpression(value)) {
    let text = value.head.text;
    for (const span of value.templateSpans) {
      // Once text is prose, a route displayed through a variable is not a new construction.
      text +=
        (/\s/.test(text) ? unknown : stringValue(span.expression, checker, visiting)) +
        span.literal.text;
    }
    return text;
  }
  if (ts.isBinaryExpression(value) && value.operatorToken.kind === ts.SyntaxKind.PlusToken) {
    return stringValue(value.left, checker, visiting) + stringValue(value.right, checker, visiting);
  }
  if (ts.isArrayLiteralExpression(value)) {
    return value.elements.flatMap((element) => {
      if (!ts.isSpreadElement(element)) return [stringValue(element, checker, visiting)];
      const spread = routeValue(element.expression, checker, visiting);
      return Array.isArray(spread) ? spread : [unknown];
    });
  }
  if (
    ts.isCallExpression(value) &&
    ts.isPropertyAccessExpression(value.expression) &&
    value.expression.name.text === "join"
  ) {
    const [separator, ...rest] = value.arguments;
    if (
      separator !== undefined &&
      rest.length === 0 &&
      stringValue(separator, checker, visiting) === "/"
    ) {
      const segments = routeValue(value.expression.expression, checker, visiting);
      if (Array.isArray(segments)) return segments.join("/");
    }
  }
  return unknown;
}

function stringValue(node: ts.Expression, checker: ts.TypeChecker, visiting: Set<ts.Node>): string {
  const value = routeValue(node, checker, visiting);
  return typeof value === "string" ? value : unknown;
}

function decodeRouteLetters(value: string): string {
  // An encoded slash is data in its segment, not a segment boundary.
  return value.replace(/%([0-9a-f]{2})/gi, (escaped, hex: string) => {
    const decoded = String.fromCharCode(Number.parseInt(hex, 16));
    return /[a-z]/i.test(decoded) ? decoded : escaped;
  });
}

function isRoute(value: Value): boolean {
  if (typeof value === "string") return artifactSegment.test(decodeRouteLetters(value));
  return (
    Array.isArray(value) &&
    value.length > 1 &&
    value.some((segment) => decodeRouteLetters(segment) === "artifacts")
  );
}

function lexicalScope(node: ts.Node): string {
  const names: string[] = [];
  for (let parent = node.parent; parent !== undefined; parent = parent.parent) {
    if (
      (ts.isVariableDeclaration(parent) ||
        ts.isFunctionDeclaration(parent) ||
        ts.isClassDeclaration(parent) ||
        ts.isMethodDeclaration(parent) ||
        ts.isPropertyAssignment(parent)) &&
      parent.name !== undefined
    ) {
      names.unshift(parent.name.getText());
    }
  }
  return names.join(".") || "<module>";
}

function compact(node: ts.Node): string {
  return node
    .getText()
    .replace(/\s+/g, " ")
    .replace(/([[(]) | ([\])])/g, "$1$2");
}

function isArgument(node: ts.Node): boolean {
  const parent = node.parent;
  return (
    (ts.isCallExpression(parent) || ts.isNewExpression(parent)) &&
    (parent.arguments?.some((arg) => arg === node) ?? false)
  );
}

// Unit tests can name routes in assertions and mock responses without sending them.
const requestSink =
  /^(?:agentGet|asMachine|asPerson|dispatchRead|fetch|readRoute|recordHttp|request|sendRoute)$/;

function isInlineProgram(node: ts.Expression): boolean {
  const args = node.parent;
  if (!ts.isArrayLiteralExpression(args)) return false;
  const flag = args.elements[args.elements.indexOf(node) - 1];
  return (
    args.elements[0]?.getText() === "process.execPath" &&
    flag !== undefined &&
    ts.isStringLiteralLike(flag) &&
    flag.text === "-e"
  );
}

function unaliasRequestCallee(expression: ts.Expression, checker: ts.TypeChecker): ts.Expression {
  let callee = unwrap(expression);
  let seen: Set<ts.VariableDeclaration> | undefined;
  while (ts.isIdentifier(callee) && !requestSink.test(callee.text)) {
    const declaration = checker.getSymbolAtLocation(callee)?.valueDeclaration;
    if (
      declaration === undefined ||
      !ts.isVariableDeclaration(declaration) ||
      (declaration.parent.flags & ts.NodeFlags.Const) === 0 ||
      declaration.initializer === undefined ||
      seen?.has(declaration)
    ) {
      break;
    }
    seen ??= new Set();
    seen.add(declaration);
    callee = unwrap(declaration.initializer);
  }
  return callee;
}

function isRequestArgument(node: ts.Expression, checker: ts.TypeChecker): boolean {
  const parent = node.parent;
  if (!ts.isCallExpression(parent) || !parent.arguments.some((argument) => argument === node))
    return false;
  const callee = unaliasRequestCallee(parent.expression, checker);
  if (ts.isIdentifier(callee)) return requestSink.test(callee.text);
  if (!ts.isPropertyAccessExpression(callee) && !ts.isElementAccessExpression(callee)) return false;
  const name = ts.isPropertyAccessExpression(callee)
    ? callee.name.text
    : stringValue(callee.argumentExpression, checker, new Set());
  if (!requestSink.test(name)) return false;
  if (name === "readRoute" || name === "sendRoute") {
    const client = checker.getSymbolAtLocation(callee.expression)?.valueDeclaration;
    const initializer =
      client !== undefined && ts.isVariableDeclaration(client) ? client.initializer : undefined;
    if (
      initializer !== undefined &&
      ts.isNewExpression(initializer) &&
      initializer.expression.getText() === "DispatchClient"
    ) {
      const injected = initializer.arguments?.[2];
      const binding =
        injected === undefined
          ? undefined
          : checker.getSymbolAtLocation(injected)?.valueDeclaration;
      if (binding !== undefined && ts.isBindingElement(binding)) {
        const fixture = binding.parent.parent;
        if (
          ts.isVariableDeclaration(fixture) &&
          fixture.initializer !== undefined &&
          ts.isCallExpression(fixture.initializer) &&
          fixture.initializer.expression.getText() === "fakeFetch"
        )
          return false;
      }
    }
  }
  return true;
}

function isRouteReference(node: ts.Expression): boolean {
  const reference = unwrap(node);
  return (
    ts.isIdentifier(reference) ||
    ts.isPropertyAccessExpression(reference) ||
    ts.isElementAccessExpression(reference)
  );
}

function isComposition(node: ts.Node): boolean {
  return (
    ts.isStringLiteralLike(node) ||
    ts.isTemplateExpression(node) ||
    ts.isArrayLiteralExpression(node) ||
    (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.PlusToken) ||
    ts.isCallExpression(node)
  );
}

function site(node: ts.Expression): string {
  const parent = node.parent;
  if (isArgument(node)) return compact(parent);
  if (ts.isArrayLiteralExpression(parent) && parent.elements[1] === node) {
    const method = parent.elements[0];
    if (method !== undefined && ts.isStringLiteralLike(method) && /^[A-Z]+$/.test(method.text))
      return `${method.text} ${ts.isStringLiteralLike(node) ? node.text : compact(node)}`;
  }
  if (ts.isPropertyAssignment(parent) && ts.isObjectLiteralExpression(parent.parent)) {
    const method = parent.parent.properties.find(
      (property): property is ts.PropertyAssignment =>
        ts.isPropertyAssignment(property) && property.name.getText() === "method"
    );
    if (method !== undefined && ts.isStringLiteralLike(method.initializer))
      return `${method.initializer.text} ${ts.isStringLiteralLike(node) ? node.text : compact(node)}`;
    if (isArgument(parent.parent)) return compact(parent.parent.parent);
  }
  return compact(node);
}

type CatalogueShape = "pattern" | "matcher" | "tuple";

function fixedDescriptor(node: ts.Expression, checker: ts.TypeChecker): CatalogueShape | undefined {
  if (!ts.isStringLiteralLike(node)) return undefined;
  const parent = node.parent;
  let shape: CatalogueShape;
  let table: ts.Node;
  if (
    ts.isPropertyAssignment(parent) &&
    parent.name.getText() === "pattern" &&
    ts.isObjectLiteralExpression(parent.parent)
  ) {
    if (
      !parent.parent.properties.some(
        (property) =>
          ts.isPropertyAssignment(property) &&
          property.name.getText() === "method" &&
          ts.isStringLiteralLike(property.initializer)
      )
    ) {
      return undefined;
    }
    shape = "pattern";
    table = parent.parent.parent;
  } else if (
    ts.isArrayLiteralExpression(parent) &&
    parent.elements[1] === node &&
    ts.isArrayLiteralExpression(parent.parent)
  ) {
    const method = parent.elements[0];
    if (method === undefined || !ts.isStringLiteralLike(method) || !/^[A-Z]+$/.test(method.text))
      return undefined;
    shape = "tuple";
    table = parent.parent;
    const call = table.parent;
    if (ts.isCallExpression(call)) {
      if (
        call.arguments.length !== 1 ||
        call.arguments[0] !== table ||
        !ts.isPropertyAssignment(call.parent) ||
        call.parent.name.getText() !== "match" ||
        !ts.isObjectLiteralExpression(call.parent.parent)
      )
        return undefined;
      const imported = checker.getSymbolAtLocation(call.expression)?.declarations?.[0];
      if (
        imported === undefined ||
        !ts.isImportSpecifier(imported) ||
        (imported.propertyName ?? imported.name).text !== "routes"
      )
        return undefined;
      const declaration = imported.parent.parent.parent;
      if (
        !ts.isImportDeclaration(declaration) ||
        !ts.isStringLiteral(declaration.moduleSpecifier) ||
        declaration.moduleSpecifier.text !== "./dispatch-routes"
      )
        return undefined;
      shape = "matcher";
      table = call.parent.parent.parent;
    }
  } else {
    return undefined;
  }
  if (!ts.isArrayLiteralExpression(table)) return undefined;
  let owner = table.parent;
  while (ts.isExpression(owner) && unwrap(owner) === table) owner = owner.parent;
  return ts.isVariableDeclaration(owner) &&
    (owner.parent.flags & ts.NodeFlags.Const) !== 0 &&
    ts.isSourceFile(owner.parent.parent.parent)
    ? shape
    : undefined;
}

type Source = { file: string; text: string };
type Occurrence = {
  file: string;
  line: number;
  scope: string;
  site: string;
  shape?: CatalogueShape | undefined;
};

function routeOccurrences(sources: readonly Source[]): Occurrence[] {
  const files = new Map(
    sources
      .filter(({ file }) => script.test(file))
      .map(({ file, text }) => {
        const absolute = join(packages, file);
        return [
          absolute,
          ts.createSourceFile(absolute, text, ts.ScriptTarget.Latest, true),
        ] as const;
      })
  );
  const options = { noLib: true, noResolve: true, allowJs: true, types: [] };
  const host = ts.createCompilerHost(options);
  host.getSourceFile = (file) => files.get(file);
  // Resolve the shared transport's exports from the scanned source, not an installed bundle.
  const transport = join(packages, transportPath);
  host.resolveModuleNames = (names, from) =>
    names.map((specifier) => {
      const relative = specifier.startsWith(".") ? resolve(dirname(from), specifier) : "";
      if (
        files.has(transport) &&
        (specifier === "@legion/envoy-client/dispatch-http" ||
          relative === transport ||
          `${relative}.ts` === transport ||
          relative.replace(/\.js$/, ".ts") === transport)
      ) {
        return { resolvedFileName: transport, extension: ts.Extension.Ts };
      }
      return undefined;
    });
  const checker = ts.createProgram([...files.keys()], options, host).getTypeChecker();
  const occurrences: Occurrence[] = [];
  for (const { file, text } of sources) {
    if (transportAndResolver.includes(file)) continue;
    const source = files.get(join(packages, file));
    if (source === undefined) {
      for (const [line, textLine] of text.split("\n").entries()) {
        if (
          !/^\s*(?:#|\/\/)/.test(textLine) &&
          scriptArtifactSegment.test(decodeRouteLetters(textLine))
        )
          occurrences.push({ file, line: line + 1, scope: "<line>", site: textLine.trim() });
      }
      continue;
    }
    const requestsOnly = (testFile.test(file) && !liveTest.test(file)) || file === standIn;
    const visit = (node: ts.Node): void => {
      if (
        ts.isExpression(node) &&
        (requestsOnly
          ? isRequestArgument(node, checker) || isInlineProgram(node)
          : isComposition(node) || (isRouteReference(node) && isArgument(node)))
      ) {
        const value = routeValue(node, checker);
        const inlineRoute =
          typeof value === "string" &&
          isInlineProgram(node) &&
          scriptArtifactSegment.test(decodeRouteLetters(value));
        const parent = node.parent;
        const composition = ts.isTemplateSpan(parent) ? parent.parent : parent;
        // Report the complete composition, not also the fragments it consumed.
        if (
          (isRoute(value) || inlineRoute) &&
          (!ts.isExpression(composition) ||
            !isComposition(composition) ||
            ts.isCallExpression(composition) ||
            !isRoute(routeValue(composition, checker)))
        ) {
          const line = source.getLineAndCharacterOfPosition(node.getStart()).line + 1;
          occurrences.push({
            file,
            line,
            scope: lexicalScope(node),
            site: site(node),
            shape: fixedDescriptor(node, checker),
          });
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(source);
  }
  return occurrences;
}

type Allowances = Readonly<
  Record<
    string,
    {
      reason: string;
      scopes: Readonly<Record<string, readonly string[]>>;
    }
  >
>;

const command = "envoy-client/src/dispatch-commands/";
const clientTests = "envoy-client/src/__tests__/";
const capture = "envoy-client/test/kind-at-cut/capture.ts";
const scenario = "pi-legion/scripts/skill-scenarios/";

type Catalogues = Readonly<
  Record<
    string,
    Readonly<
      Record<
        string,
        {
          shape: CatalogueShape;
          reason: string;
        }
      >
    >
  >
>;

const catalogueAllowances: Catalogues = {
  [`${command}api.ts`]: {
    "NAMED_WRITE_ROUTES.pattern": {
      shape: "pattern",
      reason: "Named write-route patterns select a CLI command; they do not send requests.",
    },
  },
  [`${scenario}controller-dispatch-fields.ts`]: {
    "SCOPED_BODY.match": {
      shape: "matcher",
      reason: "Fixed matcher tuples classify fields in recorded requests, including controls.",
    },
  },
  [`${scenario}dispatch-routes.ts`]: {
    TEXT_ROUTES: {
      shape: "tuple",
      reason: "Fixed tuples locate text fields in recorded requests.",
    },
    BOTH_API_TEXT_FIELDS: {
      shape: "tuple",
      reason: "Fixed tuples classify fields in both API versions.",
    },
    OTHER_TEXT_ROUTES: {
      shape: "tuple",
      reason: "Fixed tuples classify fields in version-specific writes.",
    },
    DOCUMENT_ROUTES: {
      shape: "tuple",
      reason: "Fixed tuples classify recorded edits and uploads.",
    },
  },
};

const allowances: Allowances = {
  [`${command}document-delete.ts`]: {
    reason: "The follow-up hint points to the same artifact ID the delete command resolved.",
    scopes: {
      "artifactDeleteCommand.check.path": [
        'commandLine("dispatch_api", { path: `/api/v1/artifacts/${artifact.id}/text` })',
      ],
    },
  },
  [`${command}uploaded-file.ts`]: {
    reason: "The display hint points to the selected file ID and version.",
    scopes: {
      "readUploadedFile.bytesRoute": [
        "`GET /api/v1/artifacts/${artifact.id}/versions/${number} serves its bytes.`",
      ],
    },
  },
  [`${clientTests}ci-results.live.test.ts`]: {
    reason:
      "A job with a results-only token attempts the artifact upload to prove Dispatch refuses the write.",
    scopes: { routes: ["POST `/api/v1/projects/${project}/artifacts`"] },
  },
  [`${clientTests}design-gate-advice.live.test.ts`]: {
    reason:
      "The live fixture reviews the selected document and its recorded plan version to exercise design-gate advice.",
    scopes: {
      "approve.review": [
        'asPerson<{ version: number }>("POST", `/api/v1/artifacts/${artifactId}/reviews`, { state: "approved" })',
      ],
      "<module>": [
        'asMachine("POST", `/api/v1/artifacts/${plan.artifact.id}/plan-reviews`, { actor: { kind: "session", id: SESSION }, version: plan.version.number, })',
      ],
    },
  },
  [`${clientTests}dispatch-document-request.ts`]: {
    reason: "The fixture builds expected inventory URLs independently of the client.",
    scopes: {
      projectDocumentInventory: [`\`/api/v2/projects/\${project}/artifacts?\${query}\``],
    },
  },
  [`${clientTests}dispatch-document-selection-boundary.test.ts`]: {
    reason:
      "The recording HTTP fixture alone serves exact-ID reads and receives deliberately premature, wrong-ID and DELETE controls.",
    scopes: {
      "{ result, served, refused }.beforeResolve": [
        "client.readRoute(`${path}?include=text`)",
        "client.readRoute(body)",
        'client.sendRoute("DELETE", metadata)',
      ],
      "heldRead.beforeResolve": ["client.readRoute(body)"],
      "{ result, refused }.beforeResolve": ["client.readRoute(path)"],
      "{ result, refused, served }.beforeResolve": ["client.readRoute(path)"],
      "<module>": ["client.readRoute(`/api/v1/artifacts/${raw}/text`)"],
    },
  },
  [`${clientTests}moved-approval-advice.live.test.ts`]: {
    reason:
      "The live test opens an approval request on its spec ID to exercise the moved-approval advice.",
    scopes: {
      "requestApproval.opened": [
        'asMachine<OpenedApprovalRequest>("POST", `/api/v1/artifacts/${specArtifactID}/approval-requests`, { actor: { kind: "session", id: SESSION }, include_verification: true })',
      ],
    },
  },
  [`${clientTests}retired-document-read.live.test.ts`]: {
    reason:
      "The live test converts a reviewed premortem, then checks the retired document's inventory, versions and headers against the still-live spec.",
    scopes: {
      "retiredPremortem.review": [
        'asPerson<{ version: number; created_at: string }>("POST", `/api/v1/artifacts/${uploaded.artifact.id}/reviews`, { state: "approved" })',
      ],
      retiredPremortem: [
        'asPerson("POST", `/api/v1/issues/${issue.key}/artifacts/${SLUG}/premortem-convert`, { prevented_by: [{ risk: 0, checks: [], reason: "No check of this issue covers it." }], })',
      ],
      listed: ['asPerson<Artifact[]>("GET", `/api/v1/issues/${retired.issue.key}/artifacts`)'],
      stored: ['asPerson<Artifact>("GET", `/api/v1/artifacts/${retired.id}`)'],
      route: ["`/api/v1/issues/${retired.issue.key}/artifacts/${SLUG}`"],
      now: ["headersOf(route)"],
      // biome-ignore lint/suspicious/noThenProperty: The key names a lexical scope in the test.
      then: ["headersOf(`${route}?as_of=${encodeURIComponent(retired.approvedAt)}`)"],
      spec: ["headersOf(`/api/v1/artifacts/${retired.issue.primary_artifact_id}`)"],
    },
  },
  [`${clientTests}typed-block-insert.live.test.ts`]: {
    reason:
      "The live edit test reads the fixture spec's original Markdown and blocks and then reads the saved Markdown by the same ID.",
    scopes: {
      spec: ["`/api/v1/artifacts/${issue.primary_artifact_id}`"],
      "{ markdown }": ['asPerson<{ markdown: string }>("GET", `${spec}/text`)'],
      blocks: ['asPerson<ArtifactBlock[]>("GET", `${spec}/blocks`)'],
      after: ['asPerson<{ markdown: string }>("GET", `${spec}/text`)'],
    },
  },
  "envoy-client/test/dispatch-cli-live.ts": {
    reason:
      "The live CLI harness uploads documents into its fixture issue before exercising commands.",
    scopes: {
      "dispatchCliLive.upload": [
        'asPerson<UploadedDocument>("POST", `/api/v1/issues/${issue}/artifacts`, { name, content })',
      ],
    },
  },
  [capture]: {
    reason:
      "The capture script seeds its fixture issues and project, converts the seeded artifacts, and records live and cut-time requests against their fixture owners, IDs, slugs and versions.",
    scopes: {
      exchange: [
        'recordHttp(origin, commit, `upload-${name}-data`, "POST", `/api/v1/issues/${scenario.issue}/artifacts`, { ...person, "content-type": upload.headers.get("content-type") ?? "", }, Buffer.from(await upload.arrayBuffer()))',
      ],
      "<module>": [
        'request(`${name}-before-conversion`, "GET", `/api/v1/artifacts/${scenario.artifact}`)',
        'write("create-bytes-project-document", "POST", `/api/v1/projects/${scenarios.bytes.project}/artifacts`, { name: "handbook.md", content: "# Handbook\\n\\nThe project\'s own document.\\n" })',
        'write(`convert-${name}-with-markdown`, "POST", `/api/v1/issues/${scenario.issue}/artifacts`, { name: scenario.name, content: name === "typeless" ? "# Verification\\n\\nThe checks as Markdown.\\n" : "# Plan\\n\\nThe plan as Markdown.\\n", })',
        "`/api/v1/artifacts/${scenario.artifact}/versions/2`",
      ],
      response: [
        'request(`${name}-conversion-visible`, "GET", `/api/v1/artifacts/${scenario.artifact}`)',
      ],
      "routes.metadata": ["`/api/v1/artifacts/${scenario.artifact}`"],
      "routes.text": ["`/api/v1/artifacts/${scenario.artifact}/text`"],
      "routes.version": ["`/api/v1/artifacts/${scenario.artifact}/versions/1`"],
      "routes.slug": ["`/api/v1/issues/${scenario.issue}/artifacts/${scenario.slug}`"],
      "routes.list": ["`/api/v1/issues/${scenario.issue}/artifacts`"],
      'routes."list-with-deleted"': [
        "`/api/v1/issues/${scenario.issue}/artifacts?include_deleted=true`",
      ],
      'routes."project-list"': ["`/api/v1/projects/${scenario.project}/artifacts`"],
      'routes."data-slug"': ["`/api/v1/issues/${scenario.issue}/artifacts/data-txt`"],
    },
  },
  [`${scenario}approval-request.ts`]: {
    reason: "A replay refusal prints a fixed public route pattern without sending a request.",
    scopes: {
      requestApproval: [
        'refusal(409, "PLAN_APPROVED_BY_REVIEW", "a plan is approved by its plan review, not by a person: record it with dispatch plan-approve (POST /api/v1/artifacts/{id}/plan-reviews)")',
      ],
    },
  },
  [`${scenario}catch-up-capture.ts`]: {
    reason: "The version route uses the exact artifact ID returned by the issue document resolver.",
    scopes: {
      "caseMoment.route": ["cliRoute(artifactVersionPath(artifact.id, act.version))"],
    },
  },
  [`${scenario}case-world.ts`]: {
    reason:
      "These keys read a captured inventory or write a synthetic capture for the path-check world.",
    scopes: {
      "capturedDispatch.issues.artifactsRead": ["byPath(`${read.path}/artifacts`)"],
      "writePathCheckWorld.dispatch": [
        'read(`${issuePath}/artifacts/spec/text`, { markdown: "# Exercise the defect reporting path\\n", })',
      ],
    },
  },
  [`${scenario}daemon-standin.ts`]: {
    reason:
      "The replay stand-in uses the request's validated UUID and confirms the owner before reading the version.",
    scopes: {
      "planCheck.documentRoute": ["`/api/v1/artifacts/${encodeURIComponent(artifactId)}`"],
      "planCheck.document": ["dispatchRead(DISPATCH, documentRoute, DispatchDocument)"],
      "planCheck.route": ["`${documentRoute}/versions/${request.version}?blocks=true`"],
      "planCheck.version": ["dispatchRead(DISPATCH, route, DispatchVersion)"],
    },
  },
  [`${scenario}dispatch-blocks-api-with-input-types.go`]: {
    reason: "The parser overlay uses the route pattern as a decoder key.",
    scopes: { "<line>": ['case "POST /api/v1/artifacts/{id}/approval-requests":'] },
  },
  [`${scenario}dispatch-blocks-api-without-input-types.go`]: {
    reason: "The alternate parser overlay uses the route pattern as a decoder key.",
    scopes: {
      "<line>": [
        '"DELETE /api/v1/issues/{key}/claim", "POST /api/v1/artifacts/{id}/approval-requests":',
      ],
    },
  },
  [`${scenario}dispatch-blocks-api.go`]: {
    reason:
      "The parser overlay builds an in-memory request or matches a decoder key without sending HTTP.",
    scopes: {
      "<line>": [
        'request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/document/edits", bytes.NewReader(body))',
        'case "POST /api/v1/artifacts/{id}/approval-requests":',
      ],
    },
  },
  [`${scenario}dispatch-proxy.test.ts`]: {
    reason:
      "The proxy tests forward fixture multipart uploads to a local server to check request logging and redaction.",
    scopes: {
      uploaded: [
        'fetch(`${url}/api/v1/issues/artifacts`, { method: "POST", headers: { "Content-Type": contentType }, body: multipart, })',
      ],
      "send.response": [
        'fetch(`${url}${route}?row=${row}`, { method: "POST", headers: { Authorization: `Bearer ${bearer}`, ...(contentType === undefined ? {} : { "Content-Type": contentType }), }, body, })',
      ],
    },
  },
  [`${scenario}gated-documents.ts`]: {
    reason: "Capture the owner's inventory at the cut without selecting any document by name.",
    scopes: { "documentsAt.lists.route": ['cliRoute(["api", "v1", "issues", key, "artifacts"])'] },
  },
  [`${scenario}owner-cases.ts`]: {
    reason: "The keys look up the case's captured issue inventory and text, not live documents.",
    scopes: {
      "caseRecords.documents": ["first(`/api/v1/issues/${key}/artifacts`)"],
      "caseRecords.documentText": ["first(`/api/v1/artifacts/${id}/text`)"],
    },
  },
  [`${scenario}owner-cases-rig.test.ts`]: {
    reason:
      "A subprocess uploads the fixture plan to the replay server to exercise the owner-case runner.",
    scopes: {
      launched: [
        '`const response = await fetch(process.env.SKILL_SCENARIOS_REPLAY_DISPATCH_URL + "/api/v1/issues/${entry.issue}/artifacts", {method: "POST", headers: {"Content-Type":"application/json"}, body: ${JSON.stringify(body)}}); if (!response.ok) throw new Error(await response.text());`',
      ],
    },
  },
  [`${scenario}owner-walk-seed.ts`]: {
    reason: "The text read uses a document ID returned by Dispatch in the issue inventory.",
    scopes: {
      "captureScored.live": [
        "agentGet(`/api/v1/artifacts/${encodeURIComponent(artifact.id)}/text?blocks=true`)",
      ],
    },
  },
  [`${scenario}owner-walk.ts`]: {
    reason: "The routes identify issue uploads and plan writes in the recorded proxy log.",
    scopes: {
      "planWrites.own": ["`/api/v1/issues/${evidence.planned}/artifacts`"],
      "planWrites.plan": ["`/api/v1/artifacts/${evidence.planArtifact}`"],
      planWrites: ["line.path.startsWith(`${own}/`)"],
    },
  },
  [`${scenario}plan-version.ts`]: {
    reason:
      "The metadata and version keys use the replay plan ID from the registration or write record.",
    scopes: {
      documentRoute: ["`/api/v1/artifacts/${encodeURIComponent(artifactId)}`"],
      "planVersion.document": ["dispatchRead(url, documentRoute(artifactId), DispatchDocument)"],
      "storedPlanVersion.document": [
        "dispatchRead(url, documentRoute(artifactId), DispatchDocument)",
      ],
      "versionAsked.route": ["`${documentRoute(artifactId)}/versions/${asked}?blocks=true`"],
      "versionAsked.cut": ["dispatchRead(url, route, DispatchVersion)"],
    },
  },
  [`${scenario}planning-capture.ts`]: {
    reason:
      "Capture issue inventories and build other replay keys from the returned IDs or captured ID routes.",
    scopes: {
      "planningReads.issueReads": [
        'cliRoute(["api", "v1", "issues", key, "artifacts"])',
        'cliRoute(["api", "v1", "issues", key, "artifacts"], { include_deleted: true })',
        'cliRoute(["api", "v1", "artifacts", id, "versions", String(latest)])',
        "cliRoute(text)",
        "cliRoute(text, { blocks: true })",
      ],
      "planningReads.issueReads.text": ['["api", "v1", "artifacts", id, "text"]'],
      caseWorldReads: ['cliRoute(["api", "v1", "artifacts", id, "text"], { blocks: true })'],
    },
  },
  [`${scenario}production-dispatch.ts`]: {
    reason:
      "The exporter passes a resolved project document ID or the primary ID returned by Dispatch.",
    scopes: {
      "ProductionDispatch.artifactText": ['this.#get(["api", "v1", "artifacts", id, "text"])'],
    },
  },
  [`${scenario}rebuild.test.ts`]: {
    reason:
      "The replay request reads a withheld fixture version to prove the rebuild records it as followed up rather than captured.",
    scopes: {
      "followed.run.response": ["fetch(`${agent.DISPATCH_URL}${notesVersion}?${atTheCut}`)"],
    },
  },
  [`${scenario}replay-document-reads.ts`]: {
    reason: "The text and block keys match captured responses for the replay document's ID.",
    scopes: {
      "ReplayDocumentReads.#liveRead.read": [
        "this.#captured(`/api/v1/artifacts/${id}/text`)",
        "this.#captured(`/api/v1/artifacts/${id}/text?blocks=true`)",
      ],
      "ReplayDocumentReads.capturedParsed.withBlocks": [
        "this.#captured(`/api/v1/artifacts/${id}/text?blocks=true`)",
      ],
      "ReplayDocumentReads.capturedParsed.blockRead": [
        "this.#captured(`/api/v1/artifacts/${id}/blocks`)",
      ],
    },
  },
  [`${scenario}replay-memory.ts`]: {
    reason: "The issue inventory key looks up a captured replay response in memory.",
    scopes: {
      "RunMemory.read.captured": [
        'this.#captured(`/api/v1/issues/${id}/artifacts${includeDeleted ? "?include_deleted=true" : ""}`)',
      ],
    },
  },
  [`${scenario}replay-writes.ts`]: {
    reason: "The fixed patterns select a decoder or label an untyped edit in the replay log.",
    scopes: {
      "ReplayWrites.#route": ['json("/api/v1/artifacts/{id}/approval-requests")'],
      "ReplayWrites.#edit": ['"POST /api/v1/artifacts/{id}/edits"'],
    },
  },
  [`${scenario}seed.ts`]: {
    reason: "The read uses the primary artifact ID returned by issue creation.",
    scopes: {
      "specBlockAsks.blocks": [
        "agentGet<ArtifactBlock[]>(`/api/v1/artifacts/${encodeURIComponent(spec)}/blocks`)",
      ],
    },
  },
  [`${scenario}split-world.ts`]: {
    reason: "The keys read, rewrite, or remove captured responses in the staged replay.",
    scopes: {
      "splitWorld.textOf.route": ["`/api/v1/artifacts/${id}/text`"],
      "splitWorld.textOf.text": [`parsed(route, DocumentText, "document's text")`],
      "splitWorld.documents": [
        'parsed(`/api/v1/issues/${key}/artifacts`, DocumentList, "list of documents")',
      ],
      splitWorld: ["gone.add(`/api/v1/artifacts/${document}`)"],
      "splitWorld.planRoute": ["`/api/v1/artifacts/${planId}`"],
      "splitWorld.dispatch": [
        "`${planRoute}/text`",
        "under(read.path, `${planRoute}/text`)",
        "under(read.path, `${planRoute}/blocks`)",
      ],
    },
  },
};

function unappliedRoutes(
  sources: readonly Source[],
  allowed: Allowances = {},
  catalogues: Catalogues = {}
): string[] {
  const key = (file: string, scope: string, site: string) => `${file} ${scope}: ${site}`;
  const remaining = new Map<string, string>();
  const duplicates: string[] = [];
  for (const [file, { reason, scopes }] of Object.entries(allowed)) {
    for (const [scope, sites] of Object.entries(scopes)) {
      for (const site of sites) {
        const entry = key(file, scope, site);
        if (remaining.has(entry)) duplicates.push(`Duplicate allowance: ${entry}`);
        remaining.set(entry, reason);
      }
    }
  }
  const unusedCatalogues = new Map(
    Object.entries(catalogues).flatMap(([file, scopes]) =>
      Object.entries(scopes).map(([scope, { reason }]) => [`${file} ${scope}`, reason] as const)
    )
  );
  const unexpected: string[] = [];
  for (const { file, line, scope, site, shape } of routeOccurrences(sources)) {
    if (shape !== undefined && catalogues[file]?.[scope]?.shape === shape) {
      unusedCatalogues.delete(`${file} ${scope}`);
    } else if (!remaining.delete(key(file, scope, site))) {
      unexpected.push(`${file}:${line} ${scope}: ${site}`);
    }
  }
  return [
    ...duplicates,
    ...unexpected,
    ...[...remaining].map(([site, reason]) => `Stale allowance: ${site} (${reason})`),
    ...[...unusedCatalogues].map(([scope, reason]) => `Stale catalogue: ${scope} (${reason})`),
  ];
}

function censusIssues(sources: readonly Source[], allowed = allowances): string[] {
  const rows: string[] = [];
  for (const [file, { reason, scopes }] of Object.entries(allowed)) {
    for (const [scope, sites] of Object.entries(scopes)) {
      for (const site of sites) rows.push(JSON.stringify(["call", file, scope, site, reason]));
    }
  }
  for (const [file, scopes] of Object.entries(catalogueAllowances)) {
    for (const [scope, { shape, reason }] of Object.entries(scopes)) {
      rows.push(JSON.stringify(["catalogue", file, scope, shape, reason]));
    }
  }
  // The separate pin makes a new matching allowance an explicit review change.
  const actual = createHash("sha256").update(rows.sort().join("\n")).digest("hex");
  const pin = readFileSync(
    join(import.meta.dir, "fixtures/artifact-route-allowances.sha256"),
    "utf8"
  ).trim();
  const issues = unappliedRoutes(sources, allowed, catalogueAllowances);
  if (actual !== pin) issues.push(`Artifact route allowance pin mismatch: ${pin} != ${actual}`);
  return issues;
}

function censusSources(files = censusFiles()): Source[] {
  return files.map((file) => ({ file, text: readFileSync(join(packages, file), "utf8") }));
}

function censusFiles(): string[] {
  return packageNames.flatMap((name) => [...sourceFiles(name)]).sort();
}

test("the artifact route census reads both packages, including entry points and scripts", () => {
  const files = censusFiles();
  expect(files).toContain("envoy-client/bin/dispatch.ts");
  expect(files).toContain("envoy-client/scripts/test-inputs.ts");
  expect(files).toContain("envoy-client/scripts/build-dispatch-cli.sh");
  expect(files).toContain("envoy-client/src/dispatch-execute.ts");
  expect(files).toContain(`${clientTests}design-gate-advice.live.test.ts`);
  expect(files).toContain("envoy-client/test/dispatch-cli-live.ts");
  expect(files).toContain(capture);
  expect(files).toContain("envoy-client/test/kind-at-cut/capture.sh");
  expect(files).toContain("envoy-client/test/fixtures/ci-report/make-reports.sh");
  expect(files).toContain("pi-legion/extensions/legion.ts");
  expect(files).toContain("pi-legion/preload/not-dumpable.ts");
  expect(files).toContain("pi-legion/src/tools.ts");
  expect(files).toContain("pi-legion/scripts/skill-scenarios/catch-up-capture.ts");
  expect(files).toContain("pi-legion/test/prewarm-omp.ts");
  expect(files).toContain("pi-legion/scripts/skill-scenarios/rig.sh");
  expect(files).toContain("pi-legion/test-timeout-preload.ts");
  expect(files).not.toContain(censusTest);
});

test("artifact routes outside the transport and resolver must have an exact allowance", () => {
  expect(censusIssues(censusSources())).toEqual([]);
});

test("the census refuses an added artifact read in the kind-at-cut capture script", () => {
  const [source] = censusSources(censusFiles().filter((file) => file === capture));
  const allowed = allowances[capture];
  if (source === undefined || allowed === undefined) {
    throw new Error("Missing capture script or allowlist");
  }
  const scoped = { [capture]: allowed };
  expect(unappliedRoutes([source], scoped)).toEqual([]);

  const addedPath = "/api/v2/artifacts/CENSUS-CONTROL/text";
  const withExtraRead = { ...source, text: `${source.text}\nvoid fetch("${addedPath}");\n` };
  const issues = unappliedRoutes([withExtraRead], scoped);
  expect(issues).toHaveLength(1);
  expect(issues[0]).toContain(addedPath);
});

test("test roots census actual sends but not expected paths or mutation source strings", () => {
  const file = "envoy-client/test/kind-at-cut/audit-new-route.test.ts";
  const text = [
    'expect(path).toBe("/api/v2/artifacts/expected/text");',
    "const fixture = 'fetch(\"/api/v2/artifacts/fixture/text\");';",
    'fetch("http://dispatch.test/api/v2/artifacts/AUDIT/text");',
    'const paths = { byId: "/api/v2/artifacts/AUDIT/text" } as const;',
    "client.readRoute(paths.byId);",
    "const network = globalThis.fetch; const send = network;",
    "send(paths.byId);",
  ].join("\n");
  expect(unappliedRoutes([{ file, text }])).toEqual([
    `${file}:3 <module>: fetch("http://dispatch.test/api/v2/artifacts/AUDIT/text")`,
    `${file}:5 <module>: client.readRoute(paths.byId)`,
    `${file}:7 <module>: send(paths.byId)`,
  ]);
});

test("rejects a matched new runtime call and allowance without updating the pin", () => {
  const file = "pi-legion/scripts/allowance-probe.ts";
  const site = 'fetch("/api/v2/artifacts/AUDIT/text")';
  const added = {
    [file]: {
      reason: "review probe: one additional matching exception",
      scopes: { "<module>": [site] },
    },
  };
  const source = { file, text: `${site};` };
  expect(unappliedRoutes([source], added)).toEqual([]);
  expect(
    censusIssues([...censusSources(), source], { ...allowances, ...added }).join("\n")
  ).toContain("Artifact route allowance pin mismatch");
});

const controlFile = "pi-legion/scripts/injected.ts";

test.each([
  "client.readRoute(`/api/v1/artifacts/${raw}/text`);",
  "fetch(`https://dispatch.test/api/v2/issues/${issue}/artifacts/${slug}/future-content`);",
  'const segment = "artifacts"; fetch(`/api/v2/${segment}/${raw}`);',
  'const base = ["api", "v2"]; const segment = "artifacts"; send([...base, segment, raw].join("/"));',
  "fetch(`/api/v2/%61rtif%61cts/${raw}/future-content`);",
])("rejects unnamed route constructions: %s", (text) => {
  expect(unappliedRoutes([{ file: controlFile, text }]).join("\n")).toContain(controlFile);
});

test.each([
  'const parts = { area: "artifacts" } as const; client.readRoute(`/api/v2/${parts.area}/${id}/text`);',
  'const endpoint = { resource: "artifacts" }; fetch(`/api/v2/${endpoint.resource}/AUDIT/text`);',
  'const parts = { path: { area: "artifacts" } } as const; const alias = parts.path; const key = "area"; client.readRoute(`/api/v2/${alias[key]}/${id}/text`);',
])("rejects routes built from static object properties: %s", (text) => {
  expect(unappliedRoutes([{ file: "pi-legion/scripts/audit-new-route.ts", text }])).toHaveLength(1);
});

test("rejects the former caseMoment route from issue and document selectors", () => {
  const file = `${scenario}catch-up-capture.ts`;
  const text = `async function caseMoment(acts, present) {
  for (const act of acts) {
    const route = cliRoute([
      "api",
      "v1",
      "issues",
      act.issue,
      "artifacts",
      act.document,
      "versions",
      String(act.version),
    ]);
  }
}`;
  expect(unappliedRoutes([{ file, text }])).toEqual([
    `${file}:3 caseMoment.route: cliRoute(["api", "v1", "issues", act.issue, "artifacts", act.document, "versions", String(act.version),])`,
  ]);
});

test("rejects a concatenated route and its use through a local variable", () => {
  const text =
    'const segment = "artifacts"; const path = "/api/v2/" + segment + "/" + raw; send((path));';
  expect(unappliedRoutes([{ file: controlFile, text }])).toEqual([
    `${controlFile}:1 path: "/api/v2/" + segment + "/" + raw`,
    `${controlFile}:1 <module>: send((path))`,
  ]);
});

test("rejects raw artifact routes in shell scripts", () => {
  const file = "envoy-client/scripts/probe.sh";
  const text = 'curl "$DISPATCH_URL/api/v2/artifacts/${id}/future-content"';
  expect(unappliedRoutes([{ file, text }])).toEqual([`${file}:1 <line>: ${text}`]);
});

test("ignores route checks, comments and unrelated local variables", () => {
  const text = `
// fetch("/api/v2/artifacts/INJECTED/text");
const segment = "artifacts";
function issues(segment) { return fetch("/api/v2/" + segment); }
if (resource === "artifacts") log("not an artifact request");
fetch("/api/v2/issues/literal%2Fartifacts%2Fname");
`;
  expect(unappliedRoutes([{ file: controlFile, text }])).toEqual([]);
});

test("derives transport factory calls from their route, even through a renamed import", () => {
  const sources = [
    {
      file: "envoy-client/src/dispatch-http.ts",
      text: 'export function futureRoute(id: string) { return ["api", "v2", "artifacts", id, "future-content"]; }',
    },
    {
      file: controlFile,
      text: 'import { futureRoute as build } from "@legion/envoy-client/dispatch-http"; send(build(raw));',
    },
  ];
  expect(unappliedRoutes(sources)).toEqual([`${controlFile}:1 <module>: send(build(raw))`]);
});

test("rejects an allowance when the site disappears or is copied elsewhere", () => {
  const file = controlFile;
  const allowed = {
    [file]: { reason: "control", scopes: { original: ['send("/artifacts/{id}/text")'] } },
  };
  const original = 'function original() { send("/artifacts/{id}/text"); }';
  expect(unappliedRoutes([{ file, text: original }], allowed)).toEqual([]);
  expect(unappliedRoutes([{ file, text: original.replace("original", "other") }], allowed)).toEqual(
    [
      `${file}:1 other: send("/artifacts/{id}/text")`,
      `Stale allowance: ${file} original: send("/artifacts/{id}/text") (control)`,
    ]
  );
  expect(unappliedRoutes([{ file, text: `${original}\n${original}` }], allowed)).toEqual([
    `${file}:2 original: send("/artifacts/{id}/text")`,
  ]);
});

test.each([
  {
    scope: "NAMED_WRITE_ROUTES.pattern",
    shape: "pattern",
    before: 'const NAMED_WRITE_ROUTES = [{method: "POST", pattern: "/api/v1/artifacts/{id}/edits"}',
    after: "];",
    injected:
      ', {method: "POST", pattern: `/api/v1/artifacts/${raw}/text`}, {method: "POST", pattern: fetch("/api/v1/artifacts/RAW/blocks")}',
  },
  {
    scope: "SCOPED_BODY.match",
    shape: "matcher",
    before:
      'import { routes } from "./dispatch-routes"; const SCOPED_BODY = [{match: routes([["POST", "/api/v1/artifacts/{id}/edits"]])}',
    after: "];",
    injected:
      ', {match: routes([["POST", `/api/v1/artifacts/${raw}/text`]])}, {match: fetch([["POST", "/api/v1/artifacts/RAW/blocks"]])}',
  },
  {
    scope: "DOCUMENT_ROUTES",
    shape: "tuple",
    before: 'const DOCUMENT_ROUTES = [["POST", "/api/v1/artifacts/{id}/edits"]',
    after: "] as const;",
    injected:
      ', ["POST", `/api/v1/artifacts/${raw}/text`], ["POST", fetch("/api/v1/artifacts/RAW/blocks")]',
  },
] as const)(
  "permits only fixed literal rows in $scope",
  ({ scope, shape, before, after, injected }) => {
    const catalogues = {
      [controlFile]: { [scope]: { shape, reason: "fixed descriptor control" } },
    };
    expect(unappliedRoutes([{ file: controlFile, text: before + after }], {}, catalogues)).toEqual(
      []
    );
    const found = unappliedRoutes(
      [{ file: controlFile, text: before + injected + after }],
      {},
      catalogues
    );
    expect(found).toHaveLength(2);
    expect(found[0]).toContain("/api/v1/artifacts/${raw}/text");
    expect(found[1]).toContain("/api/v1/artifacts/RAW/blocks");
    expect(unappliedRoutes([{ file: controlFile, text: "" }], {}, catalogues)).toEqual([
      `Stale catalogue: ${controlFile} ${scope} (fixed descriptor control)`,
    ]);
  }
);
