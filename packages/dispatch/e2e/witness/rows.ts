/** Both specs use the same driver and row assertions. Producer qualification starts from fresh
 *  contexts. Each row records its release/topology classification before running, then checks
 *  the judgement and, for carried/deletion rows, placement on every recorded surface.
 *  Compatibility limits and merge-base controls use expectations.ts; rollback reads the stored
 *  shape again with only the previous release serving. */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { type Browser, expect, type TestInfo } from "../test";
import type { OrderId, WitnessCase } from "./cases";
import { carriedIdFailures, keptRetypeIdFailures } from "./control-ids";
import { crossBuildRun, mergeBaseMode, resultFailures, rowExpectation } from "./expectations";
import { prepareSteps } from "./gestures";
import type { SurfaceRead } from "./judge";
import { type PlacementExpectation, placementOf } from "./placement";
import type { PageRead, WitnessRecord } from "./record";
import { runWitness } from "./run";
import { type PreparedRun, rollbackTopologyOf, type TopologyName, topologyOf } from "./run-plan";
import { markdownTree } from "./surfaces";

export const witnessMode = process.env.DISPATCH_E2E_WITNESS === "1" || mergeBaseMode;

/** Producer trials, two live writers, ordered appends, settlement, the schema re-check, reloads
 *  and fresh readers all share this bound. The harness reserves its last 20 s to attach evidence.
 */
export const witnessTimeout = 180_000;

/** Each document surface `record` holds, named as the judge names it (`observe`, `run.ts`): the
 *  stored state, each process's live text and newest version, read as `markdownTree` reads
 *  Markdown, each writer's page reloaded and each process's fresh reader. The judge also reads
 *  each room's observer, whose tree the record does not keep (it keeps the observer's frames), and
 *  a writer's page is read only once reloaded, so neither a room nor a page before its reload is
 *  here. Each distinct Markdown is parsed once, within `deadline`. */
export async function recordedSurfaces(
  record: WitnessRecord,
  deadline: number
): Promise<SurfaceRead[]> {
  const parsed = new Map<string, Promise<DocumentJSON>>();
  const fromMarkdown = async (
    name: string,
    target: string,
    markdown: string | undefined
  ): Promise<SurfaceRead> => {
    const where = { name, process: target };
    if (markdown === undefined) return { ...where, refused: "the record holds no Markdown" };
    const within = Math.max(deadline - Date.now(), 1_000);
    const tree = parsed.get(markdown) ?? markdownTree(markdown, within);
    parsed.set(markdown, tree);
    return { ...where, tree: await tree };
  };
  const fromPage = (name: string, read: PageRead): SurfaceRead =>
    read.tree === null
      ? { name, process: read.process, refused: read.error ?? "the record holds no tree" }
      : { name, process: read.process, tree: read.tree };
  const final = record.stored.final;
  const reads: (SurfaceRead | Promise<SurfaceRead>)[] = [
    final === null
      ? { name: "stored", refused: "the record holds no final stored state" }
      : { name: "stored", tree: final.tree },
    ...Object.entries(record.markdown).flatMap(([target, read]) => [
      fromMarkdown(`live:${target}`, target, read?.live?.markdown),
      fromMarkdown(`version:${target}`, target, read?.newest?.markdown),
    ]),
    ...Object.entries(record.live?.pages ?? {}).flatMap(([writer, read]) =>
      read === undefined ? [] : [fromPage(`page:${writer}`, read)]
    ),
    ...Object.entries(record.reloaded.pages).flatMap(([writer, read]) =>
      read === undefined ? [] : [fromPage(`reloaded:${writer}`, read)]
    ),
    ...Object.entries(record.reloaded.readers).flatMap(([target, read]) =>
      read === undefined ? [] : [fromPage(`reader:${target}`, read)]
    ),
  ];
  return Promise.all(reads);
}

/** Each way a surface of `surfaces` misplaces what `placement` names (`placementOf`), as
 *  `<surface>: <kind>: <detail>`, and each surface with no tree to read. */
export function misplacedOn(
  surfaces: readonly SurfaceRead[],
  placement: PlacementExpectation
): string[] {
  return surfaces.flatMap(({ name, refused, tree }) =>
    tree === undefined
      ? [`${name}: no tree to read (${refused ?? "none recorded"})`]
      : placementOf(tree, placement).map(({ detail, kind }) => `${name}: ${kind}: ${detail}`)
  );
}

/** Runs `witnessCase` in `order` on `processes` processes in `variant`'s placement and holds its
 *  record to the row's class (`rowExpectation`) and placement; answers the record. `around` wraps
 *  the prepared steps before the run, as the report check's rows watch each writer page through
 *  its steps (`report-rows.ts`). */
export async function witnessRow(
  fixtures: { readonly browser: Browser; readonly testInfo: TestInfo },
  witnessCase: WitnessCase,
  order: OrderId,
  processes: 1 | 2,
  variant: TopologyName | "rollback" = "default",
  around: (prepared: PreparedRun) => PreparedRun = (prepared) => prepared
): Promise<WitnessRecord> {
  const rowStartedAt = Date.now();
  const name = variant === "rollback" ? rollbackTopologyOf(witnessCase) : variant;
  const prepared = await prepareSteps(
    fixtures,
    witnessCase,
    topologyOf(witnessCase, processes, name)
  );
  // The whole-table control can select an API producer instead of a page gesture. Record that
  // actual writer and its topology rather than pretending the API write came from page A.
  const actual = { ...witnessCase, steps: prepared.steps.map(({ step }) => step) };
  const topology = topologyOf(actual, processes, name);
  const expectation = rowExpectation({
    case: actual,
    crossBuild: crossBuildRun,
    mergeBase: mergeBaseMode,
    order,
    topology,
  });
  const record = await runWitness(
    { ...fixtures, rowStartedAt },
    {
      ...around(prepared),
      case: actual,
      expectation,
      order,
      rollback: variant === "rollback",
      topology,
    }
  );
  const failures = resultFailures(expectation, record.judgement);
  expect(failures, JSON.stringify(record.judgement)).toEqual([]);
  if (variant === "rollback") {
    const rollback = record.rollback;
    expect(rollback, "the record has no rollback observations").toBeDefined();
    expect(rollback?.findings).toEqual([]);
    // A previous-release API's move keeps main's document through the rollback, which the
    // placement below reads on b; the judge counts what that move misplaces as lost.
    if (expectation.class !== "placed as at main" && expectation.class !== "refused as at main") {
      expect(rollback?.judgement.verdict, JSON.stringify(rollback?.judgement)).toBe("no loss");
    }
    if (rollback !== undefined && rollback.judgement.verdict !== "not producible") {
      expect(rollback.judgement.duplicated).toEqual([]);
    }
  }
  if (!mergeBaseMode) expect(keptRetypeIdFailures(record)).toEqual([]);
  const placement = expectation.placement;
  if (placement === undefined) return record;
  const budget = fixtures.testInfo.timeout > 0 ? fixtures.testInfo.timeout : 600_000;
  const surfaces = await recordedSurfaces(record, rowStartedAt + budget);
  if (record.rollback !== undefined) {
    const rollback = record.rollback;
    const reads = await recordedSurfaces(
      {
        ...record,
        live: { pages: {} },
        markdown: { b: rollback.markdown },
        reloaded: { pages: rollback.pages, readers: { b: rollback.reader } },
        stored: { ...record.stored, final: rollback.stored },
      },
      rowStartedAt + budget
    );
    surfaces.push(...reads.map((read) => ({ ...read, name: `rollback:${read.name}` })));
  }
  expect(
    misplacedOn(surfaces, placement),
    `where ${witnessCase.id} ${order} leaves its text`
  ).toEqual([]);
  if (!mergeBaseMode && expectation.class === "preserved" && !("paragraph" in placement)) {
    const seed = record.stored.seed?.tree;
    const seedWords = new Set(record.fixture.words);
    const words = placement.words.map(({ word }) => word);
    const anchor = words.find((word) => seedWords.has(word));
    const carried = words.filter((word) => !seedWords.has(word));
    expect(seed, "the record holds no stored seed").toBeDefined();
    if (seed !== undefined && anchor !== undefined) {
      // Markdown carries no block ID, so only the surfaces read as trees are held to one.
      const trees = surfaces.filter(({ name }) => !/(^|:)(live|version):/u.test(name));
      for (const word of carried) {
        expect(carriedIdFailures(seed, trees, anchor, word), `where ${word} is carried`).toEqual(
          []
        );
      }
    }
  }
  return record;
}
