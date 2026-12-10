/** What both witness specs drive from the same table. Producer qualification runs before the
 *  concurrent run, whose seed and contexts are fresh. Content runs assert preservation, never
 *  an expected loss but the delete an order makes on purpose of a word its placement names
 *  (`PlacementExpectation.deleted`), and then, where the case names a placement for the order,
 *  where its text stands on each surface the record holds (`placementOf`); a schema-impossible
 *  request instead asserts its distinct schema result. */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { type Browser, expect, type TestInfo } from "../test";
import type { OrderId, WitnessCase } from "./cases";
import { prepareSteps } from "./gestures";
import type { SurfaceRead } from "./judge";
import { placementOf } from "./placement";
import type { PageRead, WitnessRecord } from "./record";
import { runWitness } from "./run";
import { topologyOf } from "./run-plan";
import { markdownTree } from "./surfaces";

export const witnessMode = process.env.DISPATCH_E2E_WITNESS === "1";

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
async function recordedSurfaces(record: WitnessRecord, deadline: number): Promise<SurfaceRead[]> {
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
    ...Object.entries(record.reloaded.pages).flatMap(([writer, read]) =>
      read === undefined ? [] : [fromPage(`reloaded:${writer}`, read)]
    ),
    ...Object.entries(record.reloaded.readers).flatMap(([target, read]) =>
      read === undefined ? [] : [fromPage(`reader:${target}`, read)]
    ),
  ];
  return Promise.all(reads);
}

export async function witnessRow(
  fixtures: { readonly browser: Browser; readonly testInfo: TestInfo },
  witnessCase: WitnessCase,
  order: OrderId,
  processes: 1 | 2
): Promise<void> {
  const rowStartedAt = Date.now();
  const prepared = await prepareSteps(fixtures, witnessCase, topologyOf(witnessCase, processes));
  // The whole-table control can select an API producer instead of a page gesture. Record that
  // actual writer and its topology rather than pretending the API write came from page A.
  const actual = { ...witnessCase, steps: prepared.steps.map(({ step }) => step) };
  const record = await runWitness(
    { ...fixtures, rowStartedAt },
    { ...prepared, case: actual, order, topology: topologyOf(actual, processes) }
  );
  const { judgement } = record;
  expect(judgement, "the attached record has no judgement").not.toBeNull();
  const judged = JSON.stringify(judgement, null, 2);
  if (witnessCase.expected === "not producible") {
    expect(judgement?.verdict, judged).toBe("not producible");
    return;
  }
  const placement = witnessCase.placement?.[order];
  const deleted = placement?.deleted ?? [];
  if (deleted.length === 0) {
    expect(judgement?.verdict, judged).toBe("no loss");
  } else if (judgement?.verdict === "loss") {
    // The judge holds every surface to every word a step adds, so a word this order deletes on
    // purpose is lost on each surface it judged; nothing else may be.
    const lost = judgement.lost.map(({ kind, surface, what }) => `${surface}: ${kind} ${what}`);
    const wanted = judgement.surfaces.flatMap((surface) =>
      deleted.map((word) => `${surface}: word ${word}`)
    );
    expect(lost.sort(), judged).toEqual(wanted.sort());
  } else {
    expect(judgement?.verdict, judged).toBe("loss");
  }
  if (placement === undefined) return;
  const budget = fixtures.testInfo.timeout > 0 ? fixtures.testInfo.timeout : 600_000;
  const surfaces = await recordedSurfaces(record, rowStartedAt + budget);
  const misplaced = surfaces.flatMap(({ name, refused, tree }) =>
    tree === undefined
      ? [`${name}: no tree to read (${refused ?? "none recorded"})`]
      : placementOf(tree, placement).map(({ detail, kind }) => `${name}: ${kind}: ${detail}`)
  );
  expect(misplaced, `where ${witnessCase.id} ${order} leaves its text`).toEqual([]);
}
