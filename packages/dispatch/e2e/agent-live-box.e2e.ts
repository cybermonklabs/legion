/** @stack real
 * Dispatch serves the seeded session's live view, with a replayed transcript where a row needs
 * one, whose message box a real browser lays out as a person writes in it: the box is as tall as
 * its draft, from one row up to its cap of 40% of the screen, past which it scrolls inside itself;
 * it keeps the caret's line and the reader's place in view, in the box and in the transcript,
 * follows a change of its width, and leaves its own undo history and an input method's
 * composition as they were. */
import { publishAgentStreamFrame } from "./api";
import { type CDPSession, expect, type Locator, test } from "./textarea-list-test";
import { caret, openBox } from "./textarea-lists";
import { SESSION, seedWritingBoxes } from "./writing-boxes";

/** The screen of most rows. Its height sets the box's `max-h-[40dvh]`, its width the box's
 *  `text-sm`: below 1280 px a textarea takes 16 px type (`web/src/styles.css`). */
const SCREEN = { height: 844, width: 1280 } as const;
/** A wider screen of the same height, so the same cap and the same type. */
const WIDE_SCREEN = { height: 844, width: 1600 } as const;
/** The box's `max-h-[40dvh]` on those screens, in CSS pixels. */
const CAP = 337.6;
/** The box's `min-h-11`, one row of its text and more. */
const ONE_ROW = 44;
/** How far apart two heights may lie and still be one height: the layout's own fractions of a
 *  pixel, as at the cap. */
const HALF_PIXEL = 0.5;

/** The lines the first row types, enough to run past the cap. */
const TYPED_LINES = 20;
/** The lines of a draft past the cap, and the line the rows put the caret on in its middle. */
const DRAFT_LINES = 30;
const MIDDLE_LINE = 14;

/** An input method's reading, and the shorter converted form it then shows and commits, after a
 *  list item's marker: there the box's newline key would continue the list. */
const MARKER = "- ";
const READING = "にほんごにゅうりょく".repeat(24);
const CONVERTED = "日本語入力".repeat(24);
/** The DevTools protocol's modifier bit for Shift. */
const SHIFT = 8;
/** The key code Chromium gives a key an input method takes. */
const INPUT_METHOD_KEY = 229;

/** The turns of a transcript long enough to scroll, how far a reader scrolls back from its end,
 *  and the lines of a draft that makes the box more than that much taller than one row. */
const TURNS = 40;
const SCROLLED_BACK = 100;
const TALL_DRAFT_LINES = 12;

/** A paragraph of words that wraps at the box's width on either screen. */
const WRAPPING = Array(30).fill("wrapping words").join(" ");

/** Two lines of wide letters and of narrow ones, so the narrow line wraps into fewer rows of the
 *  box: each paste row puts one over the other, of the same length or one character longer. */
const WIDE_LINE = Array(20).fill("W".repeat(9)).join(" ");
const NARROW_LINE = Array(20).fill("i".repeat(9)).join(" ");
const NARROW_PASTES = [
  { length: "of the same length", text: NARROW_LINE },
  { length: "one character longer", text: `${NARROW_LINE}i` },
] as const;

/** What the box shows of its draft, read in one task, in CSS pixels. */
interface BoxReading {
  /** Its height on screen. */
  readonly height: number;
  /** The height its text takes in a fresh box of its classes and its width. */
  readonly natural: number;
  /** That height held between the box's `min-height` and `max-height`. */
  readonly fitted: number;
  readonly min: number;
  readonly max: number;
  readonly lineHeight: number;
  readonly paddingBottom: number;
  /** How far its text runs past what it shows: 0 where nothing scrolls inside it. */
  readonly overflow: number;
  readonly scrollTop: number;
  /** The lines of its text, 0 for none. */
  readonly lines: number;
  /** Whether the line its caret is on, the end its selection moves from, shows whole: for a text
   *  whose lines do not wrap. */
  readonly caretInView: boolean;
  readonly selection: readonly [number, number];
  readonly width: number;
  /** The width of the composer's cell the box stands in. */
  readonly slot: number;
}

function readBox(field: Locator): Promise<BoxReading> {
  return field.evaluate((box) => {
    if (!(box instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
    const round = (value: number) => Math.round(value * 100) / 100;
    const style = getComputedStyle(box);
    const bounds = box.getBoundingClientRect();
    // The text's own height, read off a box of the same classes, width and text whose height
    // nothing has set, beside it so that it inherits what the box inherits. It shows nothing and
    // takes no room, and leaves within this task.
    const probe = document.createElement("textarea");
    probe.className = box.className;
    probe.rows = box.rows;
    probe.tabIndex = -1;
    probe.value = box.value;
    Object.assign(probe.style, {
      height: "auto",
      left: "0",
      overflowY: "hidden",
      position: "absolute",
      top: "0",
      visibility: "hidden",
      width: `${bounds.width}px`,
    });
    box.after(probe);
    const natural = probe.scrollHeight + probe.offsetHeight - probe.clientHeight;
    probe.remove();
    const min = Number.parseFloat(style.minHeight);
    const max = Number.parseFloat(style.maxHeight);
    const lineHeight = Number.parseFloat(style.lineHeight);
    const text = box.value;
    const end = box.selectionDirection === "backward" ? box.selectionStart : box.selectionEnd;
    let caretLine = 0;
    let lines = text === "" ? 0 : 1;
    for (let at = text.indexOf("\n"); at !== -1; at = text.indexOf("\n", at + 1)) {
      lines += 1;
      if (at < end) caretLine += 1;
    }
    const caretTop = Number.parseFloat(style.paddingTop) + caretLine * lineHeight;
    return {
      caretInView:
        caretTop >= box.scrollTop - 1 &&
        caretTop + lineHeight <= box.scrollTop + box.clientHeight + 1,
      fitted: round(Math.min(max, Math.max(min, natural))),
      height: round(bounds.height),
      lineHeight,
      lines,
      max: round(max),
      min,
      natural,
      overflow: box.scrollHeight - box.clientHeight,
      paddingBottom: Number.parseFloat(style.paddingBottom),
      scrollTop: round(box.scrollTop),
      selection: [box.selectionStart, box.selectionEnd] as const,
      slot: round(box.parentElement?.getBoundingClientRect().width ?? Number.NaN),
      width: round(bounds.width),
    };
  });
}

function near(one: number, two: number): boolean {
  return Math.abs(one - two) <= HALF_PIXEL;
}

/** Whether the box scrolls inside itself just where its text runs past its cap: not at all, and
 *  from its top, while the text fits under the cap, and once the text runs past it by more than
 *  the pixel a rounding of the cap can hide. */
function scrollsOnlyPastCap(at: BoxReading): boolean {
  if (at.natural <= at.max) return at.overflow <= 0 && at.scrollTop === 0;
  return at.natural - at.max <= 1 || at.overflow > 0;
}

/**
 * Waits until the box is as tall as its text, held between its minimum and its cap (`fitted`),
 * and each of `claims` holds of it, then answers that reading. Until then the poll answers the
 * claims that do not hold and the reading itself, so a failure shows both.
 */
async function expectBox(
  field: Locator,
  message: string,
  claims: (at: BoxReading) => Record<string, boolean>
): Promise<BoxReading> {
  let reading = await readBox(field);
  await expect
    .poll(
      async () => {
        reading = await readBox(field);
        const held = { fits: near(reading.height, reading.fitted), ...claims(reading) };
        const failed = Object.entries(held)
          .filter(([, holds]) => !holds)
          .map(([claim]) => claim);
        return failed.length === 0 ? [] : [...failed, `reading ${JSON.stringify(reading)}`];
      },
      { message }
    )
    .toEqual([]);
  return reading;
}

/** Writes `text` into `field` as a restored draft does, in one write of the box's value. */
async function load(field: Locator, text: string): Promise<void> {
  await field.evaluate((textarea, value) => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")?.set?.call(
      textarea,
      value
    );
    textarea.dispatchEvent(new Event("input", { bubbles: true }));
  }, text);
  await expect(field, "the draft stands in the box").toHaveValue(text);
}

/** `count` short lines that never wrap, `line 1` first. */
function numbered(count: number): string {
  return Array.from({ length: count }, (_, index) => `line ${index + 1}`).join("\n");
}

/** Selects from the caret of `field` to the end of its text. */
async function selectToEnd(field: Locator): Promise<void> {
  await field.evaluate((box) => {
    if (!(box instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
    box.setSelectionRange(box.selectionStart, box.value.length);
  });
}

/** Pastes `text` from the clipboard over the selection of `field`, as a reader's paste does. */
async function paste(field: Locator, text: string): Promise<void> {
  const page = field.page();
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.evaluate((value) => navigator.clipboard.writeText(value), text);
  await field.press("ControlOrMeta+V");
}

/** Sets `words` as an input method's composition, whole, with its caret at their end. */
async function compose(cdp: CDPSession, words: string): Promise<void> {
  await cdp.send("Input.imeSetComposition", {
    selectionEnd: words.length,
    selectionStart: words.length,
    text: words,
  });
}

// SLOW(>=2s): Opens the live view, types twenty lines into its box one at a time and deletes them again, reading the box after each.
test("agent live composer: the box rests one row tall, grows a line at a time up to its 40dvh cap, scrolls inside only past it, and shrinks back to one row as lines go", async ({
  page,
}) => {
  await page.setViewportSize(SCREEN);
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "agent live composer");
  const rest = await expectBox(
    field,
    `at rest the empty box is one row, its ${ONE_ROW} px min-h-11, as wide as its cell, under a ${CAP} px cap`,
    (at) => ({
      asWideAsItsCell: near(at.width, at.slot),
      cap: near(at.max, CAP),
      empty: at.lines === 0,
      oneRow: at.min === ONE_ROW && near(at.height, ONE_ROW),
    })
  );
  await caret(field, 0);
  const heights: number[] = [];
  let previous = rest;
  for (let line = 1; line <= TYPED_LINES; line++) {
    if (line > 1) await page.keyboard.press("Shift+Enter");
    await page.keyboard.type(String(line));
    const before = previous;
    previous = await expectBox(
      field,
      `with ${line} lines typed the box fits them: taller than with ${line - 1} under its cap and its cap's height past it, scrolling inside only past the cap, with the caret's line in view and as wide as its cell`,
      (at) => ({
        asWideAsItsCell: near(at.width, at.slot),
        caretInView: at.caretInView,
        grows:
          at.natural <= at.max ? line === 1 || at.height > before.height : near(at.height, at.max),
        lines: at.lines === line,
        scrollsOnlyPastCap: scrollsOnlyPastCap(at),
      })
    );
    heights.push(previous.height);
  }
  expect(
    {
      reachedCap: near(heights.at(-1) ?? 0, CAP),
      rowsUnderCap: heights.filter((height) => height < CAP - HALF_PIXEL).length >= 10,
    },
    `the box grew under its ${CAP} px cap for ten lines and more, and ${TYPED_LINES} lines took it to the cap: ${heights.join(", ")} px`
  ).toEqual({ reachedCap: true, rowsUnderCap: true });
  for (let left = TYPED_LINES - 1; left >= 0; left--) {
    await field.evaluate((box) => {
      if (!(box instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
      box.setSelectionRange(Math.max(0, box.value.lastIndexOf("\n")), box.value.length);
    });
    await page.keyboard.press("Backspace");
    const before = previous;
    previous = await expectBox(
      field,
      `with the last line deleted and ${left} left the box fits them: one row for one line or none, its cap's height past the cap and shorter than with ${left + 1} under it, scrolling inside only past the cap`,
      (at) => ({
        asWideAsItsCell: near(at.width, at.slot),
        caretInView: at.caretInView,
        lines: at.lines === left,
        scrollsOnlyPastCap: scrollsOnlyPastCap(at),
        shrinks:
          left <= 1
            ? near(at.height, ONE_ROW)
            : at.natural <= at.max
              ? at.height < before.height
              : near(at.height, at.max),
      })
    );
  }
  await expect(field, "every line is deleted").toHaveValue("");
  expect(previous.height, "the emptied box is one row again, as at rest").toBe(rest.height);
});

// SLOW(>=2s): Opens the live view, loads a word that wraps onto a third row, and types a space inside it.
test("agent live composer: a space typed inside a wrapped word, which lets its first letters up a row, makes the box a row shorter", async ({
  page,
}) => {
  await page.setViewportSize(SCREEN);
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "agent live composer");
  // The fewest letters after `x ` that run onto a third row at the box's width: the word starts a
  // row of its own and breaks, and once a space follows its first letters those go up to the first
  // row, and the rest fits in one row below it. Each count is read as the box's text height.
  const most = 2000;
  const natural = async (text: string) => {
    await load(field, text);
    return (await readBox(field)).natural;
  };
  const draft = (letters: number) => `x ${"b".repeat(letters)}`;
  const threeRows = await natural("x\nb\nb");
  expect(
    await natural(draft(most)),
    `${most} letters after "x " run onto a third row at the box's width`
  ).toBeGreaterThanOrEqual(threeRows);
  let fewer = 0;
  let letters = most;
  while (letters - fewer > 1) {
    const middle = Math.floor((fewer + letters) / 2);
    if ((await natural(draft(middle))) >= threeRows) letters = middle;
    else fewer = middle;
  }
  const lead = 5;
  await load(field, draft(letters));
  const wrapped = await expectBox(
    field,
    `"x " and ${letters} letters, which wrap onto a third row, fit in the box`,
    (at) => ({ threeRows: near(at.natural, threeRows), underCap: at.natural < at.max })
  );
  await caret(field, `x ${"b".repeat(lead)}`.length);
  await page.keyboard.type(" ");
  await expect(field).toHaveValue(`x ${"b".repeat(lead)} ${"b".repeat(letters - lead)}`);
  await expectBox(
    field,
    `a space after the word's first ${lead} letters takes them up to the first row, and the box is a row shorter`,
    (at) => ({
      oneRowShorter:
        near(wrapped.natural - at.natural, at.lineHeight) &&
        near(wrapped.height - at.height, at.lineHeight),
    })
  );
});

// SLOW(>=2s): Opens the live view, loads a draft past the box's cap, then types and deletes at its end and in its middle, reading the box's scroll after each.
test("agent live composer: in a draft past its cap the box keeps the caret's line in view at the end and the reader's place in the middle, and fits what is left once lines go", async ({
  page,
}) => {
  await page.setViewportSize(SCREEN);
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "agent live composer");
  const draft = numbered(DRAFT_LINES);
  await load(field, draft);
  await expectBox(
    field,
    `a ${DRAFT_LINES}-line draft takes the box to its ${CAP} px cap, where it scrolls inside`,
    (at) => ({ atCap: near(at.height, CAP), scrolls: at.overflow > 0 })
  );

  await caret(field, draft.length);
  await page.keyboard.press("Shift+Enter");
  await page.keyboard.type("end");
  const ended = `${draft}\nend`;
  await expect(field, "a line typed at the end of the draft").toHaveValue(ended);
  await expectBox(
    field,
    "after a line typed at the end the box holds its cap, scrolled to its bottom with the caret's line in view",
    (at) => ({
      atBottom: at.overflow - at.scrollTop <= at.paddingBottom + 1,
      atCap: near(at.height, CAP),
      caretInView: at.caretInView,
    })
  );

  const middle = ended.indexOf(`\nline ${MIDDLE_LINE + 1}\n`);
  await caret(field, middle);
  // The reader scrolls the box until the caret's line stands in its middle.
  await field.evaluate((box, line) => {
    if (!(box instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
    const style = getComputedStyle(box);
    const lineHeight = Number.parseFloat(style.lineHeight);
    box.scrollTop =
      Number.parseFloat(style.paddingTop) + (line - 0.5) * lineHeight - box.clientHeight / 2;
  }, MIDDLE_LINE);
  const placed = await readBox(field);
  expect(
    { caretInView: placed.caretInView, scrolled: placed.scrollTop > 0 },
    `the reader's place: line ${MIDDLE_LINE}, the caret's, in the middle of the box scrolled from its top`
  ).toEqual({ caretInView: true, scrolled: true });
  await page.keyboard.type("y");
  await expect(field, `a character typed at the end of line ${MIDDLE_LINE}`).toHaveValue(
    `${ended.slice(0, middle)}y${ended.slice(middle)}`
  );
  await expectBox(
    field,
    `a character typed on line ${MIDDLE_LINE} leaves the box at its cap, scrolled where the reader left it, give or take that line`,
    (at) => ({
      atCap: near(at.height, CAP),
      caretInView: at.caretInView,
      keptPlace: Math.abs(at.scrollTop - placed.scrollTop) <= at.lineHeight,
    })
  );
  await page.keyboard.press("Backspace");
  await expect(field, "the typed character deleted").toHaveValue(ended);
  await expectBox(
    field,
    `deleting that character leaves the box at its cap, scrolled where the reader left it, give or take line ${MIDDLE_LINE}`,
    (at) => ({
      atCap: near(at.height, CAP),
      caretInView: at.caretInView,
      keptPlace: Math.abs(at.scrollTop - placed.scrollTop) <= at.lineHeight,
    })
  );

  await selectToEnd(field);
  await page.keyboard.press("Backspace");
  await expect(field, `the lines below line ${MIDDLE_LINE} deleted`).toHaveValue(
    numbered(MIDDLE_LINE)
  );
  await expectBox(
    field,
    `with the lines below the caret's deleted the box shrinks under its cap to fit the ${MIDDLE_LINE} left, with nothing to scroll inside`,
    (at) => ({
      lines: at.lines === MIDDLE_LINE,
      scrollsOnlyPastCap: scrollsOnlyPastCap(at),
      underCap: at.height < at.max - HALF_PIXEL,
    })
  );
});

// SLOW(>=2s): Opens the live view, loads a draft past the box's cap, types over most of it and undoes once, reading the box after each.
test("agent live composer: one undo after typing over most of a long draft puts the draft back as the box's own history writes it, and the box fits each", async ({
  page,
}) => {
  await page.setViewportSize(SCREEN);
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "agent live composer");
  const draft = numbered(DRAFT_LINES);
  await load(field, draft);
  await expectBox(
    field,
    `a ${DRAFT_LINES}-line draft takes the box to its ${CAP} px cap`,
    (at) => ({ atCap: near(at.height, CAP) })
  );
  const kept = 5;
  const start = draft.indexOf(`\nline ${kept + 1}\n`) + 1;
  await caret(field, start);
  await selectToEnd(field);
  await page.keyboard.type("x");
  await expect(field, `x typed over lines ${kept + 1} to ${DRAFT_LINES}`).toHaveValue(
    `${draft.slice(0, start)}x`
  );
  await expectBox(
    field,
    `x typed over lines ${kept + 1} to ${DRAFT_LINES} leaves ${kept + 1} lines, which the box fits under its cap with nothing to scroll inside`,
    (at) => ({
      lines: at.lines === kept + 1,
      scrollsOnlyPastCap: scrollsOnlyPastCap(at),
      underCap: at.height < at.max - HALF_PIXEL,
    })
  );
  // Each input the box takes from here: an undo the box's history answers is an edit it writes
  // itself, where the browser's own undo is a `historyUndo`.
  const inputs = await field.evaluateHandle((box) => {
    const types: string[] = [];
    box.addEventListener("input", (event) =>
      types.push(event instanceof InputEvent ? event.inputType : event.type)
    );
    return types;
  });
  await field.press("ControlOrMeta+z");
  await expect(field, "one undo puts the whole draft back").toHaveValue(draft);
  await expectBox(
    field,
    `after the undo the box is at its cap again, with lines ${kept + 1} to ${DRAFT_LINES} selected again`,
    (at) => ({
      atCap: near(at.height, CAP),
      selection: at.selection[0] === start && at.selection[1] === draft.length,
    })
  );
  const types = await inputs.jsonValue();
  expect(
    { browserUndo: types.includes("historyUndo"), written: types.length > 0 },
    `the box's own history wrote the undo, as an edit of its own and not the browser's undo: ${types.join(", ")}`
  ).toEqual({ browserUndo: false, written: true });
});

// SLOW(>=2s): Opens the live view and composes a long reading after a list item's marker, then its shorter converted form, through Chromium's input method commands, pressing Enter and Shift+Enter while it composes and reading the box after each step.
test("agent live composer: an input method's composition lands once, the box fits its reading and then its shorter converted form, and Enter and Shift+Enter pressed while it composes change nothing", async ({
  page,
}) => {
  await page.setViewportSize(SCREEN);
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "agent live composer");
  await load(field, MARKER);
  await caret(field, MARKER.length);
  const seen = await field.evaluateHandle((box) => {
    const record = { ends: 0, inputs: [] as string[], keys: [] as string[], starts: 0 };
    window.addEventListener(
      "keydown",
      (event) => {
        if (event.target !== box) return;
        const shift = event.shiftKey ? "Shift+" : "";
        const composing = event.isComposing ? " composing" : "";
        record.keys.push(`${shift}${event.key} ${event.keyCode}${composing}`);
      },
      { capture: true }
    );
    box.addEventListener("input", (event) =>
      record.inputs.push(event instanceof InputEvent ? event.inputType : event.type)
    );
    box.addEventListener("compositionstart", () => {
      record.starts += 1;
    });
    box.addEventListener("compositionend", () => {
      record.ends += 1;
    });
    return record;
  });
  const cdp = await page.context().newCDPSession(page);
  await compose(cdp, READING);
  await expect(field, "the reading stands in the box while it composes").toHaveValue(
    `${MARKER}${READING}`
  );
  const reading = await expectBox(
    field,
    "the box fits the reading while it composes, which wraps past one row under the cap",
    (at) => ({
      underCap: at.height < at.max - HALF_PIXEL,
      wraps: at.height > at.min + HALF_PIXEL,
    })
  );
  await compose(cdp, CONVERTED);
  const converted = `${MARKER}${CONVERTED}`;
  await expect(field, "the converted form stands in the box while it composes").toHaveValue(
    converted
  );
  await expectBox(
    field,
    "the box fits the converted form while it composes, shorter than it was for the reading",
    (at) => ({ shorter: at.height < reading.height - HALF_PIXEL })
  );
  // Enter and Shift+Enter as an input method hands them to the page while it composes: key code
  // 229 and no character, so the browser itself writes nothing for them. Enter would send the
  // draft, and Shift+Enter continue the list item, were the box to take either.
  for (const modifiers of [0, SHIFT]) {
    for (const type of ["rawKeyDown", "keyUp"] as const) {
      await cdp.send("Input.dispatchKeyEvent", {
        code: "Enter",
        key: "Enter",
        modifiers,
        nativeVirtualKeyCode: INPUT_METHOD_KEY,
        type,
        windowsVirtualKeyCode: INPUT_METHOD_KEY,
      });
    }
  }
  await expect
    .poll(() => seen.evaluate((record) => record.keys), {
      message: "Enter and Shift+Enter reached the box as an input method's keys while it composed",
    })
    .toEqual([`Enter ${INPUT_METHOD_KEY} composing`, `Shift+Enter ${INPUT_METHOD_KEY} composing`]);
  await expect(
    field,
    "Enter and Shift+Enter pressed while it composed left the text as it was: no send, no list item"
  ).toHaveValue(converted);
  await cdp.send("Input.insertText", { text: CONVERTED });
  await expect(field, "the committed text lands in the box once").toHaveValue(converted);
  await expectBox(field, "the box fits the committed text", (at) => ({
    shorter: at.height < reading.height - HALF_PIXEL,
  }));
  const record = await seen.jsonValue();
  expect(
    {
      compositions: [record.starts, record.ends],
      lineBreaks: record.inputs.filter(
        (type) => type === "insertLineBreak" || type === "insertParagraph"
      ),
    },
    `one composition started and ended, with no line break written: inputs ${record.inputs.join(", ")}`
  ).toEqual({ compositions: [1, 1], lineBreaks: [] });
});

// SLOW(>=2s): Opens the live view at 1600 px wide, closes its activity pane, loads a draft that wraps, then narrows the screen to 1280 px and widens it again, reading the box after each.
test("agent live composer: a narrower screen makes the box taller for a draft that wraps, and a wider one shorter again", async ({
  page,
}) => {
  await page.setViewportSize(WIDE_SCREEN);
  const world = await seedWritingBoxes();
  const { field } = await openBox(page, world, "agent live composer");
  // The open activity pane takes the width at 1600 px, so the row closes it to compare the box alone.
  await page.getByRole("button", { name: "Close the activity pane" }).click();
  await expect(page.getByTestId("agent-activity-pane")).toHaveCount(0);
  await load(field, WRAPPING);
  const wide = await expectBox(
    field,
    `at ${WIDE_SCREEN.width} px the draft wraps past one row and the box fits it under its cap`,
    (at) => ({
      underCap: at.height < at.max - HALF_PIXEL,
      wraps: at.height > at.min + HALF_PIXEL,
    })
  );
  await page.setViewportSize(SCREEN);
  await expectBox(
    field,
    `at ${SCREEN.width} px the box is narrower and grows to fit the rows the draft wraps into there, under its cap`,
    (at) => ({
      narrower: at.width < wide.width - HALF_PIXEL,
      taller: at.height > wide.height + HALF_PIXEL,
      underCap: at.height < at.max - HALF_PIXEL,
    })
  );
  await page.setViewportSize(WIDE_SCREEN);
  await expectBox(
    field,
    `back at ${WIDE_SCREEN.width} px the box is as wide as it was there and shrinks to the height it had there`,
    (at) => ({ asWide: near(at.width, wide.width), asTall: near(at.height, wide.height) })
  );
});

for (const pasted of NARROW_PASTES) {
  // SLOW(>=2s): Opens the live view, loads a draft whose second line wraps over several rows, and pastes over that line a line of narrow letters that wraps into fewer.
  test(`agent live composer: a paste ${pasted.length}, with the same line count, that wraps into fewer rows makes the box shorter`, async ({
    page,
  }) => {
    await page.setViewportSize(SCREEN);
    const world = await seedWritingBoxes();
    const { field } = await openBox(page, world, "agent live composer");
    const heading = "Pasted over:";
    await load(field, `${heading}\n${WIDE_LINE}`);
    const before = await expectBox(
      field,
      "the box fits the line of wide letters under its cap",
      (at) => ({ underCap: at.height < at.max - HALF_PIXEL })
    );
    await caret(field, heading.length + 1);
    await selectToEnd(field);
    await paste(field, pasted.text);
    await expect(
      field,
      `the paste put the line of narrow letters, ${pasted.length}, over the wide one`
    ).toHaveValue(`${heading}\n${pasted.text}`);
    await expectBox(
      field,
      `the box is shorter after the paste: its text is ${pasted.length} with its two lines, and the narrow letters wrap into fewer rows`,
      (at) => ({ lines: at.lines === 2, shorter: at.height < before.height - HALF_PIXEL })
    );
  });
}

// SLOW(>=2s): Opens the live view on a forty-turn transcript, loads a twelve-line draft, scrolls the transcript back from its end and deletes the draft's last character, reading the transcript's place after it.
test("agent live composer: a deletion in a draft many rows tall leaves a reader scrolled back near the transcript's end where they were", async ({
  page,
}) => {
  await page.setViewportSize(SCREEN);
  const world = await seedWritingBoxes();
  const frames = Array.from({ length: TURNS }, (_, index) => ({
    kind: "message",
    message: {
      at: (index + 1) * 1_000,
      id: `turn-${index + 1}`,
      parts: [{ text: `Turn ${index + 1} of the conversation so far.`, type: "text" }],
      role: index % 2 === 0 ? "user" : "assistant",
      streaming: false,
    },
    seq: index + 1,
    v: 1,
  }));
  await publishAgentStreamFrame(
    SESSION.session_id,
    { frames, session_id: SESSION.session_id, v: 1 },
    "replay"
  );
  const { field } = await openBox(page, world, "agent live composer");
  await expect(
    page.getByTestId("agent-message-assistant").last(),
    "the transcript's last turn is drawn"
  ).toContainText(`Turn ${TURNS} of`);
  const draft = numbered(TALL_DRAFT_LINES);
  await load(field, draft);
  await expectBox(
    field,
    `the box fits the ${TALL_DRAFT_LINES}-line draft under its cap, more than ${SCROLLED_BACK} px taller than one row`,
    (at) => ({
      tallerThanTheReadersPlace: at.height - at.min > SCROLLED_BACK,
      underCap: at.height < at.max - HALF_PIXEL,
    })
  );
  // The caret goes to the draft's end before the reader scrolls, so no focus moves the transcript
  // after its place is read.
  await caret(field, draft.length);
  const transcript = page.getByTestId("agent-thread");
  const fromEnd = () =>
    transcript.evaluate((element) =>
      Math.round(element.scrollHeight - element.clientHeight - element.scrollTop)
    );
  await expect
    .poll(fromEnd, { message: "the view follows the transcript's end over the box it now has" })
    .toBe(0);
  await transcript.evaluate((element, back) => {
    element.scrollTop = element.scrollHeight - element.clientHeight - back;
  }, SCROLLED_BACK);
  await expect(
    page.getByTestId("jump-to-latest"),
    "the view takes the reader as scrolled back from the live end"
  ).toBeVisible();
  await expect
    .poll(fromEnd, { message: `the reader stands ${SCROLLED_BACK} px back from the end` })
    .toBe(SCROLLED_BACK);
  const place = await transcript.evaluate((element) => ({
    range: element.scrollHeight - element.clientHeight,
    top: element.scrollTop,
  }));
  expect(
    place.range,
    `the transcript scrolls more than three times ${SCROLLED_BACK} px: ${JSON.stringify(place)}`
  ).toBeGreaterThan(3 * SCROLLED_BACK);
  const scrolls = await transcript.evaluateHandle((element) => {
    const tops: number[] = [];
    element.addEventListener("scroll", () => tops.push(element.scrollTop));
    return tops;
  });
  await page.keyboard.press("Backspace");
  await expect(field, "the draft's last character deleted").toHaveValue(draft.slice(0, -1));
  await expectBox(field, `the box fits the draft, still ${TALL_DRAFT_LINES} lines`, (at) => ({
    lines: at.lines === TALL_DRAFT_LINES,
  }));
  // Two frames, so a scroll the deletion made has reached the transcript's listener.
  await page.evaluate(() => {
    const { promise, resolve } = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
    return promise;
  });
  const top = await transcript.evaluate((element) => element.scrollTop);
  const moved = (await scrolls.jsonValue()).filter((at) => Math.abs(at - place.top) > 1);
  expect(
    { kept: Math.abs(top - place.top) <= 1, moved },
    `the transcript stays where the reader left it, within a pixel, through the deletion: ${place.top} px before, ${top} px after`
  ).toEqual({ kept: true, moved: [] });
});
