/** @stack real the sentence an accept changes is read from the live document, which a second writer
 *  rewrites while the reader looks at it, and the accept edits that document */
import AxeBuilder from "@axe-core/playwright";
import type { Comment } from "@legion/contracts";

import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { createComment, createIssue, createProject, editArtifact, getArtifactText } from "./api";
import { documentEditor, documentTransport, marginCard, placeCaret, setSheet } from "./editor";
import { nextFrames } from "./frames";
import { gotoIssue, issuePage } from "./issue-page";
import { nodeRow } from "./issue-page-g";
import { rowFacts } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const ACCEPT = { name: "Accept suggestion" } as const;
const REJECT = { name: "Reject suggestion" } as const;
const NEXT = "The boats wait outside.";

interface Seed {
  readonly artifact: string;
  readonly key: string;
  readonly suggestion: Comment;
  readonly others: readonly Comment[];
}

async function seedSuggestion(
  spec = `:::requirement{#r-port}\nThe port closes early on Fridays. ${NEXT}\n:::\n`,
  ...suggested: readonly (readonly [quote: string, replaceWith: string, reason?: string])[]
): Promise<Seed> {
  await createProject({ key: "SUGG", name: "Suggestions" });
  const issue = await createIssue({
    project: "SUGG",
    spec,
    title: "The port's hours",
  });
  const suggest = ([quote, replaceWith, body = "Say when."]: (typeof suggested)[number]) =>
    createComment(
      issue.key,
      {
        anchor: { artifact: "spec", quote },
        body,
        suggestion: { replace_with: replaceWith },
      },
      { login: "bob" }
    );
  const [first = ["early", "at noon"], ...rest] = suggested;
  const suggestion = await suggest(first);
  const others: Comment[] = [];
  for (const other of rest) others.push(await suggest(other));
  return { artifact: issue.primary_artifact_id, key: issue.key, others, suggestion };
}

async function watchPlaces(page: Page, watched: readonly string[]) {
  const seen = await page.evaluateHandle((selectors) => {
    const accepts = new Set<number>();
    const places = new Set<string>();
    const shown = (selector: string) =>
      [...document.querySelectorAll(selector)].filter((one) => one.getClientRects().length > 0);
    const look = () => {
      accepts.add(shown('button[aria-label="Accept suggestion"]').length);
      places.add(
        selectors
          .flatMap((selector) =>
            shown(selector).map((one) => {
              const { height, width, x, y } = one.getBoundingClientRect();
              return `${selector} at ${x}, ${y}: ${width} x ${height}`;
            })
          )
          .join("\n")
      );
      requestAnimationFrame(look);
    };
    look();
    return { accepts, places };
  }, watched);
  return async (offered: readonly number[]) => {
    const { accepts, places } = await seen.evaluate((looks) => ({
      accepts: [...looks.accepts],
      places: [...looks.places],
    }));
    expect(accepts, "how many suggestions offered Accept").toEqual(offered);
    expect(places.slice(1), `where else they stood than\n${places[0]}`).toEqual([]);
    expect(places[0]?.split("\n")).toHaveLength(watched.length * Math.max(...offered));
  };
}

interface Place {
  readonly cards: number;
  readonly name: string;
  readonly open: (page: Page, seed: Seed) => Promise<Locator>;
  readonly still: readonly string[];
}

const PLACES: readonly Place[] = [
  {
    cards: 3,
    name: "the card beside the document",
    open: async (page, { key, suggestion }) => {
      await page.goto(buildIssuePath({ key, kind: "spec" }));
      const phone = (page.viewportSize()?.width ?? 0) < 600;
      await setSheet(page, phone ? "iphone" : "chromium", true);
      return marginCard(page, suggestion.id);
    },
    still: ["[data-margin-item]", 'button[aria-label="Reject suggestion"]'],
  },
  {
    cards: 1,
    name: "the Threads tab",
    open: async (page, { key, suggestion }) => {
      await page.goto(
        `${buildIssuePath({ key, kind: "threads", record: suggestion.id })}?threads=1`
      );
      return page.locator(`[data-inbox-thread-turn="${suggestion.id}"]`);
    },
    still: [
      "[data-inbox-thread-turn]",
      '[data-inbox-thread-turn] button[aria-label="Pin"]',
      '[data-inbox-thread-turn] button[aria-label="Reject suggestion"]',
    ],
  },
];

for (const { cards, name, open, still } of PLACES) {
  // SLOW(>=2s): the document opens, a second writer changes it, and the accept changes it again.
  test(`${name} shows the sentence an accept changes with its words marked, follows a rewrite of it, and Accept changes exactly that sentence`, async ({
    page,
  }) => {
    const seed = await seedSuggestion();
    const place = await open(page, seed);
    const accept = place.getByRole("button", ACCEPT);
    await expect(accept).toHaveAccessibleDescription(
      "The port closes removed early added at noon on Fridays."
    );
    await expect(place.locator("del")).toHaveText("early");
    await expect(place.locator("ins")).toHaveText("at noon");
    await expect(place).not.toContainText(NEXT);
    await expect(place.getByRole("link", { name: "Open in document" })).toHaveCount(0);
    const scan = await new AxeBuilder({ page })
      .include(
        name === "the Threads tab"
          ? `[data-inbox-thread-turn="${seed.suggestion.id}"]`
          : `[data-margin-item="${seed.suggestion.id}"]`
      )
      .analyze();
    expect(scan.violations).toEqual([]);

    await editArtifact(
      seed.artifact,
      { ops: [{ find: "on Fridays", op: "replace", with: "on the last day of each month" }] },
      { login: "bob" }
    );
    await expect(accept).toHaveAccessibleDescription(
      "The port closes removed early added at noon on the last day of each month."
    );
    await accept.click();
    await expect(accept).toHaveCount(0);
    await expect
      .poll(async () => (await getArtifactText(seed.artifact)).markdown)
      .toContain(`The port closes at noon on the last day of each month. ${NEXT}`);
  });

  for (const [width, height] of [
    [1440, 900],
    [390, 844],
  ] as const) {
    // SLOW(>=2s): the document opens, a second person types in it, and it loses and finds its connection.
    test(`${name} offers Accept only where it holds, and moves no card and no button at ${width} px`, async ({
      browser,
      page,
    }) => {
      const seed = await seedSuggestion(
        "The port closes early. The boat is red. The pier is short.\n",
        ["early", "late"],
        ["red", "blue"],
        ["short", "long"]
      );
      await page.setViewportSize({ height, width });
      const transport = await documentTransport(page);
      await page.clock.install();
      const place = await open(page, seed);
      const accept = page.getByRole("button", ACCEPT);
      const first = place.getByRole("button", ACCEPT);
      await expect(accept).toHaveCount(cards);
      const bob = await asUser(browser, "bob");
      const writer = await bob.newPage();
      await writer.goto(buildIssuePath({ key: seed.key, kind: "spec" }));
      await expect(documentEditor(writer)).toContainText("The port closes early");

      const typed = await watchPlaces(page, still);
      await placeCaret(writer, "after", "ear");
      await writer.keyboard.type("l");
      await expect(first).toHaveAccessibleDescription("The port closes removed earlly added late.");
      await typed([cards, cards - 1]);

      const lost = await watchPlaces(page, still);
      transport.hold();
      await transport.sever();
      await expect(accept).toHaveCount(0);
      await transport.release();
      await page.clock.fastForward(RECONNECT_SPREAD_MS);
      await expect(accept).toHaveCount(cards);
      await lost([cards, 0]);
      await bob.close();
    });
  }
}

const seenText = (element: Element) => (element as HTMLElement).innerText;

async function expectSentences(page: Page, described: readonly string[]) {
  const accepts = page.getByRole("button", ACCEPT);
  await expect(accepts).toHaveCount(described.length);
  for (const [nth, words] of described.entries()) {
    const accept = accepts.nth(nth);
    await expect(accept).toHaveAccessibleDescription(words);
    const sentence = await accept.getAttribute("aria-describedby");
    await expect(page.locator(`[id="${sentence}"]`)).toBeVisible();
  }
}

for (const [width, height] of [
  [1440, 900],
  [390, 844],
] as const) {
  // SLOW(>=2s): a second person signs in, and the document opens beside two cards that are each opened and edited.
  test(`every Accept beside the document stands with its sentence, folded, opened and while its author edits the comment, at ${width} px`, async ({
    browser,
  }) => {
    const { key, others, suggestion } = await seedSuggestion(
      "The port  closes early on Fridays.\n",
      ["  ", "", "Suggested replacement."],
      ["early", "at noon"]
    );
    const described = [
      "The port removed white space closes early on Fridays.",
      "The port closes removed early added at noon on Fridays.",
    ];
    const author = await asUser(browser, "bob", { viewport: { height, width } });
    const page = await author.newPage();
    await page.goto(buildIssuePath({ key, kind: "spec" }));
    const phone = width < 600;
    await setSheet(page, phone ? "iphone" : "chromium", true);

    for (const [nth, { id }] of [suggestion, ...others].entries()) {
      await expectSentences(page, described);
      const card = marginCard(page, id);
      const beside = phone ? described.slice(nth, nth + 1) : described;
      await card.locator("del").click();
      const edit = card.getByRole("button", { exact: true, name: "Edit" });
      await expect(edit).toBeVisible();
      await expectSentences(page, beside);

      await edit.click();
      await expect(card.getByRole("button", { exact: true, name: "Save" })).toBeVisible();
      await expectSentences(page, beside);
      await expect(card.locator("del")).toBeInViewport();
      if (phone) await page.getByRole("button", { exact: true, name: "Back" }).click();
    }
    await author.close();
  });
}

const UNSHOWN =
  "something that the suggestion does not show, such as other words or a picture, stands between its words, and accepting it would remove that";
const PARAGRAPH = "The harbour office moved its closing hour last spring. ".repeat(8).trim();

async function expectUncovered(part: Locator, what: string) {
  await expect
    .poll(
      () =>
        part.evaluate((element) => {
          const lines = [...element.getClientRects()];
          return (
            lines.length > 0 &&
            lines.every(({ height, left, top, width }) =>
              element.contains(document.elementFromPoint(left + width / 2, top + height / 2))
            )
          );
        }),
      `${what} lies on the screen with nothing over it`
    )
    .toBe(true);
}

async function refuse(page: Page, id: string, act: "accept" | "reject", error: string) {
  await page.route(`**/api/v1/comments/${id}/${act}`, (route) =>
    route.fulfill({ json: { code: "CONFLICT", error }, status: 409 })
  );
}

for (const [width, height] of [
  [1440, 900],
  [390, 844],
] as const) {
  // SLOW(>=2s): three suggestions open in turn, and two acts on each are refused.
  test(`in the Threads tab the note of a refused Accept or Reject stands under the sentence, covers and moves none of it, at ${width} px`, async ({
    browser,
  }) => {
    const { key, others, suggestion } = await seedSuggestion(
      "The port closes early. The boat is red. The pier is short.\n",
      ["early", "at noon", "Suggested replacement."],
      ["red", "blue", "Say when."],
      ["short", "long", PARAGRAPH]
    );
    const alice = await asUser(browser, "alice", {
      hasTouch: width < 600,
      viewport: { height, width },
    });
    const page = await alice.newPage();
    for (const { id } of [suggestion, ...others]) {
      await refuse(page, id, "accept", UNSHOWN);
      await refuse(page, id, "reject", "The comment changed.");
      await page.goto(`${buildIssuePath({ key, kind: "threads", record: id })}?threads=1`);
      const turn = page.locator(`[data-inbox-thread-turn="${id}"]`);
      const sentence = turn.locator("[data-inbox-thread-suggestion]");
      await expect(turn.getByRole("button", ACCEPT)).toBeVisible();
      const places = async () => {
        await nextFrames(page);
        const top = (await turn.boundingBox())?.y ?? Number.NaN;
        const parts = [
          turn.getByRole("button", ACCEPT),
          turn.getByRole("button", REJECT),
          sentence,
        ];
        const boxes = await Promise.all(parts.map((part) => part.boundingBox()));
        return boxes.map((box) => box && { ...box, y: box.y - top });
      };
      const still = await places();
      for (const [named, said, retried] of [
        [ACCEPT, UNSHOWN, "Retry accepting the suggestion"],
        [REJECT, "The comment changed.", "Retry rejecting the suggestion"],
      ] as const) {
        await turn.getByRole("button", named).click();
        const note = turn.locator("[data-inbox-turn-refusal]");
        await expect(note.getByRole("alert")).toHaveText(said);
        await expectUncovered(turn.locator("del"), "the word that goes");
        await expectUncovered(turn.locator("ins"), "the word that comes");
        await expectUncovered(note.getByRole("alert"), "the note");
        await expectUncovered(note.getByRole("button", { name: retried }), "Retry");
        expect(await places(), `${named.name} refused`).toEqual(still);
        await note.getByRole("button", { exact: true, name: "Discard" }).click();
        await expect(note).toHaveCount(0);
        await expect(sentence).toBeInViewport({ ratio: 1 });
        expect(await places(), `${named.name} discarded`).toEqual(still);
      }
    }
    await alice.close();
  });
}

for (const [width, height] of [
  [1440, 900],
  [390, 844],
] as const) {
  // SLOW(>=2s): the document opens beside a long thread.
  test(`a suggestion opened in the Threads tab shows Accept and the whole sentence together, before a reason longer than the pane, at ${width} px`, async ({
    browser,
  }) => {
    const { key, suggestion } = await seedSuggestion(undefined, [
      "early",
      "at noon",
      Array.from({ length: 12 }, (_, nth) => `Reason ${nth + 1}. ${PARAGRAPH}`).join("\n\n"),
    ]);
    const alice = await asUser(browser, "alice", {
      hasTouch: width < 600,
      viewport: { height, width },
    });
    const page = await alice.newPage();
    await page.goto(`${buildIssuePath({ key, kind: "threads", record: suggestion.id })}?threads=1`);
    const turn = page.locator(`[data-inbox-thread-turn="${suggestion.id}"]`);
    await expectUncovered(turn.getByRole("button", ACCEPT), "Accept");
    await expect(turn.getByText("Reason 12.")).not.toBeInViewport();
    await expect(turn.locator("[data-inbox-thread-suggestion]")).toBeInViewport({ ratio: 1 });
    await expectUncovered(turn.locator("del"), "the word that goes");
    await expectUncovered(turn.locator("ins"), "the word that comes");
    await alice.close();
  });
}

// SLOW(>=2s): a long document opens, and two refused acts scroll the pane.
test("the note of a refused Accept scrolls into view where the sentence starts or ends below the edge of the pane", async ({
  browser,
}) => {
  const paragraphs = Array.from({ length: 6 }, () => PARAGRAPH);
  const { key, suggestion } = await seedSuggestion(
    `${[...paragraphs, "The port closes early."].join("\n\n")}\n`,
    ["early", PARAGRAPH]
  );
  const alice = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 844, width: 390 },
  });
  const page = await alice.newPage();
  await refuse(page, suggestion.id, "accept", UNSHOWN);
  await page.goto(`${buildIssuePath({ key, kind: "threads", record: suggestion.id })}?threads=1`);
  const turn = page.locator(`[data-inbox-thread-turn="${suggestion.id}"]`);
  const sentence = turn.locator("[data-inbox-thread-suggestion]");
  const pane = page.getByTestId("inbox-pane-scroller");
  const accept = turn.getByRole("button", ACCEPT);
  await expect(accept).toBeVisible();
  const belowPane = async (edge: "end" | "start") => {
    await nextFrames(page);
    const [port, words] = await Promise.all([pane.boundingBox(), sentence.boundingBox()]);
    if (port === null || words === null) throw new Error("the pane or the sentence is not drawn");
    return Math.round(words.y + (edge === "end" ? words.height : 0) - port.y - port.height);
  };
  for (const edge of ["end", "start"] as const) {
    await pane.evaluate(
      (scroller, by) => scroller.scrollBy({ behavior: "instant", top: by }),
      (await belowPane(edge)) - 4
    );
    expect(await belowPane(edge), `the ${edge} of the sentence below the pane`).toBe(4);
    await expectUncovered(accept, "Accept");

    await accept.click();
    const note = turn.locator("[data-inbox-turn-refusal]");
    const discard = note.getByRole("button", { exact: true, name: "Discard" });
    await expect(note.getByRole("alert")).toHaveText(UNSHOWN);
    await expect(note).toBeInViewport({ ratio: 1 });
    await expectUncovered(discard, "Discard");
    await discard.click();
    await expect(note).toHaveCount(0);
  }
  await alice.close();
});

// SLOW(>=2s): the document opens, and its sheet opens at four heights of the window.
test("at 390 px the sheet opens where its list ends just below the text's own place, and its card stands at the top of the list", async ({
  page,
}) => {
  const { key, suggestion } = await seedSuggestion(
    `${"A line above.\n\n".repeat(8)}The port closes early.\n`,
    ["early", "at noon"]
  );
  const width = 390;
  const tall = 1_200;
  await page.setViewportSize({ height: tall, width });
  await page.goto(buildIssuePath({ key, kind: "spec" }));
  const list = page.getByRole("region", { name: "Anchored comments" });
  const card = marginCard(page, suggestion.id);
  const belowListTop = async (one: Locator) => {
    await nextFrames(page);
    return list.evaluate(
      (top, element) =>
        (element?.getBoundingClientRect().top ?? NaN) - top.getBoundingClientRect().top,
      await one.elementHandle()
    );
  };
  await setSheet(page, "iphone", true);
  await expect(card).toBeVisible();
  const text = documentEditor(page, { behindDialog: true }).getByText("early", { exact: true });
  const meeting = Math.floor(tall + (await belowListTop(text)));
  for (const above of [1, 3, 5]) {
    await setSheet(page, "iphone", false);
    await page.setViewportSize({ height: meeting - above, width });
    await setSheet(page, "iphone", true);
    await expect(card.getByRole("button", ACCEPT)).toBeVisible();
    expect(await belowListTop(card)).toBe(0);
  }
});

// SLOW(>=2s): the document opens, and an accept changes it.
test("two spaces that become one stand on the card as signs, and the accept leaves one space", async ({
  page,
}) => {
  const { artifact, key, suggestion } = await seedSuggestion("The port  closes at noon.\n", [
    "  ",
    " ",
  ]);
  await page.goto(buildIssuePath({ key, kind: "spec" }));
  const card = marginCard(page, suggestion.id);
  await expectSentences(page, ["The port removed white space added white space closes at noon."]);
  await expect(card.locator("del")).toContainText("␣␣");
  await expect(card.locator("ins")).toContainText("␣");

  await card.getByRole("button", ACCEPT).click();
  await expect
    .poll(async () => (await getArtifactText(artifact)).markdown)
    .toBe("The port closes at noon.\n");
});

// SLOW(>=2s): the document opens, and an accept changes it.
test("two spaces between quoted words stand on the card, and the accept leaves one space", async ({
  page,
}) => {
  const { artifact, key, suggestion } = await seedSuggestion("The port  closes at noon.\n", [
    "port  closes",
    "port closes",
  ]);
  await page.goto(buildIssuePath({ key, kind: "spec" }));
  const card = marginCard(page, suggestion.id);
  await expectSentences(page, ["The removed port closes added port closes at noon."]);
  expect(await card.locator("del").evaluate(seenText)).toBe("port  closes");
  expect(await card.locator("ins").evaluate(seenText)).toBe("port closes");

  await card.getByRole("button", ACCEPT).click();
  await expect
    .poll(async () => (await getArtifactText(artifact)).markdown)
    .toBe("The port closes at noon.\n");
});

// SLOW(>=2s): the document opens, and three accepts change it.
test("in a code block a card shows each character that the accept writes or takes out", async ({
  page,
}) => {
  const { artifact, key, others, suggestion } = await seedSuggestion(
    "```\nport.init(\n)\n```\n",
    ["init", "__init__"],
    ["\n", ""],
    [")", "  # noon\n)"]
  );
  await page.goto(buildIssuePath({ key, kind: "spec" }));
  await expectSentences(page, [
    "port. removed init added __init__(",
    "port.init( removed U+000A)",
    "removed ) added # noon )",
  ]);
  const comes = marginCard(page, others[1]?.id ?? "").locator("ins");
  expect(await comes.evaluate(seenText)).toBe("  # noon\n)");

  for (const { id } of [suggestion, ...others]) {
    await marginCard(page, id).getByRole("button", ACCEPT).click();
    await expect(marginCard(page, id).getByRole("button", ACCEPT)).toHaveCount(0);
  }
  await expect
    .poll(async () => (await getArtifactText(artifact)).markdown)
    .toBe("```\nport.__init__(  # noon\n)\n```\n");
});

// SLOW(>=2s): the document opens, and two accepts change it.
test("where an accept joins two sentences or two lines of code, the card shows both", async ({
  page,
}) => {
  const { artifact, key, others, suggestion } = await seedSuggestion(
    "The port closes. The boat waits. The pier is short.\n\n```\nsafe\n// note\nrun()\nstay\n```\n",
    ["closes. ", "closes, and "],
    ["\n// note\n", ""]
  );
  await page.goto(buildIssuePath({ key, kind: "spec" }));
  await expectSentences(page, [
    "The port removed closes. added closes, and The boat waits.",
    "safe removed // note run()",
  ]);

  for (const { id } of [suggestion, ...others]) {
    await marginCard(page, id).getByRole("button", ACCEPT).click();
    await expect(marginCard(page, id).getByRole("button", ACCEPT)).toHaveCount(0);
  }
  await expect
    .poll(async () => (await getArtifactText(artifact)).markdown)
    .toBe("The port closes, and The boat waits. The pier is short.\n\n```\nsaferun()\nstay\n```\n");
});

const ELSEWHERE: readonly {
  readonly name: string;
  readonly newer?: true;
  readonly open: (page: Page, seed: Seed) => Promise<Locator>;
}[] = [
  {
    name: "a card in the Conversation, reached from the document inside one page,",
    open: async (page, { key, suggestion }) => {
      await page.goto(buildIssuePath({ key, kind: "spec" }));
      await expect(page.getByRole("button", ACCEPT)).toBeVisible();
      await page.getByRole("tab", { name: "Conversation" }).click();
      return page.locator(`[data-turn="comment:${suggestion.id}"]`);
    },
  },
  {
    name: "a card in the Comments column beside the Conversation",
    open: async (page, { key, suggestion }) => {
      await page.goto(buildIssuePath({ key, kind: "conversation" }));
      const margin = page.getByRole("complementary", { name: "Review margin" });
      await margin.getByRole("tab", { name: "Comments" }).click();
      return margin.locator(`[data-margin-item="${suggestion.id}"]`);
    },
  },
  {
    name: "a card beside a row of the newer page",
    newer: true,
    open: async (page, { key, suggestion }) => {
      await gotoIssue(page, `/issues/${key}/comments/${suggestion.id}`);
      return nodeRow(page, "spec#b-r-port").locator(
        `[data-text-margin] [data-margin-item="${suggestion.id}"]`
      );
    },
  },
  {
    name: "the Details of the newer page",
    newer: true,
    open: (page, { key, suggestion }) => rowFacts(page, key, suggestion.id),
  },
];

for (const { name, newer, open } of ELSEWHERE) {
  // SLOW(>=2s): a page with no document opens, and its link then opens the document.
  test(`${name} offers Reject and no Accept, and its link leads to the sentence`, async ({
    page,
  }) => {
    const seed = await seedSuggestion();
    await page.setViewportSize({ height: 900, width: 1770 });
    if (newer === true) await withIssuePage(page.context(), "alice");
    const place = await open(page, seed);
    await expect(place.getByRole("button", { name: /^Reject/ })).toBeVisible();
    await expect(place.getByRole("button", { name: /^Accept/ })).toHaveCount(0);

    await place.getByRole("link", { name: "Open in document" }).click();
    await expect(issuePage(page)).toHaveCount(0);
    await expect(
      marginCard(page, seed.suggestion.id).getByRole("button", ACCEPT)
    ).toHaveAccessibleDescription("The port closes removed early added at noon on Fridays.");
    await expect(marginCard(page, seed.suggestion.id).getByRole("button", REJECT)).toBeVisible();
  });
}
