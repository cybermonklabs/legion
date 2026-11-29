import { type KeyboardEvent, type ReactNode, useEffect, useId, useRef, useState } from "react";
import { flushSync } from "react-dom";
import { useLocation, useNavigate } from "react-router-dom";
import { SearchBox } from "../../components/SearchBox";
import {
  borderTransparent,
  focusVisibleRing,
  pageDecisionText,
  pageFailedText,
  pageHairBorder,
  pageHeaderControl,
  pageInkBorder,
  pageInkText,
  pageMenu,
  pageMenuItem,
  pageMutedText,
  pagePaperBg,
  pageQuietText,
} from "../../theme/classes";
import { buildIssuePath } from "../refs/routes";
import { dialogOpen, useMediaQuery } from "../shell/useDialog";
import { FILTER_ROW_ATTRIBUTE, HEADER_SCROLLS_QUERY } from "./identity-block";
import { presetPath } from "./issue-address";
import { authorText, pageChrome } from "./page-structure";
import {
  CONTROL_LABELS,
  FILTER_SIGNAL_WORDS,
  PRESET_NAMES,
  PRESET_ORDER,
  type Preset,
} from "./page-words";
import { type Filter, isFilter, type PresetSignal } from "./presets";
import { IN_MORE, ROW_CONTROL_ATTRIBUTE, ROW_MORE_ATTRIBUTE, useRowFit } from "./row-fit";
import { useShortcutHelpOpener } from "./shortcut-help-opener";

/**
 * The view row (R2, R11, R20, and the prototype's view tabs): eight controls, Dashboard - the
 * page's opening view, which draws no signal (dispatch://INFRA-5702/spec#b-r-new-page) - and
 * Conversation - the page with no view on - then Spec, Verification, Plan, Decisions and Threads,
 * and part N's Documents; the four filters draw signals, Threads draws its count where it has one
 * (Threads' spec), and Dashboard, Conversation and Documents draw none. Keys sits at the right end.
 *
 * The row is one line at every width (the architect's ruling 5, the 1440 and 390 px pictures).
 * At 760 px and below the row is the one control and Outline,
 * which stay at the top of the screen while the header scrolls away (`identity-block.ts` finds
 * the row by `FILTER_ROW_ATTRIBUTE`), and Keys is not drawn.
 *
 * One view is on at a time or none. The row is a toolbar of toggle buttons, each carrying
 * `aria-pressed`: pressing a view turns it on and any other off, pressing the view that is on
 * turns it off, and pressing Conversation turns every view off. Each control's state is an
 * address of its own (`issue-address.ts`'s `presetPath`), so pressing one is navigation and a
 * view survives a reload and a link. The toolbar is one tab stop, the control that is pressed,
 * or the row's first where that one is in More; the arrow keys, Home and End move between those
 * drawn on the row, and Enter and Space press.
 *
 * A toggle is the prototype's `.tab`: its name, which is the button, named by that word alone -
 * the word a voice user says. A control's signal is beside the button in the same box, as a
 * `<label>` so a press on the count presses the button too. The signal is the button's
 * description (`aria-describedby`), not a word drawn inside the button and missing from its
 * name (WCAG 2.5.3). Each filter holds its signal's room from its first draw, empty until the
 * counts are read (`Signal`), so no control moves when they arrive. Threads holds no room: it
 * draws its signal only where it has one.
 *
 * From 1280 px, which is where R2 says the views are one row, the row takes root R2's rule: its
 * controls, in their fixed order, are the eight (`PRESET_ORDER`), then the version control,
 * Filter and Keys at its end, and each control that fits is drawn whole, with its count and its
 * words. The controls that do not fit move, from the row's end, into one More at its very end,
 * outside the toolbar, whose menu draws each of them with its count and its words and opens each
 * as the row does; More is drawn as the active control is where that control is in it, and where
 * every control fits no More is drawn. The open words box, and the version control while its
 * panel is open, stay on the row, at its end before More, and the controls before them that then
 * do not fit move into More. Which controls move is `row-fit.ts`'s, from the widths they measure
 * and the room the row has left of Details' drawer while it is open, which is drawn over the
 * row's end, so the row never wraps, never runs past its end or under the drawer, and no control
 * is drawn over another. Below 1280 px - R2's 1024 px and every width between, where the row of
 * five, before Dashboard and Documents, and the small controls measured up to 47 px wider than
 * the row at 1025 px with a view on - and at any width where not even the row's first control
 * fits beside More, it is one control naming the one on, with its signal if drawn, which opens a
 * menu of the eight, each a `menuitemradio` that says whether it is the one on; below 1024 px the
 * Outline control stands beside it (R2, R14). The one control and More are WAI-ARIA menu
 * buttons: Enter, Space, Down and Up open the menu, the one control's with the focus on the view
 * that is on and More's on its first item; Up and Down move in it, wrapping, and Home and End go
 * to its ends; Escape closes it and gives the focus back to its control, and Tab closes it.
 */
export function IssuePresets({
  active,
  filter,
  issueKey,
  onFilterChange,
  outline,
  signals,
  sheet,
  threads,
  toolbar,
}: {
  /** What the filter by words holds, which is `?q=`. No words control is drawn without it and
   *  `onFilterChange`. */
  filter?: string;
  active: Preset;
  issueKey: string;
  onFilterChange?: (next: string) => void;
  /** The Outline control, beside the one control below 1024 px where the Contents pane is not
   *  drawn (R14), and undefined wherever no Outline control is drawn. */
  outline?: ReactNode;
  /** The Outline sheet below 1024 px, handed the two small controls this row moves into it there
   *  - the version control and the filter by words (part N's R4) - with a view on too. Where it
   *  is not given the two stand at the row's right end, as on Documents and on a document drawn
   *  as the stage, which draw no sheet. A caller that gives it leaves `outline` undefined, so
   *  the row draws one Outline control (`slots/view-row.tsx`). */
  sheet?: (tools: ReactNode) => ReactNode;
  /** What each filter control draws after its name (`presets.ts`'s `filterSignals`). Dashboard
   *  draws no signal, since what waits on the reader is counted in the header
   *  (Dashboard's spec), and nor do Conversation and Documents.
   *  The whole record is undefined until the counts can be read (`slots/view-row.tsx`), and until
   *  then each filter holds its signal's room empty. */
  signals?: Readonly<Record<Filter, PresetSignal>>;
  /** What the Threads control draws after its name: the number of the rows of Waiting on me, in
   *  the words `new_replies` (dispatch://INFRA-5704/spec#b-r-control). It is read off no tree, so
   *  it is drawn whether or not `signals` is, and it is undefined at 0 and while its read has not
   *  answered (`slots/view-row.tsx`): then the control draws its name alone, and holds no room. */
  threads?: PresetSignal;
  /** The version control: the view's document's while a view is on, or the opened document's;
   *  none with neither (part N's R3). */
  toolbar?: ReactNode;
}): ReactNode {
  const navigate = useNavigate();
  const { pathname } = useLocation();
  // Part N's Documents hands its list the address it is pressed at (`press`).
  const { search } = useLocation();
  const openKeys = useShortcutHelpOpener();
  // The row of eight is drawn exactly where the one control is not.
  const row = !useMediaQuery(ONE_CONTROL_QUERY);
  // Where the header scrolls away, the row holds the one control and Outline alone.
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
  // its first draw; Threads its count where it has one; Dashboard, Conversation and Documents
  // nothing.
  const drawnSignal = (preset: Preset): DrawnSignal | undefined => {
    if (isFilter(preset)) return { preset, signal: signals?.[preset] };
    return preset === "threads" && threads !== undefined ? { preset, signal: threads } : undefined;
  };
  const activeSignal = drawnSignal(active);
  // Part N's version control opens its panel, and the page still opens at most one menu at a
  // time: opening the panel shuts the row's own, and the row's shuts the panel.
  const [versionOpen, setVersionOpen] = useState(false);
  const versionPanelId = `${ids}-version`;
  const versionToggle = useRef<HTMLButtonElement>(null);
  // The last press React carried up through the version panel (`onPointerDown` below): a press
  // in the panel, or in a list the panel opened.
  const versionPress = useRef<Event | null>(null);
  // From 1280 px the controls that do not fit move into More, from the row's end, while the words
  // box, open (`WordsFilter`'s `onCaret`, or words in it), and the version control, its panel
  // open, stay on the row; where not even the row's first control fits beside More, the row is
  // the one control (`row-fit.ts`).
  const [wordsCaret, setWordsCaret] = useState(false);
  const fit = useRowFit(wrapper, [
    ...(versionOpen ? ["version"] : []),
    ...(wordsCaret || (filter ?? "") !== "" ? ["filter"] : []),
  ]);
  const drawsRow = row && !fit.one;
  // From 1280 px the row keeps clear the end Details' drawer stands over, so More, or the one
  // control's small controls, stand left of it.
  const clearOfDetails = row && fit.covered > 0 ? { paddingRight: fit.covered } : undefined;
  const inMore = (name: RowName) => drawsRow && fit.moved.includes(name);
  // More, the row's menu button at its very end, which takes the focus back as the one control
  // does.
  const more = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    if (open !== undefined) setVersionOpen(false);
  }, [open]);
  useEffect(() => {
    if (!versionOpen) return;
    setOpen(undefined);
    const inDialog = (target: EventTarget | null) =>
      target instanceof Element && target.closest('[role="dialog"]') !== null;
    // A press in the list the panel's picker opened (`MultiSelect`) is no press outside it,
    // though the list stands outside the panel, portalled to the body: as `AnchoredPanel` counts
    // a press in a panel opened inside it as one in itself, the reader picking a version, or
    // typing in the list's text box, is still in the panel they opened the list from. The panel
    // is no `AnchoredPanel`, since it is drawn while it is shut too, so it reads that press as
    // React carries it: through the portal along React's own tree, to the panel's own handler.
    // React hears the press at the body the list is portalled to, before it reaches this
    // listener at the document, so the handler has marked it by then (`versionPress`).
    const closeOutside = (event: PointerEvent) => {
      if (inDialog(event.target) || event === versionPress.current) return;
      if (!(event.target instanceof Node) || wrapper.current?.contains(event.target) !== true) {
        setVersionOpen(false);
      }
    };
    // The press is the open menu's alone: the page's own Escape - which closes a document
    // opened in place of the outline and turns a view off - waits for the next one. An Escape
    // in the picker's list never reaches here: the list's `AnchoredPanel` takes it at the
    // document's capture phase and stops it, so it closes the list alone and puts the reader
    // back on the picker's trigger in the panel (`useNestedPanels`), whose next Escape is this.
    const closeOnEscape = (event: globalThis.KeyboardEvent) => {
      if (event.key !== "Escape" || inDialog(event.target)) return;
      event.preventDefault();
      setVersionOpen(false);
      // The panel's Escape gives the focus back to its control, as the row's menu to its chooser.
      if (document.getElementById(versionPanelId)?.contains(document.activeElement) === true) {
        versionToggle.current?.focus({ preventScroll: true });
      }
    };
    document.addEventListener("pointerdown", closeOutside);
    document.addEventListener("keydown", closeOnEscape);
    return () => {
      document.removeEventListener("pointerdown", closeOutside);
      document.removeEventListener("keydown", closeOnEscape);
    };
  }, [versionOpen, versionPanelId]);

  useEffect(() => {
    // The menu that opened or closed: the one control's or More's.
    const menu = open ?? wasOpen.current;
    const opened = wasOpen.current === undefined && open !== undefined;
    const closed = wasOpen.current !== undefined && open === undefined;
    wasOpen.current = open;
    if (opened) {
      // The one control's menu opens on the view that is on, and More's on its first item.
      const item =
        menu === "more" ? '[role^="menuitem"]' : '[role="menuitemradio"][aria-checked="true"]';
      wrapper.current?.querySelector<HTMLElement>(item)?.focus();
      return;
    }
    if (!closed) return;
    if (leftByTab.current) {
      leftByTab.current = false;
      return;
    }
    const focus = document.activeElement;
    if (focus === null || focus === document.body || wrapper.current?.contains(focus) === true) {
      (menu === "more" ? more : chooser).current?.focus();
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
    // Details' drawer asks it.
    const closeOnEscape = (event: globalThis.KeyboardEvent) => {
      if (event.key !== "Escape" || inDialog(event.target)) return;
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
    // Part N's words (its R4) go with the reader, as `?q=`, to the control they press.
    const words =
      filter === undefined || filter === "" ? "" : `?${new URLSearchParams({ q: filter })}`;
    // Part N's Documents (its R4): its list goes back to the address it was opened from on
    // Escape (the location's `outline`, `escape-order.ts`).
    if (preset === "documents" && active !== "documents") {
      navigate(`${presetPath(issueKey, "documents")}${words}`, {
        state: { outline: `${pathname}${search}` },
      });
      return;
    }
    // The view pressed draws with the words, and the box keeps them.
    if (words !== "") {
      const to = preset === active && preset !== "conversation" ? "conversation" : preset;
      navigate(`${presetPath(issueKey, to)}${words}`);
      return;
    }
    navigate(
      presetPath(issueKey, preset === active && preset !== "conversation" ? "conversation" : preset)
    );
  };
  const walk = (event: KeyboardEvent<HTMLElement>, from: Preset) => {
    // The arrow keys walk the toggles drawn on the row alone: a toggle in More takes no focus.
    const drawn = PRESET_ORDER.filter((preset) => !inMore(preset));
    const at = drawn.indexOf(from);
    const to = step(event.key, at, drawn.length, "ArrowLeft", "ArrowRight");
    const next = to === undefined ? undefined : drawn[to];
    if (next === undefined) return;
    event.preventDefault();
    toggles.current[next]?.focus();
  };
  // Inside the open menu, Up and Down move between the eight, wrapping, and Home and End go to
  // the ends. Tab closes it: the focus goes back to the control first, so Tab moves on from the
  // control, and the items take no tab stop of their own.
  const walkMenu = (event: KeyboardEvent<HTMLElement>) => {
    if (event.key === "Tab") {
      leftByTab.current = true;
      (open === "more" ? more : chooser).current?.focus();
      setOpen(undefined);
      return;
    }
    const items = [...event.currentTarget.querySelectorAll<HTMLElement>('[role^="menuitem"]')];
    const at = event.target instanceof HTMLElement ? items.indexOf(event.target) : -1;
    const to = at < 0 ? undefined : step(event.key, at, items.length, "ArrowUp", "ArrowDown");
    if (to === undefined) return;
    event.preventDefault();
    items[to]?.focus();
  };
  // The control the toolbar's one tab stop rests on, which the arrow keys move from.
  const [stop, setStop] = useState<Preset>(active);
  useEffect(() => setStop(active), [active]);
  // The row's first toggle is the tab stop where the one it rests on is in More.
  const tabStop = inMore(stop) ? PRESET_ORDER[0] : stop;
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
  // An item of More's menu shuts the menu, the focus going back to More, and then does what its
  // control does on the row: a view's press; the version control's panel, the control pinned to
  // the row with the focus on it; the words box, pinned with the caret in it, opened from its
  // control as `t f` opens it (`useIssueKeymap.ts`); and Keys' list.
  const fromMore = (act: () => void) => () => {
    flushSync(() => setOpen(undefined));
    act();
  };
  const toolActs: Readonly<Record<"filter" | "keys" | "version", () => void>> = {
    filter: () => wrapper.current?.querySelector<HTMLElement>(WORDS_CONTROL)?.click(),
    keys: showKeys,
    version: () => {
      flushSync(() => setVersionOpen(true));
      versionToggle.current?.focus({ preventScroll: true });
    },
  };
  // From 1280 px the small controls stand on the row's line, 7 px above its rule as the toggles'
  // names do, and each carries its name, by which the fit measures it.
  const onRowLine = drawsRow ? "mb-[7px]" : "";

  const keys =
    openKeys === undefined ? null : (
      <button
        className={`${pageHeaderControl} ${inMore("keys") ? IN_MORE : onRowLine}`}
        onClick={showKeys}
        type="button"
        {...{ [ROW_CONTROL_ATTRIBUTE]: "keys" }}
        {...pageChrome}
      >
        {CONTROL_LABELS.keys}
      </button>
    );
  // The small controls, at the row's right end from 761 px up.
  const atTheEnd = (
    <div className={drawsRow ? "contents" : "flex shrink-0 items-center gap-2"}>{keys}</div>
  );
  // Part N's two small controls (R4): the version control, while a view is on or a document is
  // open, and the filter by words. They stand at the row's right end before Keys, and below
  // 1024 px in the Outline sheet (`sheet`); where no sheet is drawn - on Documents, and on a
  // document drawn as the stage - at the row's end.
  const tools = (
    <div className={drawsRow ? "contents" : "flex shrink-0 items-center gap-2"}>
      {toolbar === undefined ? null : (
        <div
          className={`flex shrink-0 ${inMore("version") ? IN_MORE : `relative ${onRowLine}`}`}
          {...{ [ROW_CONTROL_ATTRIBUTE]: "version" }}
        >
          <button
            aria-controls={versionPanelId}
            aria-expanded={versionOpen}
            className={pageHeaderControl}
            onClick={() => setVersionOpen((shown) => !shown)}
            ref={versionToggle}
            type="button"
            {...pageChrome}
          >
            {CONTROL_LABELS.version}
            <MenuMark />
          </button>
          {/* Drawn while it is shut too, so a version the reader picked, a name they typed and
              a comparison they opened outlive the control closing. React hands its press
              handler every press in it and in a list it opened, though that list is portalled
              to the body, which is how the panel tells a press in its picker's list from one
              outside it (`closeOutside`). */}
          <div
            className={`absolute top-full right-0 z-30 mt-1 w-max max-w-[min(480px,calc(100vw-24px))] rounded-[10px] border p-2 shadow-[0_12px_30px_rgba(28,25,23,0.18)] ${pageHairBorder} ${pagePaperBg}`}
            hidden={!versionOpen}
            id={versionPanelId}
            onPointerDown={(event) => {
              versionPress.current = event.nativeEvent;
            }}
          >
            {toolbar}
          </div>
        </div>
      )}
      {filter === undefined || onFilterChange === undefined ? null : (
        <span
          className={
            drawsRow ? `flex shrink-0 ${inMore("filter") ? IN_MORE : onRowLine}` : "contents"
          }
          {...{ [ROW_CONTROL_ATTRIBUTE]: "filter" }}
        >
          <WordsFilter filter={filter} onCaret={setWordsCaret} onFilterChange={onFilterChange} />
        </span>
      )}
    </div>
  );
  // The same two in the Outline sheet below 1024 px, each drawn open: the sheet is where the
  // reader went to find them.
  const inTheSheet = (
    <>
      {toolbar}
      {filter === undefined || onFilterChange === undefined ? null : (
        <WordsFilter filter={filter} inSheet onFilterChange={onFilterChange} />
      )}
    </>
  );
  const filterRow = { [FILTER_ROW_ATTRIBUTE]: "" };

  if (!drawsRow) {
    return (
      // The prototype's `#viewbar`: the one control and Outline on one line, 8 px above and
      // below, and from 761 px the small controls at its right end.
      <div
        className="flex min-w-0 items-center gap-2 py-2"
        ref={wrapper}
        style={clearOfDetails}
        {...filterRow}
      >
        {/* Named by what it draws - "Spec 21" - since the signal is inside this control and
            nothing holds it to a name of its own (WCAG 2.5.3). */}
        <div
          className="relative flex min-w-0 max-[761px]:flex-1 min-[761px]:shrink"
          data-testid="issue-presets"
        >
          <button
            aria-expanded={open === "presets"}
            aria-haspopup="menu"
            className={`flex min-w-0 flex-1 items-center justify-between gap-2 rounded-lg border px-3 py-1.5 text-sm leading-5 font-semibold ${pageHairBorder} ${pagePaperBg} ${pageInkText} ${focusVisibleRing}`}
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
          >
            <span className="flex min-w-0 items-baseline gap-1.5">
              <span data-preset-name="" {...pageChrome}>
                {PRESET_NAMES[active]}
              </span>
              {activeSignal === undefined ? null : (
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
                  <button
                    aria-checked={preset === active}
                    aria-labelledby={
                      signal === undefined
                        ? nameId(preset)
                        : `${nameId(preset)} ${signalId(preset)}`
                    }
                    className={`${pageMenuItem} flex items-baseline gap-1.5`}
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
        {/* After the one control, as the 390 px picture draws it. */}
        {sheet === undefined ? null : sheet(inTheSheet)}
        {outline}
        {phone ? null : (
          <>
            <span className="flex-1" />
            {sheet === undefined ? tools : null}
            {atTheEnd}
          </>
        )}
        {/* At 760 px and below too, where no sheet is drawn: Documents and a document. */}
        {phone && sheet === undefined ? tools : null}
      </div>
    );
  }

  return (
    <div
      className="relative flex min-w-0 items-end gap-x-2"
      ref={wrapper}
      style={clearOfDetails}
      {...filterRow}
    >
      <div
        aria-label={CONTROL_LABELS.presets}
        className="flex min-w-0 flex-1 items-end gap-0.5"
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
              className={`-mb-px inline-flex shrink-0 items-baseline whitespace-nowrap border-b-2 text-sm leading-5 ${inMore(preset) ? IN_MORE : ""} ${
                on
                  ? `font-semibold ${pageInkText} ${pageInkBorder}`
                  : `${borderTransparent} font-medium ${pageMutedText}`
              }`}
              key={preset}
              {...{ [ROW_CONTROL_ATTRIBUTE]: preset }}
            >
              <button
                aria-describedby={signal === undefined ? undefined : signalId(preset)}
                aria-labelledby={nameId(preset)}
                aria-pressed={on}
                className="pt-[7px] pb-1.5 pl-3 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-page-ink"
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
                tabIndex={preset === tabStop ? 0 : -1}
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
                  of that activation. */}
              {/* biome-ignore lint/a11y/useKeyWithClickEvents: the button beside it is the
                  keyboard's way in; the label takes no focus, so no key reaches it. */}
              <label
                className="cursor-pointer pt-[7px] pr-3 pb-1.5 pl-1.5"
                htmlFor={toggleId(preset)}
                onClick={(event) => {
                  event.preventDefault();
                  press(preset);
                }}
                onMouseDown={(event) => event.preventDefault()}
              >
                {drawn === undefined ? null : (
                  <Signal id={signalId(preset)} preset={drawn.preset} signal={signal} />
                )}
              </label>
            </span>
          );
        })}
      </div>
      {tools}
      {atTheEnd}
      {/* More (root R2's rule): the controls that do not fit, from the row's end, in one menu
          button at its very end, outside the toolbar, whose menu draws each with its count and
          its words; drawn as the active control is, as `on` draws a toggle, where that control
          is in it. Mounted where nothing is in it too, `IN_MORE`, so its width is known. */}
      <div
        className={fit.moved.length === 0 ? IN_MORE : "relative -mb-px flex shrink-0"}
        {...{ [ROW_MORE_ATTRIBUTE]: "" }}
      >
        <button
          aria-expanded={open === "more"}
          aria-haspopup="menu"
          className={`inline-flex items-center gap-1 whitespace-nowrap border-b-2 pt-[7px] pr-2 pb-1.5 pl-3 text-sm leading-5 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-page-ink ${
            inMore(active)
              ? `font-semibold ${pageInkText} ${pageInkBorder}`
              : `${borderTransparent} font-medium ${pageMutedText}`
          }`}
          onClick={() => setOpen((shown) => (shown === "more" ? undefined : "more"))}
          // Down and Up open the menu as Enter and Space do.
          onKeyDown={(event) => {
            if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return;
            event.preventDefault();
            setOpen("more");
          }}
          // As the one control's press does, the press leaves the focus where it is; the menu
          // takes it once it opens.
          onMouseDown={(event) => event.preventDefault()}
          ref={more}
          type="button"
        >
          <span {...pageChrome}>{CONTROL_LABELS.more}</span>
          <MenuMark />
        </button>
        {open === "more" ? (
          <div className={`${pageMenu} right-0`} onKeyDown={walkMenu} role="menu">
            {ROW_ORDER.filter(inMore).map((name) => {
              if (name === "filter" || name === "keys" || name === "version") {
                return (
                  <button
                    className={`${pageMenuItem} flex items-baseline gap-1.5`}
                    key={name}
                    onClick={fromMore(toolActs[name])}
                    role="menuitem"
                    tabIndex={-1}
                    type="button"
                  >
                    <span aria-hidden="true" className="w-3 shrink-0" />
                    <span {...pageChrome}>{CONTROL_LABELS[name]}</span>
                  </button>
                );
              }
              // A view, as the one control's menu draws it: named by its name and any signal it
              // draws, and checked where it is the one on; pressed as its toggle is.
              const drawn = drawnSignal(name);
              const itemName = `${ids}-more-name-${name}`;
              const itemSignal = `${ids}-more-signal-${name}`;
              return (
                <button
                  aria-checked={name === active}
                  aria-labelledby={
                    drawn?.signal === undefined ? itemName : `${itemName} ${itemSignal}`
                  }
                  className={`${pageMenuItem} flex items-baseline gap-1.5`}
                  key={name}
                  onClick={fromMore(() => press(name))}
                  role="menuitemradio"
                  tabIndex={-1}
                  type="button"
                >
                  <span aria-hidden="true" className={`w-3 shrink-0 ${pageInkText}`}>
                    {name === active ? "●" : ""}
                  </span>
                  <span id={itemName} {...pageChrome}>
                    {PRESET_NAMES[name]}
                  </span>
                  {drawn === undefined ? null : (
                    <Signal id={itemSignal} preset={drawn.preset} signal={drawn.signal} />
                  )}
                </button>
              );
            })}
          </div>
        ) : null}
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

/** Which of the row's menus is open: the one control's or More's; the page opens at most one at
 *  a time. */
type OpenMenu = "presets" | "more" | undefined;

/** A control of the row from 1280 px, by the name it carries (`ROW_CONTROL_ATTRIBUTE`). */
type RowName = Preset | "filter" | "keys" | "version";

/** The row's controls from 1280 px in their fixed order (root R2), which More's menu keeps: the
 *  eight, then the version control, Filter and Keys at its end. */
const ROW_ORDER: readonly RowName[] = [...PRESET_ORDER, "version", "filter", "keys"];

/** The widths the row is one control at: below 1280 px, from which R2 has the views one row.
 *  1279 px, not `80rem`: the row's widths are the reader's pixels, as the header's are. */
const ONE_CONTROL_QUERY = "(max-width: 1279px)";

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
 * those 32 px. With Keys (50 px) and the row's two 8 px gaps the row needs 798 px and
 * Dashboard's, which the 1168 px the row has at 1280 px (less the 56 px rail and the 28 px
 * insets) and the 1328 px it has at 1440 px hold on one line. Below 1280 px the one control's
 * widest name and room, Decisions', take 230 px of the 362 px it has at 390 px; the menu is at
 * least 260 px wide (`pageMenu`), and its widest item, Decisions with its room, takes 214 px of
 * the 246 px inside its padding and rule, so no item widens it when the signals arrive. The last
 * two controls of the row hold no room: Threads, whose count `Signal` draws with none, and
 * Documents, which draws no signal (`drawnSignal`); so these widths leave them out.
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

/**
 * The filter by words (R2's `?q=`, `t f`, part N's R4 and its ST-1): one small control while it
 * holds no words, which opens the box with the caret in it, and the box itself while it holds
 * words or the caret: emptied with the caret in it, it stays open, and left empty it shuts back
 * into its control. In the Outline sheet the box is drawn open. The box is `main`'s one search box
 * (`SearchBox`), which shows its name as its placeholder, so a reader sees what it is for before
 * typing (WCAG 3.3.2), and is at least 24 px tall at every width, as the row's controls are.
 * `SearchBox` takes no mark and no `onFocus` of a page's own, so the element around it carries
 * the mark and the caret's `onFocus` and draws no box (`contents`): the box's focus reaches it, as
 * React's `onFocus` bubbles.
 */
function WordsFilter({
  filter,
  inSheet = false,
  onCaret,
  onFilterChange,
}: {
  filter: string;
  inSheet?: boolean;
  /** Hears whether the box holds the caret at each change, in the press that changes it, and
   *  false as the box goes: the row keeps the open box on its line by it (`row-fit.ts`). */
  onCaret?: (caret: boolean) => void;
  onFilterChange: (next: string) => void;
}): ReactNode {
  // Whether the box holds the caret, or was opened to take it.
  const [caret, setOwnCaret] = useState(false);
  const setCaret = (next: boolean) => {
    setOwnCaret(next);
    onCaret?.(next);
  };
  useEffect(() => () => onCaret?.(false), [onCaret]);
  const box = useRef<HTMLInputElement>(null);
  // The control's press opens the box with the caret in it, once the box is drawn.
  useEffect(() => {
    if (caret) box.current?.focus();
  }, [caret]);
  if (!inSheet && !caret && filter === "") {
    return (
      <button
        className={pageHeaderControl}
        {...{ [WORDS_FILTER_ATTRIBUTE]: "" }}
        onClick={() => setCaret(true)}
        type="button"
        {...pageChrome}
      >
        {CONTROL_LABELS.filter}
      </button>
    );
  }
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: it draws no box and takes no focus - the focus it hears is its search box's, the control inside it.
    <span className="contents" {...{ [WORDS_FILTER_ATTRIBUTE]: "" }} onFocus={() => setCaret(true)}>
      <SearchBox
        className={inSheet ? "w-full basis-full" : "w-40"}
        data-testid="issue-filter"
        label={CONTROL_LABELS.filter}
        onBlur={() => setCaret(false)}
        onChange={onFilterChange}
        placeholder={CONTROL_LABELS.filter}
        ref={box}
        size="compact"
        value={filter}
      />
    </span>
  );
}

/** The mark the filter by words carries, on its small control and on the element that holds its
 *  box, by which `t f` finds it (`useIssueKeymap.ts`) and Escape tells the box and the control
 *  apart (`escape-order.ts`). */
export const WORDS_FILTER_ATTRIBUTE = "data-words-filter";

/** The filter by words open as its box: the one input inside the element that carries the mark. */
export const WORDS_BOX = `[${WORDS_FILTER_ATTRIBUTE}] input`;

/** The filter by words' small control, which carries the mark itself and opens into the box. */
export const WORDS_CONTROL = `button[${WORDS_FILTER_ATTRIBUTE}]`;

/** The view row's Outline control, whose sheet holds the filter by words below 1024 px: `t f`
 *  opens it where the words control is not drawn (`useIssueKeymap.ts`). */
export const OUTLINE_CONTROL = `[${FILTER_ROW_ATTRIBUTE}] button[aria-haspopup="dialog"]`;
