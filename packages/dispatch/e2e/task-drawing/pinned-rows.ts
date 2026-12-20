/** The row bodies `task-comment-drawing.multiprocess.e2e.ts` runs on several mounts: an editor's
 *  drawing of each fixture on both builds, an ask's drawing on the head, on pinned main and on the
 *  reference, a search hit's drawing on the same three contexts, and the `[[` picker's block rows
 *  on the same three. */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { createProject } from "../api";
import type { DispatchProcess } from "../harness-processes";
import { searchPath } from "../search";
import { serveWithoutDisplayTrees } from "../strip-trees";
import {
  type Browser,
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  type TestInfo,
} from "../test";
import {
  buildContext,
  expectPageBuild,
  formAtom,
  ordinalAtom,
  type ReferenceTarget,
} from "./builds";
import { expectCutsHeld, seedReferencedExcerpts } from "./excerpt-seeds";
import {
  answerStartShown,
  askParts,
  commentParts,
  documentParts,
  expectAnswerStart,
  expectDrawnUnderEmptyCut,
  expectExcerptTree,
  expectPickedBlock,
  foundExcerpts,
  owedExcerptLog,
  pickerParts,
} from "./excerpts";
import { type DrawingFixture, originCase } from "./fixtures";
import { openSearch, searchOption } from "./mounts";
import {
  closeBuilds,
  EXCERPT_REFERENCE,
  expectPinnedShowsComment,
  openBuilds,
  pageAt,
  watchedPageAt,
} from "./pinned-builds";
import {
  answerTrees,
  type Carried,
  commentsShown,
  exactComments,
  expectBaselineCut,
  expectConsumed,
  expectEditorDrawing,
  expectQuestionTrees,
  expectSearchHit,
  FIXTURE_WORDS,
  isForm,
  ORIGIN_QUERY,
  PROJECT,
  paintInputs,
  REFERENCED_WORDS,
  type SeededAsk,
  type SeededOrigin,
  searchHit,
  seedAsks,
} from "./rows";
import { type SeededDocument, seedDocument } from "./seed";
import {
  type EditorState,
  expectBoxAndBlock,
  formOf,
  markerAbsence,
  RowEvidence,
  shownText,
  watchAnswers,
} from "./surfaces";
import { blockIdsOf, comparable, htmlOccurrences } from "./trees";

/** The editors' rows: the head's drawing of each form and negative shape, pinned main's drawing
 *  of the same document, the two editors' trees the same input, and pinned main failing the
 *  marker absence for each form. */
export async function editorRow(
  browser: Browser,
  testInfo: TestInfo,
  row: string,
  open: (page: Page, seeded: SeededDocument) => Promise<{ root: Locator; state: EditorState }>,
  prepare: (seeded: SeededDocument) => Promise<void>,
  fixtures: readonly DrawingFixture[],
  strip = false
): Promise<void> {
  await createProject({ key: PROJECT, name: "Drawing" });
  const evidence = new RowEvidence(testInfo, row);
  const head = await buildContext(browser, "a");
  const pinned = await buildContext(browser, "b");
  if (strip) {
    await serveWithoutDisplayTrees(head);
    await serveWithoutDisplayTrees(pinned);
  }
  try {
    for (const fixture of fixtures) {
      const seeded = await seedDocument(fixture, PROJECT, "hook");
      await prepare(seeded);
      const headPage = await head.newPage();
      const drawn = await open(headPage, seeded);
      await expectPageBuild(headPage, "a");
      const headDrawing = await expectEditorDrawing(
        drawn.root,
        drawn.state,
        fixture,
        `${fixture.name} on the head`
      );
      const pinnedPage = await pinned.newPage();
      const main = await open(pinnedPage, seeded);
      await expectPageBuild(pinnedPage, "b");
      const ids = blockIdsOf(fixture.tree);
      expect(comparable(main.state.doc, ids), `${fixture.name}: both builds draw one tree`).toEqual(
        comparable(drawn.state.doc, ids)
      );
      const mainText = await shownText(main.root, `${fixture.name} on pinned main`);
      expect(
        main.state.html.map((node) => node.shown),
        "pinned main draws every html node"
      ).toEqual(main.state.html.map(() => true));
      let failures: string[] = [];
      if (isForm(fixture)) {
        failures = expectPinnedShowsComment(mainText, fixture, fixture.name);
      } else {
        expect(mainText, `${fixture.name}: the negative shape draws as pinned main`).toBe(
          headDrawing.shown
        );
      }
      evidence.add({
        fixture: fixture.name,
        head: headDrawing,
        pinned: { failures, shown: mainText, tree: main.state.doc },
      });
      await headPage.close();
      await pinnedPage.close();
    }
  } finally {
    await head.close();
    await pinned.close();
  }
  await evidence.attach();
}

/** A reference target for each form ask's question tree. */
function questionReferences(asks: readonly SeededAsk[]): ReferenceTarget[] {
  return asks
    .filter(({ fixture }) => isForm(fixture))
    .map(({ id }) => ({ atom: formAtom, field: "question_tree", id, url: /^\/api\/v1\// }));
}

/** The ask rows: each ask drawn by `read` on the head (with its inputs checked), on pinned main
 *  from the original answers, and on pinned main from the reference answers. */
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
    const head = await pageAt(builds.head, "a", "/");
    const answers = watchAnswers(head, (path) => path.startsWith("/api/v1/"));
    await head.reload();
    const pinned = await pageAt(builds.pinned, "b", "/");
    const reference = await pageAt(builds.reference, "b", "/");
    for (const ask of asks) {
      const drawn = await read(head, ask);
      const main = await read(pinned, ask);
      if (!isForm(ask.fixture)) {
        expect(main.text, `${ask.fixture.name}: the negative shape draws as pinned main`).toBe(
          drawn.text
        );
        evidence.add({ fixture: ask.fixture.name, head: drawn.text, pinned: main.text });
        continue;
      }
      const failures = expectPinnedShowsComment(main.text, ask.fixture, ask.fixture.name);
      const referred = await read(reference, ask);
      expect(
        drawn.text,
        `${ask.fixture.name}: the head draws what pinned main draws of the reference`
      ).toBe(referred.text);
      if (full) {
        await expectBoxAndBlock(drawn.root, formOf(ask.fixture));
        await expectBoxAndBlock(referred.root, formOf(ask.fixture));
      }
      evidence.add({
        fixture: ask.fixture.name,
        head: drawn.text,
        pinned: { failures, shown: main.text },
        reference: referred.text,
      });
    }
    expect(builds.taken.length, "the reference answers each took one atom out").toBeGreaterThan(0);
    const carried: Carried[] = await expectQuestionTrees(answers, asks);
    expectConsumed(await paintInputs(head), probed, carried);
    evidence.add({ references: builds.taken });
  } finally {
    await closeBuilds(builds);
  }
  await evidence.attach();
}

/** A search row's cases: those whose producer names one eligible comment, which pinned main
 *  draws and the reference takes out, and the controls whose producer names none. */
export interface SearchCases {
  readonly eligible: readonly string[];
  readonly controls: readonly string[];
}

/** The search rows: each case's hit drawn on the head (its response holding the producer's
 *  ordinals, its input checked), on pinned main (whose own response is pinned main's cut byte for
 *  byte, `main.json`), and on pinned main with the eligible atom taken out of a clone of its
 *  answer. An ask seeded with a fixture's Markdown as its answer (`SeededOrigin.answer`) names no
 *  origin case: its answer's start is held to the state and block the fixture's task holds and,
 *  as every answer's start is, to pinned main's reference, and its whole hit to the reference's. */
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
    // pinned main then draws the answer's start from.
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
    const read = async (context: BrowserContext, build: DispatchProcess) => {
      const page = await pageAt(context, build, "/");
      const answers = watchAnswers(page, (path) => searchPath(new URL(path, "http://x/")));
      const dialog = await openSearch(page, ORIGIN_QUERY);
      return { answers, dialog, page };
    };
    const head = await read(builds.head, "a");
    const pinned = await read(builds.pinned, "b");
    const reference = await read(builds.reference, "b");
    const carried: Carried[] = [];
    const snippets: Carried[] = [];
    for (const { answer, id, name } of seeded) {
      const headHit = await searchOption(head.dialog, kind, id);
      const hit = await searchHit(head.answers, kind, id);
      const mainHit = await searchOption(pinned.dialog, kind, id);
      const mainText = await shownText(mainHit.preview, `${name} on pinned main`);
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
        expect(commentsShown(mainText), `${name}: pinned main draws that comment`).toBe(1);
      }
      const checked =
        wanted === undefined
          ? await expectSearchHit(name, hit, headHit.option, headHit.preview)
          : undefined;
      if (checked !== undefined) {
        snippets.push(checked.carried);
        // An ask hit's answer draws under the excerpt too (`AskHitStatus`), from its own tree.
        carried.push(checked.carried, ...answerTrees(name, hit));
        const mainCut = expectBaselineCut(name, await searchHit(pinned.answers, kind, id));
        expect(commentsShown(mainText), `${name}: pinned main draws every exact comment`).toBe(
          exactComments(mainCut)
        );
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
        const main = await answerStartShown(
          mainHit.option,
          `${name}'s answer start on pinned main`
        );
        expect(
          commentsShown(main),
          `${name}: pinned main draws every exact comment of the answer's start`
        ).toBe(exactComments(start.carried.tree));
        const referred = await searchOption(reference.dialog, kind, id);
        const ref = await answerStartShown(
          referred.option,
          `${name}'s answer start of the reference`
        );
        expect(
          start.shown,
          `${name}: the head draws the answer's start as pinned main draws its reference`
        ).toBe(ref);
        answerStart = { head: start.evidence, pinned: main, reference: ref };
      }
      if (checked === undefined) {
        // The snippet holds the answer's text: pinned main draws its task form's comment there,
        // and its reference, with that comment taken out of the snippet, does not.
        const headText = await shownText(headHit.preview, `${name}'s hit`);
        const refHit = await searchOption(reference.dialog, kind, id);
        const refText = await shownText(refHit.preview, `${name} of the reference`);
        expect(headText, `${name}: the hit draws as pinned main draws its reference`).toBe(refText);
        evidence.add({
          answerStart,
          case: name,
          head: headText,
          pinned: mainText,
          reference: refText,
          wanted,
        });
        continue;
      }
      if (cases.controls.includes(name)) {
        expect(checked.shown, `${name}: the control draws as pinned main`).toBe(mainText);
        evidence.add({ answerStart, case: name, head: checked.evidence, pinned: mainText });
        continue;
      }
      const refHit = await searchOption(reference.dialog, kind, id);
      const refText = await shownText(refHit.preview, `${name} of the reference`);
      expect(checked.shown, `${name}: the head draws what pinned main draws of the reference`).toBe(
        refText
      );
      expect(await headHit.option.locator("mark").allTextContents()).toEqual(
        await refHit.option.locator("mark").allTextContents()
      );
      evidence.add({
        answerStart,
        case: name,
        head: checked.evidence,
        pinned: mainText,
        reference: refText,
      });
    }
    expect(builds.taken.length, "the reference answers each took one atom out").toBeGreaterThan(0);
    expectConsumed(await paintInputs(head.page), "paintInlineMarkdown", carried, snippets);
  } finally {
    await closeBuilds(builds);
  }
  await evidence.attach();
}

/** The `[[` picker's block rows of each holder, the citing document, the comment and the ask, on
 *  the head, on pinned main and on the reference: each block row the head projects is what pinned
 *  main projects of the reference cut, where pinned main projects the comment of the original,
 *  and a comment's block, read in the body mode, projects as pinned main projects it. */
export async function pickerBlockPinnedRow(browser: Browser, testInfo: TestInfo): Promise<void> {
  const seeded = await seedReferencedExcerpts();
  const evidence = new RowEvidence(testInfo, "task drawing/picker-block (pinned)");
  const builds = await openBuilds(browser, [EXCERPT_REFERENCE], REFERENCED_WORDS);
  try {
    const path = `/issues/${seeded.host}/conversation`;
    const head = await watchedPageAt(builds.head, "a", path);
    const pinned = await watchedPageAt(builds.pinned, "b", path);
    const reference = await watchedPageAt(builds.reference, "b", path);
    const carried: Carried[] = [];
    let hidden = 0;
    for (const holder of [
      documentParts(seeded.citing),
      commentParts(seeded.comment),
      askParts(seeded.askPart),
    ]) {
      await expectCutsHeld(seeded.citing, "the head");
      const drawn = await pickerParts(head.page, holder, "the head");
      await expectCutsHeld(seeded.citing, "pinned main");
      const main = await pickerParts(pinned.page, holder, "pinned main");
      await expectCutsHeld(seeded.citing, "the reference");
      const referred = await pickerParts(reference.page, holder, "the reference");
      for (const [index, picked] of drawn.entries()) {
        const { excerpt, label } = picked;
        const theirs = main[index].label;
        const ours = referred[index].label;
        let failures: string[] = [];
        if (excerpt.source === "comment block") {
          expect(label, `${excerpt.name}: the body mode projects as pinned main`).toBe(theirs);
        } else {
          failures = markerAbsence(theirs, excerpt.form);
          expect(
            failures.length,
            `${excerpt.name}: pinned main's projection of the original cut fails the head's check`
          ).toBeGreaterThan(0);
          expect(
            label,
            `${excerpt.name}: the head projects what pinned main projects of the reference`
          ).toBe(ours);
          hidden += 1;
        }
        const found = await foundExcerpts(head.answers, excerpt, holder.read);
        for (const each of found) expectExcerptTree(each.tree, excerpt, "head", excerpt.name);
        for (const each of await foundExcerpts(pinned.answers, excerpt, holder.read)) {
          expectExcerptTree(each.tree, excerpt, "pinned main", `${excerpt.name} on pinned main`);
        }
        carried.push({ label: excerpt.name, tree: found[0].tree });
        evidence.add({
          block: { id: expectPickedBlock(picked, found), owner: found[0].node.parent ?? null },
          clause: excerpt.clause,
          excerpt: excerpt.name,
          head: label,
          owed_log: owedExcerptLog(excerpt, found),
          pinned: { failures, shown: theirs },
          reference: ours,
        });
      }
    }
    expect(
      builds.taken.filter(({ path: taken }) => taken === "/api/v1/references").length,
      "the reference answers took the comment out of each cut that hides it"
    ).toBeGreaterThanOrEqual(hidden);
    evidence.add({
      input: {
        plainLines: await expectDrawnUnderEmptyCut(head.page, "plainLines", head.answers, carried),
      },
      references: builds.taken,
    });
  } finally {
    await closeBuilds(builds);
  }
  await evidence.attach();
}
