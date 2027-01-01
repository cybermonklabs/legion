import { expect, type Locator, type Page } from "@playwright/test";

export interface Box {
  readonly bottom: number;
  readonly height: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

export async function drawnBox(locator: Locator, what: string): Promise<Box> {
  await expect(locator, what).toBeVisible();
  const box = await locator.boundingBox();
  if (box === null) throw new Error(`${what} is not drawn`);
  if (what === "in the drawer at 390 px the thread's first words") {
    const state = await locator.evaluate((element) => {
      const preview = element.closest("[data-markdown-preview]");
      const chain = [];
      let part: Element | null = element;
      while (part !== null && chain.length < 5) {
        const style = getComputedStyle(part);
        chain.push({
          tag: part.tagName,
          className: part.className,
          box: part.getBoundingClientRect().toJSON(),
          display: style.display,
          overflowX: style.overflowX,
          font: [style.fontFamily, style.fontSize, style.fontWeight],
        });
        part = part.parentElement;
      }
      return {
        viewport: [innerWidth, innerHeight],
        fallback: preview?.hasAttribute("data-markdown-fallback") ?? null,
        pending: preview?.hasAttribute("data-markdown-pending") ?? null,
        fonts: Array.from(document.fonts, ({ family, status, weight }) => ({ family, status, weight })),
        refusal: Boolean(element.closest("[data-inbox-row]")?.querySelector("[data-ask-head-refusal]")),
        chain,
      };
    });
    console.log(`DRAWER_TITLE_GEOMETRY ${JSON.stringify({ box, state })}`);
  }
  return {
    bottom: box.y + box.height,
    height: box.height,
    left: box.x,
    right: box.x + box.width,
    top: box.y,
  };
}

export async function expectWholeReason(card: Locator, at: string, reason: string): Promise<void> {
  const note = card.locator("[data-ask-head-refusal]");
  await expect(note, `${at} the refusal names its reason`).toContainText(reason);
  const cut = await note.evaluate((element) => {
    const words = element.querySelector("p");
    if (words === null) return "the refusal draws no words";
    const over = (part: Element) => {
      const box = part.getBoundingClientRect();
      return {
        down: Math.round(part.scrollHeight - box.height),
        right: Math.round(part.scrollWidth - box.width),
      };
    };
    const hidden = [...element.querySelectorAll("[title]")].map((part) => part.tagName);
    const parts = { note: over(element), words: over(words) };
    const clipped = Object.entries(parts).flatMap(([what, { down, right }]) =>
      down > 1 || right > 1 ? [`${what} is cut by ${right} px across and ${down} px down`] : []
    );
    return [...clipped, ...hidden.map((tag) => `${tag} holds its words in a title`)].join(", ");
  });
  expect(cut, `${at} the refusal draws every word of the reason`).toBe("");
}

export function headBand(card: Locator): Promise<Box> {
  return card
    .locator("[data-ask-card-head]")
    .first()
    .evaluate((head) => {
      const drawn = (part: Element): Element[] =>
        getComputedStyle(part).display === "contents" ? [...part.children].flatMap(drawn) : [part];
      const boxes = drawn(head).map((part) => part.getBoundingClientRect());
      if (boxes.length === 0) throw new Error("the card head draws no box");
      const top = Math.min(...boxes.map((box) => box.top));
      const bottom = Math.max(...boxes.map((box) => box.bottom));
      return {
        bottom,
        height: bottom - top,
        left: Math.min(...boxes.map((box) => box.left)),
        right: Math.max(...boxes.map((box) => box.right)),
        top,
      };
    });
}

export function drawnOver(target: Locator): Promise<string | null> {
  return target.evaluate((element) => {
    const box = element.getBoundingClientRect();
    const hit = document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2);
    if (hit !== null && element.contains(hit)) return null;
    if (hit === null) return "nothing drawn at its centre";
    return hit.closest("[data-ask-head-refusal]") === null ? hit.tagName : "the head's refusal";
  });
}

export async function expectNoteOverTheHead(
  page: Page,
  card: Locator,
  at: string,
  still: readonly { readonly box: Box; readonly part: Locator; readonly what: string }[]
): Promise<Locator> {
  const note = card.locator("[data-ask-head-refusal]");
  const box = await drawnBox(note, `${at} the refusal`);
  const band = await headBand(card);
  const frame = await drawnBox(card, `${at} the card`);
  expect
    .soft(
      {
        bottom: box.bottom <= frame.bottom + 1,
        left: box.left >= band.left - 1,
        right: box.right <= band.right + 1,
        top: box.top >= band.top - 1 && box.top <= band.bottom + 1,
      },
      `${at} the refusal (${JSON.stringify(box)}) hangs from the head band (${JSON.stringify(band)}) and lies inside the card (${JSON.stringify(frame)})`
    )
    .toEqual({ bottom: true, left: true, right: true, top: true });
  for (const { box: drawn, part, what } of still) {
    const now = await drawnBox(part, `${at} ${what}`);
    expect.soft(now, `${at} ${what} stays where it was before the refusal`).toEqual(drawn);
  }
  const option = card.locator("[data-ask-option]").first();
  if ((await option.count()) > 0) {
    expect(
      await drawnOver(option),
      `${at} what stands over the card's first answer control`
    ).toBeNull();
  }
  const buttons = note.getByRole("button");
  const names = await buttons.allInnerTexts();
  expect(names, `${at} the refusal's buttons`).toEqual(["Retry", "Discard"]);
  for (const [index, name] of names.entries()) {
    const button = await drawnBox(buttons.nth(index), `${at} ${name}`);
    expect
      .soft(
        button.top >= box.top - 1 &&
          button.bottom <= box.bottom + 1 &&
          button.left >= box.left - 1 &&
          button.right <= box.right + 1,
        `${at} ${name} (${JSON.stringify(button)}) is drawn whole inside the refusal (${JSON.stringify(box)})`
      )
      .toBe(true);
    expect(await drawnOver(buttons.nth(index)), `${at} what stands over ${name}`).toBeNull();
  }
  const more = card.locator("[data-ask-card-head] [data-ask-more]").first();
  expect(
    await drawnOver(more),
    `${at} what stands over More, with the refusal at ${JSON.stringify(box)}`
  ).toBeNull();
  await more.click();
  const copy = card
    .locator("[data-ask-more-menu]")
    .getByRole("menuitem", { name: /^Copy reference / });
  await expect(copy, `${at} More's Copy reference`).toBeVisible();
  expect(await drawnOver(copy), `${at} what stands over More's Copy reference`).toBeNull();
  await copy.click({ trial: true });
  await page.keyboard.press("Escape");
  await expect(copy, `${at} Escape closes More`).toBeHidden();
  return note;
}
