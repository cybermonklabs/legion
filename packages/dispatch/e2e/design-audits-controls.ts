import { expect, type Page } from "@playwright/test";

import { coveredPresses, type DesignAudit, designFindings, wordsUnder } from "./design-audits";

const ROOT = "[data-audit-root]";

const MOUSE_AUDITS: readonly DesignAudit[] = [
  "controls",
  "spacing",
  "type",
  "icons",
  "overflow",
  "glued",
  "dots",
];

interface Parts {
  button?: string;
  extra?: string;
  gap?: number;
  icon?: number;
  words?: string;
}

function pageOf({
  button = "height: 28px",
  extra = "",
  gap = 8,
  icon = 16,
  words = '<span style="font-size: 12px">Saved · now</span>',
}: Parts = {}): string {
  return `<!doctype html>
<meta content="width=device-width, initial-scale=1" name="viewport" />
<style>
  body { margin: 0; font: 14px/20px sans-serif; }
  button { padding: 0 8px; margin: 0; border: 0; font: inherit; }
</style>
<main data-audit-root style="width: 1000px; padding: 16px">
  <div style="display: flex; gap: ${gap}px; align-items: center">
    <button style="${button}" type="button">Save</button>
    <svg height="${icon}" viewBox="0 0 16 16" width="${icon}"><circle cx="8" cy="8" r="6" /></svg>
    ${words}
  </div>
  ${extra}
</main>`;
}

async function read(page: Page, html: string, audits: readonly DesignAudit[] = MOUSE_AUDITS) {
  await page.setContent(html);
  const found: Partial<Record<DesignAudit, string[]>> = {};
  for (const audit of audits) found[audit] = await designFindings(page, ROOT, audit);
  return found;
}

function fired(found: Partial<Record<DesignAudit, string[]>>): DesignAudit[] {
  return (Object.keys(found) as DesignAudit[]).filter((audit) => (found[audit] ?? []).length > 0);
}

async function readsNothing(page: Page): Promise<void> {
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.setContent(pageOf());
  for (const audit of MOUSE_AUDITS) {
    expect
      .soft(await designFindings(page, "[data-no-such-part]", audit), audit)
      .toEqual(["nothing read: no drawn element matches [data-no-such-part]"]);
  }
  expect
    .soft(await designFindings(page, ROOT, "presses"), "presses")
    .toEqual(["nothing read: the window has no coarse pointer, so no press square stands"]);
  const empty = pageOf().replace(
    /<main data-audit-root[\s\S]*<\/main>/u,
    '<main data-audit-root style="width: 16px; height: 16px"></main>'
  );
  expect.soft(await read(page, empty), "an empty part").toEqual({
    controls: [`nothing read: no drawn control under ${ROOT}`],
    dots: [`nothing read: no drawn words under ${ROOT}`],
    glued: [`nothing read: no drawn words under ${ROOT}`],
    icons: [`nothing read: no drawn icon under ${ROOT}`],
    overflow: [],
    spacing: [],
    type: [`nothing read: no drawn words or field under ${ROOT}`],
  });
}

const FAULTS: readonly { audit: DesignAudit; name: string; parts: Parts; finds: string }[] = [
  {
    audit: "controls",
    finds: '<button> "Save": 40 px, not 28 px',
    name: "a 40 px control at 1440 px",
    parts: { button: "height: 40px" },
  },
  {
    audit: "spacing",
    finds: "columnGap 13px",
    name: "a 13 px gap",
    parts: { gap: 13 },
  },
  {
    audit: "type",
    finds: "font-size 15px",
    name: "15 px text",
    parts: { words: '<span style="font-size: 15px">Saved · now</span>' },
  },
  {
    audit: "overflow",
    finds: "draws 500 px past its box 1000 px wide",
    name: "a 1,500 px box in a 1,000 px column",
    parts: {
      extra: '<div style="width: 1000px"><div style="width: 1500px; height: 8px"></div></div>',
    },
  },
  {
    audit: "overflow",
    finds: "scrolls sideways, 500 px past its box 1000 px wide",
    name: "a 1,000 px column that scrolls a 1,500 px box sideways",
    parts: {
      extra:
        '<div style="width: 1000px; overflow-x: auto"><div style="width: 1500px; height: 8px"></div></div>',
    },
  },
  {
    audit: "overflow",
    finds: "the page scrolls sideways: 560 px past the window's 1440 px",
    name: "a part that runs 2,000 px across the page",
    parts: {
      extra: '<div style="position: absolute; left: 0; width: 2000px; height: 8px"></div>',
    },
  },
  {
    audit: "icons",
    finds: "20 by 20 px",
    name: "a 20 px icon",
    parts: { icon: 20 },
  },
  {
    audit: "glued",
    finds: '"Saved" and "now" drawn',
    name: "two words drawn with no space between them",
    parts: { words: '<span style="font-size: 12px"><b>Saved</b><i>now</i></span>' },
  },
  {
    audit: "dots",
    finds: 'a line starts with "·"',
    name: "a line that starts with a middle dot",
    parts: { words: '<span style="font-size: 12px">Saved<br />· now</span>' },
  },
];

export async function auditControlsWithMouse(page: Page): Promise<void> {
  await page.setViewportSize({ height: 900, width: 1440 });
  expect
    .soft(await read(page, pageOf()), "the clean page")
    .toEqual(Object.fromEntries(MOUSE_AUDITS.map((audit) => [audit, []])));
  for (const { audit, finds, name, parts } of FAULTS) {
    const found = await read(page, pageOf(parts));
    expect.soft(fired(found), `${name}: the audits it fails`).toEqual([audit]);
    expect
      .soft((found[audit] ?? []).join("\n"), `${name}: what the ${audit} audit finds`)
      .toContain(finds);
  }
  await readsNothing(page);
  await inlinePadding(page);
  await wordsUnderANote(page);
}

async function wordsUnderANote(page: Page): Promise<void> {
  const note = page.getByRole("status");
  const panel = (inside: string) => `<!doctype html>
<style>
  body { margin: 0; font: 14px/20px sans-serif; }
  p { position: absolute; margin: 0; }
</style>
<p style="top: 880px">Behind</p>
<p style="top: 910px">Behind and lower</p>
<div style="position: fixed; inset: 0; overflow: auto; background: white">
  <div style="height: 908px"></div>
  <div style="position: relative">${inside}</div>
</div>`;
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.setContent(panel('<span role="status">Copy failed</span>'));
  expect(await wordsUnder(note), "a note below the window, over the page behind its panel").toEqual(
    []
  );
  await page.setContent(
    panel('<span>Under</span><span role="status" style="position: absolute; left: 0">Copied</span>')
  );
  expect(await wordsUnder(note), "a note below the window, over a word of its panel").toEqual([
    "Under",
  ]);
  await page.setContent(panel('<span role="status" style="position: fixed">Copied</span>'));
  expect(await wordsUnder(note), "a note that no scroll brings into the window").toEqual([
    "nothing read: the note stands outside the window",
  ]);
}

async function inlinePadding(page: Page): Promise<void> {
  await page.setViewportSize({ height: 900, width: 1440 });
  const prose = (inside: string) =>
    pageOf({ extra: `<p style="margin: 0">See ${inside} now.</p>` });
  const offLine = await read(page, prose('<a href="#x" style="padding-block: 1.6px">CORE-1</a>'));
  expect.soft(fired(offLine), "an inline link padded above and below").toEqual([]);
  const sides = await read(page, prose('<a href="#x" style="padding-inline: 1.6px">CORE-1</a>'));
  expect.soft(fired(sides), "an inline link padded at its sides").toEqual(["spacing"]);
  expect.soft((sides.spacing ?? []).join("\n"), "its finding").toContain("paddingLeft 1.6px");
  const box = await read(
    page,
    prose('<span style="display: inline-block; padding-block: 1.6px">CORE-1</span>')
  );
  expect.soft(fired(box), "an inline box padded above and below").toEqual(["spacing"]);
  expect.soft((box.spacing ?? []).join("\n"), "its finding").toContain("paddingTop 1.6px");
}

const BAR_SEARCH = (wrapper: string, height = 36) =>
  `<span class="${wrapper}" data-search-wrapper="" style="display: block; position: relative; margin-top: 8px; height: ${height}px; width: 160px"><input aria-label="Search" style="position: absolute; inset-inline: -1px; top: 50%; translate: 0 -50%; width: calc(100% + 2px); height: 44px; border: 0; padding: 0 8px; font-size: 16px" type="search" /></span>`;

export async function auditControlsWithFinger(page: Page): Promise<void> {
  const audits: readonly DesignAudit[] = ["presses", ...MOUSE_AUDITS];
  const narrow = (html: string) => html.replace("width: 1000px; padding: 16px", "padding: 16px");
  const bar = (wrapper: string, height?: number) =>
    narrow(
      `${PRESS_SQUARE_STYLE}${pageOf({
        button: "height: 36px",
        extra: BAR_SEARCH(wrapper, height),
      }).replace("<button ", '<button class="ds-control" ')}`
    );
  expect.soft(fired(await read(page, bar("bar-control"), audits)), "the 36 px wrapper").toEqual([]);
  const tall = await read(page, bar("bar-control", 40), audits);
  expect.soft(fired(tall), "the 40 px wrapper").toEqual(["controls"]);
  expect
    .soft((tall.controls ?? []).join("\n"), "the 40 px wrapper's finding")
    .toContain("<span[data-search-wrapper]>: 40 px, not 36 px");
  const outside = await read(page, bar("search-wrapper"), audits);
  expect.soft(fired(outside), "the field outside the wrapper").toEqual(["controls"]);
  expect
    .soft((outside.controls ?? []).join("\n"), "the field outside the wrapper's finding")
    .toContain('<input[aria-label="Search"]>: 44 px, not 36 px');
  await pressSquares(page);
}

const PRESS_SQUARE_STYLE = `<style>
  .ds-control { position: relative; }
  .ds-control::before {
    content: ""; position: absolute; left: 50%; top: 50%;
    width: max(100%, 44px); height: max(100%, 44px); transform: translate(-50%, -50%);
  }
</style>`;

const PRESS_AREA_KINDS = [
  { hook: 'class="ds-control"', name: "a control of the app", side: "before" },
  { hook: 'class="ds-press"', name: "a pressed box of the app", side: "before" },
  {
    hook: 'class="any-pointer-coarse:before:min-w-[min(44px,2.75rem)]"',
    name: "a control of the package",
    side: "before",
  },
  { hook: "", name: "a control in a control row", row: "control-row", side: "after" },
  { hook: 'data-list-group-toggle=""', name: "a group's toggle", side: "after" },
  { hook: 'class="max-md:after:w-11"', name: "a priority's chip", side: "after" },
] as const;

async function pressAreaKinds(page: Page): Promise<void> {
  const wide = '<span style="display: block; width: 60px; height: 8px"></span>';
  for (const kind of PRESS_AREA_KINDS) {
    for (const [box, overflow, finding] of [
      ["a plain box", "visible", /draws \d+ px past its box 36 px wide/u],
      ["a scroll box", "auto", /scrolls sideways, \d+ px past its box 36 px wide/u],
    ] as const) {
      const named = `${kind.name} in ${box}`;
      const row = "row" in kind ? kind.row : "";
      const drawn = (inside = "") => `<!doctype html>
<style>
  button { position: relative; height: 36px; width: 36px; padding: 0; border: 0; }
  button::${kind.side} {
    content: ""; position: absolute; left: 50%; top: 50%;
    width: 44px; height: 44px; transform: translate(-50%, -50%);
  }
</style>
<main data-audit-root><div data-control="${row}" style="overflow-x: ${overflow}; width: 36px"><button aria-label="Close" ${kind.hook} type="button">${inside}</button></div></main>`;
      await page.setContent(drawn());
      const past = await page
        .getByRole("button")
        .evaluate((button) => (button.parentElement?.scrollWidth ?? 0) - 36);
      expect(past, `${named}: px its press area reaches past the box`).toBe(4);
      expect(await designFindings(page, ROOT, "overflow"), named).toEqual([]);
      await page.setContent(drawn(wide));
      expect(
        (await designFindings(page, ROOT, "overflow")).join("\n"),
        `${named}, with 60 px inside`
      ).toMatch(finding);
    }
  }
}

async function pressSquares(page: Page): Promise<void> {
  const control = pageOf({ button: "height: 36px" }).replace(
    "<button ",
    '<button class="ds-control" '
  );
  const audits: readonly DesignAudit[] = ["presses", ...MOUSE_AUDITS];
  const narrow = (html: string) => html.replace("width: 1000px; padding: 16px", "padding: 16px");
  const clean = await read(page, narrow(`${PRESS_SQUARE_STYLE}${control}`), audits);
  expect(fired(clean)).toEqual([]);
  const bare = await read(page, narrow(control), audits);
  expect(fired(bare)).toEqual(["presses"]);
  expect((bare.presses ?? []).join("\n")).toContain("presses on its 44 px square miss it");
  await page.setContent(
    `<div style="display: grid; padding: 16px">
      <button style="height: 36px">Above</button>
      <button style="height: 36px" id="middle">Middle</button>
      <button style="height: 36px">Below</button>
    </div>`
  );
  expect((await designFindings(page, "#middle", "presses")).join("\n")).toContain(
    "presses on its 44 px square miss it"
  );
  const short = await read(
    page,
    narrow(`${PRESS_SQUARE_STYLE}${control.replace("height: 36px", "height: 28px")}`),
    audits
  );
  expect(fired(short)).toEqual(["controls"]);
  const plain = await read(page, narrow(pageOf({ button: "height: 36px" })), audits);
  expect(fired(plain)).toEqual(["presses"]);
  expect((plain.presses ?? []).join("\n")).toContain("presses on its 44 px square miss it");
  await page.setContent(
    narrow(
      `${PRESS_SQUARE_STYLE}${pageOf().replace(
        /<button [^>]*>Save<\/button>/u,
        '<label class="ds-control" style="display: inline-flex; height: 36px"><input aria-label="Name" style="height: 36px; width: 120px; border: 0; padding: 0 8px; font-size: 14px" /></label>'
      )}`
    )
  );
  expect(await designFindings(page, ROOT, "presses")).toEqual([]);
  const square = (inside = "") =>
    narrow(
      `${PRESS_SQUARE_STYLE}${control.replace(
        "Save</button>",
        `Save</button><button aria-label="Close" class="ds-control" data-design-focus="" style="height: 36px; width: 36px" type="button">${inside}</button>`
      )}`
    ).replace("gap: 8px", "gap: 12px");
  expect(fired(await read(page, square(), audits)), "a 36 px square's press area").toEqual([]);
  const wide = await read(
    page,
    square('<span style="display: block; width: 60px; height: 8px"></span>'),
    audits
  );
  expect(fired(wide), "a box wider than its 36 px square").toEqual(["overflow"]);
  expect((wide.overflow ?? []).join("\n")).toMatch(/draws \d+ px past its box 36 px wide/u);
  await pressAreaKinds(page);
  const reaching = `<style>
  .reach::before { left: -12px; right: 0; width: auto; transform: translateY(-50%); }
</style>`;
  const covered = await read(
    page,
    narrow(
      `${PRESS_SQUARE_STYLE}${reaching}${control.replace(
        "Save</button>",
        'Save</button><button class="ds-control reach" style="height: 36px" type="button">Undo</button>'
      )}`
    ),
    audits
  );
  expect(fired(covered)).toEqual(["presses"]);
  expect((covered.presses ?? []).join("\n")).toMatch(
    /<button> "Save": \d+ presses on its own box land on <button> "Undo"'s press square/u
  );
  const pair = `<div style="display: flex; gap: 8px; padding: 16px 0">
    <button class="ds-control" style="height: 36px" type="button">Save</button>
    <button class="ds-control reach" style="height: 36px" type="button">Undo</button>
  </div>`;
  await page.setContent(
    narrow(`${PRESS_SQUARE_STYLE}${reaching}${pageOf({ extra: `${pair}${pair}` })}`)
  );
  expect(await coveredPresses(page, ROOT), "one press area over two like controls").toEqual([
    expect.stringMatching(/"Save": \d+ presses on its own box land on .+ \(2 times\)$/u),
  ]);
  await page.setContent(narrow(pageOf().replace(/<button [^>]*>Save<\/button>/u, "")));
  expect(await designFindings(page, ROOT, "presses")).toEqual([
    `nothing read: no drawn control under ${ROOT}`,
  ]);
  expect(await coveredPresses(page, ROOT)).toEqual([
    `nothing read: no drawn control under ${ROOT}`,
  ]);
}
