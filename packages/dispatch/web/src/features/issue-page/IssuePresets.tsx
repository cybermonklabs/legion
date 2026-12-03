import {
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { useLocation, useNavigate } from "react-router-dom";
import { DisplayMenu, type DisplayMenuSection } from "../../components/DisplayMenu";
import { SearchBox } from "../../components/SearchBox";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import {
  pageControlHeight,
  pageControlHitArea,
  pageDecisionText,
  pageFailedText,
  pageHairBorder,
  pageInkBg,
  pageInkBorder,
  pageListLine,
  pageMenu,
  pagePaperBg,
  pageSmallControl,
  pageViewRowMenuItem,
} from "../../theme/classes";
import {
  borderTransparent,
  focusVisibleRing,
  pageInkText,
  pageMutedText,
  pageQuietText,
} from "../../theme/shell-classes";
import { buildIssuePath } from "../refs/page-routes";
import { dialogOpen, useMediaQuery } from "../shell/useDialog";
import { FILTER_ROW_ATTRIBUTE, HEADER_SCROLLS_QUERY } from "./identity-block";
import { presetPath, wordsQuery } from "./issue-address";
import { NodeGlyph } from "./NodeGlyph";
import { authorText, pageChrome } from "./page-structure";
import {
  CONTROL_LABELS,
  FILTER_SIGNAL_WORDS,
  PRESET_NAMES,
  PRESET_ORDER,
  type Preset,
  VERIFICATION_WORDS,
} from "./page-words";
import { type Filter, isFilter, type PresetSignal } from "./presets";
import { useShortcutHelpOpener } from "./shortcut-help-opener";
import { type FilterState, filterStateOf, type ViewFilter } from "./view-row-tools";

/** What the view row's Filter control is drawn from (`FilterControl`), where the view draws
 *  one: how the words box writes `?q=`, how a press on a state of its menu writes `?state=`
 *  (undefined is "All"), the address's `?state=`, which the control names where it is one of
 *  `states`, and the states the view drawn offers (`view-row-tools.tsx`), which its menu draws
 *  under the words box; none where the view offers none. */
export interface FilterMenu {
  readonly onFilterChange: (next: string) => void;
  readonly onStateChange?: (state: string | undefined) => void;
  readonly stateOn?: string;
  readonly states?: ViewFilter;
}

/**
 * The view row (R2, R11, R20, and the prototype's view tabs): seven controls, Dashboard - the
 * page's opening view, which draws no signal (dispatch://INFRA-5702/spec#b-r-new-page) - and
 * Conversation - the page with no view on - then Spec, Verification, Plan, Decisions and Threads;
 * the four filters draw signals, Threads draws its count where it has one
 * (dispatch://INFRA-5704/spec#b-r-control), and Dashboard and Conversation draw none. Keys sits at
 * the right end.
 *
 * The row is one line at every width (the architect's ruling 5, the 1440 and 390 px pictures).
 * Wherever the Contents pane does not stand under a view that draws the Contents list, the
 * Outline control stands first, at the row's left, in both shapes (`outline`, design part 3.1).
 * The view's one Filter control stands at the row's right end at every width, before Keys
 * (`FilterControl`, design part 5), wherever the view draws its menu's words box (`filter`); at
 * 760 px and below the row is Outline, the one control and Filter, and Keys is not drawn; the row
 * stays at the top of the screen at every width (`slots/view-row.tsx`, which `identity-block.ts`
 * finds by `FILTER_ROW_ATTRIBUTE`). Where its controls do not fit its one line, they give way in
 * one order, read from the row's own width (`useGivingWay`): the Filter control's words, then the
 * one control's signal, then the Outline control's word, and each comes back wherever it fits
 * again, so the row never wraps, cuts no word (root R2, R18) and draws a control's icon form only
 * where its words do not fit.
 *
 * One view is on at a time or none. The row is a toolbar of toggle buttons, each carrying
 * `aria-pressed`: pressing a view turns it on and any other off, pressing the view that is on
 * turns it off, and pressing Conversation turns every view off. Each control's state is an
 * address of its own (`issue-address.ts`'s `presetPath`), so pressing one is navigation and a
 * view survives a reload and a link. The toolbar is one tab stop, the control that is pressed;
 * the arrow keys, Home and End move between the seven, and Enter and Space press.
 *
 * A toggle is the prototype's `.tab`: its name, which is the button, named by that word alone -
 * the word a voice user says. A control's signal is beside the button in the same box, as a
 * `<label>` so a press on the count presses the button too. The signal is the button's
 * description (`aria-describedby`), not a word drawn inside the button and missing from its
 * name (WCAG 2.5.3). Each filter holds its signal's room from its first draw, empty until the
 * counts are read (`Signal`), so no control moves when they arrive. Threads holds no room: it
 * draws its signal only where it has one.
 *
 * The row has two shapes and no third. From 1280 px it is the row of seven, which is where R2
 * says the views are one row; below it - R2's 1024 px and every width between, where the row of
 * five, before Dashboard, and the small controls measured up to 47 px wider than the row at
 * 1025 px with a view on - it is one control naming the one on, with its signal if drawn, which
 * opens a menu of the seven, each a `menuitemradio` that says whether it is the one on (R2, R14).
 * One query and its negation decide the
 * two (`ONE_CONTROL_QUERY`), so no width answers both shapes or neither, and the row is one line
 * at every width. The one control is a WAI-ARIA menu button: Enter, Space, Down and Up open its
 * menu with the focus on the view that is on; Up and Down move in it, wrapping, and Home and End
 * go to its ends; Escape closes it and gives the focus back to the control, and Tab closes it.
 */
export function IssuePresets({
  active,
  filter,
  filterMenu,
  issueKey,
  outline,
  signals,
  threads,
}: {
  /** What the filter by words holds, which is `?q=`. No Filter control is drawn without it and
   *  `filterMenu`. */
  filter?: string;
  /** What the view's Filter control is drawn from, where the view draws one (`FilterMenu`). */
  filterMenu?: FilterMenu;
  active: Preset;
  issueKey: string;
  /** The Outline control and its sheet (`contents-frame.tsx`'s `OutlineSheet`), drawn first in
   *  the row wherever the Contents pane does not stand (design part 3.1), in its icon form where
   *  the row has no room for its word (`compact`). Where it is not given no Outline control is
   *  drawn (`slots/view-row.tsx`). */
  outline?: (compact: boolean) => ReactNode;
  /** What each filter control draws after its name (`presets.ts`'s `filterSignals`). Dashboard
   *  draws no signal, since what waits on the reader is counted in the header
   *  (dispatch://INFRA-5702/spec#b-r-header-count), and nor does Conversation.
   *  The whole record is undefined until the counts can be read (`slots/view-row.tsx`), and until
   *  then each filter holds its signal's room empty. */
  signals?: Readonly<Record<Filter, PresetSignal>>;
  /** What the Threads control draws after its name: the number of the rows of Waiting on me, in
   *  the words `new_replies` (dispatch://INFRA-5704/spec#b-r-control). It is read off no tree, so
   *  it is drawn whether or not `signals` is, and it is undefined at 0 and while its read has not
   *  answered (`slots/view-row.tsx`): then the control draws its name alone, and holds no room. */
  threads?: PresetSignal;
}): ReactNode {
  const navigate = useNavigate();
  const { pathname } = useLocation();
  const openKeys = useShortcutHelpOpener();
  // The row of seven is drawn exactly where the one control is not.
  const row = !useMediaQuery(ONE_CONTROL_QUERY);
  // Where the header scrolls away, the row holds Outline, the one control and Filter alone.
  const phone = useMediaQuery(HEADER_SCROLLS_QUERY);
  // The page opens at most one menu at a time, so which one is open is one value.
  const [open, setOpen] = useState<OpenMenu>(undefined);
  const wrapper = useRef<HTMLDivElement>(null);
  const toggles = useRef<Partial<Record<Preset, HTMLButtonElement | null>>>({});
  // The one control, a menu button (WAI-ARIA's pattern): its menu opens with the focus on the view
  // that is on, and the control takes the focus back when the menu closes with the focus in it -
  // on a chosen view or on Escape - since the item the focus was on goes with the menu. Tab
  // leaves the menu from the control (`leftByTab`), so the focus stays where Tab moved it.
  const chooser = useRef<HTMLButtonElement>(null);
  const wasOpen = useRef<OpenMenu>(undefined);
  const leftByTab = useRef(false);
  // The ids a control's name and signal are read by; one prefix per drawn row, since two issue
  // pages in one document would otherwise write the same ids.
  const ids = useId();
  const nameId = (preset: Preset) => `${ids}-name-${preset}`;
  const signalId = (preset: Preset) => `${ids}-signal-${preset}`;
  const toggleId = (preset: Preset) => `${ids}-toggle-${preset}`;
  // What `preset`'s control draws after its name: a filter its signal, in the room it holds from
  // its first draw; Threads its count where it has one; Dashboard and Conversation nothing.
  const drawnSignal = (preset: Preset): DrawnSignal | undefined => {
    if (isFilter(preset)) return { preset, signal: signals?.[preset] };
    return preset === "threads" && threads !== undefined ? { preset, signal: threads } : undefined;
  };
  const activeSignal = drawnSignal(active);
  // The state of the view's Filter menu that is on, read once for the row and its control.
  const chosen = filterStateOf(filterMenu?.states, filterMenu?.stateOn)?.state;
  // Which of the row's parts give way to keep it one line (`YIELDING`), read from the row's own
  // width and its controls' once the browser has laid them out (`useGivingWay`). A part's widths
  // are its own while the words it holds stay the same; a part drawn small is measured small at
  // every reading, so the icon's box, which a finger widens, is always read as drawn.
  const given = useGivingWay(wrapper, {
    filter: chosen?.word ?? "",
    outline: "",
    signal: `${active} ${JSON.stringify(activeSignal?.signal)}`,
  });
  const small = (part: Yielding): boolean => given.includes(part);

  useEffect(() => {
    const opened = wasOpen.current === undefined && open === "presets";
    const closed = wasOpen.current === "presets" && open === undefined;
    wasOpen.current = open;
    if (opened) {
      wrapper.current
        ?.querySelector<HTMLElement>('[role="menuitemradio"][aria-checked="true"]')
        ?.focus();
      return;
    }
    if (!closed) return;
    if (leftByTab.current) {
      leftByTab.current = false;
      return;
    }
    const focus = document.activeElement;
    if (focus === null || focus === document.body || wrapper.current?.contains(focus) === true) {
      chooser.current?.focus();
    }
  }, [open]);

  useEffect(() => {
    if (open === undefined) return;
    // A dialog drawn over the row - the Outline sheet - takes its own presses and its own
    // Escape: the row's menu waits for it.
    const inDialog = (target: EventTarget | null) =>
      target instanceof Element && target.closest('[role="dialog"]') !== null;
    const closeOutside = (event: PointerEvent) => {
      if (inDialog(event.target)) return;
      if (!(event.target instanceof Node) || wrapper.current?.contains(event.target) !== true) {
        setOpen(undefined);
      }
    };
    // The press is the open menu's alone: the page's own Escape - Details' among them - waits for
    // the next one. The menu reads it in the capture phase, so it marks the press before any
    // listener of the page's that a layer under it added earlier. A dialog open over the row
    // takes the press wherever the focus is: on the dialog itself in its first frame, on its
    // field, or gone to the page after a press on its text. Whether one is open is `useDialog`'s
    // registry's answer (`dialogOpen()`), which also decides which dialog the key closes, as
    // Details' drawer asks it. An input method's Escape (`inputMethodKey`) is the input method's,
    // and the menu stays open: the focus can be in a field while it is, as `e` opens the title's
    // editor without closing it.
    const closeOnEscape = (event: globalThis.KeyboardEvent) => {
      if (event.key !== "Escape" || inputMethodKey(event) || inDialog(event.target)) return;
      if (dialogOpen()) return;
      event.preventDefault();
      setOpen(undefined);
    };
    document.addEventListener("pointerdown", closeOutside);
    document.addEventListener("keydown", closeOnEscape, true);
    return () => {
      document.removeEventListener("pointerdown", closeOutside);
      document.removeEventListener("keydown", closeOnEscape, true);
    };
  }, [open]);

  // A press on a view turns it on, or off where it is the one on; Conversation turns every view
  // off, and is a press that changes nothing only where Conversation is on at its own address or
  // at the issue's own one naming a node or words: from any other address of the issue -
  // Dashboard's, `/collaborators` among them - it goes to Conversation's own. Pressing Dashboard
  // while it is on returns to Conversation, as every view does
  // (dispatch://INFRA-5702/spec#b-r-new-page).
  const press = (preset: Preset) => {
    if (
      preset === "conversation" &&
      active === "conversation" &&
      (pathname === presetPath(issueKey, "conversation") ||
        pathname === buildIssuePath({ key: issueKey, kind: "issue" }))
    ) {
      return;
    }
    // Part N's words (its R4) go with the reader, as `?q=`, to the control they press: the view
    // pressed draws with the words, and the box keeps them.
    const to = preset === active && preset !== "conversation" ? "conversation" : preset;
    navigate(`${presetPath(issueKey, to)}${wordsQuery(filter ?? "")}`);
  };
  const walk = (event: KeyboardEvent<HTMLElement>, from: Preset) => {
    const at = PRESET_ORDER.indexOf(from);
    const to = step(event.key, at, PRESET_ORDER.length, "ArrowLeft", "ArrowRight");
    const next = to === undefined ? undefined : PRESET_ORDER[to];
    if (next === undefined) return;
    event.preventDefault();
    toggles.current[next]?.focus();
  };
  // Inside the open menu, Up and Down move between the six, wrapping, and Home and End go to
  // the ends. Tab closes it: the focus goes back to the control first, so Tab moves on from the
  // control, and the items take no tab stop of their own.
  const walkMenu = (event: KeyboardEvent<HTMLElement>) => {
    if (event.key === "Tab") {
      leftByTab.current = true;
      chooser.current?.focus();
      setOpen(undefined);
      return;
    }
    const items = [...event.currentTarget.querySelectorAll<HTMLElement>('[role="menuitemradio"]')];
    const at = event.target instanceof HTMLElement ? items.indexOf(event.target) : -1;
    const to = at < 0 ? undefined : step(event.key, at, items.length, "ArrowUp", "ArrowDown");
    if (to === undefined) return;
    event.preventDefault();
    items[to]?.focus();
  };
  // The control the toolbar's one tab stop rests on, which the arrow keys move from.
  const [stop, setStop] = useState<Preset>(active);
  useEffect(() => setStop(active), [active]);
  // Keys lists the keys as they stand where the reader reads: the outline's own keys are offered
  // while the focus is in the outline, so the focus goes to the outline's tab stop before the
  // list is taken, rather than the list greying every outline key as the button's.
  const showKeys = () => {
    document
      .querySelector<HTMLElement>(
        `[role="tree"][aria-label="${CONTROL_LABELS.tree}"] [data-node-row][tabindex="0"]`
      )
      ?.focus({ preventScroll: true });
    openKeys?.();
  };

  const keys =
    openKeys === undefined ? null : (
      <button className={pageSmallControl} onClick={showKeys} type="button" {...pageChrome}>
        {CONTROL_LABELS.keys}
      </button>
    );
  // The view's one Filter control (design part 5), wherever the view draws the words box: on
  // Conversation and each filter, and neither on Dashboard nor on Threads (`slots/view-row.tsx`).
  // Opening its menu closes the view menu, so the page has one menu open at a time.
  const filterControl =
    filter === undefined || filterMenu === undefined ? null : (
      <FilterControl
        chosen={chosen}
        compact={small("filter")}
        filter={filter}
        menu={filterMenu}
        onOpen={() => setOpen(undefined)}
      />
    );
  const filterRow = { [FILTER_ROW_ATTRIBUTE]: "" };

  if (!row) {
    return (
      // The prototype's `#viewbar`: Outline, the one control and Filter on one line, 8 px above
      // and below, and from 761 px Keys after Filter at its right end.
      <div className="flex min-w-0 items-center gap-2 py-2" ref={wrapper} {...filterRow}>
        {outline === undefined ? null : (
          <div className="flex shrink-0" {...{ [ROW_YIELDS_ATTRIBUTE]: "outline" }}>
            {outline(small("outline"))}
          </div>
        )}
        {/* Named by what it draws - "Spec 21" - since the signal is inside this control and
            nothing holds it to a name of its own (WCAG 2.5.3). */}
        <div className="relative flex shrink-0" data-testid="issue-presets">
          <button
            aria-expanded={open === "presets"}
            aria-haspopup="menu"
            className={`flex items-center justify-between gap-2 rounded-lg border px-3 text-sm leading-5 font-semibold whitespace-nowrap ${pageControlHeight} ${pageControlHitArea} ${pageHairBorder} ${pagePaperBg} ${pageInkText} ${focusVisibleRing}`}
            onClick={() => setOpen((shown) => (shown === "presets" ? undefined : "presets"))}
            // Down and Up open the menu as Enter and Space do.
            onKeyDown={(event) => {
              if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return;
              event.preventDefault();
              setOpen("presets");
            }}
            // As a toggle's press does (below), the press leaves the focus where it is; the
            // menu takes it once it opens.
            onMouseDown={(event) => event.preventDefault()}
            ref={chooser}
            type="button"
            {...{ [ROW_YIELDS_ATTRIBUTE]: "signal" }}
          >
            <span className="flex min-w-0 items-baseline gap-1.5">
              <span data-preset-name="" {...pageChrome}>
                {PRESET_NAMES[active]}
              </span>
              {activeSignal === undefined || small("signal") ? null : (
                <Signal preset={activeSignal.preset} signal={activeSignal.signal} />
              )}
            </span>
            <MenuMark />
          </button>
          {open === "presets" ? (
            <div className={`${pageMenu} left-0`} onKeyDown={walkMenu} role="menu">
              {PRESET_ORDER.map((preset) => {
                const drawn = drawnSignal(preset);
                const signal = drawn?.signal;
                return (
                  // Named by its name and any signal it draws; checked where it is the one on.
                  // One line of the list from 600 px, where the menu widens to its widest item
                  // (Threads with its count of new replies passes the 260 px it is at least);
                  // on a phone it wraps rather than run past the screen's edge.
                  <button
                    aria-checked={preset === active}
                    aria-labelledby={
                      signal === undefined
                        ? nameId(preset)
                        : `${nameId(preset)} ${signalId(preset)}`
                    }
                    className={`${pageViewRowMenuItem} flex items-baseline gap-1.5 min-[600px]:whitespace-nowrap`}
                    key={preset}
                    onClick={() => {
                      setOpen(undefined);
                      if (preset !== active || preset === "conversation") press(preset);
                    }}
                    role="menuitemradio"
                    tabIndex={-1}
                    type="button"
                  >
                    <span aria-hidden="true" className={`w-3 shrink-0 ${pageInkText}`}>
                      {preset === active ? "●" : ""}
                    </span>
                    <span id={nameId(preset)} {...pageChrome}>
                      {PRESET_NAMES[preset]}
                    </span>
                    {drawn === undefined ? null : (
                      <Signal id={signalId(preset)} preset={drawn.preset} signal={signal} />
                    )}
                  </button>
                );
              })}
            </div>
          ) : null}
        </div>
        <div className="ml-auto flex shrink-0 items-center gap-2">
          {filterControl}
          {phone ? null : keys}
        </div>
      </div>
    );
  }

  return (
    // Over the heading line that hangs under it (`heading-line.tsx`): the toggles end at the
    // row's lower edge, and by touch their 44 px hit areas reach 4 px under it (design part 4).
    // By touch the row keeps 4 px above them too: on a scrolled page it sticks right under the
    // header's band, which stands over it and would cut the top of each control's hit area.
    <div
      className="relative z-[1] flex min-w-0 items-end gap-x-2 any-pointer-coarse:pt-1"
      ref={wrapper}
      {...filterRow}
    >
      {/* 2 px up, as the small controls are, so its box stands level with a tab's. */}
      {outline === undefined ? null : (
        <div className="mb-0.5" {...{ [ROW_YIELDS_ATTRIBUTE]: "outline" }}>
          {outline(small("outline"))}
        </div>
      )}
      <div
        aria-label={CONTROL_LABELS.presets}
        className="flex shrink-0 items-end gap-0.5"
        data-testid="issue-presets"
        role="toolbar"
      >
        {PRESET_ORDER.map((preset) => {
          const on = preset === active;
          const drawn = drawnSignal(preset);
          const signal = drawn?.signal;
          return (
            // The prototype's `.tab`: the name and any signal on one baseline, the rule under
            // both, ink and semibold for the one on.
            <span
              className={`-mb-px inline-flex shrink-0 items-baseline whitespace-nowrap border-b-2 text-sm leading-5 ${
                on
                  ? `font-semibold ${pageInkText} ${pageInkBorder}`
                  : `${borderTransparent} font-medium ${pageMutedText}`
              }`}
              key={preset}
            >
              <button
                aria-describedby={signal === undefined ? undefined : signalId(preset)}
                aria-labelledby={nameId(preset)}
                aria-pressed={on}
                className={`inline-flex items-center pl-3 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-page-ink ${pageControlHeight} ${pageControlHitArea}`}
                id={toggleId(preset)}
                onClick={() => press(preset)}
                onFocus={() => setStop(preset)}
                onKeyDown={(event) => walk(event, preset)}
                // A press leaves the focus where it is. Focus taken on mousedown leaves the
                // outline, which closes the body its row had open: on an address that names a
                // node (`#b-`) the page grows shorter under the pointer, the press ends on
                // something else, and the view does not change.
                onMouseDown={(event) => event.preventDefault()}
                ref={(node) => {
                  toggles.current[preset] = node;
                }}
                tabIndex={preset === stop ? 0 : -1}
                type="button"
              >
                <span data-preset-name="" id={nameId(preset)} {...pageChrome}>
                  {PRESET_NAMES[preset]}
                </span>
              </button>
              {/* Its press leaves the focus where it is too, as its button's does. A label
                  takes no focus, so its mousedown would move the focus to the body and out of
                  the outline; and its own activation focuses the button before pressing it. So
                  the label holds the mousedown, and its click presses the view itself in place
                  of that activation. The label is centred beside the name, the control's height,
                  and takes no part in the tab's baseline, so the tab is as tall with a signal as
                  without one, its room still empty, or none at all: a label baseline-aligned
                  with nothing in it stood above the name by the name's line under its baseline,
                  and a room empty until the counts came stood under it, so the row grew and
                  shrank as the counts and the threads' count came and went and moved the whole
                  page under it (design part 4's 28 and 36 px). The signal stands on one line of
                  the name's own type, the tab's, so it shares the name's baseline all the same. */}
              {/* biome-ignore lint/a11y/useKeyWithClickEvents: the button beside it is the
                  keyboard's way in; the label takes no focus, so no key reaches it. */}
              <label
                className={`inline-flex cursor-pointer items-center self-center pr-3 pl-1.5 ${pageControlHeight}`}
                htmlFor={toggleId(preset)}
                onClick={(event) => {
                  event.preventDefault();
                  press(preset);
                }}
                onMouseDown={(event) => event.preventDefault()}
              >
                {drawn === undefined ? null : (
                  <span>
                    <Signal id={signalId(preset)} preset={drawn.preset} signal={signal} />
                  </span>
                )}
              </label>
            </span>
          );
        })}
      </div>
      {/* 2 px up, the tabs' rule under them, so each control's box stands level with a tab's. */}
      <div className="mb-0.5 ml-auto flex shrink-0 items-center gap-2">
        {filterControl}
        {keys}
      </div>
    </div>
  );
}

/** The one control's ▾, drawn one em square so it takes the size of the control's text, in its
 *  colour. It is a shape and not text, as `StatusGlyph`'s are, because the page's typeface lacks
 *  ▾: as text, it is drawn in a face of the reader's own machine, at that face's width. The
 *  control's `aria-haspopup` says it opens a menu, so the shape is hidden from assistive
 *  technology. */
export function MenuMark(): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className="inline-block size-[1em] shrink-0 align-middle"
      focusable="false"
      viewBox="0 0 16 16"
    >
      <path d="M4.5 6.5h7L8 10.5z" fill="currentColor" />
    </svg>
  );
}

/** Which of the row's menus is open; the page opens at most one at a time. The Filter control
 *  holds its own (`FilterControl`), which closes this one as it opens and is closed by any press
 *  outside it. */
type OpenMenu = "presets" | undefined;

/** The widths the row is one control at: below 1280 px, from which R2 has the views one row.
 *  1279 px, not `80rem`: the row's widths are the reader's pixels, as the header's are. */
const ONE_CONTROL_QUERY = "(max-width: 1279px)";

/**
 * The filter by words (R2's `?q=`, `t f`, part N's R4 and its ST-1), the first control of the
 * Filter menu (`FilterControl`, design part 5), where it is drawn open. The box is `main`'s one
 * search box (`SearchBox`), which shows its name as its placeholder, so a reader sees what it is
 * for before typing (WCAG 3.3.2), and is drawn at the page's control height, as the row's controls
 * are (design part 4): `min-h-0!` takes off its compact size's 44 px least height, which no class
 * of the same weight would outrank, and it keeps 16 px type below 1280 px (`styles.css`).
 * `SearchBox` takes no mark of a page's own, so the element around it carries the mark and draws
 * no box (`contents`).
 */
function WordsFilter({
  filter,
  onFilterChange,
}: {
  filter: string;
  onFilterChange: (next: string) => void;
}): ReactNode {
  return (
    <span className="contents" {...{ [WORDS_FILTER_ATTRIBUTE]: "" }}>
      <SearchBox
        className={`${pageControlHeight} min-h-0! w-full`}
        data-testid="issue-filter"
        label={CONTROL_LABELS.filter}
        onChange={onFilterChange}
        placeholder={CONTROL_LABELS.filter}
        size="compact"
        value={filter}
      />
    </span>
  );
}

/** The mark the filter by words carries, on the element that holds its box, by which `t f`
 *  finds it (`useIssueKeymap.ts`). */
const WORDS_FILTER_ATTRIBUTE = "data-words-filter";

/** The filter by words' box: the one input inside the element that carries the mark. */
export const WORDS_BOX = `[${WORDS_FILTER_ATTRIBUTE}] input`;

/** The mark of the element around the view row's Filter control. */
const FILTER_CONTROL_ATTRIBUTE = "data-filter-control";

/** The view row's Filter control, whose menu holds the words box: `t f` opens it
 *  (`useIssueKeymap.ts`). */
export const FILTER_CONTROL = `[${FILTER_ROW_ATTRIBUTE}] [${FILTER_CONTROL_ATTRIBUTE}] button`;

/** The Filter control's 16 px funnel, in the control's colour. The control's words, or its name
 *  in its icon form, say what it is, so the shape is hidden from assistive technology. */
function FilterIcon(): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className="size-4 shrink-0"
      fill="none"
      focusable="false"
      stroke="currentColor"
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth="1.5"
      viewBox="0 0 16 16"
    >
      <path d="M2.5 3.5h11l-4.25 5v4l-2.5 1.25V8.5z" />
    </svg>
  );
}

/** The value no choice of the Filter menu carries, which a section of it is given where the state
 *  on is none of its own, so none of its radios is checked. "All" carries the empty value. */
const NONE_OF_THESE = "\u0000";

/**
 * The view's one Filter control (design part 5), at the view row's right end: its 16 px icon and
 * "Filter", or "Filter · Failed" while a state is on, at the page's control height with its hit
 * area by touch (part 4); in its icon form (`compact`), where the row has no room for its words,
 * the icon alone in a square box, named "Filter" or "Filter: Failed", with a dot while a state is
 * on. It is the shared display menu (`DisplayMenu`, over `PanelTrigger`), so its menu - a dialog
 * named "Filter" - is placed, dismissed and named by the rules every panel of Dispatch follows:
 * its press opens it with the caret in the words box, its first control; under the box stand
 * "All", with the view's total, and the view's states (`states`, which the view hands over by
 * `view-row-tools.tsx`), each group of them under its heading, each state one line of the list
 * (part 4) with its shape, its word and its count, the menu as wide as its widest line
 * (`widens`) and as tall as its lines, to the room down to the screen's foot less 8 px, where it
 * scrolls inside only where the screen holds less (`lengthens`, the architect's ruling 7). A press
 * or an arrow key turns one on (`onStateChange`, which writes `?state=`). A
 * view that hands no states has the words box alone.
 * The menu stays open as a state is chosen, so the reader can type words too; Escape, Tab past
 * its ends and a press outside it close it, the first two with the focus on the control.
 */
function FilterControl({
  chosen,
  compact,
  filter,
  menu,
  onOpen,
}: {
  /** The state of `menu`'s states that is on, which the control names. */
  chosen: FilterState | undefined;
  compact: boolean;
  filter: string;
  menu: FilterMenu;
  /** Told as the menu opens, which closes the row's other menu. */
  onOpen: () => void;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const { onFilterChange, onStateChange, states } = menu;
  const word = chosen?.word;
  const choose = (state: string) => onStateChange?.(state === "" ? undefined : state);
  const sections: readonly DisplayMenuSection[] =
    states === undefined || states.groups.length === 0 || onStateChange === undefined
      ? []
      : [
          {
            id: "all",
            onChange: choose,
            options: [{ count: states.all, label: VERIFICATION_WORDS.all, value: "" }],
            value: chosen === undefined ? "" : NONE_OF_THESE,
          },
          ...states.groups.map(
            (group): DisplayMenuSection => ({
              id: group.heading,
              label: group.heading,
              onChange: choose,
              options: group.states.map((state) => ({
                count: state.count,
                glyph:
                  state.glyph === undefined ? undefined : (
                    <NodeGlyph className={`size-3 ${state.glyph.tone}`} token={state.glyph.token} />
                  ),
                label: state.word,
                value: state.token,
              })),
              value: chosen?.token ?? NONE_OF_THESE,
            })
          ),
        ];
  return (
    <span
      className="flex shrink-0"
      {...{ [FILTER_CONTROL_ATTRIBUTE]: "", [ROW_YIELDS_ATTRIBUTE]: "filter" }}
    >
      <DisplayMenu
        align="right"
        ariaLabel={
          compact
            ? word === undefined
              ? CONTROL_LABELS.filter
              : `${CONTROL_LABELS.filter}: ${word}`
            : undefined
        }
        head={
          <div className="p-1">
            <WordsFilter filter={filter} onFilterChange={onFilterChange} />
          </div>
        }
        label={CONTROL_LABELS.filter}
        lengthens
        onOpenChange={(next) => {
          if (next) onOpen();
          setOpen(next);
        }}
        open={open}
        optionClassName={pageListLine}
        sections={sections}
        trigger={
          <>
            <FilterIcon />
            {compact ? (
              word === undefined ? null : (
                <span
                  aria-hidden="true"
                  className={`absolute top-1 right-1 size-1.5 rounded-full ${pageInkBg}`}
                />
              )
            ) : (
              <span {...pageChrome}>
                {word === undefined
                  ? CONTROL_LABELS.filter
                  : `${CONTROL_LABELS.filter} ${CONTROL_LABELS.target_separator} ${word}`}
              </span>
            )}
          </>
        }
        triggerClassName={`${rowLayerControl(compact)} whitespace-nowrap`}
        widens
      />
    </span>
  );
}

/** The look of the view row's two controls that open a layer, the Filter control and the Outline
 *  control (`contents-frame.tsx`): bordered, at the page's control height with its hit area by
 *  touch (design part 4), its icon and its word, or in its icon form (`compact`) the icon alone in
 *  a square box. */
export function rowLayerControl(compact: boolean): string {
  return `inline-flex shrink-0 items-center rounded-lg border text-sm leading-5 font-semibold ${
    compact ? "w-7 justify-center any-pointer-coarse:w-9" : "gap-1 px-3"
  } ${pageControlHeight} ${pageControlHitArea} ${pageHairBorder} ${pagePaperBg} ${pageInkText} ${focusVisibleRing}`;
}

/**
 * The parts of the view row that give way where its controls do not fit its one line, in the
 * order they do (design part 5): the Filter control's words first, which leave its icon form, so
 * Spec at 390 px with a state on keeps its count beside Filter's icon; then the one control's
 * signal, which its menu draws beside each view as well; then the Outline control's word, last,
 * so it is found at once (O5). A part that gave way comes back wherever its words fit beside the
 * rest as they stand (`nextGiven`), so Filter's words stand beside a one control whose signal
 * gave way. Each is the element of the row that carries `ROW_YIELDS_ATTRIBUTE`, where it is
 * drawn: the signal is the one control's, below 1280 px; the Outline control stands where the
 * Contents pane does not.
 */
const YIELDING = ["filter", "signal", "outline"] as const;
export type Yielding = (typeof YIELDING)[number];
const ROW_YIELDS_ATTRIBUTE = "data-row-yields";

/** The parts of the row that gave way at its first draw: none. */
const NONE_GIVEN: readonly Yielding[] = [];

/** One part's widths as the row measured them, drawn whole and drawn small; each undefined until
 *  the part has been drawn so for what it holds now. */
export interface PartWidths {
  readonly small?: number;
  readonly whole?: number;
}

/** How far the row's boxes may sum past its own width and still stand on its one line: each box
 *  is laid out to a fraction of a pixel. */
const ROW_ROUNDING = 0.5;

/**
 * Which of the row's parts give way after a draw in which `given` did, in `YIELDING`'s order:
 * `needed` is how wide the row's controls and the gaps between them were drawn, `room` the row's
 * own width, and `parts` each part's widths (`PartWidths`), none for a part the row does not
 * draw, which gives no way. Where the controls run past the row, the first part in `YIELDING`'s
 * order that is drawn whole gives way, and the row is measured again. Where they fit, a part that
 * gave way comes back, the last in that order first: where its whole width fits beside the rest
 * as they are drawn, or where it has not been drawn whole for what it holds yet, which the next
 * measure says; where it does not fit, the part before it is read the same way. So a part takes
 * its small form only where its words do not fit: Filter's words come back beside a one control
 * whose signal gave way, where they fit (Verification at 390 px, 316 of its 362 px), and a
 * Filter that was drawn small for a state's words is drawn whole again once the state goes off.
 * The row settles one part at a time, and no part comes back to run past the row again. `given`
 * itself where nothing changes.
 */
export function nextGiven({
  given,
  needed,
  parts,
  room,
}: {
  given: readonly Yielding[];
  needed: number;
  parts: Readonly<Partial<Record<Yielding, PartWidths>>>;
  room: number;
}): readonly Yielding[] {
  const drawn = given.filter((part) => parts[part] !== undefined);
  const held = drawn.length === given.length ? given : drawn;
  if (needed > room + ROW_ROUNDING) {
    const next = YIELDING.find((part) => parts[part] !== undefined && !held.includes(part));
    return next === undefined
      ? held
      : YIELDING.filter((part) => part === next || held.includes(part));
  }
  // From the last part to give way to the first: `held` stands in `YIELDING`'s order.
  for (let at = held.length - 1; at >= 0; at -= 1) {
    const part = held[at];
    const widths = part === undefined ? undefined : parts[part];
    if (widths === undefined) continue;
    if (
      widths.whole === undefined ||
      widths.small === undefined ||
      needed - widths.small + widths.whole <= room + ROW_ROUNDING
    ) {
      return held.filter((one) => one !== part);
    }
  }
  return held;
}

/**
 * Which of the view row's parts give way (`YIELDING`, `nextGiven`), read from the row's own
 * width and its controls' as the browser laid them out, never from the window's, and never in
 * the commit that first draws them, where the page around the row may not have taken its place
 * yet: a `ResizeObserver` reads the row once it has settled, and again whenever the row or one of
 * its controls changes size - a part drawn whole or small, a control whose words or count change,
 * the row's own width - or the document's fonts finish loading, which draws every word at another
 * width. So a reading taken while the page was still laying itself out is read again once it
 * has, and a part that gave way then comes back where the row has room for it. Each part's widths
 * are kept for what it holds (`keys`), so a part that changes its words is measured again. A row
 * laid out at no width - a document that lays out nothing - gives nothing way.
 *
 * Two draws are read once they are laid out, observer or not, since each may change no size for
 * the observer to report. One a reading asked for: a part may give way and draw nothing
 * different - the one control of a view with no signal, Conversation's - where the next part
 * must still give way, or the row runs past the screen at 320 px. And one that changes what a
 * part holds (`keys`): Filter's icon form is one 36 px box with a state on and with none, so as
 * a state goes off at 390 px no size changed, and its words, which fit again, stayed away until
 * a reload (the preview's third use at dae86557).
 */
function useGivingWay(
  row: RefObject<HTMLElement | null>,
  keys: Readonly<Record<Yielding, string>>
): readonly Yielding[] {
  const [given, setGiven] = useState(NONE_GIVEN);
  const widths = useRef(new Map<Yielding, PartWidths & { readonly key: string }>());
  // The parts the last reading asked to give way, until the draw that holds them has been read.
  const asked = useRef<readonly Yielding[] | undefined>(undefined);
  // What each part held at the last draw, by which a draw that changes it is read.
  const drawnKeys = useRef(keys);
  const fit = useRef(() => {});
  fit.current = () => {
    const element = row.current;
    if (element === null) return;
    const room = element.getBoundingClientRect().width;
    if (room <= 0) return;
    const items = [...element.children];
    const gap = Number.parseFloat(getComputedStyle(element).columnGap) || 0;
    const needed =
      items.reduce((sum, item) => sum + item.getBoundingClientRect().width, 0) +
      gap * Math.max(0, items.length - 1);
    const parts: Partial<Record<Yielding, PartWidths>> = {};
    for (const part of YIELDING) {
      const box = element.querySelector(`[${ROW_YIELDS_ATTRIBUTE}="${part}"]`);
      if (box === null) continue;
      const held = widths.current.get(part);
      const known = held?.key === keys[part] ? held : { key: keys[part] };
      const width = box.getBoundingClientRect().width;
      const measured = given.includes(part)
        ? { ...known, small: width }
        : { ...known, whole: width };
      widths.current.set(part, measured);
      parts[part] = measured;
    }
    const next = nextGiven({ given, needed, parts, room });
    if (next === given) return;
    asked.current = next;
    setGiven(next);
  };
  // One observer for the row's life, watching the row - the row of seven's or the one control's,
  // whichever is drawn - each control in it and each part that gives way: after every draw the
  // elements drawn now are watched, and the ones gone are let go. A newly watched element is read
  // as soon as the browser has laid it out.
  const sizes = useRef<ResizeObserver | undefined>(undefined);
  const watched = useRef<ReadonlySet<Element>>(new Set());
  useLayoutEffect(() => {
    if (typeof ResizeObserver === "undefined") return;
    sizes.current ??= new ResizeObserver(() => fit.current());
    const element = row.current;
    const now = new Set<Element>(
      element === null
        ? []
        : [element, ...element.children, ...element.querySelectorAll(`[${ROW_YIELDS_ATTRIBUTE}]`)]
    );
    for (const gone of watched.current) if (!now.has(gone)) sizes.current.unobserve(gone);
    for (const drawn of now) if (!watched.current.has(drawn)) sizes.current.observe(drawn);
    watched.current = now;
    // The draw the last reading asked for, or one that changed what a part holds, is laid out
    // now: read it.
    const changed = YIELDING.some((part) => keys[part] !== drawnKeys.current[part]);
    drawnKeys.current = keys;
    if (!changed && asked.current !== given) return;
    asked.current = undefined;
    fit.current();
  });
  useEffect(() => {
    const fonts = "fonts" in document ? document.fonts : undefined;
    const loaded = () => {
      widths.current.clear();
      fit.current();
    };
    fonts?.addEventListener("loadingdone", loaded);
    return () => {
      fonts?.removeEventListener("loadingdone", loaded);
      sizes.current?.disconnect();
      sizes.current = undefined;
      watched.current = new Set();
    };
  }, []);
  return given;
}

/** Where a roving focus goes from `at` of `count` controls on `key`: `back` and `forward` step
 *  one, wrapping, and Home and End go to the ends; undefined for any other key. */
function step(
  key: string,
  at: number,
  count: number,
  back: string,
  forward: string
): number | undefined {
  if (key === forward) return (at + 1) % count;
  if (key === back) return (at - 1 + count) % count;
  if (key === "Home") return 0;
  if (key === "End") return count - 1;
  return undefined;
}

/**
 * The room each filter's signal takes from its control's first draw, in the signal's own `ch`,
 * the advance of "0" in its 12 px medium face: the counts arrive seconds after the row on a large
 * issue (`slots/view-row.tsx`), and a control that grew then moved every control after it under a
 * press aimed at one of them. Each room holds its filter's longest signal (`PresetSignal`) with a
 * count of three digits and a flag of two. In the page's Inter, where "0" is 7.57 px at 12 px and
 * no digit is wider, "000" is 3.00 ch, "000 steps" 7.53 ch, "000 · 00 failing" 11.33 ch and
 * "000 · 00 to review" 13.73 ch; each room rounds that up, which leaves room for the medium face
 * the signal is drawn in. A longer signal still widens its control.
 *
 * With every room drawn the five controls after Dashboard are 732 px: each control its 12 px
 * before the name, the name (14 px: Conversation 88 px, Spec 34, Verification 76, Plan 28,
 * Decisions 64), the label's 6 px and 12 px and the room (Spec 23 px, Verification 91, Plan 61,
 * Decisions 110), and 2 px between controls. Dashboard, which holds no room, adds its name and
 * those 32 px. With Keys (50 px), the Filter control ("Filter · Could not read", 192 px) and the
 * row's three 8 px gaps the row needs 998 px and Dashboard's, which the 1168 px the row has at
 * 1280 px (less the 56 px rail and the 28 px insets) and the 1328 px it has at 1440 px hold on one
 * line. Below 1280 px the one control's widest name and room, Decisions', take 230 px of the
 * 362 px it has at 390 px, beside the Outline control and the Filter control, where the row has
 * no room for its signal, which gives way after Filter's words (`useGivingWay`); the menu is at
 * least 260 px wide (`pageMenu`), and its widest item, Decisions with its room, takes 214 px of
 * the 246 px inside its padding and rule, so no item widens it when the signals arrive. Threads,
 * the last control of the row, holds no room (`Signal`), so these widths leave it out.
 */
const SIGNAL_ROOM: Readonly<Record<Filter, string>> = {
  decisions: "min-w-[14.5ch]",
  plan: "min-w-[8ch]",
  spec: "min-w-[3ch]",
  verification: "min-w-[12ch]",
};

/** The signal a control draws after its name (`IssuePresets`'s `drawnSignal`): a filter's, which
 *  is undefined until the counts are read, or Threads' count, which is drawn only where it has
 *  one. */
interface DrawnSignal {
  readonly preset: Filter | "threads";
  readonly signal: PresetSignal | undefined;
}

/**
 * What one control draws after its name: its count, then the noun the count is in, or what of
 * it asks something of the reader, in the prototype's `.sig` (12 px, the quiet grey; the failed
 * red for what failed and the decision violet for what waits for review, each with its word, so
 * the colour repeats what the word says). The count is the author's number and carries
 * `data-preset-count`, which the checks read it by. A filter's signal stands in its room
 * (`SIGNAL_ROOM`): until the signal is known the room is drawn empty and hidden from assistive
 * technology, so it holds the control's width and no screen reader hears it or find-in-page
 * matches in it. The room carries `data-preset-signal` either way. Threads' signal holds no room,
 * and is drawn only once it is known (`IssuePresets`'s `threads`).
 */
function Signal({
  id,
  preset,
  signal,
}: {
  id?: string;
  preset: DrawnSignal["preset"];
  signal: PresetSignal | undefined;
}): ReactNode {
  const room = preset === "threads" ? "" : ` ${SIGNAL_ROOM[preset]}`;
  return (
    <span
      aria-hidden={signal === undefined ? true : undefined}
      className={`inline-block${room} text-xs leading-4 font-medium ${pageQuietText}`}
      data-preset-signal={preset}
      id={id}
    >
      {signal === undefined ? null : (
        <>
          <span data-preset-count={preset} {...authorText}>
            {signal.count}
          </span>
          {signal.unit === undefined ? null : (
            <span {...pageChrome}> {FILTER_SIGNAL_WORDS[signal.unit]}</span>
          )}
          {signal.flag === undefined ? null : (
            <span
              className={signal.flag.word === "failing" ? pageFailedText : pageDecisionText}
              data-preset-flag={signal.flag.word}
              {...pageChrome}
            >
              {" · "}
              <span {...authorText}>{signal.flag.count}</span>{" "}
              {FILTER_SIGNAL_WORDS[signal.flag.word]}
            </span>
          )}
        </>
      )}
    </span>
  );
}
