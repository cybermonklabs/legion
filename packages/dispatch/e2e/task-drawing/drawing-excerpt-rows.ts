import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { searchPath } from "../search";
import { type Browser, expect, type TestInfo } from "../test";
import { textOf } from "../witness/step-edits";
import {
  expectCutsHeld,
  type ReferencedExcerpts,
  seedKeptExcerpts,
  seedReferencedExcerpts,
} from "./excerpt-seeds";
import {
  answerHead,
  answerPreview,
  answerTreeOf,
  askParts,
  commentParts,
  documentParts,
  drawnExcerpts,
  expectCalloutProvenance,
  expectDrawnUnderEmptyCut,
  expectExcerptTree,
  expectMentionExcerpt,
  expectNoCommentWords,
  expectPickedBlock,
  foundExcerpts,
  type GraphReadOf,
  openedExcerpt,
  owedExcerptLog,
  pickerParts,
  referencedByPanel,
} from "./excerpts";
import { renderMode } from "./mounts";
import {
  type Carried,
  commentsShown,
  exactComments,
  FIXTURE_WORDS,
  probedContext,
  REFERENCED_WORDS,
  searchHit,
} from "./rows";
import { storedVersion } from "./seed";
import { expectBoxAndBlock, markerAbsence, RowEvidence, shownText, watchAnswers } from "./surfaces";
import { COMMENT, htmlOccurrences } from "./trees";

const refReadOrSearch = (path: string): boolean =>
  path.startsWith("/api/v1/") || searchPath(new URL(path, "http://x/"));

function nodeTypes(tree: DocumentJSON): string[] {
  return [tree.type ?? "", ...(tree.content ?? []).flatMap(nodeTypes)];
}

async function literalDisplayReads(
  literal: ReferencedExcerpts["literal"]
): Promise<Record<string, unknown>[]> {
  const reads: Record<string, unknown>[] = [];
  for (const { form, id, name, version } of literal) {
    const { tree } = await storedVersion(id, version);
    const first = tree.content?.[0];
    const shown = textOf(first);
    const line = form.slice(0, form.indexOf("\n"));
    expect(first?.type, `${name}: the display read's first block`).toBe("paragraph");
    expect(shown.startsWith(line), `${name}: the list's literal text, from ${line}`).toBe(true);
    expect(
      nodeTypes(tree).filter((type) => type.endsWith("list") || type === "list_item"),
      `${name}: no list is drawn`
    ).toEqual([]);
    reads.push({
      clause: `c-drawing: ${name}'s whole text's display read shows the list as literal text`,
      document: id,
      first: { shown: shown.slice(0, 200), type: first?.type },
      version,
    });
  }
  return reads;
}

export async function referencedByRow(browser: Browser, testInfo: TestInfo): Promise<void> {
  const seeded = await seedReferencedExcerpts();
  const read: GraphReadOf = { kind: null, of: `/${seeded.target.slug}` };
  const evidence = new RowEvidence(testInfo, "task drawing/referenced-by");
  const alice = await probedContext(browser, REFERENCED_WORDS);
  try {
    const page = await alice.newPage();
    const answers = watchAnswers(page, (path) => path.startsWith("/api/v1/"));
    await expectCutsHeld(seeded.citing, "the head");
    await page.goto(seeded.target.path);
    const panel = referencedByPanel(page);
    const carried: Carried[] = [];
    const clamped: Carried[] = [];
    for (const excerpt of [...seeded.citing.excerpts, seeded.comment, seeded.ask]) {
      for (const drawn of await drawnExcerpts(panel, excerpt, "the head")) {
        const drawings =
          drawn.presentation === "clamped"
            ? [drawn, await openedExcerpt(drawn, excerpt.name)]
            : [drawn];
        for (const each of drawings) {
          const what = `${excerpt.name}, ${each.presentation}`;
          expect(markerAbsence(each.text, excerpt.form), what).toEqual([]);
          expectNoCommentWords(each.projected, what);
          if (each.presentation === "full") await expectBoxAndBlock(each.root, excerpt.form);
          evidence.add({
            clause: excerpt.clause,
            excerpt: excerpt.name,
            mount: "the target document's Referenced by, ReferencedBy's Excerpt",
            presentation: each.presentation,
            projected: each.projected,
            render: each.render,
            shown: each.text,
            source: excerpt.source,
          });
        }
      }
      const found = await foundExcerpts(answers, excerpt, read);
      for (const each of found) expectExcerptTree(each.tree, excerpt, excerpt.name);
      carried.push({ label: excerpt.name, tree: found[0].tree });
      if (excerpt.clamped) clamped.push({ label: excerpt.name, tree: found[0].tree });
      evidence.add({
        clause: excerpt.clause,
        excerpt: excerpt.name,
        input: { mode: "graph excerpt text_tree, empty cut", text: found[0].text },
        owed_log: owedExcerptLog(excerpt, found),
        tree: found[0].tree,
      });
    }
    evidence.add({ display: await literalDisplayReads(seeded.literal) });
    evidence.add({
      input: {
        paintBlock: await expectDrawnUnderEmptyCut(page, "paintBlock", answers, carried),
        paintInlineMarkdown: await expectDrawnUnderEmptyCut(
          page,
          "paintInlineMarkdown",
          answers,
          clamped
        ),
      },
    });
  } finally {
    await alice.close();
  }
  await evidence.attach();
}

export async function pickerBlockRow(browser: Browser, testInfo: TestInfo): Promise<void> {
  const seeded = await seedReferencedExcerpts();
  const evidence = new RowEvidence(testInfo, "task drawing/picker-block");
  const alice = await probedContext(browser, REFERENCED_WORDS);
  try {
    const page = await alice.newPage();
    const answers = watchAnswers(page, refReadOrSearch);
    await page.goto(`/issues/${seeded.host}/conversation`);
    const carried: Carried[] = [];
    for (const holder of [
      documentParts(seeded.citing),
      commentParts(seeded.comment),
      askParts(seeded.askPart),
    ]) {
      await expectCutsHeld(seeded.citing, "the head");
      for (const picked of await pickerParts(page, holder, "the head")) {
        const { excerpt, label, row } = picked;
        expect(markerAbsence(label, excerpt.form), `${excerpt.name}'s label`).toEqual([]);
        expect(markerAbsence(row, excerpt.form), `${excerpt.name}'s row`).toEqual([]);
        const found = await foundExcerpts(answers, excerpt, holder.read);
        for (const each of found) expectExcerptTree(each.tree, excerpt, excerpt.name);
        carried.push({ label: excerpt.name, tree: found[0].tree });
        evidence.add({
          block: { id: expectPickedBlock(picked, found), owner: found[0].node.parent ?? null },
          clause: excerpt.clause,
          excerpt: excerpt.name,
          input: { mode: "graph excerpt text_tree (part_of), empty cut", text: found[0].text },
          mount: "[[ reference picker block row, RefRowLabel through PlainText",
          owed_log: owedExcerptLog(excerpt, found),
          projected: { label, row },
          source: excerpt.source,
          tree: found[0].tree,
        });
      }
    }
    evidence.add({
      input: { plainLines: await expectDrawnUnderEmptyCut(page, "plainLines", answers, carried) },
    });
  } finally {
    await alice.close();
  }
  await evidence.attach();
}

export async function excerptKeptRow(browser: Browser, testInfo: TestInfo): Promise<void> {
  const seeded = await seedKeptExcerpts();
  const evidence = new RowEvidence(testInfo, "task drawing/excerpt-kept");
  const alice = await probedContext(browser, REFERENCED_WORDS);
  try {
    const listed = await alice.newPage();
    const listedAnswers = watchAnswers(listed, (path) => path.startsWith("/api/v1/"));
    await expectCutsHeld(seeded.citing, "the head");
    await listed.goto(seeded.target.path);
    const read: GraphReadOf = { kind: null, of: `/${seeded.target.slug}` };
    const listedTrees: Carried[] = [];
    const clampedTrees: Carried[] = [];
    for (const excerpt of [...seeded.citing.excerpts, seeded.ask, ...seeded.callouts]) {
      const drawings = await drawnExcerpts(referencedByPanel(listed), excerpt, "the head");
      const found = await foundExcerpts(listedAnswers, excerpt, read);
      for (const each of found) expectExcerptTree(each.tree, excerpt, excerpt.name);
      for (const drawn of drawings) {
        expect(
          commentsShown(drawn.text),
          `${excerpt.name}: the comment draws as its tree holds it`
        ).toBe(exactComments(found[0].tree));
        if (drawn.presentation === "full") await expectBoxAndBlock(drawn.root, excerpt.form);
        evidence.add({
          clause: excerpt.clause,
          excerpt: excerpt.name,
          mount: "the target document's Referenced by, ReferencedBy's Excerpt",
          presentation: drawn.presentation,
          render: drawn.render,
          shown: drawn.text,
          source: excerpt.source,
        });
      }
      (excerpt.clamped ? clampedTrees : listedTrees).push({
        label: excerpt.name,
        tree: found[0].tree,
      });
      evidence.add({
        clause: excerpt.clause,
        excerpt: excerpt.name,
        owed_log: owedExcerptLog(excerpt, found),
        tree: found[0].tree,
      });
    }
    for (const callout of seeded.callouts) {
      const found = await foundExcerpts(listedAnswers, callout, read);
      evidence.add({
        excerpt: callout.name,
        provenance: await expectCalloutProvenance(callout, seeded.target, found),
      });
    }
    const { mention } = seeded;
    const [mentioned] = await drawnExcerpts(referencedByPanel(listed), mention, "the head");
    const mentionReads = await foundExcerpts(listedAnswers, mention, read);
    expectMentionExcerpt(mentionReads, mention, "the head");
    expect(mentioned.text, "the mention's heading draws no comment").not.toContain("<!--");
    for (const word of FIXTURE_WORDS) {
      expect(mentioned.text, "the mention's heading draws its words").toContain(word);
    }
    await expect(
      mentioned.root.locator('li[data-item-type="task"]'),
      "the mention's heading draws no task"
    ).toHaveCount(0);
    listedTrees.push({ label: mention.name, tree: mentionReads[0].tree });
    evidence.add({
      excerpt: mention.name,
      owed_log: owedExcerptLog(mention, mentionReads),
      render: mentioned.render,
      shown: mentioned.text,
      tree: mentionReads[0].tree,
    });
    evidence.add({
      input: {
        paintBlock: await expectDrawnUnderEmptyCut(
          listed,
          "paintBlock",
          listedAnswers,
          listedTrees
        ),
        paintInlineMarkdown: await expectDrawnUnderEmptyCut(
          listed,
          "paintInlineMarkdown",
          listedAnswers,
          clampedTrees
        ),
      },
    });

    const picked = await alice.newPage();
    const pickedAnswers = watchAnswers(picked, refReadOrSearch);
    await picked.goto(`/issues/${seeded.host}/conversation`);
    const holder = documentParts(seeded.citing);
    const pickedTrees: Carried[] = [];
    await expectCutsHeld(seeded.citing, "the head");
    for (const { excerpt, label } of await pickerParts(picked, holder, "the head")) {
      const found = await foundExcerpts(pickedAnswers, excerpt, holder.read);
      for (const each of found) expectExcerptTree(each.tree, excerpt, excerpt.name);
      expect(commentsShown(label), `${excerpt.name}: the label projects the comment`).toBe(
        exactComments(found[0].tree)
      );
      pickedTrees.push({ label: excerpt.name, tree: found[0].tree });
      evidence.add({
        clause: excerpt.clause,
        excerpt: excerpt.name,
        mount: "[[ reference picker block row, RefRowLabel through PlainText",
        owed_log: owedExcerptLog(excerpt, found),
        projected: label,
      });
    }
    evidence.add({
      input: {
        plainLines: await expectDrawnUnderEmptyCut(
          picked,
          "plainLines",
          pickedAnswers,
          pickedTrees
        ),
      },
    });

    const searched = await alice.newPage();
    const searchedAnswers = watchAnswers(searched, refReadOrSearch);
    const preview = await answerPreview(searched, seeded.answered.id);
    const shown = await shownText(preview, "the answer's start");
    const whole = answerTreeOf(await searchHit(searchedAnswers, "ask", seeded.answered.id));
    expect(
      htmlOccurrences(whole).map(({ qualifies, value }) => ({ qualifies, value })),
      "the answer's tree keeps the comment, which the words after it leave no form's"
    ).toEqual([{ qualifies: false, value: COMMENT }]);
    const head = answerHead(whole);
    expect(
      htmlOccurrences(head).map(({ qualifies, value }) => ({ qualifies, value })),
      "the start keeps the comment alone in its task's first paragraph"
    ).toEqual([{ qualifies: true, value: COMMENT }]);
    expect(commentsShown(shown), "the answer's start draws the comment").toBe(1);
    evidence.add({
      input: {
        head,
        paintInlineMarkdown: await expectDrawnUnderEmptyCut(
          searched,
          "paintInlineMarkdown",
          searchedAnswers,
          [{ label: "the answer's start", tree: head }]
        ),
        whole,
      },
      mount: "search palette ask hit, AskHitStatus MarkdownPreview of the answer's start",
      render: await renderMode(preview),
      shown,
    });
  } finally {
    await alice.close();
  }
  await evidence.attach();
}
