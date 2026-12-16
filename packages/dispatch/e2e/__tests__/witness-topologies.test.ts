import { expect, test } from "bun:test";
import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { Y } from "@legion/proof-editor/sync-wire";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import {
  type OrderId,
  ordersOf,
  type WitnessCase,
  witnessCases,
  witnessControls,
} from "../witness/cases";
import { DOCUMENT_CLOSE_CODES, summariseUpdate, type WireFrame } from "../witness/doc-wire";
import {
  mainResults,
  type RowExpectation,
  resultFailures,
  rowExpectation,
} from "../witness/expectations";
import { judge, netChange } from "../witness/judge";
import { measuredAtMergeBase } from "../witness/merge-base-results";
import { placementOf } from "../witness/placement";
import { emptyRecord, recordName } from "../witness/record";
import { recordHeading, witnessDocuments } from "../witness/report";
import { rollbackFindings } from "../witness/rollback";
import { rollbackTopologyOf, topologiesOf, topologyOf } from "../witness/run-plan";

function named(id: string): WitnessCase {
  const entry = witnessCases.find((candidate) => candidate.id === id);
  if (entry === undefined) throw new Error(`no case ${id}`);
  return entry;
}

function typed(tree: DocumentJSON): DocumentJSON {
  return {
    ...tree,
    ...(tree.text === undefined ? {} : { text: tree.text.replace("KTARGET", "KTARGETKEPT") }),
    ...(tree.content === undefined ? {} : { content: tree.content.map(typed) }),
  };
}

function misplaced(tree: DocumentJSON, wanted: RowExpectation) {
  if (wanted.placement === undefined) throw new Error("no placement to test");
  return placementOf(tree, wanted.placement);
}

/** Promote the actual table fixture, once or with the A prefix the witness child measured. */
function promoted(twice = false): DocumentJSON {
  const tree = fixture("witness-T-header-delete-type").pm_json;
  const [intro, table] = tree.content ?? [];
  const [header, body, last] = table?.content ?? [];
  if (!intro || !table || !header || !body || !last) throw new Error("incomplete table fixture");
  const row: DocumentJSON = {
    ...header,
    content: body.content?.map((cell, index) => ({
      ...(header.content?.[index] ?? cell),
      content: cell.content?.map((paragraph) => ({
        ...paragraph,
        content: [
          ...(twice
            ? [
                {
                  type: "text",
                  text: "A",
                  ...(index === 0 ? { marks: [{ type: "strong" }] } : {}),
                },
              ]
            : []),
          ...(paragraph.content ?? []),
        ],
      })),
    })),
  };
  return { ...tree, content: [intro, { ...table, content: [row, last] }] };
}

function judged(witnessCase: WitnessCase, tree: DocumentJSON) {
  return judge({
    ...netChange([
      ...(witnessCase.before ?? []),
      ...witnessCase.steps,
      ...(witnessCase.after ?? []),
    ]),
    fixture: witnessCase.fixture,
    surfaces: ["stored", "reloaded:A", "live:b"].map((name) => ({ name, tree })),
  });
}

function plan(
  id: string,
  order: OrderId,
  variant: Parameters<typeof topologyOf>[2],
  crossBuild = true
) {
  const witnessCase = named(id);
  return {
    case: witnessCase,
    crossBuild,
    mergeBase: false,
    order,
    topology: topologyOf(witnessCase, 2, variant),
  };
}

test("default and each variant place page assets, sockets and API writes on their intended processes", () => {
  const pageCase = named("K-tab");
  expect(topologyOf(pageCase, 1)).toMatchObject({
    name: "default",
    pages: { A: "a", B: "a" },
    writers: { A: "a", B: "a" },
  });
  expect(topologyOf(pageCase, 2)).toMatchObject({
    pages: { A: "a", B: "b" },
    writers: { A: "a", B: "b" },
  });
  expect(topologyOf(pageCase, 2, "replacer-b")).toMatchObject({
    pages: { A: "b", B: "a" },
    writers: { A: "b", B: "a" },
  });
  expect(topologyOf(pageCase, 2, "old-page-new-server")).toMatchObject({
    pages: { A: "b", B: "a" },
    writers: { A: "a", B: "b" },
  });
  expect(topologyOf(named("K-markdown-replace"), 2, "api-b")).toMatchObject({
    pages: { B: "a" },
    writers: { api: "b", B: "a" },
  });
  // The socket process, not the assets' process, decides which room must see each held update.
  for (const variant of topologiesOf(pageCase, 2)) {
    const topology = topologyOf(pageCase, 2, variant);
    expect(topology.writers.A).not.toBe(topology.writers.B);
  }
  expect(() => topologyOf(pageCase, 1, "replacer-b")).toThrow("needs two processes");
  expect(() => topologyOf(pageCase, 2, "api-b")).toThrow("makes no API write");
  expect(topologiesOf(named("K-markdown-replace"), 2)).toEqual(["default", "api-b"]);
  expect(rollbackTopologyOf(pageCase)).toBe("replacer-b");
  const rollback = rollbackTopologyOf(named("K-markdown-replace"));
  expect(rollback).toBe("api-retype-on-a");
  expect(topologyOf(named("K-markdown-replace"), 2, rollback)).toMatchObject({
    pages: { B: "a" },
    writers: { api: "a", B: "a" },
  });
});

test("a cross-build run adds every writer on a, and page A alone on the previous release beside a whole list's move", () => {
  const pageCase = named("K-tab");
  expect(topologiesOf(pageCase, 2)).not.toContain("all-on-a");
  expect(topologiesOf(pageCase, 2, true)).toEqual([
    "default",
    "replacer-b",
    "old-page-new-server",
    "all-on-a",
  ]);
  // both-local's two rooms need the pages on two processes.
  expect(topologiesOf(pageCase, 2, true, "both-local")).not.toContain("all-on-a");
  expect(topologyOf(pageCase, 2, "all-on-a")).toMatchObject({
    pages: { A: "a", B: "a" },
    writers: { A: "a", B: "a" },
  });
  // Every writer runs this release, so the typed word is carried as on one build.
  expect(rowExpectation(plan("K-tab", "a-first", "all-on-a")).class).toBe("preserved");
  expect(rowExpectation(plan("K-api-move", "api-while-held", "all-on-a")).class).toBe("preserved");
  const listMove = named("K-api-move-list");
  expect(topologiesOf(listMove, 2, true)).toEqual(["default", "api-b", "all-on-a", "a-on-b"]);
  // A case that names main's result for its edits still holds an old page A to its own result.
  const adjacent = rowExpectation(plan("K-api-move-list-adjacent", "api-while-held", "a-on-b"));
  expect(adjacent).toMatchObject({ class: "lost to a limit" });
  expect(adjacent.namedLosses).toContain("word KNEW");
  const apiWord = rowExpectation(plan("K-tab-api-word", "page-before-api", "a-on-b"));
  expect(apiWord).toMatchObject({
    class: "lost to a limit",
    namedLosses: ["word KAPI", "word KEPT"],
  });
  expect(rowExpectation(plan("K-api-move-list-adjacent", "api-while-held", "default")).class).toBe(
    "preserved"
  );
  expect(topologiesOf(named("K-api-move-list-delete-third"), 2, true)).not.toContain("a-on-b");
  expect(topologyOf(listMove, 2, "a-on-b")).toMatchObject({
    pages: { A: "b", B: "a" },
    writers: { A: "b", api: "a", B: "a" },
  });
  // Page A of the previous release loses its own KNEW; page B's KEPT and box are carried.
  const oldA = rowExpectation(plan("K-api-move-list", "api-while-held", "a-on-b"));
  expect(oldA).toMatchObject({ class: "lost to a limit", namedLosses: ["word KNEW"] });
  expect(oldA.placement).toEqual(listMove.whenOld?.A?.["api-while-held"]?.placement);
});

test("table line 1: this-release writers carry KEPT and a row refuses its loss", () => {
  const row = plan("K-tab", "a-first", "default", false);
  const wanted = rowExpectation(row);
  expect(wanted.class).toBe("preserved");
  const tree = typed(fixture("witness-K-nested").pm_json);
  expect(resultFailures(wanted, judged(row.case, tree))).toEqual([]);
  expect(misplaced(tree, wanted)).toEqual([]);
  const lost = judged(row.case, fixture("witness-K-nested").pm_json);
  expect(resultFailures(wanted, lost)).not.toEqual([]);
});

test("table line 2: the old replacing page on a new server keeps IDs and the new typist carries", () => {
  const row = plan("K-tab", "b-first", "old-page-new-server");
  const wanted = rowExpectation(row);
  expect(wanted.class).toBe("preserved");
  const tree = typed(fixture("witness-K-nested").pm_json);
  expect(resultFailures(wanted, judged(row.case, tree))).toEqual([]);
  expect(misplaced(tree, wanted)).toEqual([]);
  expect(misplaced(typed(fixture("witness-K-bullet").pm_json), wanted)).not.toEqual([]);
});

test("table line 3: an old page's move is carried, but R4's API retype loses exactly main's KEPT", () => {
  expect(rowExpectation(plan("K-tab", "a-first", "replacer-b")).class).toBe("preserved");
  const row = plan("K-markdown-replace", "api-while-held", "api-b");
  const wanted = rowExpectation(row);
  expect(wanted.class).toBe("lost as at main");
  const tree = fixture("witness-K-bullet").pm_json;
  expect(resultFailures(wanted, judged(row.case, tree))).toEqual([]);
  expect(resultFailures(wanted, judged(row.case, typed(tree)))).not.toEqual([]);
});

test("table line 4: the old typist loses recorded KEPT, not an arbitrary additional word", () => {
  const row = plan("K-tab", "a-first", "default");
  const wanted = rowExpectation(row);
  expect(wanted.class).toBe("lost as at main");
  const tree = fixture("witness-K-nested").pm_json;
  expect(resultFailures(wanted, judged(row.case, tree))).toEqual([]);
  expect(resultFailures(wanted, judged(row.case, { type: "doc", content: [] }))).not.toEqual([]);
  // A variant the witness child recorded nothing of is held to main's result measured at the
  // merge base: KEPT lost, and the item where main leaves it.
  const variant = plan("K-tab-strong", "a-first", "default");
  const measured = rowExpectation(variant);
  expect(measured).toMatchObject({ class: "lost to a limit", namedLosses: ["word KEPT"] });
  const old = fixture("witness-K-strong-run-nested").pm_json;
  expect(resultFailures(measured, judged(variant.case, old))).toEqual([]);
  expect(misplaced(old, measured)).toEqual([]);
  expect(resultFailures(measured, judged(variant.case, typed(old)))).not.toEqual([]);
  expect(misplaced(fixture("witness-K-strong-run").pm_json, measured)).not.toEqual([]);
});

test("table line 4: an old page's Undo of its own delete is no typed text, so the item it keeps, as main does, fails no row", () => {
  const row = plan("K-undo-delete-tab", "a-first", "default");
  const wanted = rowExpectation(row);
  expect(wanted).toMatchObject({ class: "lost to a limit", namedLosses: [] });
  const kept = fixture("witness-K-nested").pm_json;
  expect(resultFailures(wanted, judged(row.case, kept))).toEqual([]);
  expect(misplaced(kept, wanted)).toEqual([]);
});

test("a limit with neither a main record nor a measured result refuses to assert nothing", () => {
  const unmeasured = {
    ...plan("K-undo-delete-tab", "a-first", "default"),
    case: { ...named("K-undo-delete-tab"), id: "K-undo-delete-tab-unmeasured" },
  };
  expect(() => rowExpectation(unmeasured)).toThrow("the row would assert nothing");
});

test("d-api-typist: the API's word a Tab's element takes with it is asserted lost as at main, beside the carried word", () => {
  const drop = JSON.stringify(fixture("witness-K-drop").pm_json);
  const reading = (text: string): DocumentJSON =>
    JSON.parse(drop.replace('"KTARGET KDROP"', JSON.stringify(text)));
  for (const order of ["api-while-held", "page-before-api"] as const) {
    for (const variant of ["default", "api-b"] as const) {
      const row = plan("K-tab-api-word", order, variant);
      const wanted = rowExpectation(row);
      expect({ class: wanted.class, lost: wanted.namedLosses }).toEqual({
        class: "preserved",
        lost: ["word KAPI"],
      });
      expect(resultFailures(wanted, judged(row.case, reading("KTARGETKEPT KDROP")))).toEqual([]);
      expect(
        resultFailures(wanted, judged(row.case, reading("KTARGETKEPT KDROPKAPI")))
      ).not.toEqual([]);
      expect(resultFailures(wanted, judged(row.case, reading("KTARGET KDROP")))).not.toEqual([]);
    }
  }
});

/** `seed` as the API's move of list A leaves it, last in the document, with each text `texts`
 *  names changed and only the items `checked` names checked. */
function afterListMove(
  seed: string,
  texts: Readonly<Record<string, string>>,
  checked: readonly string[]
): DocumentJSON {
  const tree = fixture(seed).pm_json;
  const visit = (node: DocumentJSON): DocumentJSON => {
    const first = node.content?.[0]?.content?.[0]?.text ?? "";
    const attrs =
      node.type === "list_item" ? { ...node.attrs, checked: checked.includes(first) } : node.attrs;
    return {
      ...node,
      ...(attrs === undefined ? {} : { attrs }),
      ...(node.text === undefined ? {} : { text: texts[node.text] ?? node.text }),
      ...(node.content === undefined ? {} : { content: node.content.map(visit) }),
    };
  };
  const content = tree.content ?? [];
  const listA = content.filter(
    (node) => node.content?.[0]?.content?.[0]?.content?.[0]?.text === "AFIRST"
  );
  return visit({
    ...tree,
    content: [...content.filter((node) => !listA.includes(node)), ...listA],
  });
}

test("side by side lists: the page's word and box stay in the kept items as at main, and the item written again carries its word", () => {
  const seed = "witness-K-two-lists-adjacent";
  const atHead = afterListMove(seed, { ATHIRD: "ATHIRDKNEW", BFIRST: "BFIRSTKEPT" }, ["BSECOND"]);
  const inOwnItems = afterListMove(seed, { AFIRST: "AFIRSTKEPT", ATHIRD: "ATHIRDKNEW" }, [
    "ASECOND",
  ]);
  const unkept = afterListMove(seed, { ATHIRD: "ATHIRDKNEW" }, ["BSECOND"]);
  // Beside a page of the previous release too: the kept items need no carry.
  for (const order of ["api-while-held", "page-before-api"] as const) {
    for (const crossBuild of [false, true]) {
      const row = plan("K-api-move-list-adjacent", order, "default", crossBuild);
      const wanted = rowExpectation(row);
      expect(wanted.class).toBe("preserved");
      expect(resultFailures(wanted, judged(row.case, atHead))).toEqual([]);
      expect(misplaced(atHead, wanted)).toEqual([]);
      expect(resultFailures(wanted, judged(row.case, inOwnItems))).not.toEqual([]);
      expect(misplaced(inOwnItems, wanted)).not.toEqual([]);
      // List B is outside the target's list: only the whole document holds its word.
      expect(misplaced(unkept, wanted).map(({ kind }) => kind)).toEqual(["document shape"]);
    }
  }
});

test("merge base: each whole-list row asserts main's measured document and losses, which the head's fail", () => {
  const rows = [
    [
      "K-api-move-list",
      afterListMove("witness-K-two-lists", {}, []),
      afterListMove("witness-K-two-lists", { AFIRST: "AFIRSTKEPT", ATHIRD: "ATHIRDKNEW" }, [
        "ASECOND",
      ]),
    ],
    [
      "K-api-move-list-adjacent",
      afterListMove("witness-K-two-lists-adjacent", { BFIRST: "BFIRSTKEPT" }, ["BSECOND"]),
      afterListMove(
        "witness-K-two-lists-adjacent",
        { ATHIRD: "ATHIRDKNEW", BFIRST: "BFIRSTKEPT" },
        ["BSECOND"]
      ),
    ],
  ] as const;
  for (const [id, atMain, atHead] of rows) {
    for (const order of ["api-while-held", "page-before-api"] as const) {
      for (const [variant, crossBuild] of [
        ["default", false],
        ["default", true],
        ["api-b", true],
      ] as const) {
        const row = { ...plan(id, order, variant, crossBuild), mergeBase: true };
        const wanted = rowExpectation(row);
        expect(wanted.class, `${id} ${order} ${variant}`).toBe("lost as at main");
        expect(resultFailures(wanted, judged(row.case, atMain))).toEqual([]);
        expect(misplaced(atMain, wanted)).toEqual([]);
        expect(resultFailures(wanted, judged(row.case, atHead))).not.toEqual([]);
        expect(misplaced(atHead, wanted)).not.toEqual([]);
      }
    }
  }
});

test("D1 with two typists: the previous release's page loses its own edits, the other page's word is carried, and the case is preserved where no typist is old", () => {
  const seed = "witness-K-two-lists";
  const oldB = afterListMove(seed, { ATHIRD: "ATHIRDKNEW" }, []);
  const carried = afterListMove(seed, { AFIRST: "AFIRSTKEPT", ATHIRD: "ATHIRDKNEW" }, ["ASECOND"]);
  const atMain = afterListMove(seed, {}, []);
  for (const order of ["api-while-held", "page-before-api"] as const) {
    const row = plan("K-api-move-list", order, "default");
    const old = rowExpectation(row);
    expect({ class: old.class, lost: old.namedLosses }).toEqual({
      class: "lost to a limit",
      lost: ["box checked=true of the item holding ASECOND", "word KEPT"],
    });
    expect(resultFailures(old, judged(row.case, oldB))).toEqual([]);
    expect(misplaced(oldB, old)).toEqual([]);
    expect(resultFailures(old, judged(row.case, atMain))).not.toEqual([]);
    expect(misplaced(atMain, old)).not.toEqual([]);
    expect(resultFailures(old, judged(row.case, carried))).not.toEqual([]);
    for (const [variant, crossBuild] of [
      ["api-b", true],
      ["default", false],
    ] as const) {
      const current = plan("K-api-move-list", order, variant, crossBuild);
      const wanted = rowExpectation(current);
      expect(wanted.class, `${variant} ${crossBuild}`).toBe("preserved");
      expect(resultFailures(wanted, judged(current.case, carried))).toEqual([]);
      expect(misplaced(carried, wanted)).toEqual([]);
      expect(misplaced(oldB, wanted)).not.toEqual([]);
    }
  }
});

/** `tree` without the list item whose first paragraph reads `text`. */
function withoutItem(tree: DocumentJSON, text: string): DocumentJSON {
  return {
    ...tree,
    content: tree.content?.map((block) => ({
      ...block,
      ...(block.content === undefined
        ? {}
        : {
            content: block.content.filter((node) => node.content?.[0]?.content?.[0]?.text !== text),
          }),
    })),
  };
}

test("R7 in a whole-list move: the deleted ASECOND comes back as at main everywhere; the other deletes hold where page B runs this release", () => {
  const twoLists = afterListMove("witness-K-two-lists", {}, []);
  const drop = afterListMove("witness-K-two-lists-drop", {}, []);
  const rows = [
    ["second", twoLists, withoutItem(twoLists, "ASECOND")],
    ["third", twoLists, withoutItem(twoLists, "ATHIRD")],
    ["word", drop, afterListMove("witness-K-two-lists-drop", { "ASECOND ADROP": "ASECOND" }, [])],
  ] as const;
  for (const [name, atMain, held] of rows) {
    const id = `K-api-move-list-delete-${name}`;
    for (const order of ["api-while-held", "page-before-api"] as const) {
      for (const [variant, crossBuild, mergeBase, wantedClass] of [
        ["default", false, false, name === "second" ? "lost as at main" : "preserved"],
        ["api-b", true, false, name === "second" ? "lost as at main" : "preserved"],
        ["default", true, false, name === "second" ? "lost as at main" : "lost to a limit"],
        ["default", false, true, "lost as at main"],
      ] as const) {
        const row = { ...plan(id, order, variant, crossBuild), mergeBase };
        const wanted = rowExpectation(row);
        const where = `${id} ${order} ${variant} ${crossBuild} ${mergeBase}`;
        expect(wanted.class, where).toBe(wantedClass);
        const [passes, fails] = wantedClass === "preserved" ? [held, atMain] : [atMain, held];
        expect(resultFailures(wanted, judged(row.case, passes)), where).toEqual([]);
        expect(misplaced(passes, wanted), where).toEqual([]);
        expect(misplaced(fails, wanted), where).not.toEqual([]);
      }
    }
  }
});

test("a deleted task item takes its box with it: the judge reads R7's document as no loss, and the item back as a deleted word kept", () => {
  const moved = afterListMove("witness-K-two-lists", {}, []);
  const removed = (text: string) => withoutItem(moved, text);
  for (const [name, text] of [
    ["second", "ASECOND"],
    ["third", "ATHIRD"],
  ] as const) {
    const row = plan(`K-api-move-list-delete-${name}`, "api-while-held", "default", false);
    const kept = judged(row.case, removed(text));
    const back = judged(row.case, moved);
    expect({ extra: kept.extra, lost: kept.lost, verdict: kept.verdict }).toEqual({
      extra: [],
      lost: [],
      verdict: "no loss",
    });
    expect(back.lost).toEqual([]);
    expect(new Set(back.extra.map((extra) => `${extra.kind} ${extra.text}`))).toEqual(
      new Set([`deleted word ${text}`])
    );
  }
});

test("the API's move of a paragraph replaces nothing, so beside an old typist it holds main's document, not D1's loss", () => {
  const seed = JSON.stringify(fixture("witness-P-paragraphs").pm_json);
  const atMain: DocumentJSON = JSON.parse(
    seed.replace('"PTARGET"', '"__"').replace('"PLAST"', '"PTARGET"').replace('"__"', '"PLASTKEPT"')
  );
  for (const order of ["api-while-held", "page-before-api"] as const) {
    for (const variant of ["default", "api-b"] as const) {
      const row = plan("K-api-move-paragraph", order, variant);
      const wanted = rowExpectation(row);
      expect(wanted.class).toBe("preserved");
      expect(resultFailures(wanted, judged(row.case, atMain))).toEqual([]);
      expect(misplaced(atMain, wanted)).toEqual([]);
      expect(
        resultFailures(wanted, judged(row.case, fixture("witness-P-paragraphs").pm_json))
      ).not.toEqual([]);
    }
  }
});

test("R5's fourth limit: a previous-release API's move is held to main's document, and to main's refusal where main refuses it", () => {
  const row = plan("K-api-move", "api-while-held", "api-b");
  const wanted = rowExpectation(row);
  expect(wanted.class).toBe("placed as at main");
  // main's move rewrites item 2 as KLAST and the last item as KTARGET; the typing stays in item 2.
  const atMain = (tree: DocumentJSON): DocumentJSON => {
    const text = { KLAST: "KTARGET", KTARGET: "KLASTKEPT" }[tree.text ?? ""];
    return {
      ...tree,
      ...(text === undefined ? {} : { text }),
      ...(tree.content === undefined ? {} : { content: tree.content.map(atMain) }),
    };
  };
  const seed = fixture("witness-K-bullet").pm_json;
  expect(misplaced(atMain(seed), wanted)).toEqual([]);
  expect(misplaced(typed(seed), wanted)).not.toEqual([]);
  const deleteItem = named("K-api-move-delete-item");
  for (const variant of ["api-b", rollbackTopologyOf(deleteItem)] as const) {
    const refused = rowExpectation(plan(deleteItem.id, "page-before-api", variant));
    expect(refused.class, variant).toBe("refused as at main");
  }
  expect(rowExpectation(plan("K-api-move", "api-while-held", "api-b", false)).class).toBe(
    "preserved"
  );
});

test("table line 5: a new promoter dedupes matching runs beside the old page or the API", () => {
  const rows = [
    ["T-two-header-deletes", "a-first"],
    ["T-two-header-deletes-api", "api-while-held"],
  ] as const;
  for (const [id, order] of rows) {
    const row = plan(id, order, id.endsWith("-api") ? "api-b" : "default");
    const wanted = rowExpectation(row);
    expect(wanted.class).toBe("one copy");
    expect(resultFailures(wanted, judged(row.case, promoted()))).toEqual([]);
    expect(misplaced(promoted(), wanted)).toEqual([]);
    expect(misplaced(promoted(true), wanted)).not.toEqual([]);
  }
});

test("table line 6: only the API and an old page promote, so AA1 and AA2 stay", () => {
  const row = plan("T-two-header-deletes-api", "api-while-held", "default");
  const wanted = rowExpectation(row);
  expect(wanted.class).toBe("doubled header");
  expect(resultFailures(wanted, judged(row.case, promoted(true)))).toEqual([]);
  expect(misplaced(promoted(true), wanted)).toEqual([]);
  expect(misplaced(promoted(), wanted)).not.toEqual([]);
});

test("merge-base mode separates recorded loss, doubled headers, deliberate deletes, typed-word loss and recorded-only rows", () => {
  const classification = (id: string, order: OrderId) =>
    rowExpectation({ ...plan(id, order, "default"), mergeBase: true });
  expect(classification("K-tab", "a-first").class).toBe("lost as at main");
  expect(classification("T-two-header-deletes", "a-first").class).toBe("doubled header");
  const base = fixture("witness-K-bullet").pm_json;
  const replace = named("K-markdown-replace");
  const rewrite = named("K-markdown-replace-rewrite");
  const rewritten = fixture("witness-K-ordered-rewritten").pm_json;
  for (const order of ["api-while-held", "page-before-api"] as const) {
    const loss = classification(replace.id, order);
    expect(loss).toMatchObject({ class: "lost as at main", lost: ["KEPT"] });
    expect(resultFailures(loss, judged(replace, base))).toEqual([]);
    expect(resultFailures(loss, judged(replace, typed(base)))).not.toEqual([]);
    // The recorded loss also holds main's measured placement: item 2 reads KTARGET.
    expect(misplaced(base, loss)).toEqual([]);
    expect(misplaced(fixture("witness-K-ordered").pm_json, loss)).not.toEqual([]);
    const deletion = classification(rewrite.id, order);
    expect(deletion.class).toBe("deletion control");
    expect(resultFailures(deletion, judged(rewrite, rewritten))).toEqual([]);
    expect(misplaced(rewritten, deletion)).toEqual([]);
    expect(classification("K-markdown-replace-delete-item", order).class).toBe("deletion control");
  }
  const markers = named("K-markdown-markers");
  // A case and order the witness child recorded no loss of asserts main's result measured at the
  // merge base (`merge-base-results.ts`): the KEPT main lost, and where its text stands. The
  // marker-only producer's page-before-api row is one: its first read holds no typed word.
  for (const [id, order] of [
    [markers.id, "page-before-api"],
    ...["strong", "checked", "unchecked"].map(
      (variant) => [`${markers.id}-${variant}`, "page-before-api"] as const
    ),
    [markers.id, "api-while-held"],
    ["K-tab-strong", "a-first"],
  ] as const) {
    const measured = classification(id, order);
    expect(measured).toMatchObject({ class: "lost as at main", namedLosses: ["word KEPT"] });
    expect(measuredAtMergeBase.get(`${id} ${order}`)?.placement).toEqual(measured.placement);
  }
  const atMain = classification(markers.id, "api-while-held");
  expect(resultFailures(atMain, judged(markers, base))).toEqual([]);
  expect(resultFailures(atMain, judged(markers, typed(base)))).not.toEqual([]);
  expect(misplaced(base, atMain)).toEqual([]);
  expect(misplaced(typed(base), atMain)).not.toEqual([]);
  expect(mainResults.size).toBe(38);
  expect(mainResults.get("K-tab b-offline 2")).toBeUndefined();
});

test("at the merge base no row of a case the structural driver runs is only recorded: each asserts a result", () => {
  // The cases of scripts/e2e/structural-witness-job.sh's check_rows; the other classes are other
  // issues' to measure.
  const driven = /^(K-|T-(api-delete|menu-delete|two-header|repair-promote))/u;
  const recorded = witnessCases
    .filter((entry) => driven.test(entry.id))
    .flatMap((entry) =>
      ([1, 2] as const).flatMap((processes) =>
        ordersOf(entry, processes).flatMap((order) =>
          topologiesOf(entry, processes, processes === 2, order).flatMap((topology) => {
            const expected = rowExpectation({
              case: entry,
              crossBuild: processes === 2,
              mergeBase: true,
              order,
              topology: topologyOf(entry, processes, topology),
            });
            return expected.class === "recorded only"
              ? [`${entry.id} ${order} ${processes} ${topology}`]
              : [];
          })
        )
      )
    );
  expect(recorded).toEqual([]);
});

test("the marker-only producer's page-before-api rows carry KEPT on current pages and lose it under D1 and R4", () => {
  const markers = named("K-markdown-markers");
  const base = fixture("witness-K-bullet").pm_json;
  const current = rowExpectation(plan(markers.id, "page-before-api", "default", false));
  expect(current.class).toBe("preserved");
  expect(resultFailures(current, judged(markers, typed(base)))).toEqual([]);
  expect(resultFailures(current, judged(markers, base))).not.toEqual([]);
  expect(misplaced(typed(base), current)).toEqual([]);
  expect(misplaced(base, current)).not.toEqual([]);
  expect(topologiesOf(markers, 2)).toEqual(["default", "api-b"]);
  const limits = [
    ["default", "decision D1"],
    ["api-b", "R4's limit"],
  ] as const;
  for (const [variant, why] of limits) {
    const limit = rowExpectation(plan(markers.id, "page-before-api", variant));
    expect(limit).toMatchObject({ class: "lost to a limit", namedLosses: ["word KEPT"] });
    expect(limit.why).toStartWith(why);
    expect(resultFailures(limit, judged(markers, base))).toEqual([]);
    expect(misplaced(base, limit)).toEqual([]);
    expect(resultFailures(limit, judged(markers, typed(base)))).not.toEqual([]);
  }
});

test("the fixture producer has the same classification in both orders", () => {
  const replace = named("K-markdown-replace");
  for (const variant of topologiesOf(replace, 2)) {
    for (const crossBuild of [false, true]) {
      for (const mergeBase of [false, true]) {
        const [held, before] = (["api-while-held", "page-before-api"] as const).map((order) => {
          const { why: _why, ...expectation } = rowExpectation({
            ...plan(replace.id, order, variant, crossBuild),
            mergeBase,
          });
          return { crossBuild, mergeBase, variant, ...expectation };
        });
        expect(before).toEqual(held);
      }
    }
  }
});

test("variant reports and record files do not collide, and default names stay unchanged", () => {
  const witnessCase = named("K-tab");
  const records = topologiesOf(witnessCase, 2).map((name) => {
    const record = emptyRecord(witnessCase, "a-first", "", "");
    record.topology = { ...record.topology, ...topologyOf(witnessCase, 2, name) };
    return record;
  });
  const first = records[0];
  if (first === undefined) throw new Error("no default record");
  expect(recordName(first)).toBe("witness-K-tab-a-first.json");
  expect(new Set(records.map(recordName)).size).toBe(records.length);
  expect(new Set(records.map(recordHeading)).size).toBe(records.length);
  const docs = witnessDocuments(records, { command: "", job: "", linkBase: "", wholeRecords: "" });
  expect(docs.map(({ name }) => name)).toContain(
    "witness-list-kind-and-tab-two-processes-replacer-b.md"
  );
  expect(docs[0]?.text).toContain("two processes @old-page-new-server");
});

function frame(update: Uint8Array): WireFrame {
  return {
    at: 1,
    bytes: "",
    connection: "B#2",
    direction: "out",
    page: "B",
    phase: "reload",
    frame: { kind: "sync", document: "document", step: "update", payload: summariseUpdate(update) },
  };
}

function rollbackDoc() {
  const doc = new Y.Doc();
  doc.getText("text").insert(0, "KEPT");
  const state = Buffer.from(Y.encodeStateAsUpdate(doc)).toString("base64");
  return { doc, evidence: { before: state, after: state, frames: [], closes: [] } };
}

test("rollback observation 1: a schema close fails even when the stored state is unchanged", () => {
  const { doc, evidence } = rollbackDoc();
  try {
    expect(rollbackFindings(evidence)).toEqual([]);
    const code = Number(Object.keys(DOCUMENT_CLOSE_CODES)[0]);
    expect(
      rollbackFindings({
        ...evidence,
        closes: [{ at: 1, by: "server", code, connection: "B#2", page: "B", unsent: 0 }],
      })
    ).toHaveLength(1);
  } finally {
    doc.destroy();
  }
});

test("rollback observation 2: a deletion-only page update fails despite an unchanged state vector", () => {
  const { doc, evidence } = rollbackDoc();
  try {
    const vector = Y.encodeStateVector(doc);
    doc.getText("text").delete(0, 1);
    const update = Y.encodeStateAsUpdate(doc, vector);
    const after = Buffer.from(Y.encodeStateAsUpdate(doc)).toString("base64");
    expect(rollbackFindings({ ...evidence, after, frames: [frame(update)] })).toEqual([
      "B: outgoing update at 1 has non-empty deletes",
    ]);
  } finally {
    doc.destroy();
  }
});

test("rollback observation 3: a stored state-vector advance fails even without a delete frame", () => {
  const { doc, evidence } = rollbackDoc();
  try {
    doc.getText("text").insert(4, "!");
    const after = Buffer.from(Y.encodeStateAsUpdate(doc)).toString("base64");
    expect(rollbackFindings({ ...evidence, after })).toEqual([
      "the stored state vector changed across the rollback reload",
    ]);
  } finally {
    doc.destroy();
  }
});

test("the witness inventory runs every structural order in its applicable topologies", () => {
  const one = witnessCases.reduce((sum, entry) => sum + ordersOf(entry, 1).length, 0);
  const two = witnessCases.reduce((sum, entry) => sum + ordersOf(entry, 2).length, 0);
  const variants = witnessCases.reduce(
    (sum, entry) => sum + ordersOf(entry, 2).length * (topologiesOf(entry, 2).length - 1),
    0
  );
  const rollback = witnessCases
    .filter((entry) => entry.placement !== undefined)
    .reduce((sum, entry) => sum + ordersOf(entry, 2).length, 0);
  expect({ controls: witnessControls.length, one, two, variants, rollback }).toEqual({
    controls: 299,
    one: 257,
    two: 344,
    variants: 262,
    rollback: 154,
  });
});

test("a measured result with duplicates holds every surface to exactly those duplicates", () => {
  // Main's rewrite in place puts KEPT inside KLAST, so the judge reads K and LAST as fragments.
  const strong = named("K-api-move-strong");
  const wanted = rowExpectation({
    ...plan(strong.id, "api-while-held", "default"),
    mergeBase: true,
  });
  expect(wanted.duplicated).toEqual([
    "fragment K within KKEPTLAST",
    "fragment LAST within KKEPTLAST",
  ]);
  const seed = fixture("witness-K-strong-run").pm_json;
  const moved = (klast: string): DocumentJSON => {
    const [intro, list] = seed.content ?? [];
    const [first, target, last] = list?.content ?? [];
    const paragraph = last?.content?.[0];
    if (intro === undefined || list === undefined || first === undefined || target === undefined) {
      throw new Error("the strong-run seed changed");
    }
    if (last === undefined || paragraph === undefined) throw new Error("the seed has no KLAST");
    const renamed = {
      ...last,
      content: [{ ...paragraph, content: [{ type: "text", text: klast }] }],
    };
    return { ...seed, content: [intro, { ...list, content: [first, renamed, target] }] };
  };
  expect(resultFailures(wanted, judged(strong, moved("KKEPTLAST")))).toEqual([]);
  expect(resultFailures(wanted, judged(strong, moved("KLASTKEPT")))).not.toEqual([]);
  // The row also holds KKEPTLAST's characters to no mark.
  expect(misplaced(moved("KKEPTLAST"), wanted)).toEqual([]);
  const strongKept = JSON.parse(
    JSON.stringify(moved("KKEPTLAST")).replace(
      '{"type":"text","text":"KKEPTLAST"}',
      '{"type":"text","text":"KKEPTLAST","marks":[{"type":"strong"}]}'
    )
  ) as DocumentJSON;
  expect(misplaced(strongKept, wanted).map(({ kind }) => kind)).toContain("mark");
});
