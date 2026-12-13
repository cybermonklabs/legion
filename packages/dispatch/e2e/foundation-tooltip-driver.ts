import { expect, type Locator, type Page } from "@playwright/test";

export interface TooltipCaseDeclaration {
  readonly id: string;
  readonly route: string;
  readonly context: "page" | "shell" | "suppressed";
}

export interface TooltipCaseContributor {
  readonly id: string;
  readonly trigger: Locator;
  readonly words: string | RegExp;
}

export interface TooltipCaseSurface {
  readonly trigger: Locator;
  readonly focusTarget: Locator;
  readonly words: string | RegExp;
  readonly reachByKeyboard: () => Promise<void>;
  readonly leaveHover?: () => Promise<void>;
  readonly revealFacts?: () => Promise<Locator>;
  readonly descriptionOwner?: Locator;
  readonly keyboardContributors?: readonly TooltipCaseContributor[];
  readonly unchangedFocusDescription?: string | null;
}

export type TooltipCaseSeed = (page: Page) => Promise<TooltipCaseSurface>;

/** A failed Tab route ends at its original focus, rather than substituting programmatic focus. */
export async function tabTo(
  page: Page,
  target: Locator,
  label: string,
  key: "Tab" | "Shift+Tab" = "Tab"
): Promise<void> {
  await expect(target, `${label}: keyboard target exists`).toHaveCount(1);
  const start = await page.evaluateHandle(() => document.activeElement);
  try {
    do {
      await page.keyboard.press(key);
      if (await target.evaluate((element) => element === document.activeElement)) return;
    } while (!(await page.evaluate((element) => element === document.activeElement, start)));
  } finally {
    await start.dispose();
  }
  throw new Error(`${label}: ${key} returned to its start without reaching the target`);
}

async function readDescriptionLink(
  popup: Locator,
  described: Locator,
  label: string
): Promise<void> {
  const id = await popup.getAttribute("id");
  expect(id, `${label}: caller popup has an id`).toBeTruthy();
  await expect
    .poll(async () => (await described.getAttribute("aria-describedby"))?.split(/\s+/u) ?? [], {
      message: `${label}: actual description owner describes this popup`,
    })
    .toContain(id);
}

async function readPopup(
  page: Page,
  described: Locator,
  words: string | RegExp,
  label: string
): Promise<void> {
  let popupId: string | undefined;
  await expect
    .poll(
      async () => {
        const ids = await described.evaluate((element) =>
          (element.getAttribute("aria-describedby") ?? "").split(/\s+/u).filter((id) => {
            if (id === "" || id === "ref-preview") return false;
            const panel = element.ownerDocument.getElementById(id);
            return (
              panel !== null &&
              panel.hasAttribute("data-anchored-panel") &&
              panel.getAttribute("data-tooltip-mode") !== "keyboard"
            );
          })
        );
        popupId = ids.length === 1 ? ids[0] : undefined;
        return ids.length;
      },
      { message: `${label}: actual trigger describes exactly one caller popup` }
    )
    .toBe(1);
  if (!popupId) throw new Error(`${label}: caller popup has no description target`);
  const popup = page.locator(`[id=${JSON.stringify(popupId)}]`);
  await expect(popup, `${label}: caller popup is visible`).toBeVisible();
  await expect(popup, `${label}: caller popup has the tooltip role`).toHaveRole("tooltip");
  await expect(popup, `${label}: caller popup contains its complete facts`).toHaveText(words);
  await readDescriptionLink(popup, described, label);
}

async function readSharedKeyboardPopup(
  page: Page,
  surface: TooltipCaseSurface,
  label: string
): Promise<void> {
  const owner = surface.descriptionOwner;
  if (owner === undefined) throw new Error(`${label}: shared popup has no actual option owner`);
  const contributors = surface.keyboardContributors;
  if (contributors === undefined || contributors.length === 0) {
    throw new Error(`${label}: shared popup declares no actual contributors`);
  }
  await expect(owner, `${label}: one actual option owns the description`).toHaveCount(1);
  await expect(owner, `${label}: actual active option remains visible`).toBeVisible();
  await expect(owner).toHaveRole("option");
  const optionId = await owner.getAttribute("id");
  if (!optionId) throw new Error(`${label}: active option has no id`);
  await expect(
    surface.focusTarget,
    `${label}: actual focused field names this active option`
  ).toHaveAttribute("aria-activedescendant", optionId);
  const popup = page.getByRole("tooltip");
  await expect(popup, `${label}: exactly one shared keyboard popup`).toHaveCount(1);
  await expect(popup, `${label}: complete shared popup is drawn`).toBeVisible();
  await expect(popup).toHaveAttribute("data-tooltip-mode", "keyboard");
  await expect(popup).toHaveAttribute("data-tooltip-option", optionId);
  await readDescriptionLink(popup, owner, label);
  const facts = popup.locator("[data-tooltip-contributor][data-tooltip-source]");
  const sources: string[] = [];
  for (const contributor of contributors) {
    const name = `${label}: contributor ${contributor.id}`;
    await expect(contributor.trigger, `${name}: actual current pointer trigger exists`).toHaveCount(
      1
    );
    await expect(contributor.trigger, `${name}: actual contributor remains drawn`).toBeVisible();
    await expect(contributor.trigger).toHaveAttribute("data-tooltip-contributor", contributor.id);
    const source = await contributor.trigger.getAttribute("data-tooltip-source");
    if (!source) throw new Error(`${name}: actual current trigger has no source identity`);
    expect(
      sources,
      `${name}: source identity belongs to only one mounted contributor`
    ).not.toContain(source);
    sources.push(source);
    const fact = popup.locator(
      `[data-tooltip-contributor][data-tooltip-source=${JSON.stringify(source)}]`
    );
    await expect(fact, `${name}: shared fact belongs to that actual trigger`).toHaveCount(1);
    await expect(fact, `${name}: complete bound words remain visible`).toBeVisible();
    await expect(fact, `${name}: complete bound words remain unchanged`).toHaveText(
      contributor.words
    );
  }
  await expect(facts, `${label}: every current contribution remains present`).toHaveCount(
    contributors.length
  );
  expect(
    (
      await facts.evaluateAll((nodes) =>
        nodes.map((node) => node.getAttribute("data-tooltip-contributor"))
      )
    ).sort(),
    `${label}: shared popup preserves each independent caller`
  ).toEqual(contributors.map((contributor) => contributor.id).sort());
  const currentSource = await surface.trigger.getAttribute("data-tooltip-source");
  expect(
    sources,
    `${label}: this caller's actual trigger contributes to the shared popup`
  ).toContain(currentSource);
  if (surface.unchangedFocusDescription === undefined) {
    throw new Error(`${label}: shared popup has no pre-opening input-description baseline`);
  }
  expect(
    await surface.focusTarget.getAttribute("aria-describedby"),
    `${label}: shared popup leaves the focused input/editor descriptions unchanged`
  ).toBe(surface.unchangedFocusDescription);
}

export async function driveTooltipCase(
  page: Page,
  declaration: TooltipCaseDeclaration,
  seed: TooltipCaseSeed,
  caller: string
): Promise<void> {
  const label = `${caller} / ${declaration.id} / ${declaration.route} / ${declaration.context}`;
  const surface = await seed(page);
  await expect(surface.trigger, `${label}: seeded caller trigger`).toHaveCount(1);
  await expect(surface.trigger, `${label}: seeded caller is visible`).toBeVisible();
  await page.mouse.move(0, 0);
  await surface.trigger.hover();
  if (declaration.context === "suppressed") {
    // Observe past the foundation's hover delay: an immediate absence would pass a delayed popup.
    await page.waitForTimeout(400);
    await expect(page.getByRole("tooltip"), `${label}: hover remains suppressed`).toHaveCount(0);
  } else {
    await readPopup(page, surface.trigger, surface.words, `${label} / hover`);
  }
  await page.mouse.move(0, 0);
  await surface.leaveHover?.();
  await expect(page.getByRole("tooltip"), `${label}: pointer popup closes`).toHaveCount(0);
  await surface.reachByKeyboard();
  await expect(
    surface.focusTarget,
    `${label}: real keys reach the actual focus owner`
  ).toBeFocused();
  if (declaration.context === "suppressed") {
    await page.waitForTimeout(400);
    await expect(page.getByRole("tooltip"), `${label}: keyboard remains suppressed`).toHaveCount(0);
    expect(
      surface.revealFacts,
      `${label}: keyboard route to full information exists`
    ).toBeDefined();
    if (surface.revealFacts === undefined) throw new Error(`${label}: no keyboard facts route`);
    const facts = await surface.revealFacts();
    await expect(facts, `${label}: keyboard draws all suppressed tooltip facts`).toBeVisible();
    await expect(facts, `${label}: keyboard preserves the complete facts`).toHaveText(
      surface.words
    );
    await expect(page.getByRole("tooltip"), `${label}: Details remains tooltip-free`).toHaveCount(
      0
    );
  } else if (surface.keyboardContributors !== undefined) {
    await readSharedKeyboardPopup(page, surface, `${label} / keyboard`);
  } else {
    await readPopup(
      page,
      surface.descriptionOwner ?? surface.focusTarget,
      surface.words,
      `${label} / keyboard`
    );
  }
  console.log(`c-tooltip executed ${label}`);
}
