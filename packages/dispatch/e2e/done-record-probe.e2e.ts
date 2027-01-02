/** @stack real a changed answer written, then read again after a full page load */
import { answerAsk, createAsk, createIssue, createProject, getAsk } from "./api";
import { answerCard, openAnswered } from "./inbox-pane";
import { expect, type Locator, test } from "./test";

const session = {
  actor: { id: "e2e-label-once", kind: "session" as const },
  as: "agent" as const,
};
const SHIP = "Ship the canary today";
const HOLD = "Hold until Monday";

function drawn(card: Locator, words: string, inRecord: boolean): Promise<number> {
  return card.evaluate(
    (root, [text, wanted]) => {
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      let count = 0;
      while (walker.nextNode()) {
        const node = walker.currentNode;
        const parent = node.parentElement;
        if (!node.textContent?.includes(text as string) || !parent) continue;
        if ((parent.closest("[data-done-record]") !== null) !== wanted) continue;
        if (parent.checkVisibility({ opacityProperty: true, visibilityProperty: true })) count += 1;
      }
      return count;
    },
    [words, inRecord] as const
  );
}

for (const width of [1280, 390]) {
  test(`at ${width} px the chosen label stands once after Cancel, after Save and after a reload`, async ({
    page,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Changeable answer" });
    const ask = await createAsk(
      issue.key,
      {
        options: [
          { description: "One server first.", label: SHIP },
          { description: "Nothing moves.", label: HOLD },
        ],
        question: "Which way?",
      },
      session
    );
    await answerAsk(ask.id, { expected_edited_at: null, selected: [HOLD] });
    await page.setViewportSize({ height: width === 390 ? 844 : 900, width });
    await openAnswered(page, ask.id);
    const card = answerCard(page, ask.id);
    const headline = card.locator("[data-ask-result-headline]");
    const change = card.locator("[data-ask-result] [data-ask-change-answer]");
    const settled = async (when: string, chosen: string, other: string) => {
      await expect(headline, when).toHaveText(`You chose ${chosen}`);
      await expect(card.getByRole("button", { name: "Save answer" }), when).toHaveCount(0);
      const counts = [
        await drawn(card, chosen, false),
        await drawn(card, other, false),
        await drawn(card, chosen, true),
        await drawn(card, other, true),
      ];
      console.log(
        `LABELS ${width} ${when}: outside the record chosen ${counts[0]}, not chosen ${counts[1]}; in the record chosen ${counts[2]}, not chosen ${counts[3]}`
      );
      expect
        .soft(counts, `${when}: outside the record once each, in the record none`)
        .toEqual([1, 1, 0, 0]);
    };
    await settled("before", HOLD, SHIP);

    await change.click();
    await expect(card.getByRole("radio", { name: HOLD })).toBeChecked();
    await card.getByRole("radio", { name: SHIP }).check();
    await card.getByRole("button", { exact: true, name: "Cancel" }).click();
    await settled("after Cancel", HOLD, SHIP);
    expect((await getAsk(ask.id)).answers?.length, "Cancel writes nothing").toBe(1);

    await change.click();
    await card.getByRole("radio", { name: SHIP }).check();
    await card.getByRole("button", { name: "Save answer" }).click();
    await settled("after Save", SHIP, HOLD);

    await page.reload();
    await openAnswered(page, ask.id);
    await settled("after Save and a reload", SHIP, HOLD);
    expect((await getAsk(ask.id)).answers?.at(-1)?.selected, "the server keeps it").toEqual([SHIP]);
  });
}
