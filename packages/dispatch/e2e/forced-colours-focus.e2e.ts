/** @stack real the row opens the Inbox, a project's List, an issue's page and an agent's live view
 *  over what it seeds, narrows, selects and opens there, and serves a fixture of the components no
 *  page draws on the app's own origin */
import { CONTROL, type ControlName } from "../web/src/components/control-names";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/page-structure";
import { pane as agentPane, expectPane, liveAddress, seedWorkspaceAgents } from "./agent-workspace";
import { createAsk, createIssue, createProject } from "./api";
import { pressMenuItem } from "./ask-card";
import {
  control,
  filterPicker,
  listOf,
  openDisplayMenu,
  openFilterPanel,
  shutDisplayMenu,
  shutMore,
} from "./filters";
import { openControlFixture } from "./forced-colours-fixture";
import { issuePage } from "./issue-page";
import { expectOpeningLanded, focusThePage } from "./issue-page-g";
import { childRow, openPreset } from "./issue-page-i";
import { withIssuePage } from "./issue-page-option";
import { settledValue } from "./settled";
import { steadyShotOf } from "./steady-shot";
import {
  closeControlPanel,
  HEADER_LINE,
  MORE_CHIPS,
  openSurface,
  seedSurfaces,
} from "./table-controls";
import { expect, type Locator, type Page, test } from "./test";

/** CSS pixels of the page a shot of an indicator's element takes in on every side: room for the
 *  widest focus outline drawn outside an element, the pressed pill's 4 px at an offset of 2 px. */
const SHOT_PADDING = 8;

/** What draws a part's focus: a shared control of `components/control-names.ts`, or one control
 *  of each other kind whose focus forced colours or a clipping container would hide. */
const SHARED = "a shared control";
const BADGE_SELECT = "a wrapper ring: badge-select's list trigger over its badge";
const NATIVE_OVERLAY = "a wrapper ring: a native select laid over its pill";
const INNER_RING = "an inner ring: the rewrite badge's pill inside its button";
const BORDER_FIELD = "a field marked by its border colour";
const ROW = "a row marked by its background";
const CLIPPED_FILL = "an element that fills a container that clips it";
const EMPTY_FRAME = "a popup frame reached by keyboard when it is empty";
type Kind =
  | typeof SHARED
  | typeof BADGE_SELECT
  | typeof NATIVE_OVERLAY
  | typeof INNER_RING
  | typeof BORDER_FIELD
  | typeof ROW
  | typeof CLIPPED_FILL
  | typeof EMPTY_FRAME;
const OTHER_KINDS: readonly Kind[] = [
  BADGE_SELECT,
  NATIVE_OVERLAY,
  INNER_RING,
  BORDER_FIELD,
  ROW,
  CLIPPED_FILL,
  EMPTY_FRAME,
];

/** What a part list holds of the elements a key reaches: every element a press or a key can
 *  focus, each kept only where it is drawn, enabled and in the order of Tab or arrow keys
 *  (`tabIndex` 0 or more). A panel's own edges are outside the panel, and so outside every
 *  scope this reads. */
const FOCUSABLE = "a[href], button, input, select, textarea, [tabindex]";

/** One element the keyboard's focus reaches, and the element that paints its indicator. */
interface Part {
  /** The shared control it is, or a part of; null for a control of another kind. */
  readonly control: ControlName | null;
  readonly kind: Kind;
  /** The part and where it stands, as a failure names it. */
  readonly what: string;
  /** What takes the focus. */
  readonly target: Locator;
  /** What paints its indicator, where the row names it: the target, its wrapper or a mark inside
   *  it. Unnamed, it is the target or its parent, whichever draws the outline, the parent only
   *  where it lays out a box: a `display: contents` wrapper has none to paint. */
  readonly carrier?: Locator;
  /** Whether it is pressed and draws a mark of that at rest, which its focus must then differ
   *  from: the issue page's pill (`forcedColorsPressedOutline`). */
  readonly pressedMark?: boolean;
  /** How the keyboard reaches it, where a key press then a focus by the page is not how. */
  readonly reach?: () => Promise<void>;
}

/** A shared control's part whose own element paints its focus. */
function own(control: ControlName, what: string, target: Locator): Part {
  return { carrier: target, control, kind: SHARED, target, what };
}

/** A part whose focus its parent element paints, as the search box's frame in a bar does. */
function wrapped(control: ControlName | null, kind: Kind, what: string, target: Locator): Part {
  return { carrier: target.locator("xpath=.."), control, kind, target, what };
}

/** Every element of `scope` a key reaches (`FOCUSABLE`), each a part of the shared control its
 *  own `data-control` names, else of `control`, named for a failure by `where`, its place among
 *  them, its tag and its name. Fails unless `scope` holds one at least. */
async function partsIn(scope: Locator, control: ControlName, where: string): Promise<Part[]> {
  const all = scope.locator(FOCUSABLE);
  const names = Object.values(CONTROL) as string[];
  // Read until two reads a poll apart agree, so the parts are those the scope has come to rest
  // on, rather than one instant's while it still draws.
  const found = await settledValue(`${where}: the elements a key reaches`, () =>
    all.evaluateAll((nodes) =>
      nodes.map((node) => {
        const element = node as HTMLElement;
        const style = getComputedStyle(element);
        const reached =
          element.tabIndex >= 0 &&
          !element.matches(":disabled") &&
          element.getClientRects().length > 0 &&
          style.visibility !== "hidden";
        const name = (element.getAttribute("aria-label") ?? element.textContent ?? "")
          .replace(/\s+/g, " ")
          .trim()
          .slice(0, 40);
        return {
          control: element.getAttribute("data-control"),
          reached,
          what: `${element.tagName.toLowerCase()} "${name}"`,
        };
      })
    )
  );
  const kept = found.flatMap((one, index) => (one.reached ? [{ ...one, index }] : []));
  expect(kept, `${where} holds nothing a key reaches`).not.toEqual([]);
  return kept.map((one, place) => ({
    control:
      one.control !== null && names.includes(one.control) ? (one.control as ControlName) : control,
    kind: SHARED,
    target: all.nth(one.index),
    what: `${where}, ${place + 1} of ${kept.length}: ${one.what}`,
  }));
}

/** An element's computed outline. */
interface Outline {
  readonly style: string;
  readonly width: number;
}

function outlineOf(box: Locator): Promise<Outline> {
  return box.evaluate((node) => {
    const style = getComputedStyle(node);
    return { style: style.outlineStyle, width: Number.parseFloat(style.outlineWidth) };
  });
}

function drawn(outline: Outline): boolean {
  return outline.style !== "none" && outline.width > 0;
}

/** Fails unless `page` reads forced colours where it now stands (`where`). */
async function expectForcedColours(page: Page, where: string): Promise<void> {
  expect(
    await page.evaluate(() => matchMedia("(forced-colors: active)").matches),
    `${where} does not read forced colours`
  ).toBe(true);
}

/**
 * Reads one part under forced colours, each fault named by `part.what`: at rest, with nothing
 * focused and the pointer parked off it, the element that would paint its indicator draws no
 * focus fallback - an outline - unless the part declares a pressed mark (`pressedMark`), which it
 * must then draw; with the keyboard's focus on it, that element draws an outline, a wrapper's
 * control none of its own; and a padded shot with the focus differs from the shot at rest, so the
 * focus changes what the screen paints. Answers whether the part took the keyboard's focus.
 *
 * The part takes the keyboard's focus once before it is read at rest. A focus scrolls its control
 * into view: the browser's own scroll, a panel's past its sticky text box and foot
 * (`AnchoredPanel`'s `scrollPanelToShow`), the issue page's past its band (`NodeRow`'s
 * `useRowOnScreen`). Each leaves a control that already stands whole where it is, so both shots
 * are taken where that first focus left the part, and the second focus moves nothing.
 */
async function readPart(page: Page, part: Part): Promise<boolean> {
  const { target, what } = part;
  const parent = target.locator("xpath=..");
  await expect(target, `${what} is not drawn`).toBeVisible();
  // Puts the keyboard's focus on the part, and answers whether it took it.
  const reach = async (): Promise<boolean> => {
    if (part.reach === undefined) {
      // A key pressed with nothing focused, which no control answers, makes the focus that
      // follows the keyboard's (`:focus-visible`), as a reader's Tab or arrow does.
      await page.keyboard.press("Pause");
      await target.focus();
    } else {
      await part.reach();
    }
    // Read until two reads a poll apart agree, so a page that moves the focus on in a later
    // commit is read where the focus came to rest, not at the instant the key or the call left it.
    const took = await settledValue(`${what}: whether it took the keyboard's focus`, () =>
      target.evaluate((node) => node === document.activeElement && node.matches(":focus-visible"))
    );
    expect.soft(took, `${what} did not take the keyboard's focus`).toBe(true);
    return took;
  };
  await page.evaluate(() => {
    if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
  });
  await page.mouse.move(0, 0);
  // reach reads the focus with settledValue, so this branch uses its settled answer.
  if (!(await reach())) return false;
  // Read until two reads a poll apart agree, so the part is read at rest where the scroll its
  // focus made has come to rest, rather than at one instant on the way.
  await settledValue(`${what}: where it stands with the keyboard's focus`, () =>
    target.boundingBox()
  );
  // Whether the parent of a part that names no carrier paints the outline of its focus, as a
  // wrapper that rings its control does: read while the part has the focus, the one state in
  // which it paints one.
  // Read until two reads a poll apart agree, so the shot uses the settled painter.
  const parentDraws =
    part.carrier === undefined &&
    (await settledValue(`${what}: whether its parent paints the focus`, async () =>
      drawn(await outlineOf(parent))
    ));
  await page.evaluate(() => {
    if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
  });
  // Read until two reads a poll apart agree, so the checks below hold and name the pressed
  // state the part has come to rest in, rather than one instant's answer.
  const pressed = await settledValue(
    `${what}: whether it is pressed at rest`,
    async () => (await target.getAttribute("aria-pressed")) === "true"
  );
  // Whether the parent of a part that names no carrier lays out a box of its own: a wrapper drawn
  // as `display: contents` has none, so it paints no outline and frames no shot. Read until two
  // reads a poll apart agree, so the part is read on the layout it has come to rest in. A named
  // carrier is read as named, and its shot fails where it has no box.
  const parentBoxed =
    part.carrier === undefined &&
    (await settledValue(`${what}: whether its parent has a box`, () =>
      parent.evaluate((node) => node.getClientRects().length > 0)
    ));
  // The elements that may paint the indicator, the one the row names first.
  const painters =
    part.carrier !== undefined ? [part.carrier] : parentBoxed ? [target, parent] : [target];
  // The shot frames what paints the focus: the carrier the row names, else the parent where it
  // lays out a box and paints the outline, else the target. A parent that paints nothing frames
  // no focus, and can be taller than the box it scrolls in, as the Status list's options are in
  // their panel: the shot scrolls its box into view, which moves that panel off the place the
  // focus left it in.
  const shot = part.carrier ?? (parentBoxed && parentDraws ? parent : target);
  const rests: Outline[] = [];
  for (const painter of painters) {
    const rest = await outlineOf(painter);
    rests.push(rest);
    if (part.pressedMark === true) {
      expect.soft(pressed, `${what} is not pressed`).toBe(true);
      expect.soft(drawn(rest), `${what} draws no pressed mark at rest`).toBe(true);
    } else {
      expect
        .soft(
          drawn(rest),
          `${what} draws an outline at rest (${rest.style} ${rest.width}px), so a move of the focus onto it changes nothing a reader sees`
        )
        .toBe(false);
    }
  }
  const before = await steadyShotOf(shot, SHOT_PADDING, what);
  // reach reads the focus with settledValue, so this branch uses its settled answer.
  if (!(await reach())) return false;
  const focused = await Promise.all(painters.map((painter) => outlineOf(painter)));
  expect
    .soft(
      focused.some(drawn),
      `${what} draws no outline while it has the keyboard's focus (${focused.map((one) => `${one.style} ${one.width}px`).join(", then its parent ")})`
    )
    .toBe(true);
  if (part.pressedMark === true) {
    // The pressed mark is an outline, so the focus must draw a different one. Pixels alone do
    // not show it: under forced colours the browser also recolours a focused button's border,
    // which keeps two shots apart where the outline did not change.
    expect
      .soft(
        focused.some(
          (one, index) => one.style !== rests[index]?.style || one.width !== rests[index]?.width
        ),
        `${what}, pressed, draws the same outline with the keyboard's focus as its pressed mark at rest (${focused.map((one) => `${one.style} ${one.width}px`).join(", then its parent ")})`
      )
      .toBe(true);
  }
  if (part.carrier !== undefined && part.carrier !== target) {
    const inner = await outlineOf(target);
    expect
      .soft(
        drawn(inner),
        `${what}: the control draws an outline of its own (${inner.style} ${inner.width}px), where another element paints its focus`
      )
      .toBe(false);
  }
  const after = await steadyShotOf(shot, SHOT_PADDING, what);
  expect.soft(after.clip, `${what} moved as it took the focus`).toEqual(before.clip);
  expect
    .soft(
      after.shot.equals(before.shot),
      pressed
        ? `${what}, pressed, is painted the same with the keyboard's focus as with its pressed mark at rest`
        : `${what} is painted the same with the keyboard's focus as at rest`
    )
    .toBe(false);
  return true;
}

// SLOW(>=2s): four seeded pages and a built fixture, and every control a key reaches in their
// bars, menus, panels, lists and tables, each shot at rest and with the keyboard's focus.
test("c-forced-colours-focus: under forced colours each shared control, each part of one the keyboard reaches, and one control of each other kind draws an outline while it has the keyboard's focus and none at rest, and a pressed chip's focus is painted apart from its pressed mark", async ({
  page,
}, testInfo) => {
  test.setTimeout(420_000);
  const scene = await seedSurfaces();
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.emulateMedia({ forcedColors: "active" });

  const covered = new Set<ControlName>();
  const kinds = new Set<Kind>();
  let focused = 0;
  const walk = async (parts: readonly Part[]) => {
    for (const part of parts) {
      await test.step(part.what, async () => {
        if (!(await readPart(page, part))) return;
        focused += 1;
        if (part.control !== null) covered.add(part.control);
        kinds.add(part.kind);
      });
    }
  };

  // The Inbox: its bar's own controls at rest, and every control of its Filter panel, its View
  // menu and More; then a narrowing's chip and Clear filters, and the selection bar a marked row
  // draws, its own box and every control in it.
  const inbox = await openSurface(page, "Inbox", scene);
  await expectForcedColours(page, "the Inbox");
  const bar = inbox.row;
  const more = control(bar, CONTROL.moreMenu);
  await walk([
    wrapped(
      CONTROL.searchBox,
      SHARED,
      "search-box: the Inbox's, in its header line",
      control(inbox.root.locator(HEADER_LINE), CONTROL.searchBox)
    ),
    ...(await partsIn(
      control(bar, CONTROL.segmentedControl),
      CONTROL.segmentedControl,
      "segmented-control: the Inbox's switch"
    )),
    own(
      CONTROL.panelTrigger,
      "panel-trigger: the Inbox's Filter",
      control(bar, CONTROL.panelTrigger)
    ),
    own(CONTROL.displayMenu, "display-menu: the Inbox's View", control(bar, CONTROL.displayMenu)),
    own(CONTROL.moreMenu, "more-menu: the Inbox's More", more),
    own(
      CONTROL.barAction,
      "bar-action: the Inbox's main action",
      control(bar, CONTROL.barAction).first()
    ),
  ]);
  const filter = await openFilterPanel(page, inbox.root);
  await walk(
    await partsIn(filter, CONTROL.panelTrigger, "panel-trigger: the Inbox's Filter panel")
  );
  await closeControlPanel(inbox.root);
  const view = await openDisplayMenu(page, "View", inbox.root);
  await walk(await partsIn(view, CONTROL.displayMenu, "display-menu: the Inbox's View menu"));
  await shutDisplayMenu(page, inbox.root);
  await more.click();
  const moreItems = page.getByRole("menu", { name: "More" });
  await expect(moreItems, "the Inbox's More opened no menu").toBeVisible();
  await walk(await partsIn(moreItems, CONTROL.moreMenu, "more-menu: the Inbox's More menu"));
  await shutMore(inbox.root);
  await inbox.narrow();
  await walk([
    ...(await partsIn(
      bar.locator("[data-chip-strip]"),
      CONTROL.chip,
      "chip: the Inbox's narrowings, pressed"
    )),
    own(
      CONTROL.controlRow,
      "control-row: the Inbox's Clear filters",
      bar.getByRole("button", { exact: true, name: "Clear filters" })
    ),
  ]);
  if (inbox.select === undefined) throw new Error("the Inbox offers no selection");
  await inbox.select();
  const selection = control(inbox.root, CONTROL.selectionBar);
  await walk([
    own(CONTROL.selectionBar, "selection-bar: the Inbox's, its own box", selection),
    ...(await partsIn(selection, CONTROL.selectionBar, "selection-bar: the Inbox's")),
  ]);

  // badge-select: the Snooze of the Inbox's open question, a list's trigger laid over its badge,
  // whose wrapper paints the ring. Then the question's card: its split button, every item of the
  // menu its chevron opens, and the people picker Hand this question to… opens, each popup
  // closed by Escape before the next opens.
  const opened = await openSurface(page, "Inbox", scene);
  await opened.firstRow.locator("time").first().click();
  const pane = page.getByTestId("inbox-pane");
  await expect(pane, "opening the Inbox's first row opened no reading pane").toBeVisible();
  await walk([
    wrapped(
      null,
      BADGE_SELECT,
      "badge-select: the Snooze of the Inbox's open question",
      pane
        .locator("button")
        .filter({ hasText: /^Snooze$/ })
        .first()
    ),
  ]);
  const card = pane.locator("[data-ask-card]");
  await expect(card, "the Inbox's reading pane drew no ask card").toBeVisible();
  const split = control(card, CONTROL.splitButton);
  const moreActions = split.getByRole("button", { exact: true, name: "More actions" });
  await walk([
    own(
      CONTROL.splitButton,
      "split-button: the Inbox's ask card's action",
      split.locator("[data-ask-action]")
    ),
    own(CONTROL.splitButton, "split-button: the Inbox's ask card's More actions", moreActions),
  ]);
  await moreActions.click();
  const askMenu = page.locator("[data-ask-menu]");
  await expect(askMenu, "the ask card's More actions opened no menu").toBeVisible();
  await walk(
    await partsIn(askMenu, CONTROL.splitButton, "split-button: the Inbox's ask card's menu")
  );
  await page.keyboard.press("Escape");
  await expect(askMenu, "Escape left the ask card's menu open").toHaveCount(0);
  await pressMenuItem(card, "hand-on");
  const handOn = page.getByRole("dialog", { exact: true, name: "Hand this question to" });
  await expect(handOn, "Hand this question to… opened no picker").toBeVisible();
  // The first render may still be loading, so wait for a person before collecting every part.
  await expect(
    handOn.locator("[data-ask-hand-on-person]").first(),
    "Hand this question to… lists no person"
  ).toBeVisible();
  await walk(
    await partsIn(
      handOn,
      CONTROL.peoplePicker,
      "people-picker: the Inbox's ask card's Hand this question to…"
    )
  );
  await page.keyboard.press("Escape");
  await expect(handOn, "Escape left Hand this question to… open").toHaveCount(0);

  // The project List: its bar's Columns and every tick box it opens, every control of the
  // table's header, every control of the pager, and the Status filter's list, whose text box is
  // a field marked by its border colour.
  const list = await openSurface(page, "project List", scene);
  await expectForcedColours(page, "the project List");
  const columns = control(list.row, CONTROL.columnsMenu);
  const table = control(list.root, CONTROL.dataTable);
  await walk([
    own(CONTROL.columnsMenu, "columns-menu: the project List's Columns", columns),
    ...(await partsIn(
      table.locator("thead"),
      CONTROL.dataTable,
      "data-table: the project List's header"
    )),
    ...(await partsIn(
      control(list.root, CONTROL.pager),
      CONTROL.pager,
      "pager: the project List's"
    )),
  ]);
  await columns.click();
  const columnsPanel = page.getByRole("dialog", { name: "Columns" });
  await expect(columnsPanel, "Columns opened no panel").toBeVisible();
  await walk(
    await partsIn(
      columnsPanel,
      CONTROL.columnsMenu,
      "columns-menu: the project List's Columns panel"
    )
  );
  await page.keyboard.press("Escape");
  await expect(columns, "Escape left Columns open").toHaveAttribute("aria-expanded", "false");
  const statusFilter = control(list.root, CONTROL.columnFilter).and(filterPicker(page, "Status"));
  await statusFilter.click();
  const statusList = listOf(statusFilter);
  await expect(statusList, "the Status filter opened no list").toBeVisible();
  const statusSearch = page.getByRole("combobox", { exact: true, name: "Search Status" });
  await walk([
    {
      ...own(CONTROL.columnFilter, "column-filter: the Status list's text box", statusSearch),
      kind: BORDER_FIELD,
    },
    // The list's every other control; its text box is read above, as a field.
    ...(await partsIn(statusList, CONTROL.columnFilter, "column-filter: the Status list")).filter(
      (part) => !part.what.includes('input "Search Status"')
    ),
  ]);
  await page.keyboard.press("Escape");
  await expect(page.getByRole("listbox"), "Escape left the Status list open").toHaveCount(0);

  // An issue's page on its Conversation, the view that draws its outline: its status, a native
  // select its pill draws the ring of, and a row of its outline, which marks its focus with its
  // background. The row is a child's. The focused row alone draws a line of acts under its words
  // (`NodeRow.tsx`'s `RowActs`), which draws nothing for a node with no act and no address, and a
  // child's node has neither (`tree-drafts.ts`'s `addChildren`). The thread and the question the
  // seed gives the issue each have an address, so their rows grow as they take the focus. The
  // child is made once the List is read, so the List reads the seed alone.
  const child = await createIssue({
    parent: scene.issue,
    project: scene.project,
    title: "Check the mirror schedule",
  });
  // The page `openPreset` waits for is the one alice, the default context's login, has chosen:
  // `withIssuePage` stores her choice for every later document, as `phase` does before it opens.
  await withIssuePage(page.context(), "alice");
  await openPreset(page, scene.issue, "conversation");
  // The outline's opening puts the focus on a row of its own once its reads have answered, and
  // takes back a focus left before then, so the row is pinned once it has landed and the focus
  // has left for the page, as `openTree` of `issue-page-i.e2e.ts` opens the outline.
  await expectOpeningLanded(page);
  await focusThePage(page);
  await expectForcedColours(page, "the issue's page");
  const status = issuePage(page).getByRole("combobox", {
    exact: true,
    name: PROPERTY_LABELS.status,
  });
  const treeRow = childRow(page, child.key);
  // The focus opens the row's body, and `o` keeps it open once the focus leaves, so the row is
  // drawn the same at rest as with the focus.
  await treeRow.focus();
  await page.keyboard.press("o");
  await expect(
    treeRow.locator("[data-node-body][data-pinned]"),
    "o kept no body of the child's row open"
  ).toHaveCount(1);
  await walk([
    wrapped(null, NATIVE_OVERLAY, "the issue's status, a native select laid over its pill", status),
    {
      carrier: treeRow,
      control: null,
      kind: ROW,
      target: treeRow,
      what: "a row of the issue's outline",
    },
  ]);

  // A user-authored ask in a clean project has no session handles or recipients. Enter on its
  // asker opens a genuinely empty panel, so AnchoredPanel focuses the frame, not a child. Seed
  // it after the Inbox and List readings so their parts still come from the original seed alone.
  await createProject({ default_assignee: "alice", key: "FRAME", name: "Frame focus" });
  const frameIssue = await createIssue({
    assignee: "alice",
    project: "FRAME",
    title: "Empty recipients",
  });
  const frameAsk = await createAsk(
    frameIssue.key,
    { question: "Who receives an answer when no session follows this question?" },
    { actor: { id: "alice", kind: "user" }, as: "user" }
  );
  // The row's default context is signed in as alice, who owns this issue and authored its ask.
  await page.goto(`/?item=${frameAsk.id}`);
  await expectForcedColours(page, "the user-authored ask");
  const emptyCard = page.getByTestId("inbox-pane").locator(`[data-ask-card="${frameAsk.id}"]`);
  await expect(emptyCard, "the user-authored ask drew no card").toBeVisible();
  const emptyOpener = control(emptyCard.locator("[data-ask-card-row]"), CONTROL.panelTrigger);
  await expect(emptyOpener, "the user-authored ask has no single asker trigger").toHaveCount(1);
  const emptyFrame = page.getByRole("dialog");
  const openEmptyFrame = async () => {
    await emptyOpener.focus();
    await expect(emptyOpener).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(emptyFrame, "the asker trigger opened no single panel").toHaveCount(1);
    await expect(emptyFrame).toBeVisible();
    await expect(emptyFrame).toHaveAttribute("tabindex", "-1");
    await expect(emptyFrame, "the empty asker panel drew content").toHaveText("");
    await expect(
      emptyFrame.locator(FOCUSABLE),
      "the empty asker panel holds a focusable child"
    ).toHaveCount(0);
    await expect(emptyFrame.getByRole("region", { name: "Recipients" })).toHaveCount(0);
  };
  await openEmptyFrame();
  await walk([
    {
      ...own(
        CONTROL.panelTrigger,
        "the user-authored ask's empty asker panel, reached by Enter on its trigger",
        emptyFrame
      ),
      kind: EMPTY_FRAME,
      // The frame is no Tab stop. Reopen it from its real trigger on each reading; Escape
      // starts from that trigger too, since readPart blurs the panel for its at-rest shot.
      reach: async () => {
        await emptyOpener.focus();
        await page.keyboard.press("Escape");
        await expect(emptyFrame, "Escape left the empty asker panel open").toHaveCount(0);
        await openEmptyFrame();
      },
    },
  ]);
  await page.keyboard.press("Escape");
  await expect(emptyFrame, "Escape left the empty asker panel open").toHaveCount(0);

  // An agent's live view: its left pane fills the area the panes share, and that area clips
  // whatever is drawn past its edges, so a ring or an outline drawn outside the pane's box is not
  // seen. The agent is seeded once the issue's page is read, so the pages above read the seed
  // alone.
  const [agent] = await seedWorkspaceAgents(1);
  await page.goto(liveAddress(agent));
  const leftPane = agentPane(page, "left");
  await expectPane(leftPane, agent);
  await expectForcedColours(page, "the agent's live view");
  await walk([
    {
      carrier: leftPane,
      control: null,
      kind: CLIPPED_FILL,
      // The reader's `h`, which the live view binds to focus its left pane: the pane is no Tab
      // stop, and a focus a page script gives in answer to a key is the keyboard's
      // (`:focus-visible`).
      reach: () => page.keyboard.press("h"),
      target: leftPane,
      what: "the left pane of an agent's live view, which fills the area that clips it",
    },
  ]);

  // The fixture: the controls and shapes no page of this seed draws.
  await openControlFixture(page);
  await expectForcedColours(page, "the fixture page");
  const fixtureBar = page.getByRole("region", { name: "A bar with a hint and an action's panel" });
  const narrowBar = page.getByRole("region", { name: "A narrow bar" });
  const moreChips = control(narrowBar, CONTROL.chip).and(
    page.getByRole("button", { name: MORE_CHIPS })
  );
  // `exact`: a role name matches as a substring, and "A table that scrolls" holds "A table".
  const holding = control(
    page.getByRole("region", { exact: true, name: "A table" }),
    CONTROL.tableShell
  );
  const revoke = holding.getByRole("button", { exact: true, name: "Revoke" });
  const scrolling = control(
    page.getByRole("region", { name: "A table that scrolls" }),
    CONTROL.tableShell
  );
  const pills = page.getByRole("region", { name: "The issue page's pills" });
  const rewriteBadge = page.getByRole("region", { name: "The rewrite badge" });
  const badge = (name: string, pressed: boolean): Part => {
    const target = rewriteBadge.getByRole("button", { exact: true, name, pressed });
    return {
      carrier: target.locator("xpath=./span"),
      control: null,
      kind: INNER_RING,
      target,
      what: `the rewrite badge, ${name}${pressed ? ", pressed" : ""}: its pill draws its ring`,
    };
  };
  await walk([
    own(
      CONTROL.viewPanel,
      "view-panel: a bar's (i) hint",
      control(fixtureBar, CONTROL.viewPanel).and(
        page.getByRole("button", { name: "About this list" })
      )
    ),
    own(
      CONTROL.viewPanel,
      "view-panel: a bar's action that opens a panel",
      control(fixtureBar, CONTROL.viewPanel).and(page.getByRole("button", { name: "Save view" }))
    ),
    ...(await partsIn(
      control(fixtureBar, CONTROL.controlRow).locator("[data-chip-strip]"),
      CONTROL.chip,
      "chip: a bar's narrowing and its link"
    )),
    own(CONTROL.chip, "chip: a narrow bar's +N more", moreChips),
    own(
      CONTROL.searchBox,
      "search-box: one drawn outside any bar",
      page
        .getByRole("region", { name: "A search box on its own" })
        .getByRole("searchbox", { name: "Search on its own" })
    ),
    own(CONTROL.tableShell, "table-shell: a table whose rows hold a control, its own box", holding),
    own(CONTROL.tableShell, "table-shell: the control a row of that table holds", revoke),
    {
      ...own(
        CONTROL.tableShell,
        "table-shell: a table whose rows hold no control, its box that scrolls",
        scrolling
      ),
      // The browser's own Tab stop, which no script gives it: Tab on from the control before it.
      reach: async () => {
        await revoke.focus();
        await page.keyboard.press("Tab");
      },
    },
    {
      ...own(
        CONTROL.chip,
        "chip: the issue page's pill, pressed",
        pills.getByRole("button", { name: "Pressed", pressed: true })
      ),
      pressedMark: true,
    },
    own(
      CONTROL.chip,
      "chip: the issue page's pill, at rest",
      pills.getByRole("button", { name: "At rest", pressed: false })
    ),
    badge("Rewritten", false),
    badge("Original", true),
  ]);
  // The chips `+N more` opens, the panel's every one.
  await moreChips.click();
  const morePanel = page.getByRole("dialog", { name: MORE_CHIPS });
  await expect(morePanel, "+N more opened no panel").toBeVisible();
  await walk(await partsIn(morePanel, CONTROL.chip, "chip: the panel of a narrow bar's +N more"));

  console.log(`c-forced-colours-focus: focused ${focused} controls`);
  testInfo.annotations.push({ description: String(focused), type: "focused controls" });
  if (focused === 0) throw new Error("UNKNOWN: the row focused no control");
  expect(
    Object.values(CONTROL)
      .filter((name) => !covered.has(name))
      .sort(),
    "shared controls of which no part took the keyboard's focus"
  ).toEqual([]);
  expect(
    OTHER_KINDS.filter((kind) => !kinds.has(kind)),
    "kinds of which no control took the keyboard's focus"
  ).toEqual([]);
});
