/** The row bodies `task-comment-drawing.multiprocess.e2e.ts` runs on several mounts: an ask's
 *  drawing on the head and on the reference, and a search hit's drawing on the same two contexts.
 *  The reference is the same answer with only the form's comment taken out (`serveReference`,
 *  `./builds.ts`): a head that hides the comment draws the original exactly as the copy. */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { searchPath } from "../search";
import { type Browser, expect, type Locator, type Page, type TestInfo } from "../test";
import {
  closeBuilds,
  formAtom,
  openBuilds,
  ordinalAtom,
  pageAt,
  type ReferenceTarget,
} from "./builds";
import { answerStartShown, expectAnswerStart } from "./excerpts";
import { type DrawingFixture, originCase } from "./fixtures";
import { openSearch, searchOption } from "./mounts";
import {
  answerTrees,
  type Carried,
  exactComments,
  expectConsumed,
  expectQuestionTrees,
  expectSearchHit,
  FIXTURE_WORDS,
  isForm,
  ORIGIN_QUERY,
  paintInputs,
  type SeededAsk,
  type SeededOrigin,
  searchHit,
  seedAsks,
} from "./rows";
import {
  expectBoxAndBlock,
  expectCommentsShown,
  formOf,
  markerAbsence,
  RowEvidence,
  shownText,
  watchAnswers,
} from "./surfaces";
import { htmlOccurrences } from "./trees";

/** A reference target for each form ask's question tree. */
function questionReferences(asks: readonly SeededAsk[]): ReferenceTarget[] {
  // SCRATCH Medium-2 control (INFRA-6469): the first form ask gets a field the answer lacks, so
  // the reference takes nothing out of its question. The old total-count guard passed; the new
  // per-case guard must fail.
  const forms = asks.filter(({ fixture }) => isForm(fixture));
  return forms.map(({ id }, index) => ({
    atom: formAtom,
    field: index === 0 ? "question_tree_x" : "question_tree",
    id,
    url: /^\/api\/v1\//,
  }));
}

/** The ask rows: each ask drawn by `read` on the head from its real answers (with its inputs
 *  checked) and on the reference. A form shows no character of its comment and draws as the
 *  reference does; a negative shape, of which the reference takes nothing out, draws as the
 *  reference does too. */
export async function askRow(
  browser: Browser,
  testInfo: TestInfo,
  row: string,
  fixtures: readonly DrawingFixture[],
  read: (page: Page, ask: SeededAsk) => Promise<{ text: string; root: Locator }>,
  probed: "paintBlock" | "paintInlineMarkdown" | "plainLines" | "replaceBlockInSlices",
  full: boolean
): Promise<void> {
  const asks = await seedAsks(fixtures);
  const evidence = new RowEvidence(testInfo, row);
  const builds = await openBuilds(browser, questionReferences(asks), FIXTURE_WORDS);
  try {
    const head = await pageAt(builds.head, "/");
    const answers = watchAnswers(head, (path) => path.startsWith("/api/v1/"));
    await head.reload();
    const reference = await pageAt(builds.reference, "/");
    for (const ask of asks) {
      const name = ask.fixture.name;
      const drawn = await read(head, ask);
      const referred = await read(reference, ask);
      if (!isForm(ask.fixture)) {
        expectCommentsShown(drawn.text, ask.fixture, `${name} on the head`);
        expect(
          drawn.text,
          `${name}: the negative shape draws as the reference, which takes nothing out of it`
        ).toBe(referred.text);
        evidence.add({ fixture: name, head: drawn.text, reference: referred.text });
        continue;
      }
      expect(markerAbsence(drawn.text, formOf(ask.fixture)), `${name} on the head`).toEqual([]);
      expect(drawn.text, `${name}: the head draws what it draws of the reference`).toBe(
        referred.text
      );
      if (full) {
        await expectBoxAndBlock(drawn.root, formOf(ask.fixture));
        await expectBoxAndBlock(referred.root, formOf(ask.fixture));
      }
      evidence.add({ fixture: name, head: drawn.text, reference: referred.text });
    }
    expect(
      asks
        .filter(({ fixture }) => isForm(fixture))
        .map(({ id }) => id)
        .filter(
          (id) => !builds.taken.some((each) => each.id === id && each.field === "question_tree")
        ),
      "every form ask's question reached the reference with its comment taken out"
    ).toEqual([]);
    const carried: Carried[] = await expectQuestionTrees(answers, asks);
    expectConsumed(await paintInputs(head), probed, carried);
    evidence.add({ references: builds.taken });
  } finally {
    await closeBuilds(builds);
  }
  await evidence.attach();
}

/** A search row's cases: those whose producer names one eligible comment, which the reference
 *  takes out, and the controls whose producer names none. */
export interface SearchCases {
  readonly eligible: readonly string[];
  readonly controls: readonly string[];
}

/** The search rows: each case's hit drawn on the head (its response holding the producer's
 *  ordinals, its input checked) and on the reference, whose copy of the answer has the eligible
 *  atom and its ordinal taken out. An eligible case draws as the reference draws it, with the same
 *  matched words; a control, of which the reference takes nothing out, draws as the reference too.
 *  An ask seeded with a fixture's Markdown as its answer (`SeededOrigin.answer`) names no origin
 *  case: its answer's start is held to the state and block the fixture's task holds and, as every
 *  answer's start is, to the reference's answer start, and its whole hit to the reference's. */
export async function searchRow(
  browser: Browser,
  testInfo: TestInfo,
  row: string,
  kind: "document" | "ask",
  cases: SearchCases,
  seeded: readonly SeededOrigin[]
): Promise<void> {
  const evidence = new RowEvidence(testInfo, row);
  const targets: ReferenceTarget[] = seeded
    .filter(({ name }) => cases.eligible.includes(name))
    .map(({ id, name }) => {
      const [ordinal] = originCase(name).eligible;
      return { atom: ordinalAtom(ordinal), field: "snippet_tree", id, url: /^\/api\/v1\/search/ };
    });
  if (kind === "ask") {
    // The reference takes the task form's comment out of each answer's tree too, which is what
    // the answer's start is drawn from.
    targets.push({
      atom: formAtom,
      field: "text_tree",
      holds: (tree) => htmlOccurrences(tree).some(({ qualifies }) => qualifies),
      url: /^\/api\/v1\/search/,
    });
    // A fixture's answer reaches the snippet too: its task form's comment, the snippet's one exact
    // comment, is what the reference takes out of it, as it takes an origin case's eligible one.
    for (const { answer, id } of seeded) {
      if (answer !== undefined) {
        targets.push({
          atom: ordinalAtom(0),
          field: "snippet_tree",
          id,
          url: /^\/api\/v1\/search/,
        });
      }
    }
  }
  // A fixture's answer holds no origin query, so the probe also keeps a drawing of its block.
  const words = seeded.flatMap(({ answer }) => {
    const block = answer === undefined ? undefined : formOf(answer).block?.text;
    return block === undefined ? [] : [block];
  });
  const builds = await openBuilds(browser, targets, [ORIGIN_QUERY, ...words]);
  try {
    const head = await pageAt(builds.head, "/");
    const headAnswers = watchAnswers(head, (path) => searchPath(new URL(path, "http://x/")));
    const headDialog = await openSearch(head, ORIGIN_QUERY);
    const referencePage = await pageAt(builds.reference, "/");
    const referenceDialog = await openSearch(referencePage, ORIGIN_QUERY);
    const carried: Carried[] = [];
    const snippets: Carried[] = [];
    for (const { answer, id, name } of seeded) {
      const headHit = await searchOption(headDialog, kind, id);
      const hit = await searchHit(headAnswers, kind, id);
      const refHit = await searchOption(referenceDialog, kind, id);
      const wanted = answer === undefined ? undefined : formOf(answer);
      if (wanted !== undefined) {
        const snippet = hit.snippet_tree;
        if (snippet === null || typeof snippet !== "object") {
          throw new Error(`${name}: the hit carries no snippet tree`);
        }
        const own = { label: name, tree: snippet as DocumentJSON };
        carried.push(own, ...answerTrees(name, hit));
        snippets.push(own);
        expect(
          exactComments(snippet as DocumentJSON),
          `${name}: the snippet's one exact comment is its answer's task form's`
        ).toBe(1);
        expect(hit.snippet_tree_task_comments, `${name}: the producer owes that comment`).toEqual([
          0,
        ]);
      }
      const checked =
        wanted === undefined
          ? await expectSearchHit(name, hit, headHit.option, headHit.preview)
          : undefined;
      if (checked !== undefined) {
        snippets.push(checked.carried);
        // An ask hit's answer draws under the excerpt too (`AskHitStatus`), from its own tree.
        carried.push(checked.carried, ...answerTrees(name, hit));
      }
      const start =
        kind === "ask" ? await expectAnswerStart(name, hit, headHit.option, wanted) : undefined;
      if (wanted !== undefined) {
        expect(start, `${name}: the answer's start holds its task form`).toBeDefined();
      }
      let answerStart: Record<string, unknown> | undefined;
      if (start !== undefined) {
        carried.push(start.carried);
        snippets.push(start.carried);
        const ref = await answerStartShown(
          refHit.option,
          `${name}'s answer start of the reference`
        );
        expect(
          start.shown,
          `${name}: the head draws the answer's start as it draws the reference's`
        ).toBe(ref);
        answerStart = { head: start.evidence, reference: ref };
      }
      const refText = await shownText(refHit.preview, `${name} of the reference`);
      if (checked === undefined) {
        // The snippet holds the answer's text, whose task form's comment the reference takes out.
        const headText = await shownText(headHit.preview, `${name}'s hit`);
        if (wanted !== undefined)
          expect(markerAbsence(headText, wanted), `${name}'s hit`).toEqual([]);
        expect(headText, `${name}: the hit draws as it draws the reference`).toBe(refText);
        evidence.add({ answerStart, case: name, head: headText, reference: refText, wanted });
        continue;
      }
      if (cases.controls.includes(name)) {
        expect(
          checked.shown,
          `${name}: the control draws as the reference, which takes nothing out of it`
        ).toBe(refText);
        evidence.add({ answerStart, case: name, head: checked.evidence, reference: refText });
        continue;
      }
      expect(checked.shown, `${name}: the head draws what it draws of the reference`).toBe(refText);
      expect(await headHit.option.locator("mark").allTextContents()).toEqual(
        await refHit.option.locator("mark").allTextContents()
      );
      evidence.add({ answerStart, case: name, head: checked.evidence, reference: refText });
    }
    expect(
      seeded
        .filter(({ name, answer }) => cases.eligible.includes(name) || answer !== undefined)
        .map(({ id }) => id)
        .filter(
          (id) => !builds.taken.some((each) => each.id === id && each.field === "snippet_tree")
        ),
      "every eligible hit reached the reference with its comment taken out"
    ).toEqual([]);
    if (kind === "ask") {
      expect(
        builds.taken.some((each) => each.field === "text_tree"),
        "an answer's tree reached the reference with its form's comment taken out"
      ).toBe(true);
    }
    expectConsumed(await paintInputs(head), "paintInlineMarkdown", carried, snippets);
    evidence.add({ references: builds.taken });
  } finally {
    await closeBuilds(builds);
  }
  await evidence.attach();
}
