import { join } from "node:path";
import { FRAGMENT_NAME } from "@legion/proof-editor/roots";
import { Y } from "@legion/proof-editor/sync-wire";
import {
  checkedOutput,
  deploymentEvidence,
  type ExportFence,
  lifecycleChecks,
  type Marker,
  markerNames,
  namesFor,
  privateDirectory,
  putJson,
  type Receipt,
  readPrivateFile,
  readReceipt,
  record,
  requestIn,
  requireEvidence,
  type Scenario,
  type ScenarioDocument,
  scenarioIn,
  UnknownEvidence,
  type UpdateRange,
  verifyDeploymentReleaseInputs,
} from "./production-read-evidence";
import { splitPsqlOutput } from "./production-read-fence";

type Verdict = "PASS" | "FAIL" | "UNKNOWN" | "NORESULT";
interface DocumentReading {
  path: ScenarioDocument["path"];
  artifactId: string;
  rows: number;
  checkpoint: boolean;
  ceiling: string | null;
  texts: Record<Marker, boolean> | null;
  updateRange: UpdateRange | null;
  failures: string[];
}
interface Reading {
  verdict: Verdict;
  documents: DocumentReading[];
  reasons: string[];
}

const exitCode = { PASS: 0, FAIL: 1, UNKNOWN: 3, NORESULT: 5 } as const;

function unreadVerdict(scenario?: Scenario): "UNKNOWN" | "NORESULT" {
  return scenario?.mode === "test" && scenario.control !== "none" ? "NORESULT" : "UNKNOWN";
}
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
    updateRange: null,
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

function deletedXMLText(parent: Y.XmlFragment, texts: string[], deleted = false) {
  for (let item = parent._start; item; item = item.right) {
    if (!(item.content instanceof Y.ContentType)) continue;
    const child = item.content.type;
    const hidden = deleted || item.deleted;
    if (child instanceof Y.XmlText) {
      let historical = hidden;
      const text: string[] = [];
      for (let part = child._start; part; part = part.right) {
        if (part.content instanceof Y.ContentString) {
          text.push(part.content.str);
          historical ||= part.deleted;
        } else if (part.countable) {
          text.push("\uFFFC");
        }
      }
      if (historical) texts.push(text.join(""));
    } else if (child instanceof Y.XmlElement) {
      deletedXMLText(child, texts, hidden);
    }
  }
}

export function decodeEvidence(scenario: Scenario, stdout: string, fence: ExportFence): Reading {
  const documents = readingsOf(scenario);
  const stored = new Map(
    documents.map((result) => [
      result.artifactId,
      {
        result,
        updates: [] as Uint8Array[],
        first: 0n,
        last: 0n,
        contiguous: true,
      },
    ])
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
          /^(0|[1-9][0-9]{0,18})$/u.test(version),
        "psql returned a malformed row or an artifact outside the request"
      );
      const number = BigInt(version);
      requireEvidence(number <= 9223372036854775807n, "psql returned an invalid version");
      requireEvidence(
        id > previousId ||
          (id === previousId &&
            (kind > previousKind || (kind === previousKind && number > previousVersion))),
        "psql returned duplicate or out-of-order rows"
      );
      previousId = id;
      previousKind = kind;
      previousVersion = number;
      if (kind === "checkpoint") {
        requireEvidence(
          !document.result.checkpoint && bytes === "NULL",
          "psql returned invalid checkpoint metadata"
        );
        document.result.checkpoint = true;
        document.result.ceiling = version;
      } else {
        requireEvidence(/^\\x(?:[0-9a-f]{2})+$/u.test(bytes), "psql returned invalid update bytes");
        if (document.result.rows === 0) document.first = number;
        else document.contiguous &&= number === document.last + 1n;
        document.last = number;
        document.updates.push(Buffer.from(bytes.slice(2), "hex"));
        document.result.rows++;
      }
    }
  } catch (error) {
    return {
      verdict: unreadVerdict(scenario),
      documents: readingsOf(scenario),
      reasons: [
        error instanceof UnknownEvidence
          ? error.message
          : "the PostgreSQL rows could not be parsed",
      ],
    };
  }

  const reasons: string[] = [];
  const expectedIds = scenario.documents.map(({ artifactId }) => artifactId);
  if (
    [fence.before, fence.after].some(
      (bounds) =>
        Object.keys(bounds).length !== 2 || !expectedIds.every((id) => Object.hasOwn(bounds, id))
    )
  ) {
    return {
      verdict: unreadVerdict(scenario),
      documents,
      reasons: ["the export fence names another artifact population"],
    };
  }
  for (const scenarioDocument of scenario.documents) {
    const entry = stored.get(scenarioDocument.artifactId);
    if (!entry) continue;
    const { result, updates } = entry;
    const before = fence.before[result.artifactId];
    const after = fence.after[result.artifactId];
    const exportedCeiling = result.ceiling;
    result.ceiling = after?.checkpoint ?? exportedCeiling ?? before?.checkpoint ?? null;
    result.checkpoint = result.ceiling !== null;
    if (result.checkpoint)
      reasons.push(`${result.path}: a checkpoint exists at version ${result.ceiling}`);
    if (result.rows === 0) reasons.push(`${result.path}: the read returned no doc_updates rows`);
    if (
      !before ||
      !after ||
      before.first !== after.first ||
      before.last !== after.last ||
      before.rows !== after.rows ||
      before.checkpoint !== after.checkpoint
    ) {
      reasons.push(`${result.path}: the stored update bounds changed across the export`);
      continue;
    }
    if (exportedCeiling !== before.checkpoint) {
      reasons.push(
        `${result.path}: the exported checkpoint differs from the database checkpoint ceiling`
      );
      continue;
    }
    const firstVersion = result.rows === 0 ? null : entry.first.toString();
    const lastVersion = result.rows === 0 ? null : entry.last.toString();
    if (
      !entry.contiguous ||
      firstVersion !== before.first ||
      lastVersion !== before.last ||
      result.rows !== before.rows
    ) {
      reasons.push(
        `${result.path}: received ${result.rows} updates from ${firstVersion} to ${lastVersion}, not the database-retained contiguous range ${before.first} to ${before.last} (${before.rows} updates)`
      );
      continue;
    }
    if (result.checkpoint || firstVersion === null || lastVersion === null) continue;
    result.updateRange = { first: firstVersion, last: lastVersion };
    const { writeReceipts } = scenarioDocument;
    const finalReceipt = writeReceipts.at(-1);
    if (
      !finalReceipt ||
      writeReceipts.some((version, index) => BigInt(version) !== BigInt(index + 1))
    ) {
      reasons.push(
        `${result.path}: the run's write receipts do not cover consecutive versions from creation`
      );
      continue;
    }
    if (lastVersion !== finalReceipt) {
      reasons.push(`${result.path}: the export does not end at the run's last write receipt`);
      continue;
    }

    const document = new Y.Doc({ gc: false });
    try {
      const first = updates[0];
      if (firstVersion !== "1" && first !== undefined) {
        const { structs } = Y.decodeUpdate(first);
        requireEvidence(
          !structs.some(
            (item) =>
              item instanceof Y.GC ||
              (item instanceof Y.Item && item.content instanceof Y.ContentDeleted)
          ),
          "the first retained fold has collected content; earlier text cannot be checked"
        );
      }
      const fragment = document.getXmlFragment(FRAGMENT_NAME);
      const texts: string[] = [];
      const forbidden = { B: false, D: false, E: false };
      for (const update of updates) {
        Y.applyUpdate(document, update);
        texts.length = 0;
        xmlText(fragment, texts);
        deletedXMLText(fragment, texts);
        for (const marker of ["B", "D", "E"] as const) {
          forbidden[marker] ||= texts.some((text) => text.includes(scenarioDocument.texts[marker]));
        }
      }
      requireEvidence(
        document.store.pendingStructs === null && document.store.pendingDs === null,
        "Yjs still has updates waiting for missing history"
      );
      texts.length = 0;
      xmlText(fragment, texts);
      result.texts = {
        A: texts.some((text) => text.includes(scenarioDocument.texts.A)),
        ...forbidden,
        C: texts.some((text) => text.includes(scenarioDocument.texts.C)),
      };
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
  if (reasons.length !== 0) return { verdict: unreadVerdict(scenario), documents, reasons };

  if (scenario.control !== "none") {
    const marker = mutations[scenario.control];
    const prerequisites =
      marker === "B" ? [...lifecycleChecks, "B saved offline at count 0"] : lifecycleChecks;
    for (const { path, checks, bReplay } of scenario.documents) {
      for (const name of prerequisites) {
        const check = checks.find((entry) => entry.name === name);
        if (!check?.passed) {
          reasons.push(
            `${path}: ${name} was not confirmed (${check?.observed ?? "no observation"})`
          );
        }
      }
      if (
        marker === "B" &&
        (bReplay?.status !== 101 || bReplay.scope !== "read-write" || bReplay.sent !== true)
      ) {
        reasons.push(
          `${path}: saved B replay did not send B (HTTP ${bReplay?.status ?? "unknown"}, scope ${bReplay?.scope ?? "none"}, sent ${bReplay?.sent ?? "unknown"})`
        );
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
        requestSlug: string;
        outputSlug: string;
        exportFence?: ExportFence;
        coordinationOrigin: string | null;
      })
    | undefined;
  let result: Reading;
  try {
    const [flag, requestedSlug, extra] = process.argv.slice(2);
    requireEvidence(
      flag === "--from-artifact" && extra === undefined,
      "use --from-artifact [output-slug]"
    );
    requireEvidence(
      process.env.DISPATCH_CHECK_KUBE_CONTEXT !== "none",
      "DISPATCH_CHECK_KUBE_CONTEXT=none selects staging; no database read is allowed"
    );
    directory = await privateDirectory();
    const held = await scenarioIn(directory);
    scenario = held.scenario;
    requireEvidence(
      scenario.mode !== "staging",
      "staging smoke records do not have a database read"
    );
    requireEvidence(
      scenario.mode === (process.env.DISPATCH_CHECK_MODE ?? "deployment"),
      "the recorded scenario mode differs from the decoder mode"
    );
    if (scenario.mode === "deployment") {
      deploymentEvidence(scenario.deployment, scenario.project, scenario.mode, process.cwd());
      verifyDeploymentReleaseInputs(scenario.deployment, process.env, process.cwd());
    }
    const {
      request,
      coordinationOrigin,
      outputSlug: slug,
    } = await requestIn(directory, scenario, held.scenarioSha256, requestedSlug);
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
    const { requestSlug, outputSlug } = namesFor(request, output.attempt);
    evidence = {
      ...receipt,
      attempt: output.attempt,
      artifactSha256,
      requestSlug,
      outputSlug,
      coordinationOrigin,
    };
    const stdout = checkedOutput(receipt, await readPrivateFile(join(directory, `${slug}.stdout`)));
    const { raw, exportFence } = splitPsqlOutput(stdout);
    evidence.exportFence = exportFence;
    result = decodeEvidence(
      scenario,
      new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(raw),
      exportFence
    );
  } catch (error) {
    result = {
      verdict: unreadVerdict(scenario),
      documents: scenario === undefined ? [] : readingsOf(scenario),
      reasons: [
        error instanceof UnknownEvidence
          ? error.message
          : "the scenario, query or database output could not be read",
      ],
    };
  }
  if (directory !== undefined && scenario?.mode !== "staging") {
    try {
      await putJson(join(directory, "final.json"), {
        mode: scenario?.mode ?? null,
        scenario,
        evidence,
        ...result,
      });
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
