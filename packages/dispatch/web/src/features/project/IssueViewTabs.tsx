import { createContext, type ReactNode, useContext, useId, useState } from "react";
import { createPortal } from "react-dom";
import type { LegionBoardHeader } from "../../api/types";
import type { BarActionProps } from "../../components/BarAction";
import { PLUS_GLYPH } from "../../components/bar-look";
import { QueryError } from "../../components/QueryError";
import { type TabDefinition, Tabs, tabButtonId } from "../../components/Tabs";
import type { ViewPanelProps } from "../../components/ViewPanel";
import { surfaceMutedHoverBg, surfaceMutedStrongBg, textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  focusVisibleRing,
  surfaceBg,
  surfaceMutedBg,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { AbsoluteTime } from "../refs/Timestamp";
import type { BoardToggles } from "./issues-tab-board";
import type { ActiveView, BuiltInView, SavedView, ViewLayout, ViewNameCheck } from "./issues-views";

/**
 * The Issues tab's own parts above the table: the row of view tabs with their counts and the
 * alert line under it; the page's own controls of the control bar, which it hands the bar as
 * their props (`ControlRow`): Save view, an action with a panel, and the (i) hint; and the
 * layout controls in the project page's header: the Table and Board switch and the Board's
 * toggles. None of them narrows the rows.
 */

/** What the view tabs' ids start with, so a view tab's button is found by its view
 *  (`viewTabButtonId`). */
const VIEW_TABS = "views";

/** A view tab's id among the view tabs: a built-in view's own id, or a saved view's name after
 *  `saved-`, written so that it holds no space. */
function viewTabId(view: ActiveView): string {
  return view.kind === "built-in" ? view.id : `saved-${encodeURIComponent(view.name)}`;
}

/** The DOM id of the view tab of `view`, which takes the focus where a press draws new tabs in
 *  place of the one it pressed. */
export function viewTabButtonId(view: ActiveView): string {
  return tabButtonId(VIEW_TABS, viewTabId(view));
}

const panelButton = `inline-flex min-h-11 shrink-0 items-center rounded-md border px-1 text-xs font-medium whitespace-nowrap md:min-h-8 md:px-1.5 ${borderDefault} ${surfaceMutedHoverBg} ${textSecondaryOnCanvas} ${focusVisibleRing}`;

/** A failed read the alert line names: its whole error, and the way to read it again. */
export interface ReadFailure {
  readonly message: string;
  readonly retry: () => void;
  readonly retrying: boolean;
}

/**
 * The row of view tabs (`Tabs`, with its keyboard: the arrow keys, Home and End): Open and Done,
 * then each saved view, each with its count where the page can count it and the dot of the view
 * the reader changed, then the open saved view's delete button after the tabs, since the
 * tablist holds tabs alone. A press on a tab opens its view as it was saved, so a press on the
 * changed tab gives its view back. Under the row, the alert line: a failed read of the daemon
 * setting, the daemon's last read failed, or a failed read of the board or of the closed rows'
 * facts, each on a line of its own with its whole error (`QueryError`).
 */
export function IssueViewTabs({
  active,
  boardFailure,
  changed,
  counts,
  daemonFailure,
  daemonReadError,
  factsFailure,
  onDelete,
  onSelect,
  onSelectSaved,
  saved,
  savedCounts,
  views,
}: {
  active: ActiveView;
  /** The read of the Legion board failed: the Legion cells show the error mark. */
  boardFailure: ReadFailure | undefined;
  /** The open view differs from its own: its tab shows the dot. */
  changed: boolean;
  /** Each built-in view's count by its id; a view the page cannot count now has none. */
  counts: ReadonlyMap<string, number | undefined>;
  /** The daemon setting's read failed, and no read has answered: the page is drawn as a
   *  project with no Legion daemon. */
  daemonFailure: ReadFailure | undefined;
  /** The board's header says the daemon's last read failed: its error, or "" for none given. */
  daemonReadError: string | undefined;
  /** The read of the closed rows' Legion facts failed. */
  factsFailure: ReadFailure | undefined;
  onDelete: (name: string) => void;
  onSelect: (id: BuiltInView["id"]) => void;
  onSelectSaved: (name: string) => void;
  saved: readonly SavedView[];
  /** Each saved view's count by its name; one the page cannot count now has none. */
  savedCounts: ReadonlyMap<string, number | undefined>;
  views: readonly BuiltInView[];
}): ReactNode {
  const alerts =
    daemonFailure !== undefined ||
    daemonReadError !== undefined ||
    boardFailure !== undefined ||
    factsFailure !== undefined;
  // The open saved view, whose delete button follows the tabs: a tablist holds tabs alone.
  const openSaved =
    active.kind === "saved" ? saved.find((view) => view.name === active.name) : undefined;
  const activeId = viewTabId(active);
  // Each tab, and what a press on it opens.
  const entries: { readonly tab: TabDefinition<string>; readonly open: () => void }[] = [
    ...views.map((view) => ({
      count: counts.get(view.id),
      id: viewTabId({ kind: "built-in", id: view.id }),
      name: view.name,
      open: () => onSelect(view.id),
    })),
    ...saved.map((view) => ({
      count: savedCounts.get(view.name),
      id: viewTabId({ kind: "saved", name: view.name }),
      name: view.name,
      open: () => onSelectSaved(view.name),
    })),
  ].map(({ count, id, name, open }) => {
    // Only the open tab is marked: another view is not changed by the reader's changes.
    const marked = changed && id === activeId;
    const counted = count === undefined ? "" : `, ${count} ${count === 1 ? "issue" : "issues"}`;
    return {
      open,
      // Its view's name, its count where it shows one, and its mark.
      tab: {
        changed: marked,
        count,
        id,
        label: name,
        name: `${name}${counted}${marked ? ", changed" : ""}`,
      },
    };
  });
  return (
    <div className="flex flex-col gap-1">
      <Tabs
        activeTab={activeId}
        ariaLabel="Views"
        idPrefix={VIEW_TABS}
        onSelect={(id) => entries.find((entry) => entry.tab.id === id)?.open()}
        panels={false}
        stacked
        tabs={entries.map((entry) => entry.tab)}
        trailing={
          openSaved === undefined ? null : (
            <button
              aria-label={`Delete saved view ${openSaved.name}`}
              className={`inline-flex min-h-11 min-w-11 items-center justify-center rounded text-xs md:min-h-8 md:min-w-6 md:justify-start md:pl-1 ${textMutedOnCanvas} ${surfaceMutedHoverBg} ${focusVisibleRing}`}
              onClick={() => onDelete(openSaved.name)}
              type="button"
            >
              <span aria-hidden>✕</span>
            </button>
          )
        }
      />
      {alerts ? (
        <div className="flex flex-col gap-0.5">
          {daemonFailure === undefined ? null : (
            <QueryError
              compact
              message={`Could not read the Legion daemon setting: ${daemonFailure.message}`}
              onRetry={daemonFailure.retry}
              retryAriaLabel="Retry reading the Legion daemon setting"
              retrying={daemonFailure.retrying}
            />
          )}
          {daemonReadError === undefined ? null : (
            <QueryError
              compact
              message={
                daemonReadError === ""
                  ? "The last read of the Legion daemon failed."
                  : `The last read of the Legion daemon failed: ${daemonReadError}`
              }
            />
          )}
          {boardFailure === undefined ? null : (
            <QueryError
              compact
              message={`Could not read the Legion board: ${boardFailure.message}`}
              onRetry={boardFailure.retry}
              retryAriaLabel="Retry reading the Legion board"
              retrying={boardFailure.retrying}
            />
          )}
          {factsFailure === undefined ? null : (
            <QueryError
              compact
              message={`Could not read the Legion columns of the closed issues: ${factsFailure.message}`}
              onRetry={factsFailure.retry}
              retryAriaLabel="Retry reading the Legion columns"
              retrying={factsFailure.retrying}
            />
          )}
        </div>
      ) : null}
    </div>
  );
}

/**
 * **Save view**'s panel: a form that asks for a name and saves the view under it. The name is
 * checked (`check`, `checkViewName`): a problem is said under the box, and a name a saved view
 * has asks to replace that view first. `initial` is the name the box opens with: the open saved
 * view's. The panel draws it afresh at each open, so each open starts from `initial`.
 */
function SaveViewForm({
  check,
  close,
  initial,
  onSave,
}: {
  check: (name: string) => ViewNameCheck;
  close: () => void;
  initial: string;
  onSave: (name: string) => void;
}): ReactNode {
  const inputId = useId();
  const [name, setName] = useState(initial);
  // The answer of the last press of Save, until the name changes.
  const [answer, setAnswer] = useState<ViewNameCheck | undefined>(undefined);
  return (
    <form
      className="flex w-full flex-col gap-2 p-2"
      onSubmit={(event) => {
        event.preventDefault();
        const checked = check(name);
        if (checked.kind === "new") {
          onSave(checked.name);
          close();
        } else setAnswer(checked);
      }}
    >
      <label className={`flex flex-col gap-1 text-xs ${textSecondaryOnCanvas}`} htmlFor={inputId}>
        Name
        <input
          // biome-ignore lint/a11y/noAutofocus: the panel opens to type a name
          autoFocus
          className={`min-h-11 rounded-md border px-2 py-1 text-sm md:min-h-0 ${borderDefault} ${surfaceBg}`}
          id={inputId}
          onChange={(event) => {
            setName(event.target.value);
            setAnswer(undefined);
          }}
          value={name}
        />
      </label>
      {answer?.kind === "problem" ? (
        <p className={`text-xs ${dangerText}`} role="alert">
          {answer.problem}
        </p>
      ) : null}
      {answer?.kind === "replace" ? (
        <p className={`text-xs ${textSecondaryOnCanvas}`} role="alert">
          A saved view has the name {answer.replaces}. Replace it?
        </p>
      ) : null}
      <span className="flex gap-2">
        {answer?.kind === "replace" ? (
          <button
            className={panelButton}
            onClick={() => {
              onSave(answer.name);
              close();
            }}
            type="button"
          >
            Replace
          </button>
        ) : (
          <button className={panelButton} type="submit">
            Save
          </button>
        )}
        <button className={panelButton} onClick={close} type="button">
          Cancel
        </button>
      </span>
    </form>
  );
}

/**
 * **Save view**, an action of the control bar with a panel of its own (`BarAction`'s `panel`),
 * which the page hands the bar while the view is changed: the bar draws it after its empty space,
 * before the (i) hint, the columns menu and the display menu, and below 640 px of the bar's
 * width as an item of **More**. The bar is one line that never grows, so its coming and going
 * moves no table row.
 */
export function saveViewAction({
  check,
  initialName,
  onSave,
}: {
  check: (name: string) => ViewNameCheck;
  initialName: string;
  onSave: (name: string) => void;
}): BarActionProps {
  return {
    icon: PLUS_GLYPH,
    label: "Save view",
    // The form is drawn afresh at each open, from the open saved view's name.
    onPress: () => undefined,
    panel: (close) => (
      <SaveViewForm check={check} close={close} initial={initialName} onSave={onSave} />
    ),
  };
}

/** What the (i) hint's panel says: the board's header, or that it is not read yet. */
function DaemonFacts({
  header,
  reading,
}: {
  header: LegionBoardHeader | undefined;
  reading: boolean;
}): ReactNode {
  return (
    <div className={`p-2 text-xs ${textSecondaryOnCanvas}`}>
      {header === undefined ? (
        <p>{reading ? "Loading…" : "Could not read the Legion board."}</p>
      ) : header.read_at === null ? (
        <p>Dispatch has not read the daemon yet.</p>
      ) : (
        <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-0.5">
          <dt className={textMutedOnCanvas}>Capacity</dt>
          <dd>
            {header.slot_cap === null
              ? header.slots_in_use
              : `${header.slots_in_use} of ${header.slot_cap}`}
          </dd>
          <dt className={textMutedOnCanvas}>Trees</dt>
          <dd>{header.trees}</dd>
          <dt className={textMutedOnCanvas}>Last read</dt>
          <dd>
            <AbsoluteTime at={header.read_at} />
          </dd>
        </dl>
      )}
    </div>
  );
}

/**
 * The (i) hint, the control bar's hint slot in a project with a Legion daemon, after Save view:
 * what the board's header says of the daemon, and no other text. Capacity is the issues the
 * daemon runs of its cap ("3 of 4"), or the issues alone where the header names no cap; Trees is
 * its tree count; Last read is the date and the time Dispatch last read the daemon. Before any
 * read, the panel says only that. Its trigger and its panel are named "Legion daemon". The hook
 * keeps whether its panel is open.
 */
export function useDaemonHint(
  /** The board's header, once the board has answered. */
  header: LegionBoardHeader | undefined,
  /** The board's read is still out. */
  reading: boolean
): ViewPanelProps {
  const [open, setOpen] = useState(false);
  return {
    align: "right",
    children: () => <DaemonFacts header={header} reading={reading} />,
    label: "i",
    onOpenChange: setOpen,
    open,
    title: "Legion daemon",
  };
}

/**
 * The layout switch: the table or the Board, of the same view. It is drawn as `main` draws the
 * project header's List and Board: a group named Layout (`fieldset`, whose legend a screen reader
 * alone reads) of two buttons whose `aria-pressed` says which one is chosen, 44 px where a finger
 * is the pointer and 36 px from `md`.
 */
export function LayoutSwitch({
  layout,
  onLayout,
}: {
  layout: ViewLayout;
  onLayout: (layout: ViewLayout) => void;
}): ReactNode {
  return (
    <fieldset className={`inline-flex shrink-0 rounded-xl border p-1 ${borderDefault}`}>
      <legend className="sr-only">Layout</legend>
      {(["table", "board"] as const).map((option) => (
        <button
          aria-pressed={layout === option}
          className={`min-h-11 rounded-lg px-3 text-sm font-medium md:min-h-9 md:px-2 ${layout === option ? surfaceMutedStrongBg : surfaceMutedBg} ${textSecondaryOnCanvas}`}
          key={option}
          onClick={() => onLayout(option)}
          type="button"
        >
          {option === "table" ? "Table" : "Board"}
        </button>
      ))}
    </fieldset>
  );
}

/** A choice of how the Board draws (Show Icebox, Lanes), which narrows nothing: a button that
 *  stays pressed, beside the layout switch and drawn like it, as `main` draws the Board's two
 *  header buttons, and no chip, since a chip of the control bar stands for a narrowing. Its name
 *  stays; `aria-pressed` says whether the choice is on. */
export function ToggleButton({
  children,
  onChange,
  pressed,
}: {
  children: ReactNode;
  onChange: (pressed: boolean) => void;
  pressed: boolean;
}): ReactNode {
  return (
    <button
      aria-pressed={pressed}
      className={`min-h-11 shrink-0 rounded-xl border px-3 text-sm font-medium md:min-h-9 md:px-2 ${borderDefault} ${pressed ? surfaceMutedStrongBg : surfaceMutedBg} ${textSecondaryOnCanvas}`}
      onClick={() => onChange(!pressed)}
      type="button"
    >
      {children}
    </button>
  );
}

/** The project page header's View group, where the Issues tab draws its layout controls
 *  (`IssueLayoutControls`): set by `ProjectPage` once its header is drawn, and null before that
 *  and wherever no project header draws the tab. */
export const IssueViewHeader = createContext<HTMLElement | null>(null);

/**
 * The Issues tab's layout controls, in the project page's header beside its tabs, where `main`
 * draws List and Board (`IssueViewHeader`): the Table and Board switch (`LayoutSwitch`) and, on
 * the Board, its toggles drawn like it, Show Icebox on the Board by Status alone, which has the
 * Icebox rail, and Lanes. The control bar under the tabs holds none of them. They are drawn
 * through a portal from the view, above its table and its Board alike, so a press on the switch
 * leaves the focus on the button it pressed.
 */
export function IssueLayoutControls({
  layout,
  onLayout,
  toggles,
}: {
  layout: ViewLayout;
  onLayout: (layout: ViewLayout) => void;
  /** The Board's toggles, while the Board is drawn, and whether it draws Show Icebox. */
  toggles: (BoardToggles & { readonly icebox: boolean }) | undefined;
}): ReactNode {
  const header = useContext(IssueViewHeader);
  if (header === null) return null;
  return createPortal(
    <>
      <LayoutSwitch layout={layout} onLayout={onLayout} />
      {toggles?.icebox ? (
        <ToggleButton onChange={toggles.setShowIcebox} pressed={toggles.showIcebox}>
          Show Icebox
        </ToggleButton>
      ) : null}
      {toggles === undefined ? null : (
        <ToggleButton onChange={toggles.setLanes} pressed={toggles.lanes}>
          Lanes
        </ToggleButton>
      )}
    </>,
    header
  );
}
