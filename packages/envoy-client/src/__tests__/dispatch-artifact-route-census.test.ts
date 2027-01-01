import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import {
  type CatalogueShape,
  packages,
  routeOccurrences,
  type Source,
  script,
} from "./dispatch-artifact-route-scan";

const packageNames = ["envoy-client", "pi-legion"];
const censusTest = "envoy-client/src/__tests__/dispatch-artifact-route-census.test.ts";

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
  "envoy-client/src/dispatch-retired-commands.ts": {
    reason:
      "A retired command prints a fixed example dispatch_api call for its fixture issue in place of the removed command; it sends nothing.",
    scopes: {
      "RETIRED_COMMANDS.path": [
        "POST /api/v1/issues/DSP-1/artifacts/premortem-md/premortem-convert",
      ],
    },
  },
  [`${clientTests}ci-results.live.test.ts`]: {
    reason:
      "A job with a results-only token attempts the artifact upload to prove Dispatch refuses the write.",
    scopes: { routes: ["POST `/api/v1/projects/${project}/artifacts`"] },
  },
  [`${clientTests}comment-mention.live.test.ts`]: {
    reason:
      "The live test uploads a fixture project document and opens a comment thread on the returned document ID before it exercises mentions.",
    scopes: {
      "{ artifact }": [
        'asPerson<UploadedDocument>("POST", `/api/v1/projects/${PROJECT}/artifacts`, { name: "C# notes.md", content: "# Notes\\n\\nKeep the cache small.\\n" })',
      ],
      "{ id: root }": [
        'asPerson<{ id: string }>("POST", `/api/v1/artifacts/${artifact.id}/comments`, { body: "How small?\\n\\nAnd for how long?" })',
      ],
    },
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
  [`${clientTests}meaning-check.live.test.ts`]: {
    reason:
      "The live test uploads a fixture project document so the meaning check can find the returned document ID.",
    scopes: {
      "{ artifact }": [
        'asPerson<{ artifact: { id: string; slug: string } }>("POST", "/api/v1/projects/DOCS/artifacts", { name: "billing.md", content: "# Billing\\n\\nHow billing asks a bank again.\\n" })',
      ],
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
  [`${scenario}captured-v2.ts`]: {
    reason:
      "The replay maps a declared v2 read template to the v1 routes it was captured under; the templates are switch keys, and the routes use the request's own parameters.",
    scopes: {
      v1Form: [
        '"/artifacts/{id}/asks"',
        'template.startsWith("/artifacts/")',
        '"/artifacts/{id}/events"',
        '"/artifacts/{id}"',
        '"/artifacts/{id}/references"',
        '"/artifacts/{id}/versions"',
        '"/artifacts/{id}/versions/{number}"',
        '"/issues/{key}/artifacts"',
        '"/agents/{session_id}/artifacts"',
        '"/projects/{key}/artifacts"',
      ],
      "v1Form.routes": ['v1At("/artifacts/{id}", params)', 'v1At("/artifacts/{id}", params)'],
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
      "planCheck.documentRoute": ["`/api/v2/artifacts/${encodeURIComponent(artifactId)}`"],
      "planCheck.document": ["dispatchRead(DISPATCH, documentRoute, DispatchDocument)"],
      "planCheck.route": ["`${documentRoute}/versions/${request.version}?include=blocks`"],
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
  [`${scenario}dispatch-v2-reads.ts`]: {
    reason:
      "The replay answers a v2 read from captured v1 responses; the keys are declared route templates, and the routes use the request's own parameters or an ID from a captured answer.",
    scopes: {
      'V1_PAGE."/agents/{session_id}/artifacts"': ['"/agents/{session_id}/artifacts"'],
      'V1_PAGE."/artifacts/{id}/events"': ['"/artifacts/{id}/events"'],
      "documentBases.own": ['v1At("/artifacts/{id}", { id })'],
      documentBases: [
        '"/issues/{owner}/artifacts/{slug}"',
        '"/agents/{owner}/artifacts/{slug}"',
        '"/projects/{owner}/artifacts/{slug}"',
      ],
      "artifactRead.own": ['read.at("/artifacts/{id}")'],
      "versionList.versions": ['read.at("/artifacts/{id}")'],
      "askRow.document": ['v1At("/artifacts/{id}", { id: ask.artifact_id })'],
      "artifactReferences.references": ['read.at("/artifacts/{id}/references")'],
      'CONVERTED."/agents/{session_id}/artifacts"': ['"/agents/{session_id}/artifacts"'],
      'CONVERTED."/artifacts/{id}"': ['"/artifacts/{id}"'],
      'CONVERTED."/artifacts/{id}/asks"': ['"/artifacts/{id}/asks"'],
      'CONVERTED."/artifacts/{id}/events"': ['"/artifacts/{id}/events"'],
      'CONVERTED."/artifacts/{id}/references"': ['"/artifacts/{id}/references"'],
      'CONVERTED."/artifacts/{id}/versions"': ['"/artifacts/{id}/versions"'],
      'CONVERTED."/artifacts/{id}/versions/{number}"': ['"/artifacts/{id}/versions/{number}"'],
      'CONVERTED."/issues/{key}/artifacts"': ['"/issues/{key}/artifacts"'],
      'CONVERTED."/projects/{key}/artifacts"': ['"/projects/{key}/artifacts"'],
    },
  },
  [`${scenario}dispatch-v2-writes.ts`]: {
    reason:
      "The replay keys map a declared v2 write route to the method of its v1 form; they send nothing.",
    scopes: {
      'V1_METHODS."POST /api/v2/artifacts/{id}/approval-requests"': [
        '"POST /api/v2/artifacts/{id}/approval-requests"',
      ],
      'V1_METHODS."POST /api/v2/artifacts/{id}/edits"': ['"POST /api/v2/artifacts/{id}/edits"'],
      'V1_METHODS."POST /api/v2/issues/{key}/artifacts"': ['"POST /api/v2/issues/{key}/artifacts"'],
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
        "agentGet(`/api/v2/artifacts/${encodeURIComponent(artifact.id)}?include=text,blocks`)",
      ],
    },
  },
  [`${scenario}owner-walk.ts`]: {
    reason: "The routes identify issue uploads and plan writes in the recorded proxy log.",
    scopes: {
      "planWrites.own": ["`/api/v1/issues/${evidence.planned}/artifacts`"],
      "planWrites.plans": [
        "`${own}/plan-md`",
        "`${own}/plan.md`",
        "`/api/v1/artifacts/${evidence.planArtifact}`",
      ],
    },
  },
  [`${scenario}plan-version.ts`]: {
    reason:
      "The metadata and version keys use the replay plan ID from the registration or write record.",
    scopes: {
      documentRoute: ["`/api/v2/artifacts/${encodeURIComponent(artifactId)}`"],
      "planVersion.document": ["dispatchRead(url, documentRoute(artifactId), DispatchDocument)"],
      "storedPlanVersion.document": [
        "dispatchRead(url, documentRoute(artifactId), DispatchDocument)",
      ],
      "versionAsked.route": ["`${documentRoute(artifactId)}/versions/${asked}?include=blocks`"],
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
      "specBlockAsks.document": [
        "agentGet<{ blocks: ArtifactBlock[] }>(`/api/v2/artifacts/${encodeURIComponent(spec)}?include=blocks`)",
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
  const remaining = new Map<string, string[]>();
  for (const [file, { reason, scopes }] of Object.entries(allowed)) {
    for (const [scope, sites] of Object.entries(scopes)) {
      for (const site of sites) {
        const entry = key(file, scope, site);
        remaining.set(entry, [...(remaining.get(entry) ?? []), reason]);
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
    } else if (remaining.get(key(file, scope, site))?.pop() === undefined) {
      unexpected.push(`${file}:${line} ${scope}: ${site}`);
    }
  }
  return [
    ...unexpected,
    ...[...remaining].flatMap(([site, reasons]) =>
      reasons.map((reason) => `Stale allowance: ${site} (${reason})`)
    ),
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

test("an allowance listed twice covers two identical sites in its scope and no third", () => {
  const file = controlFile;
  const site = 'send("/artifacts/{id}/text")';
  const allowed = { [file]: { reason: "control", scopes: { original: [site, site] } } };
  const original = `function original() { ${site}; }`;
  expect(unappliedRoutes([{ file, text: `${original}\n${original}` }], allowed)).toEqual([]);
  expect(unappliedRoutes([{ file, text: original }], allowed)).toEqual([
    `Stale allowance: ${file} original: ${site} (control)`,
  ]);
  expect(
    unappliedRoutes([{ file, text: `${original}\n${original}\n${original}` }], allowed)
  ).toEqual([`${file}:3 original: ${site}`]);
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
