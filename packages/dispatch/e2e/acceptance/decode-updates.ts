import { join } from "node:path";
import { FRAGMENT_NAME } from "@legion/proof-editor/roots";
import { Y } from "@legion/proof-editor/sync-wire";
import {
  checkedOutput,
  digest,
  lifecycleChecks,
  type Marker,
  markerNames,
  namesFor,
  privateDirectory,
  putJson,
  type Receipt,
  readOrigin,
  readPrivateFile,
  readReceipt,
  record,
  requestFor,
  requireEvidence,
  requireRequest,
  type Scenario,
  type ScenarioDocument,
  scenarioIn,
  sqlFor,
  UnknownEvidence,
} from "./production-read-evidence";

type Verdict = "PASS" | "FAIL" | "UNKNOWN" | "NORESULT";
interface DocumentReading {
  path: ScenarioDocument["path"];
  artifactId: string;
  rows: number;
  checkpoint: boolean;
  ceiling: string | null;
  texts: Record<Marker, boolean> | null;
  failures: string[];
}
interface Reading {
  verdict: Verdict;
  documents: DocumentReading[];
  reasons: string[];
}

const exitCode = { PASS: 0, FAIL: 1, UNKNOWN: 3, NORESULT: 5 } as const;
const mutations = {
  delete_count_fence_off: "B",
  capability_check_off: "D",
  generation_check_off: "E",
} as const;

function readingsOf(scenario: Scenario): DocumentReading[] {
  return scenario.documents.map(({ path, artifactId }) => ({
    path,
    artifactId,
    rows: 0,
    checkpoint: false,
    ceiling: null,
    texts: null,
    failures: [],
  }));
}

function xmlText(parent: Y.XmlFragment, texts: string[]) {
  for (const child of parent.toArray()) {
    if (child instanceof Y.XmlText) {
      const delta: { insert: unknown }[] = child.toDelta();
      texts.push(
        delta.map(({ insert }) => (typeof insert === "string" ? insert : "\uFFFC")).join("")
      );
    } else if (child instanceof Y.XmlElement) {
      xmlText(child, texts);
    }
  }
}

export function decodeEvidence(scenario: Scenario, stdout: string): Reading {
  const documents = readingsOf(scenario);
  const stored = new Map(
    documents.map((result) => [result.artifactId, { result, updates: [] as Uint8Array[] }])
  );
  try {
    const lines = stdout.split("\n");
    const end = lines.pop();
    const footer = /^\((0|[1-9][0-9]*) (row|rows)\)$/u.exec(lines.pop() ?? "");
    requireEvidence(
      end === "" &&
        footer &&
        lines.shift() === "kind\tartifact_id\tversion\tbytes" &&
        Number(footer[1]) === lines.length &&
        footer[2] === (lines.length === 1 ? "row" : "rows"),
      "psql returned a truncated or invalid table"
    );
    let previousId = "";
    let previousKind = "";
    let previousVersion = -1n;
    for (const line of lines) {
      const [kind = "", id = "", version = "", bytes = "", extra] = line.split("\t");
      const document = stored.get(id);
      requireEvidence(
        document &&
          extra === undefined &&
          (kind === "update" || kind === "checkpoint") &&
          /^(0|[1-9][0-9]{0,18})$/u.test(version) &&
          BigInt(version) <= 9223372036854775807n,
        "psql returned a malformed row or an artifact outside the request"
      );
      requireEvidence(
        id > previousId ||
          (id === previousId &&
            (kind > previousKind || (kind === previousKind && BigInt(version) > previousVersion))),
        "psql returned duplicate or out-of-order rows"
      );
      previousId = id;
      previousKind = kind;
      previousVersion = BigInt(version);
      if (kind === "checkpoint") {
        requireEvidence(
          !document.result.checkpoint && bytes === "NULL",
          "psql returned invalid checkpoint metadata"
        );
        document.result.checkpoint = true;
        document.result.ceiling = version;
      } else {
        requireEvidence(/^\\x(?:[0-9a-f]{2})+$/u.test(bytes), "psql returned invalid update bytes");
        document.updates.push(Buffer.from(bytes.slice(2), "hex"));
        document.result.rows++;
      }
    }
  } catch (error) {
    return {
      verdict: "UNKNOWN",
      documents: readingsOf(scenario),
      reasons: [
        error instanceof UnknownEvidence
          ? error.message
          : "the PostgreSQL rows could not be parsed",
      ],
    };
  }

  const reasons: string[] = [];
  for (const scenarioDocument of scenario.documents) {
    const entry = stored.get(scenarioDocument.artifactId);
    if (!entry) continue;
    const { result, updates } = entry;
    if (result.checkpoint)
      reasons.push(`${result.path}: a checkpoint exists at version ${result.ceiling}`);
    if (result.rows === 0) reasons.push(`${result.path}: the read returned no doc_updates rows`);
    if (result.checkpoint || result.rows === 0) continue;

    const document = new Y.Doc();
    try {
      for (const update of updates) Y.applyUpdate(document, update);
      requireEvidence(
        document.store.pendingStructs === null && document.store.pendingDs === null,
        "Yjs still has updates waiting for missing history"
      );
      const texts: string[] = [];
      xmlText(document.getXmlFragment(FRAGMENT_NAME), texts);
      result.texts = Object.fromEntries(
        markerNames.map((marker) => [
          marker,
          texts.some((text) => text.includes(scenarioDocument.texts[marker])),
        ])
      ) as Record<Marker, boolean>;
      for (const marker of markerNames) {
        const expected = marker === "A" || marker === "C";
        if (result.texts[marker] !== expected) {
          result.failures.push(`text ${marker} is ${expected ? "stored" : "not stored"}`);
        }
      }
    } catch (error) {
      reasons.push(
        `${result.path}: ${error instanceof UnknownEvidence ? error.message : "Yjs could not build the stored document"}`
      );
    } finally {
      document.destroy();
    }
  }
  if (reasons.length !== 0) return { verdict: "UNKNOWN", documents, reasons };

  if (scenario.control !== "none") {
    const marker = mutations[scenario.control];
    for (const { path, checks } of scenario.documents) {
      for (const name of lifecycleChecks) {
        const check = checks.find((entry) => entry.name === name);
        if (!check?.passed) {
          reasons.push(
            `${path}: ${name} was not confirmed (${check?.observed ?? "no observation"})`
          );
        }
      }
    }
    if (marker === "D") {
      for (const { path, rawSocket } of scenario.documents) {
        if (rawSocket.status !== 101 || rawSocket.scope !== "read-write" || !rawSocket.sent) {
          reasons.push(
            `${path}: earlier-page socket did not send D (HTTP ${rawSocket.status}, scope ${rawSocket.scope ?? "none"}, sent ${rawSocket.sent})`
          );
        }
      }
    }
    for (const result of documents) {
      if (!result.texts?.[marker])
        reasons.push(`${result.path}: the control did not store text ${marker}`);
    }
    return { verdict: reasons.length ? "NORESULT" : "FAIL", documents, reasons };
  }

  for (const [index, doc] of scenario.documents.entries()) {
    for (const check of doc.checks) {
      if (!check.passed) reasons.push(`${doc.path}: ${check.name} (${check.observed})`);
    }
    if (
      doc.rawSocket.status !== 409 ||
      doc.rawSocket.sent ||
      doc.rawSocket.code !== "EARLIER_PAGE_REFUSED"
    ) {
      reasons.push(`${doc.path}: the earlier-page socket refusal was not observed`);
    }
    for (const failure of documents[index]?.failures ?? []) reasons.push(`${doc.path}: ${failure}`);
  }
  return { verdict: reasons.length === 0 ? "PASS" : "FAIL", documents, reasons };
}

async function main() {
  let directory: string | undefined;
  let scenario: Scenario | undefined;
  let evidence:
    | (Receipt & {
        attempt: number;
        artifactSha256: string | null;
        coordinationOrigin: string | null;
      })
    | undefined;
  let result: Reading;
  try {
    const [flag, slug, extra] = process.argv.slice(2);
    requireEvidence(
      flag === "--from-artifact" && slug && extra === undefined,
      "use --from-artifact <output-slug>"
    );
    directory = await privateDirectory();
    const held = await scenarioIn(directory);
    scenario = held.scenario;
    const requestValue: unknown = JSON.parse(
      (await readPrivateFile(join(directory, "read-request.json"))).toString("utf8")
    );
    requireEvidence(
      record(requestValue) &&
        (requestValue.issue === null || typeof requestValue.issue === "string"),
      "the read request has no coordination issue metadata"
    );
    const request = requestFor(scenario, held.scenarioSha256, requestValue.issue);
    requireRequest(requestValue, request);
    const coordinationOrigin =
      scenario.mode === "deployment"
        ? readOrigin(requestValue.coordinationOrigin, "deployment")
        : null;
    requireEvidence(
      requestValue.coordinationOrigin === coordinationOrigin,
      "the coordination origin was not recorded"
    );
    requireEvidence(
      slug === namesFor(request, 1).outputSlug,
      "the output slug does not belong to the scenario"
    );
    requireEvidence(
      digest(await readPrivateFile(join(directory, "doc-updates-read.sql"))) ===
        digest(sqlFor(scenario)),
      "the saved SQL does not match the requested query"
    );
    const output: unknown = JSON.parse(
      (await readPrivateFile(join(directory, `${slug}.receipt.json`))).toString("utf8")
    );
    requireEvidence(
      record(output) &&
        typeof output.attempt === "number" &&
        Number.isInteger(output.attempt) &&
        output.attempt >= 1 &&
        output.attempt <= (scenario.mode === "test" ? 1 : 4),
      "the output has no valid request attempt"
    );
    const receipt = readReceipt(output.receipt, request, output.attempt);
    const artifactSha256 = output.artifactSha256;
    requireEvidence(
      artifactSha256 === null ||
        (typeof artifactSha256 === "string" && /^[0-9a-f]{64}$/u.test(artifactSha256)),
      "the output has invalid Dispatch artifact digest metadata"
    );
    requireEvidence(
      (scenario.mode === "test") === (artifactSha256 === null),
      "the output does not match the selected read route"
    );
    evidence = { ...receipt, attempt: output.attempt, artifactSha256, coordinationOrigin };
    result = decodeEvidence(
      scenario,
      checkedOutput(receipt, await readPrivateFile(join(directory, `${slug}.stdout`)))
    );
  } catch (error) {
    result = {
      verdict: "UNKNOWN",
      documents: scenario === undefined ? [] : readingsOf(scenario),
      reasons: [
        error instanceof UnknownEvidence
          ? error.message
          : "the scenario, query or database output could not be read",
      ],
    };
  }
  if (directory !== undefined) {
    try {
      await putJson(join(directory, "final.json"), { scenario, evidence, ...result });
    } catch {
      console.error("UNKNOWN: could not write a new final.json");
      return exitCode.UNKNOWN;
    }
  }
  if (result.verdict === "FAIL" || result.verdict === "NORESULT") {
    for (const doc of result.documents) {
      for (const failure of doc.failures)
        console.error(`${result.verdict}: ${doc.path}: ${failure}`);
    }
  }
  for (const reason of result.reasons) console.error(`${result.verdict}: ${reason}`);
  console.log(result.verdict);
  return exitCode[result.verdict];
}

if (import.meta.main) process.exitCode = await main();
