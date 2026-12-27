import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";

import { baseUrl, createIssue, createProject, editComment, patchIssue } from "./api";
import { setHidden } from "./doc-links-page";
import type { DispatchProcess } from "./harness-processes";
import {
  apiPinCookie,
  binaryB,
  dispatchProcesses,
  entryChunkOf,
  pagePinCookie,
  webDistOf,
} from "./harness-processes";
import type { ReferenceWorld } from "./reference-surfaces";
import { questionBlock, seedReferenceWorld } from "./reference-surfaces";
import type { ProxiedRequest, ProxiedSocket } from "./round-robin-proxy";
import type {
  SelectedQuestionException,
  SelectedQuestionFault,
  SelectedQuestionForm,
  SelectedQuestionLinks,
  SelectedQuestionResponses,
  SelectedQuestionResponseWindow,
  SelectedQuestionSurface,
} from "./selected-question-links";
import {
  assertSelectedQuestionLinks,
  assertSelectedQuestionSurface,
  dropSelectedQuestionTextControl,
  expectSelectedQuestionSurfaceFault,
  expectSelectedQuestionSurfaceText,
  expectSelectedQuestionText,
  formatSelectedQuestionFailure,
  hasActiveDecodeControls,
  hideSelectedQuestionReferenceControl,
  installSelectedQuestionFault,
  installSelectedQuestionSurfaceFault,
  MISSING_QUESTION_DOCUMENT,
  markSelectedQuestionResponses,
  refreshSelectedQuestionSurface,
  releaseAfter,
  releaseAll,
  SELECTED_QUESTION_FORMS,
  seedSelectedQuestionLinks,
  seedSelectedQuestionSurface,
  selectedQuestionBodies,
  selectedQuestionErrorAlertShown,
  selectedQuestionResponseWindow,
  selectedQuestionSurfaceBody,
  selectedQuestionSurfaceFaultProblems,
  selectedQuestionSurfacePath,
  selectedQuestionSurfaceTextCheck,
  selectedQuestionTextCheck,
  selectQuestionDocument,
  setSelectedQuestionSurfaceMissing,
  setSelectedQuestionSurfaceReserved,
  watchSelectedQuestionLinks,
  watchSelectedQuestionSurface,
} from "./selected-question-links";
import { setSelectedQuestionReserved } from "./selected-question-reservation";
import { proveSelectedQuestionWarmMap } from "./selected-question-warm-map";
import { navigateInApp } from "./sends";
import type { Browser, BrowserContext, Page, TestInfo } from "./test";
import { expect } from "./test";
import type { ApiRequests } from "./traffic";
import { expectNothingLater, watchLoad } from "./traffic";
import { readDist } from "./two-builds-pair";

export interface RequiredSelectedQuestionRun {
  readonly browserBuild: string;
  readonly startingServerDigest: string;
  readonly destinationServerDigest: string;
  readonly direction: "forward" | "rollback";
  readonly tab: "fresh" | "retained";
  readonly form: SelectedQuestionForm | "comment-replies" | "omitted-comment-map";
  readonly case: "readable" | "missing" | "denied" | "restored" | SelectedQuestionFault;
  readonly exception?: SelectedQuestionException;
  readonly metadata: "named" | "omitted";
  readonly reader: "alice" | "bob";
}

export interface SelectedQuestionPopulation {
  readonly complete: boolean;
  readonly evidence: readonly string[];
  readonly builds: readonly string[];
  readonly required: readonly RequiredSelectedQuestionRun[];
}

export interface SelectedQuestionRunPart {
  readonly part: number;
  readonly parts: number;
}

function selectedQuestionPartIdentityProblems(selection: SelectedQuestionRunPart): string[] {
  return Number.isSafeInteger(selection.part) &&
    Number.isSafeInteger(selection.parts) &&
    selection.part >= 1 &&
    selection.parts >= selection.part
    ? []
    : ["the required run part must be one-based safe integers with part <= parts"];
}

export interface SelectedQuestionRunOutcome {
  readonly run: RequiredSelectedQuestionRun;
  readonly status: "completed" | "failed" | "skipped" | "incomplete";
  readonly requestCounts?: {
    readonly physical: number;
    readonly logical: number;
    readonly questionMaps: number;
    readonly sourceMaps: number;
  };
  readonly controls?: {
    readonly errorDistinct: boolean;
    readonly silentDecodeRejected: boolean;
    readonly completeTextRejected: boolean;
    readonly hiddenReferenceRejected: boolean;
    readonly staleMapCleared?: boolean;
  };
  readonly restoration?: {
    readonly before: "readable" | "no-document";
    readonly after: "original-destination";
  };
  readonly problem?: string;
}

export interface SelectedQuestionRolloutSeam {
  splitContext(
    browser: Browser,
    page: DispatchProcess,
    api: DispatchProcess,
    login?: string
  ): Promise<BrowserContext>;
  proxiedRequests(): Promise<ProxiedRequest[]>;
  socketsProxied(): Promise<ProxiedSocket[]>;
  measuredLoad<T>(
    page: Page,
    pageProcess: DispatchProcess,
    apiProcess: DispatchProcess,
    navigate: () => Promise<T>
  ): Promise<T>;
}

function runKey(run: RequiredSelectedQuestionRun): string {
  return JSON.stringify([
    run.browserBuild,
    run.startingServerDigest,
    run.destinationServerDigest,
    run.direction,
    run.tab,
    run.form,
    run.case,
    run.reader,
    run.metadata,
    run.exception ?? null,
  ]);
}

function readRequiredRun(value: unknown, source: string): RequiredSelectedQuestionRun {
  if (typeof value !== "object" || value === null) throw new Error(`${source} holds no run object`);
  const run = value as Record<string, unknown>;
  if (
    typeof run.browserBuild !== "string" ||
    !/^index-sha256:[0-9a-f]{64};entry-sha256:[0-9a-f]{64}$/u.test(run.browserBuild) ||
    typeof run.startingServerDigest !== "string" ||
    !/^sha256:[0-9a-f]{64}$/u.test(run.startingServerDigest) ||
    typeof run.destinationServerDigest !== "string" ||
    !/^sha256:[0-9a-f]{64}$/u.test(run.destinationServerDigest) ||
    (run.direction !== "forward" && run.direction !== "rollback") ||
    (run.tab !== "fresh" && run.tab !== "retained") ||
    typeof run.form !== "string" ||
    !["comment-replies", "omitted-comment-map", ...SELECTED_QUESTION_FORMS].includes(run.form) ||
    ![
      "readable",
      "missing",
      "denied",
      "restored",
      "malformed",
      "transport",
      "silent-decode",
    ].includes(String(run.case)) ||
    ((run.exception !== undefined ||
      ["malformed", "transport", "silent-decode"].includes(String(run.case))) &&
      run.exception !== "missing" &&
      run.exception !== "denied") ||
    (!["malformed", "transport", "silent-decode"].includes(String(run.case)) &&
      run.exception !== undefined) ||
    (run.form === "omitted-comment-map" &&
      (run.metadata !== "omitted" ||
        run.tab !== "retained" ||
        !["missing", "denied", "malformed", "transport", "silent-decode"].includes(
          String(run.case)
        ))) ||
    (run.reader !== "alice" && run.reader !== "bob") ||
    (run.metadata !== "named" && run.metadata !== "omitted")
  ) {
    throw new Error(`${source} holds an uncertain run identity`);
  }
  return value as RequiredSelectedQuestionRun;
}

function readPopulation(path: string): SelectedQuestionPopulation {
  const value: unknown = JSON.parse(readFileSync(path, "utf8"));
  if (
    typeof value !== "object" ||
    value === null ||
    !("complete" in value) ||
    value.complete !== true ||
    !("evidence" in value) ||
    !Array.isArray(value.evidence) ||
    value.evidence.length === 0 ||
    !value.evidence.every((entry: unknown) => typeof entry === "string" && entry.trim() !== "") ||
    !("builds" in value) ||
    !Array.isArray(value.builds) ||
    value.builds.length === 0 ||
    !value.builds.every(
      (entry: unknown) =>
        typeof entry === "string" &&
        /^index-sha256:[0-9a-f]{64};entry-sha256:[0-9a-f]{64}$/u.test(entry)
    ) ||
    !("required" in value) ||
    !Array.isArray(value.required) ||
    value.required.length === 0
  ) {
    throw new Error(`${path} holds an empty or uncertain independent population`);
  }
  const population: SelectedQuestionPopulation = {
    builds: value.builds,
    complete: true,
    evidence: value.evidence,
    required: value.required.map((run: unknown, index: number) =>
      readRequiredRun(run, `${path} run ${index}`)
    ),
  };
  return population;
}

function selectedQuestionPopulationProblems(population: SelectedQuestionPopulation): string[] {
  const problems: string[] = [];
  if (
    population.complete !== true ||
    population.evidence.length === 0 ||
    population.evidence.some((entry) => entry.trim() === "")
  )
    problems.push("the independent supported population is uncertain");
  if (population.builds.length === 0 || population.required.length === 0)
    problems.push("the independent supported population is empty");
  if (
    new Set(population.builds).size !== population.builds.length ||
    population.builds.some(
      (build) => build.trim() === "" || /unknown|uncertain|pending/iu.test(build)
    )
  )
    problems.push("the supported browser identities are not exact and unique");
  if (!population.required.some((run) => run.form === "omitted-comment-map"))
    problems.push("the independent population names no authentic omitted-source warmed-map run");
  const required = new Set<string>();
  for (const run of population.required) {
    const key = runKey(run);
    if (required.has(key)) problems.push(`duplicate required run ${key}`);
    required.add(key);
    if (
      !population.builds.includes(run.browserBuild) ||
      !/^sha256:[0-9a-f]{64}$/u.test(run.startingServerDigest) ||
      !/^sha256:[0-9a-f]{64}$/u.test(run.destinationServerDigest) ||
      !["forward", "rollback"].includes(run.direction) ||
      !["fresh", "retained"].includes(run.tab) ||
      ![
        "readable",
        "missing",
        "denied",
        "restored",
        "malformed",
        "transport",
        "silent-decode",
      ].includes(run.case) ||
      !["alice", "bob"].includes(run.reader) ||
      !["named", "omitted"].includes(run.metadata) ||
      !["comment-replies", "omitted-comment-map", ...SELECTED_QUESTION_FORMS].includes(run.form) ||
      (["malformed", "transport", "silent-decode"].includes(run.case) &&
        run.exception !== "missing" &&
        run.exception !== "denied")
    )
      problems.push(`uncertain required run ${key}`);
    const fault = ["malformed", "transport", "silent-decode"].includes(run.case);
    if (!fault && run.exception !== undefined)
      problems.push(`an ordinary case carries a fault exception ${key}`);
    if (
      run.form === "omitted-comment-map" &&
      (run.tab !== "retained" ||
        run.metadata !== "omitted" ||
        (!fault && run.case !== "missing" && run.case !== "denied"))
    )
      problems.push(
        `the omitted-source transition requires a retained omission and a concrete exception ${key}`
      );
    if (run.case === "missing" || run.case === "denied") {
      for (const companion of ["malformed", "transport", "silent-decode"] as const) {
        const expected = runKey({ ...run, case: companion, exception: run.case });
        if (!population.required.some((entry) => runKey(entry) === expected))
          problems.push(`missing required fault/control companion ${expected}`);
      }
    } else if (fault) {
      const expected = runKey({
        ...run,
        case: run.exception as SelectedQuestionException,
        exception: undefined,
      });
      if (!population.required.some((entry) => runKey(entry) === expected))
        problems.push(`missing required exception companion ${expected}`);
    }
  }
  for (const build of population.builds) {
    if (!population.required.some((run) => run.browserBuild === build))
      problems.push(`supported build ${build} has no independently required run`);
  }
  return problems;
}

function selectedQuestionOutcomeProblems(
  required: readonly RequiredSelectedQuestionRun[],
  outcomes: readonly SelectedQuestionRunOutcome[]
): string[] {
  const problems: string[] = [];
  const requiredKeys = new Set(required.map(runKey));
  for (const build of new Set(required.map((run) => run.browserBuild))) {
    if (!outcomes.some((outcome) => outcome.run.browserBuild === build))
      problems.push(`missing supported build ${build}`);
  }
  const observed = new Map<string, SelectedQuestionRunOutcome[]>();
  for (const outcome of outcomes) {
    const key = runKey(outcome.run);
    if (!requiredKeys.has(key))
      problems.push(`unexpected outcome outside the required part ${key}`);
    const rows = observed.get(key) ?? [];
    rows.push(outcome);
    observed.set(key, rows);
  }
  for (const key of requiredKeys) {
    const matches = observed.get(key) ?? [];
    if (matches.length === 0) {
      problems.push(`missing required run ${key}`);
      continue;
    }
    if (matches.length !== 1) problems.push(`ambiguous outcomes for required run ${key}`);
    for (const outcome of matches) {
      if (outcome.status !== "completed")
        problems.push(
          `${outcome.status} required run ${key}: ${outcome.problem ?? "no completed outcome"}`
        );
      const counts = outcome.requestCounts;
      if (
        counts === undefined ||
        ![counts.physical, counts.logical, counts.questionMaps, counts.sourceMaps].every(
          (count) => Number.isSafeInteger(count) && count >= 0
        ) ||
        counts.physical < 1 ||
        counts.logical < 1 ||
        counts.sourceMaps > counts.questionMaps
      )
        problems.push(`missing or incomplete actual request counts for ${key}`);
      if (
        (outcome.run.case === "malformed" || outcome.run.case === "transport") &&
        outcome.controls?.errorDistinct !== true
      )
        problems.push(`missing actual error-path outcome for ${key}`);
      if (outcome.run.case === "silent-decode" && outcome.controls?.silentDecodeRejected !== true)
        problems.push(`missing silent-decode control outcome for ${key}`);
      const none =
        outcome.run.case === "missing" ||
        (outcome.run.case === "denied" &&
          outcome.run.reader === "bob" &&
          outcome.run.form !== "earlier-local-choice");
      if (
        none &&
        (outcome.controls?.completeTextRejected !== true ||
          outcome.controls.hiddenReferenceRejected !== true)
      )
        problems.push(`missing visible-text control outcome for ${key}`);
      const warmNone =
        outcome.run.form === "omitted-comment-map" &&
        (outcome.run.case === "missing" ||
          outcome.run.exception === "missing" ||
          outcome.run.reader === "bob");
      if (warmNone && outcome.controls?.staleMapCleared !== true)
        problems.push(`missing warmed stale-map clearing outcome for ${key}`);
      if (outcome.run.case === "restored" || outcome.run.form === "omitted-comment-map") {
        const missing = outcome.run.case === "missing" || outcome.run.exception === "missing";
        const before =
          !missing &&
          (outcome.run.reader === "alice" || outcome.run.form === "earlier-local-choice")
            ? "readable"
            : "no-document";
        if (
          outcome.restoration?.before !== before ||
          outcome.restoration.after !== "original-destination"
        )
          problems.push(`missing observed same-source restoration for ${key}`);
      }
    }
  }
  return problems;
}

export function selectedQuestionCoverageProblems(
  population: SelectedQuestionPopulation,
  outcomes: readonly SelectedQuestionRunOutcome[]
): string[] {
  return [
    ...selectedQuestionPopulationProblems(population),
    ...selectedQuestionOutcomeProblems(population.required, outcomes),
  ];
}

export function selectedQuestionPartitionProblems(
  required: readonly RequiredSelectedQuestionRun[],
  parts: readonly (readonly RequiredSelectedQuestionRun[])[]
): string[] {
  const problems: string[] = [];
  const requiredKeys = new Set(required.map(runKey));
  const counts = new Map<string, number>();
  for (const [index, part] of parts.entries()) {
    if (part.length > 1)
      problems.push(
        `required part ${index + 1} of ${parts.length} holds ${part.length} keys; cap is 1`
      );
    for (const run of part) {
      const key = runKey(run);
      if (!requiredKeys.has(key)) problems.push(`unexpected partition run ${key}`);
      counts.set(key, (counts.get(key) ?? 0) + 1);
    }
  }
  for (const key of requiredKeys) {
    const count = counts.get(key) ?? 0;
    if (count === 0) problems.push(`uncovered required run ${key}`);
    if (count > 1) problems.push(`doubled required run ${key}: assigned ${count} times`);
  }
  return problems;
}

export function selectedQuestionRunPart(): SelectedQuestionRunPart {
  const part = process.env.DISPATCH_E2E_SELECTED_QUESTION_PART;
  const parts = process.env.DISPATCH_E2E_SELECTED_QUESTION_PARTS;
  if (
    part === undefined ||
    parts === undefined ||
    !/^[1-9]\d*$/u.test(part) ||
    !/^[1-9]\d*$/u.test(parts) ||
    !Number.isSafeInteger(Number(part)) ||
    !Number.isSafeInteger(Number(parts)) ||
    Number(part) > Number(parts)
  )
    throw new Error(
      "DISPATCH_E2E_SELECTED_QUESTION_PART and DISPATCH_E2E_SELECTED_QUESTION_PARTS must be one-based integer strings with PART <= PARTS"
    );
  const selection = { part: Number(part), parts: Number(parts) };
  const input = process.env.DISPATCH_E2E_SELECTED_QUESTION_RUNS;
  if (input === undefined || input === "")
    throw new Error(
      "DISPATCH_E2E_SELECTED_QUESTION_RUNS must name the parent's independent supported runs"
    );
  partitionSelectedQuestionRuns(readPopulation(input), selection);
  return selection;
}

function partitionSelectedQuestionRuns(
  population: SelectedQuestionPopulation,
  selection: SelectedQuestionRunPart
): readonly RequiredSelectedQuestionRun[] {
  const invalid = selectedQuestionPartIdentityProblems(selection);
  if (invalid.length > 0) throw new Error(invalid.join("\n"));
  const ordered = population.required.map((run) => ({ key: runKey(run), run }));
  ordered.sort((left, right) => (left.key < right.key ? -1 : left.key > right.key ? 1 : 0));
  const parts: RequiredSelectedQuestionRun[][] = Array.from({ length: selection.parts }, () => []);
  for (const [index, { run }] of ordered.entries()) {
    const part = parts[index % selection.parts];
    if (part === undefined) throw new Error(`uncovered required run ${runKey(run)}`);
    part.push(run);
  }
  const problems = [
    ...selectedQuestionPopulationProblems(population),
    ...selectedQuestionPartitionProblems(population.required, parts),
  ];
  if (problems.length > 0) throw new Error(problems.join("\n"));
  const required = parts[selection.part - 1];
  if (required === undefined || required.length === 0)
    throw new Error(`required part ${selection.part} of ${selection.parts} holds no run`);
  return required;
}

function assertSelectedQuestionPartCoverage(
  population: SelectedQuestionPopulation,
  required: readonly RequiredSelectedQuestionRun[],
  outcomes: readonly SelectedQuestionRunOutcome[]
): void {
  const problems = [
    ...selectedQuestionPopulationProblems(population),
    ...selectedQuestionOutcomeProblems(required, outcomes),
  ];
  if (problems.length > 0) throw new Error(problems.join("\n"));
}

export function assertSelectedQuestionCoverage(
  population: SelectedQuestionPopulation,
  outcomes: readonly SelectedQuestionRunOutcome[]
): void {
  const problems = selectedQuestionCoverageProblems(population, outcomes);
  if (problems.length > 0) throw new Error(problems.join("\n"));
}

export function selectedQuestionCoverageControls(
  population: SelectedQuestionPopulation,
  outcomes: readonly SelectedQuestionRunOutcome[]
): void {
  selectedQuestionPartCoverageControls(population, population.required, outcomes);
  const removed = population.required.find(
    (run) =>
      run.direction === "rollback" &&
      run.tab === "retained" &&
      outcomes.some(
        (outcome) =>
          outcome.run.browserBuild === run.browserBuild && runKey(outcome.run) !== runKey(run)
      )
  );
  if (removed === undefined)
    throw new Error(
      "the independent population has no retained rollback run removable without losing its build"
    );
  const fewer = outcomes.filter((outcome) => runKey(outcome.run) !== runKey(removed));
  expect(new Set(fewer.map((outcome) => outcome.run.browserBuild))).toEqual(
    new Set(outcomes.map((outcome) => outcome.run.browserBuild))
  );
  expect(selectedQuestionCoverageProblems(population, fewer)).toContain(
    `missing required run ${runKey(removed)}`
  );
}

function selectedQuestionPartCoverageControls(
  population: SelectedQuestionPopulation,
  required: readonly RequiredSelectedQuestionRun[],
  outcomes: readonly SelectedQuestionRunOutcome[]
): void {
  assertSelectedQuestionPartCoverage(population, required, outcomes);
  for (const build of new Set(required.map((run) => run.browserBuild))) {
    expect(
      selectedQuestionOutcomeProblems(
        required,
        outcomes.filter((outcome) => outcome.run.browserBuild !== build)
      )
    ).toContain(`missing supported build ${build}`);
  }
  for (const outcome of outcomes) {
    expect(
      selectedQuestionOutcomeProblems(
        required,
        outcomes.filter((entry) => entry !== outcome)
      )
    ).toContain(`missing required run ${runKey(outcome.run)}`);
    const withoutCounts = outcomes.map((entry) =>
      entry === outcome ? { ...entry, requestCounts: undefined } : entry
    );
    expect(selectedQuestionOutcomeProblems(required, withoutCounts)).toContain(
      `missing or incomplete actual request counts for ${runKey(outcome.run)}`
    );
    const fault = ["malformed", "transport", "silent-decode"].includes(outcome.run.case);
    const companions =
      outcome.run.case === "missing" || outcome.run.case === "denied"
        ? (["malformed", "transport", "silent-decode"] as const).map((kind) => ({
            ...outcome.run,
            case: kind,
            exception: outcome.run.case as SelectedQuestionException,
          }))
        : fault
          ? [
              {
                ...outcome.run,
                case: outcome.run.exception as SelectedQuestionException,
                exception: undefined,
              },
            ]
          : [];
    for (const companion of companions) {
      const missing = runKey(companion);
      expect(
        selectedQuestionPopulationProblems({
          ...population,
          required: population.required.filter((run) => runKey(run) !== missing),
        })
      ).toContain(`missing required ${fault ? "exception" : "fault/control"} companion ${missing}`);
    }
    if (outcome.run.case === "restored" || outcome.run.form === "omitted-comment-map") {
      const without = outcomes.map((entry) =>
        entry === outcome ? { ...entry, restoration: undefined } : entry
      );
      expect(selectedQuestionOutcomeProblems(required, without)).toContain(
        `missing observed same-source restoration for ${runKey(outcome.run)}`
      );
    }
    if (
      outcome.run.case === "malformed" ||
      outcome.run.case === "transport" ||
      outcome.run.case === "silent-decode" ||
      outcome.run.case === "missing" ||
      (outcome.run.case === "denied" &&
        outcome.run.reader === "bob" &&
        outcome.run.form !== "earlier-local-choice")
    ) {
      const without = outcomes.map((entry) =>
        entry === outcome ? { ...entry, controls: undefined } : entry
      );
      expect(
        selectedQuestionOutcomeProblems(required, without).some((problem) =>
          problem.includes(runKey(outcome.run))
        ),
        "an executed row without its applicable control result cannot fill its required key"
      ).toBe(true);
    }
    if (outcome.run.form === "omitted-comment-map" && outcome.controls?.staleMapCleared === true) {
      const without = outcomes.map((entry) =>
        entry === outcome
          ? { ...entry, controls: { ...entry.controls, staleMapCleared: undefined } }
          : entry
      ) as SelectedQuestionRunOutcome[];
      expect(selectedQuestionOutcomeProblems(required, without)).toContain(
        `missing warmed stale-map clearing outcome for ${runKey(outcome.run)}`
      );
    }
  }
  assertSelectedQuestionPartCoverage(population, required, outcomes);
}

function sha256File(path: string): string {
  return `sha256:${createHash("sha256").update(readFileSync(path)).digest("hex")}`;
}

function rolloutIdentities(candidate: DispatchProcess) {
  const envoy = fileURLToPath(new URL("../../envoy/", import.meta.url));
  const serverA = resolve(envoy, process.env.DISPATCH_E2E_SERVER_BIN || "dispatch-e2e");
  const serverB = binaryB ?? serverA;
  const serverDigests = new Map<string, string>();
  for (const path of new Set([serverA, serverB])) serverDigests.set(path, sha256File(path));
  const browserBuilds = new Map<string, string>();
  for (const path of new Set(dispatchProcesses.map(webDistOf))) {
    const dist = readDist(path);
    const entryDigest = dist.files.get(dist.entry);
    if (entryDigest === undefined)
      throw new Error("the required browser entry has no immutable digest");
    browserBuilds.set(path, `index-sha256:${dist.indexSha256};entry-sha256:${entryDigest}`);
  }
  return dispatchProcesses.flatMap((page) =>
    dispatchProcesses.map((starting) => {
      const destination: DispatchProcess = starting === "a" ? "b" : "a";
      return {
        page,
        starting,
        browserBuild: browserBuilds.get(webDistOf(page)),
        startingServerDigest: serverDigests.get(starting === "a" ? serverA : serverB),
        destinationServerDigest: serverDigests.get(destination === "a" ? serverA : serverB),
        direction: destination === candidate ? "forward" : "rollback",
      };
    })
  );
}

function requestCounts(responses: SelectedQuestionResponses, traffic: ApiRequests) {
  const logical = responses.requested.flatMap((read) => {
    const url = new URL(read);
    return url.pathname.endsWith("/reference-reads")
      ? url.searchParams.getAll("read").map((member) => new URL(member, url))
      : [url];
  });
  const maps = logical.filter(
    (url) =>
      url.pathname === "/api/v1/references/questions" ||
      (url.pathname === "/api/v2/asks" && url.searchParams.has("source"))
  );
  return {
    logical: logical.length,
    physical: traffic.total(),
    questionMaps: maps.length,
    sourceMaps: maps.filter(
      (url) =>
        url.searchParams.get("kind") !== "artifact" &&
        !url.searchParams.get("source")?.startsWith("artifact:")
    ).length,
  };
}

async function assertAttribution(
  seam: SelectedQuestionRolloutSeam,
  responses: SelectedQuestionResponseWindow,
  before: readonly ProxiedRequest[],
  socketsBefore: readonly ProxiedSocket[],
  api: DispatchProcess
) {
  const old = new Set(before.map((request) => request.id));
  const requests = (await seam.proxiedRequests()).filter((request) => !old.has(request.id));
  const apiReads = requests.filter((request) => request.path.startsWith("/api/"));
  expect(
    apiReads.length,
    "the page actually read the selected source from its assigned server"
  ).toBeGreaterThan(0);
  expect(apiReads.filter((request) => request.upstream !== api)).toEqual([]);
  for (const read of responses.accepted) {
    const attribution: unknown = JSON.parse(read.attribution ?? "null");
    if (
      typeof attribution !== "object" ||
      attribution === null ||
      !("id" in attribution) ||
      !("process" in attribution)
    )
      throw new Error(`accepted source ${read.read} has no actual proxy attribution`);
    expect(attribution.process).toBe(api);
    expect(
      apiReads.filter(
        (request) =>
          request.id === attribution.id &&
          request.path === new URL(read.outer).pathname + new URL(read.outer).search
      )
    ).toHaveLength(1);
  }
  const earlierSockets = new Set(socketsBefore.map((socket) => socket.id));
  const sockets = await seam.socketsProxied();
  expect(
    sockets.filter((socket) => !earlierSockets.has(socket.id) && socket.upstream !== api)
  ).toEqual([]);
  for (const socket of socketsBefore.filter((entry) => entry.open)) {
    const kept = sockets.find((entry) => entry.id === socket.id);
    expect(kept?.upstream, "an established socket retains its original attribution").toBe(
      socket.upstream
    );
  }
  return { requests, sockets };
}

export async function proveSelectedQuestionRollout(
  browser: Browser,
  info: TestInfo,
  pageProcess: DispatchProcess,
  startingServer: DispatchProcess,
  selection: SelectedQuestionRunPart,
  seam: SelectedQuestionRolloutSeam
): Promise<void> {
  const input = process.env.DISPATCH_E2E_SELECTED_QUESTION_RUNS;
  if (input === undefined || input === "")
    throw new Error(
      "DISPATCH_E2E_SELECTED_QUESTION_RUNS must name the parent's independent supported runs"
    );
  const population = readPopulation(input);
  const part = partitionSelectedQuestionRuns(population, selection);
  const candidate = process.env.DISPATCH_E2E_SELECTED_QUESTION_CANDIDATE_PROCESS;
  if (candidate !== "a" && candidate !== "b")
    throw new Error(
      "DISPATCH_E2E_SELECTED_QUESTION_CANDIDATE_PROCESS must identify the candidate server from external evidence"
    );
  const destination: DispatchProcess = startingServer === "a" ? "b" : "a";
  const available = rolloutIdentities(candidate);
  const identity = available.find(
    (pair) => pair.page === pageProcess && pair.starting === startingServer
  );
  if (identity === undefined) throw new Error("the current browser/server pair has no identity");
  const matchesIdentity = (run: RequiredSelectedQuestionRun, pair: (typeof available)[number]) =>
    run.browserBuild === pair.browserBuild &&
    run.startingServerDigest === pair.startingServerDigest &&
    run.destinationServerDigest === pair.destinationServerDigest &&
    run.direction === pair.direction;
  const unavailable = part.filter((run) => !available.some((pair) => matchesIdentity(run, pair)));
  if (unavailable.length > 0)
    throw new Error(
      unavailable
        .map((run) => `required run has no available browser/server pair ${runKey(run)}`)
        .join("\n")
    );
  const required = part.filter((run) => matchesIdentity(run, identity));
  if (required.length === 0) {
    await info.attach(`selected-question-not-applicable-${pageProcess}-${startingServer}`, {
      body: JSON.stringify(
        {
          selection,
          identity,
          required: part,
          status: "not-applicable",
          outcomes: [],
        },
        null,
        2
      ),
      contentType: "application/json",
    });
    info.skip(
      true,
      `part ${selection.part} of ${selection.parts} belongs to another browser/server pair`
    );
    return;
  }
  const outcomes: SelectedQuestionRunOutcome[] = [];
  const failures: string[] = [];
  await releaseAfter(
    async () => {
      let world: ReferenceWorld | undefined;
      let surfaceIndex = 0;
      for (const reader of ["alice", "bob"] as const) {
        const runs = required.filter((run) => run.reader === reader);
        if (runs.length === 0) continue;
        let context: BrowserContext;
        try {
          context = await seam.splitContext(browser, pageProcess, startingServer, reader);
        } catch (error) {
          const problem = formatSelectedQuestionFailure(error);
          for (const run of runs) {
            failures.push(`${runKey(run)}: ${problem}`);
            outcomes.push({ problem, run, status: "failed" });
          }
          continue;
        }
        try {
          await releaseAfter(
            async () => {
              const page = await context.newPage();
              const load = await watchLoad(page);
              await seam.measuredLoad(page, pageProcess, startingServer, () =>
                page.goto("/settings")
              );
              await expect(
                page.getByRole("heading", { exact: true, name: "Settings" })
              ).toBeVisible();
              const document = await page.evaluateHandle(() => window.document);
              const entry = await page
                .locator('head > script[type="module"][src^="/assets/"]')
                .elementHandle();
              if (entry === null) throw new Error("the retained page has no entry script");
              await expect(
                page.locator('head > script[type="module"][src^="/assets/"]')
              ).toHaveAttribute("src", entryChunkOf(webDistOf(pageProcess)));
              await expectNothingLater(page, load, async () => {
                await expect(
                  page.getByRole("heading", { exact: true, name: "Settings" })
                ).toBeVisible();
              });
              const beforeSwitchEvidence: unknown[] = [];
              const project = `BEF${surfaceIndex++}`;
              await createProject({ key: project, name: "Before API switch" });
              const earlier = await seedSelectedQuestionSurface("comment-body", project);
              const beforeResponses = watchSelectedQuestionSurface(page, earlier);
              await releaseAfter(
                async () => {
                  const beforeRequests = await seam.proxiedRequests();
                  const beforeSockets = await seam.socketsProxied();
                  load.reset();
                  await navigateInApp(page, selectedQuestionSurfacePath(earlier));
                  const drawn = await selectedQuestionSurfaceBody(page, earlier);
                  await expectNothingLater(page, load, () =>
                    expectSelectedQuestionSurfaceText(drawn, earlier, true)
                  );
                  await beforeResponses.assert(earlier.document, "either");
                  const attributed = await assertAttribution(
                    seam,
                    beforeResponses,
                    beforeRequests,
                    beforeSockets,
                    startingServer
                  );
                  beforeSwitchEvidence.push({
                    attributed,
                    beforeCase: "readable",
                    fixture: earlier,
                    observations: beforeResponses.evidence(),
                  });
                },
                () =>
                  releaseAll([
                    () => beforeResponses.settled(),
                    async () => {
                      beforeSwitchEvidence.push({
                        fixture: earlier,
                        observations: beforeResponses.evidence(),
                      });
                      await info.attach(
                        `selected-question-before-switch-${pageProcess}-${reader}`,
                        {
                          body: JSON.stringify(beforeSwitchEvidence, null, 2),
                          contentType: "application/json",
                        }
                      );
                    },
                    async () => {
                      beforeResponses.stop();
                    },
                    () => beforeResponses.assert(earlier.document, "either"),
                  ])
              );
              const socketsAtSwitch = await seam.socketsProxied();
              await context.addCookies([{ name: apiPinCookie, url: baseUrl, value: destination }]);
              expect(
                (await context.cookies(baseUrl)).find((cookie) => cookie.name === pagePinCookie)
                  ?.value
              ).toBe(pageProcess);
              for (const run of runs) {
                const fresh =
                  run.tab === "fresh"
                    ? await seam.splitContext(browser, pageProcess, destination, reader)
                    : undefined;
                try {
                  const outcome = await releaseAfter(
                    async (): Promise<SelectedQuestionRunOutcome> => {
                      const reading = fresh === undefined ? page : await fresh.newPage();
                      const traffic = fresh === undefined ? load : await watchLoad(reading);
                      if (fresh !== undefined) {
                        await seam.measuredLoad(reading, pageProcess, destination, () =>
                          reading.goto("/settings")
                        );
                        await expect(
                          reading.getByRole("heading", { exact: true, name: "Settings" })
                        ).toBeVisible();
                      }
                      if (run.form === "omitted-comment-map") {
                        if (run.metadata !== "omitted" || run.tab !== "retained")
                          throw new Error(
                            "an omitted HTTP source must be retained from its actual starting response"
                          );
                        const project = `W${surfaceIndex++}`;
                        await createProject(
                          { key: project, name: "Warmed omitted source map" },
                          { login: "alice" }
                        );
                        let before: readonly ProxiedRequest[] = [];
                        let sockets: readonly ProxiedSocket[] = [];
                        const warmed = await proveSelectedQuestionWarmMap(
                          reading,
                          info,
                          project,
                          reader,
                          run.exception ?? (run.case === "missing" ? "missing" : "denied"),
                          run.case === "malformed" ||
                            run.case === "transport" ||
                            run.case === "silent-decode"
                            ? run.case
                            : undefined,
                          {
                            destination,
                            beforeLoad: async () => {
                              await expectNothingLater(reading, traffic, async () => {
                                expect(
                                  await document.evaluate((kept) => kept === window.document)
                                ).toBe(true);
                              });
                              await context.addCookies([
                                { name: apiPinCookie, url: baseUrl, value: startingServer },
                              ]);
                              before = await seam.proxiedRequests();
                              sockets = await seam.socketsProxied();
                            },
                            switchAPI: async (startingResponses) => {
                              const attribution = await assertAttribution(
                                seam,
                                startingResponses,
                                before,
                                sockets,
                                startingServer
                              );
                              await info.attach(
                                `selected-question-warm-starting-${reader}-${project}`,
                                {
                                  body: JSON.stringify(
                                    {
                                      attribution,
                                      identity,
                                      run,
                                      observations: startingResponses.evidence(),
                                    },
                                    null,
                                    2
                                  ),
                                  contentType: "application/json",
                                }
                              );
                              await context.addCookies([
                                { name: apiPinCookie, url: baseUrl, value: destination },
                              ]);
                              expect(
                                (await context.cookies(baseUrl)).find(
                                  (cookie) => cookie.name === pagePinCookie
                                )?.value
                              ).toBe(pageProcess);
                              before = await seam.proxiedRequests();
                              sockets = await seam.socketsProxied();
                            },
                          }
                        );
                        const attribution = await assertAttribution(
                          seam,
                          warmed.responses,
                          before,
                          sockets,
                          destination
                        );
                        for (const capture of warmed.captured) {
                          const header = capture.headers.find(
                            ({ name }) => name.toLowerCase() === "x-dispatch-e2e-response"
                          )?.value;
                          const actual = JSON.parse(header ?? "null") as {
                            id?: string;
                            process?: string;
                          } | null;
                          expect(actual?.process).toBe(destination);
                          expect(
                            attribution.requests.filter(
                              (request) =>
                                request.id === actual?.id &&
                                request.path ===
                                  new URL(capture.url).pathname + new URL(capture.url).search
                            )
                          ).toHaveLength(1);
                        }
                        expect(await document.evaluate((kept) => kept === window.document)).toBe(
                          true
                        );
                        expect(
                          await entry.evaluate(
                            (kept) =>
                              kept ===
                              window.document.querySelector(
                                'head > script[type="module"][src^="/assets/"]'
                              )
                          )
                        ).toBe(true);
                        await info.attach(
                          `selected-question-omitted-map-attribution-${project}-${reader}`,
                          {
                            body: JSON.stringify({ attribution, identity, run }, null, 2),
                            contentType: "application/json",
                          }
                        );
                        return {
                          controls: warmed.controls,
                          restoration: warmed.restoration,
                          requestCounts: warmed.requestCounts,
                          run,
                          status: "completed",
                        };
                      }
                      let reserved = false;
                      let missing = false;
                      let fixture: SelectedQuestionSurface | undefined;
                      let replies: SelectedQuestionLinks | undefined;
                      if (run.form === "comment-replies") {
                        if (world === undefined) {
                          world = await seedReferenceWorld();
                          replies = await seedSelectedQuestionLinks(world);
                        } else {
                          const host = await createIssue(
                            {
                              project: "CORE",
                              spec: questionBlock("q2", "spec"),
                              title: "Retained selected replies",
                            },
                            { login: "alice" }
                          );
                          replies = await seedSelectedQuestionLinks({ ...world, host });
                        }
                      } else {
                        const project = `SEL${surfaceIndex++}`;
                        await createProject({ key: project, name: `Selected question ${project}` });
                        fixture = await seedSelectedQuestionSurface(run.form, project);
                      }
                      const fault =
                        run.case === "malformed" ||
                        run.case === "transport" ||
                        run.case === "silent-decode"
                          ? run.case
                          : undefined;
                      const exception = fault === undefined ? run.case : run.exception;
                      return await releaseAfter(
                        async () => {
                          if (fixture !== undefined) {
                            if (exception === "missing") {
                              await setSelectedQuestionSurfaceMissing(fixture, true);
                              missing = true;
                            }
                            if (exception === "denied" || run.case === "restored") {
                              await setSelectedQuestionSurfaceReserved(fixture, true);
                              reserved = true;
                            }
                          } else if (replies !== undefined) {
                            const target = {
                              id: replies.document,
                              issue: replies.issue,
                              kind: "artifact" as const,
                            };
                            if (exception === "missing") {
                              await selectQuestionDocument(replies, MISSING_QUESTION_DOCUMENT);
                              missing = true;
                            }
                            if (exception === "denied" || run.case === "restored") {
                              await setSelectedQuestionReserved(target, true);
                              reserved = true;
                            }
                          }
                          traffic.reset();
                          const initialResponses =
                            fixture === undefined && replies !== undefined
                              ? watchSelectedQuestionLinks(reading, replies)
                              : fixture === undefined
                                ? undefined
                                : watchSelectedQuestionSurface(reading, fixture);
                          if (initialResponses === undefined)
                            throw new Error("the required run has no concrete source fixture");
                          const responses = initialResponses;
                          let activeResponses: SelectedQuestionResponseWindow = responses;
                          const assertResponses = (
                            document: string | null,
                            metadata: "named" | "omitted" | "either" = "either",
                            cachedDocument = false
                          ) => {
                            if (fixture !== undefined)
                              return assertSelectedQuestionSurface(
                                activeResponses,
                                fixture,
                                document,
                                metadata,
                                cachedDocument
                              );
                            if (replies !== undefined)
                              return assertSelectedQuestionLinks(
                                activeResponses,
                                replies,
                                document,
                                metadata,
                                cachedDocument
                              );
                            throw new Error("the required run has no concrete source fixture");
                          };
                          const deniedLink =
                            exception !== "missing" &&
                            ((exception !== "denied" && run.case !== "restored") ||
                              reader === "alice" ||
                              run.form === "earlier-local-choice");
                          const controls = {
                            errorDistinct: false,
                            silentDecodeRejected: false,
                            completeTextRejected: false,
                            hiddenReferenceRejected: false,
                          };
                          let linked = deniedLink;
                          return await releaseAfter(
                            async (): Promise<SelectedQuestionRunOutcome> => {
                              const before = await seam.proxiedRequests();
                              const sockets = await seam.socketsProxied();
                              if (run.case === "restored") {
                                if (fixture !== undefined) {
                                  await navigateInApp(
                                    reading,
                                    selectedQuestionSurfacePath(fixture)
                                  );
                                  const drawn = await selectedQuestionSurfaceBody(reading, fixture);
                                  await expectNothingLater(reading, traffic, () =>
                                    expectSelectedQuestionSurfaceText(drawn, fixture, deniedLink)
                                  );
                                } else if (replies !== undefined) {
                                  await navigateInApp(
                                    reading,
                                    `/issues/${replies.issue}/conversation`
                                  );
                                  const drawn = await selectedQuestionBodies(reading, replies);
                                  await expectNothingLater(reading, traffic, () =>
                                    expectSelectedQuestionText(drawn, replies, deniedLink)
                                  );
                                }
                                await info.attach(
                                  `selected-question-denied-before-restored-${run.form}-${reader}`,
                                  {
                                    body: JSON.stringify(
                                      {
                                        observations: responses.evidence(),
                                        requestCounts: requestCounts(responses, traffic),
                                        run,
                                      },
                                      null,
                                      2
                                    ),
                                    contentType: "application/json",
                                  }
                                );
                                await responses.settled();
                                const restoredFrom = markSelectedQuestionResponses(responses);
                                const beforeRestoration = selectedQuestionResponseWindow(
                                  responses,
                                  { accepted: 0, requested: 0, failed: 0, unreadable: 0 },
                                  restoredFrom
                                );
                                activeResponses = selectedQuestionResponseWindow(
                                  responses,
                                  restoredFrom
                                );
                                if (fixture !== undefined) {
                                  await assertSelectedQuestionSurface(
                                    beforeRestoration,
                                    fixture,
                                    deniedLink ? fixture.document : null,
                                    run.metadata
                                  );
                                  await setSelectedQuestionSurfaceReserved(fixture, false);
                                  reserved = false;
                                } else if (replies !== undefined) {
                                  await assertSelectedQuestionLinks(
                                    beforeRestoration,
                                    replies,
                                    deniedLink ? replies.document : null,
                                    run.metadata
                                  );
                                  await setSelectedQuestionReserved(
                                    {
                                      id: replies.document,
                                      issue: replies.issue,
                                      kind: "artifact",
                                    },
                                    false
                                  );
                                  reserved = false;
                                }
                                if (fixture !== undefined)
                                  await refreshSelectedQuestionSurface(fixture, destination);
                                else if (replies !== undefined) {
                                  await editComment(
                                    replies.root,
                                    { body: "Read the selected notes." },
                                    { login: "alice", process: destination }
                                  );
                                  await patchIssue(
                                    replies.issue,
                                    { title: "Restored selected replies" },
                                    { login: "alice", process: destination }
                                  );
                                }
                                await setHidden(reading, true);
                                await setHidden(reading, false);
                                linked = true;
                              }
                              let injected:
                                | Awaited<ReturnType<typeof installSelectedQuestionSurfaceFault>>
                                | Awaited<ReturnType<typeof installSelectedQuestionFault>>
                                | undefined;
                              await releaseAfter(
                                async () => {
                                  injected =
                                    fault === undefined
                                      ? undefined
                                      : fixture !== undefined
                                        ? await installSelectedQuestionSurfaceFault(
                                            reading,
                                            fixture,
                                            fault
                                          )
                                        : replies !== undefined
                                          ? await installSelectedQuestionFault(
                                              reading,
                                              replies,
                                              fault === "transport" ? "transport" : "malformed",
                                              fault === "silent-decode"
                                            )
                                          : undefined;
                                  if (fixture !== undefined) {
                                    await navigateInApp(
                                      reading,
                                      selectedQuestionSurfacePath(fixture)
                                    );
                                    if (fault === undefined) {
                                      const drawn = await selectedQuestionSurfaceBody(
                                        reading,
                                        fixture
                                      );
                                      await expectNothingLater(reading, traffic, () =>
                                        expectSelectedQuestionSurfaceText(drawn, fixture, linked)
                                      );
                                      await assertResponses(
                                        linked ? fixture.document : null,
                                        run.metadata,
                                        run.case === "restored" && deniedLink
                                      );
                                      if (!linked) {
                                        await dropSelectedQuestionTextControl(
                                          drawn.body,
                                          selectedQuestionSurfaceTextCheck(drawn, fixture, false)
                                        );
                                        controls.completeTextRejected = true;
                                      }
                                      if (!linked) {
                                        await hideSelectedQuestionReferenceControl(
                                          drawn.body,
                                          selectedQuestionSurfaceTextCheck(drawn, fixture, false)
                                        );
                                        controls.hiddenReferenceRejected = true;
                                      }
                                    } else if (fault === "silent-decode") {
                                      const drawn = await selectedQuestionSurfaceBody(
                                        reading,
                                        fixture
                                      );
                                      await expectNothingLater(reading, traffic, () =>
                                        expectSelectedQuestionSurfaceText(drawn, fixture, false)
                                      );
                                      const obs = await injected?.decodeObservation();
                                      expect(
                                        obs?.registered.length,
                                        "this surface fault installation registered its own decode control"
                                      ).toBeGreaterThan(0);
                                      expect(
                                        obs?.used,
                                        "this surface fault installation's exact decode control ran"
                                      ).toEqual(obs?.registered);
                                      expect(
                                        (
                                          await selectedQuestionSurfaceFaultProblems(
                                            reading,
                                            fixture
                                          )
                                        ).length,
                                        "silently decoding malformed data as named none fails the settled existing-error predicate"
                                      ).toBeGreaterThan(0);
                                      controls.silentDecodeRejected = true;
                                      await expect(assertResponses(null)).rejects.toThrow(
                                        "decode failure"
                                      );
                                    } else {
                                      await expectNothingLater(reading, traffic, () =>
                                        expectSelectedQuestionSurfaceFault(reading, fixture)
                                      );
                                      await expect(assertResponses(null)).rejects.toThrow(
                                        fault === "transport"
                                          ? "transport failure"
                                          : "decode failure"
                                      );
                                      controls.errorDistinct = true;
                                    }
                                  } else if (replies !== undefined) {
                                    await navigateInApp(
                                      reading,
                                      `/issues/${replies.issue}/conversation`
                                    );
                                    if (fault === undefined || fault === "silent-decode") {
                                      const drawn = await selectedQuestionBodies(reading, replies);
                                      await expectNothingLater(reading, traffic, () =>
                                        expectSelectedQuestionText(
                                          drawn,
                                          replies,
                                          fault === undefined ? linked : false
                                        )
                                      );
                                      if (fault === undefined)
                                        await assertResponses(
                                          linked ? replies.document : null,
                                          run.metadata,
                                          run.case === "restored" && deniedLink
                                        );
                                      if (fault === undefined && !linked) {
                                        const body = drawn[0]?.body;
                                        if (body === undefined)
                                          throw new Error("the exception source has no text node");
                                        await dropSelectedQuestionTextControl(
                                          body,
                                          selectedQuestionTextCheck(drawn, replies, false)
                                        );
                                        await hideSelectedQuestionReferenceControl(
                                          body,
                                          selectedQuestionTextCheck(drawn, replies, false)
                                        );
                                        controls.completeTextRejected = true;
                                        controls.hiddenReferenceRejected = true;
                                      }
                                      if (fault === "silent-decode") {
                                        const obs = await injected?.decodeObservation();
                                        expect(
                                          obs?.registered.length,
                                          "this reply fault installation registered its own decode control"
                                        ).toBeGreaterThan(0);
                                        expect(
                                          obs?.used,
                                          "this reply fault installation's exact decode control ran"
                                        ).toEqual(obs?.registered);
                                        expect(
                                          await selectedQuestionErrorAlertShown(
                                            reading,
                                            "comments"
                                          ),
                                          "silently decoding malformed data as named none fails the settled existing-error predicate"
                                        ).toBe(false);
                                        controls.silentDecodeRejected = true;
                                        await expect(assertResponses(null)).rejects.toThrow(
                                          "decode failure"
                                        );
                                      }
                                    } else {
                                      await expectNothingLater(reading, traffic, () =>
                                        expect(
                                          reading
                                            .getByRole("alert")
                                            .filter({ hasText: "Could not load the comments." })
                                        ).toBeVisible()
                                      );
                                      await expect(assertResponses(null)).rejects.toThrow(
                                        fault === "transport"
                                          ? "transport failure"
                                          : "decode failure"
                                      );
                                      controls.errorDistinct = true;
                                    }
                                  }
                                  if (injected !== undefined)
                                    expect(injected.captured.length).toBeGreaterThan(0);
                                },
                                () =>
                                  releaseAll([
                                    async () => {
                                      if (injected !== undefined) {
                                        await info.attach(
                                          `selected-question-post-switch-fault-${run.form}-${run.case}-${reader}`,
                                          {
                                            body: JSON.stringify(
                                              { capturedActualInputs: injected.captured, run },
                                              null,
                                              2
                                            ),
                                            contentType: "application/json",
                                          }
                                        );
                                      }
                                    },
                                    async () => {
                                      await injected?.stop();
                                    },
                                  ])
                              );
                              if (fault !== undefined) {
                                expect(
                                  await hasActiveDecodeControls(reading),
                                  "stopping a fault control leaves no active decode fallback or used flag on the retained document"
                                ).toBe(false);
                              }
                              const attribution = await assertAttribution(
                                seam,
                                responses,
                                before,
                                sockets,
                                destination
                              );
                              if (fresh === undefined) {
                                expect(
                                  await document.evaluate((kept) => kept === window.document),
                                  "the API switch retained the original document"
                                ).toBe(true);
                                expect(
                                  await entry.evaluate(
                                    (kept) =>
                                      kept ===
                                      window.document.querySelector(
                                        'head > script[type="module"][src^="/assets/"]'
                                      )
                                  ),
                                  "the retained tab kept its original entry script"
                                ).toBe(true);
                                await expect(
                                  reading.locator('head > script[type="module"][src^="/assets/"]')
                                ).toHaveAttribute("src", entryChunkOf(webDistOf(pageProcess)));
                                expect(
                                  attribution.requests.filter(
                                    (request) =>
                                      request.path === "/" || request.path === "/index.html"
                                  )
                                ).toEqual([]);
                              }
                              await info.attach(
                                `selected-question-${run.tab}-${run.direction}-${run.form}-${run.case}-${reader}`,
                                {
                                  body: JSON.stringify(
                                    {
                                      attribution,
                                      fixture: fixture ?? replies,
                                      observations: responses.evidence(),
                                      run,
                                      socketsAtSwitch,
                                    },
                                    null,
                                    2
                                  ),
                                  contentType: "application/json",
                                }
                              );
                              return {
                                controls,
                                requestCounts: requestCounts(responses, traffic),
                                restoration:
                                  run.case === "restored"
                                    ? {
                                        before: deniedLink ? "readable" : "no-document",
                                        after: "original-destination",
                                      }
                                    : undefined,
                                run,
                                status: "completed",
                              };
                            },
                            () =>
                              releaseAll([
                                () => responses.settled(),
                                () =>
                                  info.attach(
                                    `selected-question-response-inputs-${run.tab}-${run.direction}-${run.form}-${run.case}-${reader}`,
                                    {
                                      body: JSON.stringify(
                                        {
                                          fixture: fixture ?? replies,
                                          observations: responses.evidence(),
                                          run,
                                        },
                                        null,
                                        2
                                      ),
                                      contentType: "application/json",
                                    }
                                  ),
                                async () => {
                                  responses.stop();
                                },
                                async () => {
                                  if (fault !== undefined)
                                    await expect(assertResponses(null)).rejects.toThrow(
                                      fault === "transport" ? "transport failure" : "decode failure"
                                    );
                                  else
                                    await assertResponses(
                                      linked
                                        ? (fixture?.document ?? replies?.document ?? null)
                                        : null,
                                      run.metadata,
                                      run.case === "restored" && deniedLink
                                    );
                                },
                              ])
                          );
                        },
                        () =>
                          releaseAll([
                            async () => {
                              if (fixture !== undefined && reserved)
                                await setSelectedQuestionSurfaceReserved(fixture, false);
                            },
                            async () => {
                              if (fixture !== undefined && missing)
                                await setSelectedQuestionSurfaceMissing(fixture, false);
                            },
                            async () => {
                              if (replies !== undefined && reserved)
                                await setSelectedQuestionReserved(
                                  { id: replies.document, issue: replies.issue, kind: "artifact" },
                                  false
                                );
                            },
                            async () => {
                              if (replies !== undefined && missing)
                                await selectQuestionDocument(replies, replies.document);
                            },
                          ])
                      );
                    },
                    () =>
                      releaseAll([
                        async () => {
                          await context.addCookies([
                            { name: apiPinCookie, url: baseUrl, value: destination },
                          ]);
                        },
                        async () => {
                          await fresh?.close();
                        },
                      ])
                  );
                  outcomes.push(outcome);
                } catch (error) {
                  const problem = formatSelectedQuestionFailure(error);
                  failures.push(`${runKey(run)}: ${problem}`);
                  outcomes.push({ problem, run, status: "failed" });
                }
              }
            },
            async () => {
              await context.close();
            }
          );
        } catch (error) {
          const problem = formatSelectedQuestionFailure(error);
          failures.push(`${reader}: starting-server prerequisite or context release: ${problem}`);
          for (const run of runs.filter(
            (run) => !outcomes.some((outcome) => runKey(outcome.run) === runKey(run))
          )) {
            outcomes.push({ problem, run, status: "failed" });
          }
        }
      }
      if (failures.length === 0)
        selectedQuestionPartCoverageControls(population, required, outcomes);
      if (failures.length > 0) throw new Error(failures.join("\n"));
    },
    () =>
      info.attach(
        `selected-question-outcomes-${pageProcess}-part-${selection.part}-of-${selection.parts}`,
        {
          body: JSON.stringify(
            {
              independentPopulation: input,
              populationSha256: sha256File(input),
              identity,
              selection,
              required,
              outcomes,
            },
            null,
            2
          ),
          contentType: "application/json",
        }
      )
  );
}

if (process.argv[1] !== undefined && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const [populationFile, ...outcomeFiles] = process.argv.slice(2);
  if (populationFile === undefined || outcomeFiles.length === 0)
    throw new Error(
      "usage: selected-question-rollout.ts <independent-population.json> <observed-outcomes.json>..."
    );
  const population = readPopulation(populationFile);
  const outcomes = outcomeFiles.flatMap((path) => {
    const parsed: unknown = JSON.parse(readFileSync(path, "utf8"));
    if (
      typeof parsed !== "object" ||
      parsed === null ||
      !("outcomes" in parsed) ||
      !Array.isArray(parsed.outcomes)
    ) {
      throw new Error(`${path} holds no observed outcomes array`);
    }
    return parsed.outcomes.map((value: unknown, index: number): SelectedQuestionRunOutcome => {
      if (
        typeof value !== "object" ||
        value === null ||
        !("run" in value) ||
        !("status" in value) ||
        !["completed", "failed", "skipped", "incomplete"].includes(String(value.status))
      ) {
        throw new Error(`${path} outcome ${index} is incomplete`);
      }
      const run = readRequiredRun(value.run, `${path} outcome ${index}`);
      return { ...value, run } as SelectedQuestionRunOutcome;
    });
  });
  assertSelectedQuestionCoverage(population, outcomes);
  selectedQuestionCoverageControls(population, outcomes);
  console.log(
    `completed ${population.required.length} independently required question-link runs and both coverage controls`
  );
}
