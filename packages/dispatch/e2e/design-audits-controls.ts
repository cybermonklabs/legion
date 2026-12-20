/** The design audits' own controls (`e2e/design-audits.ts`): each audit reads small pages this
 *  module writes into the browser with `page.setContent`, so they need no answer at all - no
 *  recording, no server, no seed. A clean page passes every audit, and each seeded fault fails
 *  its own audit and no other. An audit whose clean reading has never been seen to fail proves
 *  nothing, and these are the failures it is seen to report. The rows of
 *  `status-marks.stub.e2e.ts` run them, before they read the app's own surfaces with the same
 *  audits, so that the pull-request lane pays one row for each pointer (its budget,
 *  `e2e/__tests__/pull-request-lane.test.ts`). */
import { expect, type Page } from "@playwright/test";

import { type DesignAudit, designFindings } from "./design-audits";

const ROOT = "[data-audit-root]";

/** The audits a page with a mouse reads: every one but `presses`, which needs a coarse pointer. */
const MOUSE_AUDITS: readonly DesignAudit[] = [
  "controls",
  "spacing",
  "type",
  "icons",
  "overflow",
  "glued",
  "dots",
];

/** The parts of the page each row changes; the clean page takes every default. */
interface Parts {
  /** The style of the page's one button. */
  button?: string;
  /** What stands after the line of controls. */
  extra?: string;
  /** The gap of the line of controls. */
  gap?: number;
  /** The icon's size, in px. */
  icon?: number;
  /** The words after the icon. */
  words?: string;
}

/** A page of one root: a line of a button, an icon and words, in the design language's sizes,
 *  as wide as a 1,000 px column. */
function pageOf({
  button = "height: 28px",
  extra = "",
  gap = 8,
  icon = 16,
  words = '<span style="font-size: 12px">Saved · now</span>',
}: Parts = {}): string {
  // The viewport meta gives a phone's window its own width, not the 980 px a page without one
  // lays out at, so the audits read the phone's width there.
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

/** Each audit's findings on `html`, by audit. */
async function read(page: Page, html: string, audits: readonly DesignAudit[] = MOUSE_AUDITS) {
  await page.setContent(html);
  const found: Partial<Record<DesignAudit, string[]>> = {};
  for (const audit of audits) found[audit] = await designFindings(page, ROOT, audit);
  return found;
}

/** The audits that found anything, so a row says which fired and which stayed quiet. */
function fired(found: Partial<Record<DesignAudit, string[]>>): DesignAudit[] {
  return (Object.keys(found) as DesignAudit[]).filter((audit) => (found[audit] ?? []).length > 0);
}

/** An audit that reads nothing says so, and is no pass. */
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
  // A part that is drawn but holds nothing of an audit's kind - no control, no icon, no words -
  // gives that audit nothing to read, and it says so; the audits of boxes read the box.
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

// The four faults spec R4's audits are held to, and one for each of the script checks besides:
// each page differs from the clean one in its fault alone.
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

// With a mouse at 1440 px: the clean page passes every audit, each fault fails its own audit and no
// other, an audit that reads nothing says so, and an inline link's padding above and below is read
// as its line reads it. Each reading is a soft assertion that names what it reads, so a failure at
// one goes on to the rest.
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
}

// A link in running text pads itself clear of the line above (`.prose a`, `styles.css`): an
// inline box's padding above and below takes no room in its line, so the spacing audit reads its
// padding at its sides alone, and reads every side of a box that takes room.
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

/** The bar's search box as `styles.css` draws it: a wrapper `height` px tall (36 px, the finger's
 *  control height) paints the field, and the field inside is its 44 px press target
 *  (`.bar-control > input.bar-search-input`). */
const BAR_SEARCH = (wrapper: string, height = 36) =>
  `<span class="${wrapper}" data-search-wrapper="" style="display: block; position: relative; height: ${height}px; width: 160px"><input aria-label="Search" style="position: absolute; inset-inline: -1px; top: 50%; translate: 0 -50%; width: calc(100% + 2px); height: 44px; border: 0; padding: 0 8px; font-size: 16px" type="search" /></span>`;

// With a finger at 390 px: the bar's search field reads as the 36 px wrapper that paints it, and a
// 40 px wrapper and the same field outside it each fail the controls audit alone; a 36 px design
// control with its press square passes, and one without it fails the presses audit alone. The
// first part's readings are soft assertions, so a failure there goes on to the second.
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
  // The wrapper is the control: its own height is read, so one that draws 40 px fails.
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

/** The press square a design control draws with a coarse pointer, as `styles.css` draws it. */
const PRESS_SQUARE_STYLE = `<style>
  .ds-control { position: relative; }
  .ds-control::after {
    content: ""; position: absolute; left: 50%; top: 50%;
    width: max(100%, 44px); height: max(100%, 44px); transform: translate(-50%, -50%);
  }
</style>`;

/** With a finger at 390 px, a 36 px design control with its press square passes, and one without
 *  it fails the presses audit alone. */
async function pressSquares(page: Page): Promise<void> {
  const control = pageOf({ button: "height: 36px" }).replace(
    "<button ",
    '<button class="ds-control" '
  );
  const audits: readonly DesignAudit[] = ["presses", ...MOUSE_AUDITS];
  // The clean page's 1,000 px column is wider than the phone: the column here is the window's.
  const narrow = (html: string) => html.replace("width: 1000px; padding: 16px", "padding: 16px");
  const clean = await read(page, narrow(`${PRESS_SQUARE_STYLE}${control}`), audits);
  expect(fired(clean)).toEqual([]);
  const bare = await read(page, narrow(control), audits);
  expect(fired(bare)).toEqual(["presses"]);
  expect((bare.presses ?? []).join("\n")).toContain("presses on its 44 px square miss it");
  const short = await read(
    page,
    narrow(`${PRESS_SQUARE_STYLE}${control.replace("height: 36px", "height: 28px")}`),
    audits
  );
  expect(fired(short)).toEqual(["controls"]);
  // A 36 px icon control's press square stands 4 px past each side of its box (the design's 44 px
  // press square, measured apart from the box it is centred on, `styles.css`'s `.ds-control::after`):
  // the overflow audit reads the box's own content, so that square is no overflow, and a label
  // wider than the box still is.
  const iconControl = control
    .replace('style="height: 36px"', 'style="height: 36px; width: 36px; padding: 0"')
    .replace(">Save</button>", ' aria-label="More">…</button>');
  const icon = await read(page, narrow(`${PRESS_SQUARE_STYLE}${iconControl}`), audits);
  expect.soft(fired(icon), "a 36 px icon control with its 44 px press square").toEqual([]);
  // The same 36 px box with a label that runs past it on one line, unclipped, as real content
  // would: its one `style` holds `white-space: nowrap`. (A second `style` attribute is dropped by
  // the parser, and the label then wrapped inside the box and drew nothing past it.)
  const wideControl = control
    .replace(
      'style="height: 36px"',
      'style="height: 36px; width: 36px; padding: 0; white-space: nowrap; overflow: visible"'
    )
    .replace(">Save</button>", ">Save the issue</button>");
  const wide = await read(page, narrow(`${PRESS_SQUARE_STYLE}${wideControl}`), audits);
  expect
    .soft(fired(wide), "the same control with a label wider than its box")
    .toContain("overflow");
  const past = Number(
    /draws (\d+) px past its box 36 px wide/u.exec((wide.overflow ?? []).join("\n"))?.[1]
  );
  expect.soft(past, "the wider label draws 4 px or more past its box").toBeGreaterThanOrEqual(4);
  // Every control takes the press square, not a design control alone: a plain 36 px button that
  // draws none fails, and a field whose label carries the square passes, since a press on a label
  // is its field's.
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
  // A press on a control's own drawn box is that control's: a sibling whose press square reaches
  // 12 px past its own box, over the control, takes the presses there, though every press on the
  // control's 44 px ring still lands on a control, and that fails the presses audit alone.
  const reaching = `<style>
  .reach::after { left: -12px; right: 0; width: auto; transform: translateY(-50%); }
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
  // A part that draws no control has no press square to read, and the audit says so rather than
  // passing on nothing.
  await page.setContent(narrow(pageOf().replace(/<button [^>]*>Save<\/button>/u, "")));
  expect(await designFindings(page, ROOT, "presses")).toEqual([
    `nothing read: no drawn control under ${ROOT}`,
  ]);
}
