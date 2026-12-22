import { expect, test } from "bun:test";
import {
  DOCUMENT_ANSWER_START_MESSAGE,
  DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX,
} from "@legion/contracts/dispatch-api-limits";
import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { fixture } from "../../web/src/__tests__/pmdoc-fixtures";
import {
  noMarkerLimitWhy,
  type OrderId,
  ordersOf,
  type WitnessCase,
  witnessCases,
  witnessControls,
} from "../witness/cases";
import {
  answerStartFault,
  answerTakingFault,
  mainResults,
  noMarkerLimitDecision,
  noMarkerLimited,
  resultFailures,
  rowExpectation,
} from "../witness/expectations";
import { judge, netChange } from "../witness/judge";
import { measuredAtMergeBase } from "../witness/merge-base-results";
import { pageOrigin } from "../witness/page-origin";
import { placementOf } from "../witness/placement";
import { emptyRecord, recordName } from "../witness/record";
import { recordHeading, witnessDocuments } from "../witness/report";
import type { RowExpectation } from "../witness/row-expectation";
import { pageProcessOf, rollsBack, topologiesOf, topologyOf } from "../witness/run-plan";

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

function plan(id: string, order: OrderId, variant: Parameters<typeof topologyOf>[2]) {
  const witnessCase = named(id);
  return {
    case: witnessCase,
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
  // A rollback row runs every writer and the API on a, before the previous release reads it.
  for (const witnessCase of [pageCase, named("K-markdown-replace")]) {
    const topology = topologyOf(witnessCase, 2, "all-on-a");
    expect(Object.values(topology.writers).every((process) => process === "a")).toBe(true);
    expect(Object.values(topology.pages).every((process) => process === "a")).toBe(true);
  }
});

test("a cross-build run puts a page's socket or the API on b only where it meets b's server, every page's assets on a, and holds the row to its this-release result", () => {
  const tab = named("K-tab");
  expect(topologiesOf(tab, 2, true)).toEqual(["typist-on-b", "replacer-on-b"]);
  expect(topologyOf(tab, 2, "replacer-on-b")).toMatchObject({
    pages: { A: "a", B: "a" },
    writers: { A: "b", B: "a" },
  });
  expect(topologyOf(named("T-two-header-deletes"), 2, "replacer-on-b")).toMatchObject({
    pages: { A: "a", B: "a" },
    writers: { A: "b", B: "a" },
  });
  // The API goes to b except for the writes whose result there the spec reads from that
  // release's code: a list-type replace and a move.
  expect(topologiesOf(named("T-api-delete-row"), 2, true)).toContain("api-b");
  expect(topologiesOf(named("K-api-move-list"), 2, true)).toEqual(["typist-on-b"]);
  expect(topologiesOf(named("K-markdown-replace"), 2, true)).toEqual(["typist-on-b"]);
  expect(topologiesOf(named("K-api-move"), 2, true)).toEqual(["typist-on-b"]);
  expect(rowExpectation(plan("T-api-delete-row", "api-while-held", "api-b")).class).toBe(
    "preserved"
  );
  expect(topologyOf(tab, 2, "typist-on-b")).toMatchObject({
    pages: { A: "a", B: "a" },
    writers: { A: "a", B: "b" },
  });
  // Both promoters are pages: the second's socket goes to b.
  expect(topologyOf(named("T-two-header-deletes"), 2, "typist-on-b")).toMatchObject({
    pages: { A: "a", B: "a" },
    writers: { A: "a", B: "b" },
  });
  expect(topologyOf(named("K-api-move-list"), 2, "typist-on-b")).toMatchObject({
    pages: { A: "a", B: "a" },
    writers: { A: "b", api: "a", B: "b" },
  });
  // With the API as one promoter, the promoting page is the typist: its socket goes to b.
  expect(topologyOf(named("T-two-header-deletes-api"), 2, "typist-on-b")).toMatchObject({
    pages: { B: "a" },
    writers: { api: "a", B: "b" },
  });
  expect(rowExpectation(plan("K-tab", "a-first", "typist-on-b")).class).toBe("preserved");
  expect(rowExpectation(plan("K-tab", "a-first", "replacer-on-b")).class).toBe("preserved");
  const alone = { ...tab, after: [], before: [], steps: tab.steps.filter((s) => s.writer === "A") };
  expect(topologiesOf(alone, 2, true)).toEqual(["replacer-on-b"]);
  expect(() => topologyOf(alone, 2, "typist-on-b")).toThrow("types beside its edit");
  expect(topologiesOf(tab, 1, true)).toEqual([]);
});

test("a cross-build run loads every page from a: each writer of each placement it runs, and a reader whose socket is on b, while a page from b is refused", () => {
  for (const entry of witnessCases) {
    const names = [
      ...topologiesOf(entry, 2, true),
      ...(ordersOf(entry, 2).some((order) => rollsBack(entry, order))
        ? (["all-on-a"] as const)
        : []),
    ];
    for (const name of names) {
      const topology = topologyOf(entry, 2, name);
      for (const writer of ["A", "B"] as const) {
        const process = topology.writers[writer];
        if (process === undefined) continue;
        expect(
          pageOrigin(process, pageProcessOf(topology, writer), true),
          `${entry.id} ${name}`
        ).toBe("a");
      }
    }
  }
  expect(pageOrigin("b", "a", true)).toBe("a");
  expect(() => pageOrigin("b", undefined, true)).toThrow("previous release's dashboard");
  expect(pageOrigin("b", undefined, false)).toBe("b");
});

test("table line 1: this-release writers carry KEPT and a row refuses its loss", () => {
  const row = plan("K-tab", "a-first", "default");
  const wanted = rowExpectation(row);
  expect(wanted.class).toBe("preserved");
  const tree = typed(fixture("witness-K-nested").pm_json);
  expect(resultFailures(wanted, judged(row.case, tree))).toEqual([]);
  expect(misplaced(tree, wanted)).toEqual([]);
  const lost = judged(row.case, fixture("witness-K-nested").pm_json);
  expect(resultFailures(wanted, lost)).not.toEqual([]);
});

test("table line 2: a replacing page whose assets come from b and whose socket goes to a keeps IDs, and the typist carries", () => {
  const row = plan("K-tab", "b-first", "old-page-new-server");
  const wanted = rowExpectation(row);
  expect(wanted.class).toBe("preserved");
  const tree = typed(fixture("witness-K-nested").pm_json);
  expect(resultFailures(wanted, judged(row.case, tree))).toEqual([]);
  expect(misplaced(tree, wanted)).toEqual([]);
  expect(misplaced(typed(fixture("witness-K-bullet").pm_json), wanted)).not.toEqual([]);
});

test("table line 3: a replacing page on b and the API's retype on b, both of this release, carry KEPT", () => {
  expect(rowExpectation(plan("K-tab", "a-first", "replacer-b")).class).toBe("preserved");
  const row = plan("K-markdown-replace", "api-while-held", "api-b");
  const wanted = rowExpectation(row);
  expect(wanted.class).toBe("preserved");
  const tree = fixture("witness-K-ordered").pm_json;
  expect(resultFailures(wanted, judged(row.case, typed(tree)))).toEqual([]);
  expect(resultFailures(wanted, judged(row.case, tree))).not.toEqual([]);
});

test("a merge-base limit with neither a main record nor a measured result refuses to assert nothing", () => {
  const markers = named("K-markdown-markers");
  const unmeasured = {
    ...plan(markers.id, "page-before-api", "default"),
    case: {
      ...markers,
      id: "K-markdown-markers-unmeasured",
      steps: markers.steps.map((step) => ({ ...step, adds: [] })),
    },
    mergeBase: true,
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
  for (const order of ["api-while-held", "page-before-api"] as const) {
    const row = plan("K-api-move-list-adjacent", order, "default");
    const wanted = rowExpectation(row);
    expect(wanted.class).toBe("preserved");
    expect(resultFailures(wanted, judged(row.case, atHead))).toEqual([]);
    expect(misplaced(atHead, wanted)).toEqual([]);
    expect(resultFailures(wanted, judged(row.case, inOwnItems))).not.toEqual([]);
    expect(misplaced(inOwnItems, wanted)).not.toEqual([]);
    // List B is outside the target's list: only the whole document holds its word.
    expect(misplaced(unkept, wanted).map(({ kind }) => kind)).toEqual(["document shape"]);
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
      for (const variant of ["default", "api-b"] as const) {
        const row = { ...plan(id, order, variant), mergeBase: true };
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

test("two typists beside a whole list's move: page B's word and box and page A's word are carried in their own items", () => {
  const seed = "witness-K-two-lists";
  const lostB = afterListMove(seed, { ATHIRD: "ATHIRDKNEW" }, []);
  const carried = afterListMove(seed, { AFIRST: "AFIRSTKEPT", ATHIRD: "ATHIRDKNEW" }, ["ASECOND"]);
  for (const order of ["api-while-held", "page-before-api"] as const) {
    for (const variant of ["default", "api-b"] as const) {
      const row = plan("K-api-move-list", order, variant);
      const wanted = rowExpectation(row);
      expect(wanted.class, variant).toBe("preserved");
      expect(resultFailures(wanted, judged(row.case, carried))).toEqual([]);
      expect(misplaced(carried, wanted)).toEqual([]);
      expect(misplaced(lostB, wanted)).not.toEqual([]);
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

test("R7 in a whole-list move: the deleted ASECOND comes back as at main everywhere; the other deletes hold", () => {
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
      for (const [variant, mergeBase, wantedClass] of [
        ["default", false, name === "second" ? "lost as at main" : "preserved"],
        ["api-b", false, name === "second" ? "lost as at main" : "preserved"],
        ["default", true, "lost as at main"],
      ] as const) {
        const row = { ...plan(id, order, variant), mergeBase };
        const wanted = rowExpectation(row);
        const where = `${id} ${order} ${variant} ${mergeBase}`;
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
    const row = plan(`K-api-move-list-delete-${name}`, "api-while-held", "default");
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

/** `tree` with the paragraph reading `text` taken out of the list item that holds it, and that
 *  item's box gone where `box` is false. */
function itemWithout(tree: DocumentJSON, text: string, box = true): DocumentJSON {
  const reads = (node: DocumentJSON) =>
    node.type === "paragraph" && node.content?.[0]?.text === text;
  const visit = (node: DocumentJSON): DocumentJSON => {
    if (node.content === undefined) return node;
    if (node.type === "list_item" && node.content.some(reads)) {
      return {
        ...node,
        ...(box ? {} : { attrs: { ...node.attrs, checked: null } }),
        content: node.content.filter((child) => !reads(child)),
      };
    }
    return { ...node, content: node.content.map(visit) };
  };
  return visit(tree);
}

const orderedListAtMain =
  "as at main under R6: page A's edit is a paragraph delete, no edit of R1, R3 or R4; " +
  "LINUX-3418 makes the deleted paragraph stay deleted";
const ruleOnlyAtMain =
  "as at main under R6: page A's edit is a paragraph delete, no edit of R1, R3 or R4; " +
  "the item is left without its leading paragraph, out of scope (the repair child); " +
  "LINUX-3418 makes the deleted paragraph stay deleted";

/** Each list-item case whose deleted paragraph `main` brings back, the paragraph `main` deletes,
 *  and why every row asserts `main`'s result. */
const itemsAsAtMain = (["plain", "checked", "unchecked"] as const).flatMap((kind) => [
  { deletedAtMain: "ALPHA", id: `L-${kind}-ordered-list-only`, kind, why: orderedListAtMain },
  { deletedAtMain: "ALPHA", id: `L-${kind}-ordered-list-siblings`, kind, why: orderedListAtMain },
  { deletedAtMain: "BRAVO", id: `L-${kind}-rule-only`, kind, why: ruleOnlyAtMain },
]);

/** Every row of `witnessCase`: each order and topology on one process and two, at the head and at
 *  the merge base. */
function everyRow(witnessCase: WitnessCase) {
  return ([1, 2] as const).flatMap((processes) =>
    ordersOf(witnessCase, processes).flatMap((order) =>
      topologiesOf(witnessCase, processes).flatMap((name) =>
        [false, true].map((mergeBase) => ({
          case: witnessCase,
          mergeBase,
          order,
          topology: topologyOf(witnessCase, processes, name),
        }))
      )
    )
  );
}

test("a list item's deleted paragraph that main brings back, beside an ordered list or a rule in the only item, is asserted as at main in every row; both deletes held is not main's document", () => {
  for (const { deletedAtMain, id, why } of itemsAsAtMain) {
    const witnessCase = named(id);
    const seed = fixture(witnessCase.seed).pm_json;
    const atMain = itemWithout(seed, deletedAtMain);
    const held = itemWithout(itemWithout(seed, "ALPHA"), "BRAVO");
    const rows = everyRow(witnessCase);
    expect(rows.map(({ order, topology }) => `${order} ${topology.processes}`)).toEqual(
      ["a-first 1", "b-first 1", "a-first 2", "b-first 2", "both-local 2"].flatMap((row) => [
        row,
        row,
      ])
    );
    for (const row of rows) {
      const wanted = rowExpectation(row);
      const where = `${id} ${row.order} ${row.topology.processes} ${row.mergeBase}`;
      expect({ class: wanted.class, why: wanted.why }, where).toEqual({
        class: "lost as at main",
        why,
      });
      expect(resultFailures(wanted, judged(witnessCase, atMain)), where).toEqual([]);
      expect(misplaced(atMain, wanted), where).toEqual([]);
      expect(misplaced(held, wanted), where).not.toEqual([]);
    }
  }
});

test("a classed list item that loses its box fails as at main: the head's rule-only item without its box, as its record judges it, and main's document without the box", () => {
  for (const { deletedAtMain, id, kind } of itemsAsAtMain) {
    if (kind === "plain") continue;
    const witnessCase = named(id);
    const seed = fixture(witnessCase.seed).pm_json;
    const unboxed = [itemWithout(seed, deletedAtMain, false)];
    if (id.endsWith("-rule-only")) {
      const tree = itemWithout(itemWithout(seed, "ALPHA", false), "BRAVO");
      const head = judged(witnessCase, tree);
      expect({
        extra: head.extra,
        lost: head.lost.map((loss) => `${loss.surface}: ${loss.kind} ${loss.what}`),
      }).toEqual({
        extra: [],
        lost: head.surfaces.map(
          (surface) =>
            `${surface}: box checked=${kind === "checked"} of the item holding no word left`
        ),
      });
      unboxed.push(tree);
    }
    for (const tree of unboxed) {
      const read = judged(witnessCase, tree);
      expect(read.lost.map((loss) => loss.kind)).toEqual(read.surfaces.map(() => "box"));
      const lost = read.lost.map((loss) => `${loss.surface}: ${loss.kind} ${loss.what}`).sort();
      for (const row of everyRow(witnessCase)) {
        expect(resultFailures(rowExpectation(row), read)).toEqual([
          `lost ${JSON.stringify(lost)}, wanted []`,
        ]);
      }
    }
  }
});

test("every other list-item case keeps its class, and only the classed items and R7's deleted ASECOND keep main's result", () => {
  const classed = new Set(itemsAsAtMain.map(({ id }) => id));
  const others = witnessCases.filter(
    (entry) => entry.className === "list-items" && !classed.has(entry.id)
  );
  expect(others.map(({ id }) => id)).toContain("L-plain-rule-siblings");
  const controls = witnessControls.filter((entry) => classed.has(entry.control?.of ?? ""));
  expect(controls.map(({ control }) => control?.id)).toContain("A-alone");
  for (const entry of [...others, ...controls]) {
    for (const row of everyRow(entry)) {
      const wanted = rowExpectation(row);
      expect(wanted.class, `${entry.id} ${row.order} ${row.mergeBase}`).not.toBe("lost as at main");
      if (entry.control === undefined) {
        expect(wanted, `${entry.id} ${row.order} ${row.mergeBase}`).toEqual(
          row.mergeBase
            ? {
                class: "recorded only",
                why: "the witness child recorded no loss of this case and order at main",
              }
            : { class: "preserved", why: "no loss, less what the steps delete on purpose" }
        );
      }
    }
  }
  expect(
    witnessCases
      .filter((entry) => entry.keepsMainResult !== undefined)
      .map(({ id }) => id)
      .sort()
  ).toEqual([...classed, "K-api-move-list-delete-second"].sort());
});

test("the API's move of a paragraph replaces nothing, so every row holds main's document", () => {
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

test("table line 5: a page promoter of this release dedupes matching runs beside another page or the API", () => {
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

test("at the merge base no row of a case that names its placement is only recorded: each asserts a result", () => {
  const recorded = witnessCases
    .filter((entry) => entry.placement !== undefined)
    .flatMap((entry) =>
      ([1, 2] as const).flatMap((processes) =>
        ordersOf(entry, processes).flatMap((order) =>
          topologiesOf(entry, processes).flatMap((topology) => {
            const expected = rowExpectation({
              case: entry,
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

test("the marker-only producer's page-before-api rows carry KEPT in every topology", () => {
  const markers = named("K-markdown-markers");
  const base = fixture("witness-K-bullet").pm_json;
  expect(topologiesOf(markers, 2)).toEqual(["default", "api-b"]);
  for (const variant of topologiesOf(markers, 2)) {
    const current = rowExpectation(plan(markers.id, "page-before-api", variant));
    expect(current.class, variant).toBe("preserved");
    expect(resultFailures(current, judged(markers, typed(base)))).toEqual([]);
    expect(resultFailures(current, judged(markers, base))).not.toEqual([]);
    expect(misplaced(typed(base), current)).toEqual([]);
    expect(misplaced(base, current)).not.toEqual([]);
  }
});

test("the fixture producer has the same classification in both orders", () => {
  const replace = named("K-markdown-replace");
  for (const variant of topologiesOf(replace, 2)) {
    for (const mergeBase of [false, true]) {
      const [held, before] = (["api-while-held", "page-before-api"] as const).map((order) => {
        const { why: _why, ...expectation } = rowExpectation({
          ...plan(replace.id, order, variant),
          mergeBase,
        });
        return { mergeBase, variant, ...expectation };
      });
      expect(before).toEqual(held);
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

test("the witness inventory runs every structural order in its applicable topologies", () => {
  const one = witnessCases.reduce((sum, entry) => sum + ordersOf(entry, 1).length, 0);
  const two = witnessCases.reduce(
    (sum, entry) =>
      sum + (topologiesOf(entry, 2).includes("default") ? ordersOf(entry, 2).length : 0),
    0
  );
  const variants = witnessCases.reduce(
    (sum, entry) =>
      sum +
      ordersOf(entry, 2).length *
        topologiesOf(entry, 2).filter((name) => name !== "default").length,
    0
  );
  const crossBuild: Record<string, number> = {};
  for (const entry of witnessCases) {
    for (const topology of topologiesOf(entry, 2, true)) {
      crossBuild[topology] = (crossBuild[topology] ?? 0) + ordersOf(entry, 2).length;
    }
  }
  const rollback = witnessCases.reduce(
    (sum, entry) => sum + ordersOf(entry, 2).filter((order) => rollsBack(entry, order)).length,
    0
  );
  expect({ controls: witnessControls.length, crossBuild, one, rollback, two, variants }).toEqual({
    controls: 315,
    crossBuild: { "api-b": 14, "replacer-on-b": 117, "typist-on-b": 175 },
    one: 273,
    rollback: 138,
    two: 364,
    variants: 294,
  });
});

test("the no-marker limit runs only where b serves the previous release, with no rollback row: B's answer from b reads main's result, KDROP back, and B's answer from a keeps KDROP cut", () => {
  const limit = named("K-tab-delete-word-no-marker-limit");
  const word = named("K-tab-delete-word");
  expect({ seed: limit.seed, steps: limit.steps }).toEqual({ seed: word.seed, steps: word.steps });
  expect(ordersOf(limit, 1)).toEqual([]);
  expect(ordersOf(limit, 2)).toEqual(["b-away"]);
  expect(topologiesOf(limit, 2)).toEqual([]);
  expect(topologiesOf(limit, 2, true)).toEqual(["typist-on-b", "replacer-on-b"]);
  expect(rollsBack(limit, "b-away")).toBe(false);
  expect(topologyOf(limit, 2, "typist-on-b").writers).toEqual({ A: "a", B: "b" });
  expect(topologyOf(limit, 2, "replacer-on-b").writers).toEqual({ A: "b", B: "a" });
  // The merge base has no carry, so no order changes main's result: K-tab-delete-word's, as
  // measured in every order it ran.
  for (const order of ordersOf(word, 2)) {
    expect(limit.atMergeBase?.["b-away"], order).toEqual(
      measuredAtMergeBase.get(`${word.id} ${order}`)
    );
  }
  const cut = fixture("witness-K-nested").pm_json;
  const back: DocumentJSON = JSON.parse(
    JSON.stringify(cut).replace('"KTARGET"', '"KTARGET KDROP"')
  );
  for (const [variant, mergeBase, wantedClass] of [
    ["typist-on-b", false, "lost as at main"],
    ["replacer-on-b", false, "preserved"],
    ["typist-on-b", true, "lost as at main"],
    ["replacer-on-b", true, "lost as at main"],
  ] as const) {
    const row = { ...plan(limit.id, "b-away", variant), mergeBase };
    const wanted = rowExpectation(row);
    const where = `${variant} ${mergeBase}`;
    expect(wanted.class, where).toBe(wantedClass);
    const [passes, fails] = wantedClass === "preserved" ? [cut, back] : [back, cut];
    expect(resultFailures(wanted, judged(limit, passes)), where).toEqual([]);
    expect(misplaced(passes, wanted), where).toEqual([]);
    expect(
      [...resultFailures(wanted, judged(limit, fails)), ...misplaced(fails, wanted)],
      where
    ).not.toEqual([]);
  }
});

test("a no-marker limit row with B's socket on b, the previous release, fails naming the marker where B's reconnect was sent the answer-start message; sent no Stateless message, or only a refusal (controls), it reads by its class", () => {
  const row = {
    ...plan("K-tab-delete-word-no-marker-limit", "b-away", "typist-on-b"),
    mergeBase: false,
  };
  const refusal = `${DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX}{}`;
  expect(answerStartFault(row, [DOCUMENT_ANSWER_START_MESSAGE])).toStartWith("marker present: ");
  expect(answerStartFault(row, [refusal, DOCUMENT_ANSWER_START_MESSAGE])).toStartWith(
    "marker present: "
  );
  expect(answerStartFault(row, [])).toBeUndefined();
  expect(answerStartFault(row, [refusal])).toBeUndefined();
});

test("a no-marker limit row with B's socket on a, this release, fails naming the marker's absence where B's reconnect was sent no answer-start message; sent it (a control), it reads by its class; at the merge base, whose server writes none, it needs none", () => {
  const id = "K-tab-delete-word-no-marker-limit";
  const head = { ...plan(id, "b-away", "replacer-on-b"), mergeBase: false };
  expect(answerStartFault(head, [])).toStartWith("no marker: ");
  expect(answerStartFault(head, [DOCUMENT_ANSWER_START_MESSAGE])).toBeUndefined();
  const mergeBase = { ...head, mergeBase: true };
  expect(answerStartFault(mergeBase, [])).toBeUndefined();
  expect(answerStartFault(mergeBase, [DOCUMENT_ANSWER_START_MESSAGE])).toStartWith(
    "marker present: "
  );
});

test("the no-marker limit moves exactly the cross-build rows in which B reconnects with its socket on b, each to main's result citing the decision; B reconnecting to a, and every row of one build, keeps the change's result", () => {
  const rows = (crossBuild: boolean) =>
    witnessCases.flatMap((entry) =>
      ([1, 2] as const).flatMap((processes) =>
        ordersOf(entry, processes).flatMap((order) =>
          topologiesOf(entry, processes, crossBuild).map((name) => ({
            case: entry,
            label: `${entry.id} ${order} @${name}`,
            mergeBase: false,
            order,
            topology: topologyOf(entry, processes, name),
          }))
        )
      )
    );
  const limited = rows(true).filter(noMarkerLimited);
  expect(limited.map(({ label }) => label)).toEqual([
    "K-tab b-offline @typist-on-b",
    "K-tab-delete-word-no-marker-limit b-away @typist-on-b",
  ]);
  for (const row of limited) {
    const wanted = rowExpectation(row);
    expect(wanted.class, row.label).toBe("lost as at main");
    expect(wanted.why, row.label).toEndWith(`; ${noMarkerLimitDecision}`);
  }
  expect(rows(false).filter(noMarkerLimited)).toEqual([]);
  const reconnecting = (crossBuild: boolean) =>
    rows(crossBuild).filter(
      ({ order, topology }) =>
        (order === "b-offline" || order === "b-away") &&
        !noMarkerLimited({ mergeBase: false, order, topology })
    );
  expect(reconnecting(true).map(({ label }) => label)).toEqual([
    "K-tab b-offline @replacer-on-b",
    "K-tab-delete-word-no-marker-limit b-away @replacer-on-b",
  ]);
  for (const row of [...reconnecting(true), ...reconnecting(false)]) {
    expect(rowExpectation(row).class, row.label).toBe("preserved");
  }
});

test("K-tab b-offline @typist-on-b, B reconnecting on b, the previous release, asserts main's measured result, KEPT lost, for the no-marker limit; with B on b serving this release (one build, the control) it keeps R3, KEPT carried", () => {
  const tab = named("K-tab");
  const atMain = measuredAtMergeBase.get("K-tab b-offline");
  if (atMain === undefined) throw new Error("the merge base measured no K-tab b-offline");
  const lost = fixture("witness-K-nested").pm_json;
  const carried = typed(lost);
  const limit = rowExpectation(plan(tab.id, "b-offline", "typist-on-b"));
  expect(limit).toEqual({
    class: "lost as at main",
    namedLosses: ["word KEPT"],
    placement: atMain.placement,
    why: `${noMarkerLimitWhy}; ${noMarkerLimitDecision}`,
  });
  expect(resultFailures(limit, judged(tab, lost))).toEqual([]);
  expect(misplaced(lost, limit)).toEqual([]);
  expect([
    ...resultFailures(limit, judged(tab, carried)),
    ...misplaced(carried, limit),
  ]).not.toEqual([]);
  const oneBuild = rowExpectation(plan(tab.id, "b-offline", "default"));
  expect(oneBuild.class).toBe("preserved");
  expect(resultFailures(oneBuild, judged(tab, carried))).toEqual([]);
  expect(misplaced(carried, oneBuild)).toEqual([]);
  expect([
    ...resultFailures(oneBuild, judged(tab, lost)),
    ...misplaced(lost, oneBuild),
  ]).not.toEqual([]);
});

test("K-tab b-offline @typist-on-b fails itself where B's answer was headed by the answer-start message, or where A's copy or the delete of what it replaces did not reach B by the answer's SyncStep2 (the controls); headed by none, both by then, in one message or apart, it reads by its class", () => {
  const row = plan("K-tab", "b-offline", "typist-on-b");
  const relayed = { copyAt: 0, deleteAt: 0, stateless: [] };
  for (const [copyAt, deleteAt] of [
    [0, 0],
    [0, 1],
    [1, 0],
  ] as const) {
    expect(
      answerTakingFault(row, { copyAt, deleteAt, stateless: [] }),
      `${copyAt} ${deleteAt}`
    ).toBeUndefined();
  }
  expect(
    answerTakingFault(row, { ...relayed, stateless: [DOCUMENT_ANSWER_START_MESSAGE] })
  ).toStartWith("marker present: ");
  for (const [copyAt, deleteAt] of [
    [-1, 0],
    [0, -1],
    [-1, -1],
  ] as const) {
    expect(
      answerTakingFault(row, { copyAt, deleteAt, stateless: [] }),
      `${copyAt} ${deleteAt}`
    ).toBeDefined();
  }
});

test("a b-away row of the no-marker limit fails itself where A's copy did not come in an earlier message than the delete, the relayed delivery a b-offline row takes included; the copy first, it reads by its class", () => {
  const row = plan("K-tab-delete-word-no-marker-limit", "b-away", "typist-on-b");
  expect(answerTakingFault(row, { copyAt: 0, deleteAt: 1, stateless: [] })).toBeUndefined();
  for (const [copyAt, deleteAt] of [
    [0, 0],
    [1, 0],
    [-1, 1],
  ] as const) {
    expect(
      answerTakingFault(row, { copyAt, deleteAt, stateless: [] }),
      `${copyAt} ${deleteAt}`
    ).toBeDefined();
  }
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

test("a row of a case that keeps a fragment holds every surface to exactly that fragment", () => {
  // d-boundary's seventh case: the promotion keeps the header's own 1 beside the cut A1.
  const cut = named("T-menu-delete-cut");
  const wanted = rowExpectation(plan(cut.id, "a-first", "default"));
  expect(wanted.duplicated).toEqual(["fragment 1 within 1"]);
  const header = (text: string): DocumentJSON =>
    JSON.parse(JSON.stringify(promoted()).replace('"text":"A1"', `"text":"${text}"`));
  expect(resultFailures(wanted, judged(cut, header("1")))).toEqual([]);
  expect(misplaced(header("1"), wanted)).toEqual([]);
  expect(resultFailures(wanted, judged(cut, header("A1")))).not.toEqual([]);
  expect(resultFailures(wanted, judged(cut, header("")))).not.toEqual([]);
});
