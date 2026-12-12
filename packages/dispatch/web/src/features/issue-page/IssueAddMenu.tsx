import {
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import type { IssueDetails } from "../../api/types";
import { afterComponents } from "../../components/after-components";
import { CONTROL_NAME_ATTRIBUTE } from "../../components/MultiSelect";
import { pageHeaderControl, pageMenu, pageMenuItem } from "../../theme/classes";
import { placeInView } from "../doc/readers-place";
import { assigneeControlName } from "../issue/AssigneeControl";
import { dueDateControlName, dueDateTextControlName } from "../issue/DueDateControl";
import { componentsControlName } from "../issue/IssueComponentsLine";
import { labelsControlName } from "../issue/IssueLabels";
import { repoControlName, repoTextControlName } from "../issue/RepoControl";
import { addPriorityControlName } from "../priorities/IssuePriorityLine";
import { roveFocus } from "../shell/roving";
import { blockedByControlName } from "./details-names";
import type { IssueField } from "./IssueFieldForms";
import { DETAILS_STAGES, useDetailsReadEffect, useMarginDrawerControls } from "./margin-slot";
import { PROPERTY_LABELS, pageChrome } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";
import { USABLE_CONTROL_ATTRIBUTES, usableControl } from "./usable-control";

/**
 * The one control that reaches a property this issue has no value for, in Details. Every
 * property that has a value is drawn where it belongs - in the header or in a row of Details -
 * so nothing is hidden behind this; what it lists is exactly what is not there yet, and picking
 * one opens the control that sets it.
 *
 * Seven of the fields it lists are edited by a control drawn elsewhere on the page (the assignee,
 * the labels, the due date, the issues this one waits on, the repository, the components and the
 * priorities it advances), so the menu presses those rather than holding a second copy of them.
 * It finds each by the name exported for that control - `assigneeControlName`,
 * `labelsControlName`, `dueDateControlName` and `dueDateTextControlName`, `blockedByControlName`,
 * `repoControlName` and `repoTextControlName`, `componentsControlName`, `addPriorityControlName` -
 * so the two sides cannot drift apart, and lists one only while that control takes a press
 * (`usableControl`). A press on an entry opens that property's control, and a control that takes
 * no press opens nothing: Advances presses "Add a priority to CORE-1", the trigger of the
 * priorities' picker, which opens the picker; while the picker's save is out that trigger takes
 * no press (`aria-disabled`), and an Advances listed then would leave the picker shut and the
 * focus on the body when pressed. A control of Details still takes a press while Details is
 * closed, since the reach opens Details first.
 *
 * Which entries can be reached - which decides whether Add is drawn at all, and what its open
 * menu lists - is read from the page, never while the menu renders: during a render the page
 * still holds the previous commit, so a control renamed in the same commit as the issue's value
 * is not found by its new name. Read during the render, removing an issue's last label drew no
 * Add: in the render where the save landed the labels' control was still "Saving labels of
 * CORE-1", that render's commit renamed it "Add a label to CORE-1", and nothing drew the menu
 * again. So it is read after each commit of the menu, and again on each change that can draw,
 * rename or remove a control an entry reaches, or change whether it takes a press, which a
 * `MutationObserver` over Details and the header reports: most such changes are a commit of the
 * control's own component alone, which draws the menu no further time. Read after the menu's
 * own commits only, Add would stay gone once a refused priorities' save gave "Add a priority to
 * CORE-1" its press back in a commit of `IssuePriorityLine` alone; the repository's select and
 * the components' picker, each drawn then once its own read answered, were never seen either.
 * The repository's row still swaps its text - "None" or the repository - and its box in commits
 * of its own control alone.
 */
export function IssueAddMenu({
  drawerBox,
  isClosed,
  issue,
  onOpenField,
  panel,
}: {
  /** The Details drawer's `aside` the panel is placed in (`slots/details.tsx`), or `null` while
   *  the panel is in none. */
  drawerBox: HTMLElement | null;
  isClosed: boolean;
  issue: IssueDetails;
  onOpenField: (field: IssueField) => void;
  /** The panel's element (`IssueMarginPanel`), under which every control of Details an entry
   *  reaches is drawn. */
  panel: RefObject<HTMLElement | null>;
}): ReactNode {
  const [open, setOpen] = useState(false);
  // The labels of the entries whose control takes a press, in `emptyFields`' order, as `read`
  // last found them: none until the first commit, which the layout effect below reads before the
  // page is painted. A read that finds the list as it was keeps the array held, so it draws the
  // menu no further time, and the observer below, which also sees the menu's own drawing, cannot
  // loop.
  const [reachable, setReachable] = useState<readonly string[]>([]);
  const drawer = useMarginDrawerControls();
  const wrapper = useRef<HTMLDivElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const menu = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return;
    // The menu opens with the focus on its first entry, so a reader on the keyboard is in it.
    menu.current?.querySelector<HTMLElement>('[role="menuitem"]')?.focus();
    const closeOutside = (event: PointerEvent) => {
      if (!(event.target instanceof Node) || wrapper.current?.contains(event.target) !== true) {
        setOpen(false);
      }
    };
    // Escape belongs to whatever the reader is in, as an anchored panel takes it
    // (`components/AnchoredPanel.tsx`): the menu takes a press from inside it or from Add,
    // closes and gives the focus back to Add. It reads the press in the capture phase and marks
    // it taken, so neither the phone's Details sheet, which holds the menu, nor Details' own
    // Escape at every other width closes Details on it.
    const closeOnEscape = (event: KeyboardEvent) => {
      if (
        event.key !== "Escape" ||
        !(event.target instanceof Node) ||
        wrapper.current?.contains(event.target) !== true
      ) {
        return;
      }
      event.preventDefault();
      event.stopPropagation();
      trigger.current?.focus();
      setOpen(false);
    };
    document.addEventListener("pointerdown", closeOutside);
    document.addEventListener("keydown", closeOnEscape, true);
    return () => {
      document.removeEventListener("pointerdown", closeOutside);
      document.removeEventListener("keydown", closeOnEscape, true);
    };
  }, [open]);

  const fields = emptyFields(issue);
  // The fields of the latest commit, which `read` reads: which entries the issue lists and the
  // names their controls have both follow the issue, and the observer that calls `read` is not
  // set up again on each render, so `read` takes them from here rather than from the render it
  // was made in.
  const committed = useRef(fields);
  const scan = useRef({
    dirty: false,
    open: drawer?.isOpen() === true,
    paused: false,
    stop: undefined as (() => void) | undefined,
  });
  const read = useCallback((openingMenu = false) => {
    if (!openingMenu && menu.current === null && scan.current.paused) {
      scan.current.dirty = true;
      return;
    }
    scan.current.dirty = false;
    const found = committed.current
      .filter((field) => field.reachable())
      .map((field) => field.label);
    setReachable((held) =>
      held.length === found.length && held.every((label, index) => label === found[index])
        ? held
        : found
    );
  }, []);
  // Keep the last list through the staged opening: answer commits can otherwise force layout
  // before both sections paint. Control scans still run while Details is shut. Opening Add scans
  // immediately, using usableControl's layout-free staging rule, so its entries are current.
  const watcher = useRef<MutationObserver | null>(null);
  const committedIssue = useRef(issue);
  useLayoutEffect(() => {
    if (committedIssue.current !== issue) scan.current.dirty = true;
    committedIssue.current = issue;
    committed.current = fields;
    if (scan.current.paused && menu.current === null) {
      if ((watcher.current?.takeRecords().length ?? 0) > 0) scan.current.dirty = true;
      return;
    }
    read();
  });
  useDetailsReadEffect((current, drawn) => {
    const held = scan.current;
    const nowOpen = current?.open === true;
    const staging = drawn >= 0 && drawn < DETAILS_STAGES.length;
    if (staging || (nowOpen && !held.open)) {
      held.stop?.();
      held.stop = undefined;
      held.paused = true;
      if ((watcher.current?.takeRecords().length ?? 0) > 0) held.dirty = true;
    }
    held.open = nowOpen;
    if (staging || !held.paused) return;
    if (!nowOpen) {
      held.stop?.();
      held.stop = undefined;
      held.paused = false;
      read();
      return;
    }
    if (held.stop !== undefined) return;
    held.stop = afterComponents(() => {
      held.stop = undefined;
      held.paused = false;
      watcher.current?.takeRecords();
      if (held.dirty) read();
    });
  });
  useEffect(() => () => scan.current.stop?.(), []);
  useEffect(() => {
    // Details' history and the Legion block above it hold no control an entry reaches: both are
    // drawn after every row of Details (`IssueMarginPanel`, `DetailsHistory`), and a long history
    // keeps drawing into its entries while its reads answer, a reference's name or an agent's
    // name at a time, as the block does at each change of its live view. A read asks of a control
    // whether it is drawn (`checkVisibility()`), which lays the page out, so a batch of changes
    // made inside them alone reads nothing, and neither does one that draws or takes away either
    // of them whole, as a press's opening of Details reveals the history's pre-mounted entries
    // and draws the block once its live read answers. A change of either's own element, or of
    // anything outside them, is read as before.
    const watching = new MutationObserver((records) => {
      const under = [...((drawerBox ?? panel.current)?.querySelectorAll(UNDER_THE_ROWS) ?? [])];
      if (records.length > 0 && records.every((record) => changesUnderTheRows(record, under))) {
        return;
      }
      if (scan.current.paused && menu.current === null) {
        scan.current.dirty = true;
        watching.takeRecords();
        return;
      }
      read();
    });
    watcher.current = watching;
    let header: Element | null = null;
    const watch = () => {
      header = document.querySelector(ISSUE_HEADER);
      watching.disconnect();
      for (const root of [drawerBox ?? panel.current, header]) {
        if (root !== null) watching.observe(root, WATCHED);
      }
    };
    // The panel is drawn before any `aside` holds it, and can be moved to another: the watch
    // starts again for each `drawerBox`, and the page is read once it is on, so a change made
    // before it started is not missed.
    watch();
    read();
    // The header can be drawn after Details, or drawn again as another element, and only an
    // element drawn can be watched: so the body is watched for drawn and removed elements alone,
    // and the header is watched again, and the page read, whenever the one found has changed.
    // That is one query per change, so the rest of the page's drawing reads no entry.
    const arriving = new MutationObserver(() => {
      if (document.querySelector(ISSUE_HEADER) === header) return;
      watch();
      read();
    });
    arriving.observe(document.body, { childList: true, subtree: true });
    return () => {
      watcher.current = null;
      watching.disconnect();
      arriving.disconnect();
    };
  }, [drawerBox, panel, read]);
  // The entries of this render's fields the page was last read to reach. A field that got a
  // value in this render is gone from them at once; one that lost it joins once the commit is read.
  const entries = fields.filter((field) => reachable.includes(field.label));

  // Add is drawn nowhere on a closed issue or with no entry to list, and the menu shuts with it,
  // set during the render as React has a prop's change reset state. Left open, it would come back
  // drawn open when the issue reopens or a property loses its value again, with the focus not in
  // it, since the effect above puts the focus on its first entry only as it opens, and its
  // listeners on the document would stay on meanwhile. A focus on Add or in its open menu goes
  // with it to the page's body, and stays there, whatever took Add away: another session setting
  // the last property it lists or closing the issue, a read taking its last entry's control away,
  // the command palette's Close issue, and a save of the reader's own that lands while they have
  // tabbed onto Add and sets the last property it lists. None of these is a press live on Add or
  // its menu; a press in its menu closes the menu with Add still drawn, and the control it opens
  // takes the focus. An entry a change made elsewhere takes out of the open menu leaves the focus
  // on the body alike.
  const drawn = !isClosed && entries.length > 0;
  if (!drawn) {
    if (open) setOpen(false);
    return null;
  }
  return (
    <div className="relative flex shrink-0" ref={wrapper}>
      <button
        aria-expanded={open}
        aria-haspopup="menu"
        aria-label={CONTROL_LABELS.add}
        className={pageHeaderControl}
        onClick={() => {
          if (!open) read(true);
          setOpen((shown) => !shown);
        }}
        ref={trigger}
        type="button"
        {...pageChrome}
      >
        {CONTROL_LABELS.add}
      </button>
      {open ? (
        <div
          aria-label={CONTROL_LABELS.add}
          className={`${pageMenu} left-0`}
          // The arrow keys walk the entries, as they walk the page's other lists
          // (`shell/roving.ts`); the press is the menu's, and no key of the page's sees it.
          onKeyDown={(event) => {
            if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return;
            event.preventDefault();
            roveFocus(
              [...event.currentTarget.querySelectorAll<HTMLElement>('[role="menuitem"]')],
              event.target instanceof HTMLElement ? event.target : null,
              event.key === "ArrowDown" ? 1 : -1
            );
          }}
          ref={menu}
          role="menu"
        >
          {entries.map((field) => (
            <button
              className={pageMenuItem}
              key={field.label}
              onClick={() => {
                setOpen(false);
                field.open();
              }}
              role="menuitem"
              type="button"
              {...pageChrome}
            >
              {field.label}
            </button>
          ))}
        </div>
      ) : null}
    </div>
  );

  /** A field's autofocus measures real rows, not the opening's intrinsic placeholders. */
  function openField(field: IssueField): void {
    if (drawer?.isOpen() === true && panel.current?.hasAttribute("data-details-staging")) {
      drawer.setOpen(true, "reader");
    }
    onOpenField(field);
  }

  /** Every property of `issue` with no value, each with the control that sets it. */
  function emptyFields(details: IssueDetails): readonly AddableField[] {
    // The name of a control the panel draws is that control's own, built by the function it
    // exports: neither side spells it, so renaming one renames both and the entry cannot go
    // missing on a word nobody meant to change. A control of the header - the assignee - is
    // reached with Details closed, since on a phone Details covers it; a control of Details is
    // reached with Details open, since shut it takes neither a press nor the focus. Either is
    // reached only while it takes a press (`controlNamed`): a press on an entry opens that
    // property's control, and a control that would not take it opens nothing, so its entry
    // is not listed and a press finds nothing to reach. A row that draws one of two controls
    // for its property names both, and the first of them that takes a press is the one
    // reached. The control is scrolled into view first, since its popover is placed from the
    // control's place on the screen. A select or a text box is focused rather than clicked,
    // since a script's click opens no select's list and puts no focus in a text box.
    const atControl = (...names: readonly string[]) => {
      const reached = () => {
        for (const name of names) {
          const control = controlNamed(name);
          if (control !== null) return control;
        }
        return null;
      };
      return {
        open: () => {
          const control = reached();
          const reach = () => {
            if (control !== null) placeInView(control, { block: "nearest" });
            if (control instanceof HTMLSelectElement || control instanceof HTMLInputElement) {
              control.focus();
            } else {
              control?.click();
            }
          };
          const inHeader = control?.closest(ISSUE_HEADER) != null;
          const shut = control?.closest("[hidden]") != null;
          const staged = control?.closest("[data-details-staging]") != null;
          // The reader's own press opens or closes Details here, so an opening of the page's own
          // after it reverses no close of theirs (`useMarginDrawerState`).
          if (
            drawer !== undefined &&
            (inHeader ? drawer.isOpen() : staged || (shut && !drawer.isOpen()))
          ) {
            drawer.setOpen(!inHeader, "reader");
            requestAnimationFrame(() => requestAnimationFrame(reach));
            return;
          }
          reach();
        },
        reachable: () => reached() !== null,
      };
    };
    const fields: AddableField[] = [];
    if (details.parent === null) {
      fields.push({
        label: PROPERTY_LABELS.parent,
        open: () => openField("parent"),
        reachable: () => true,
      });
    }
    if (details.assignee === null) {
      fields.push({
        label: PROPERTY_LABELS.assignee,
        ...atControl(assigneeControlName(details.key)),
      });
    }
    if ((details.labels ?? []).length === 0) {
      // Listed only while the issue has no label, so the control is found by the name it has
      // then: the words it draws and the issue's key ("Add a label to CORE-1"). A save in flight
      // renames it ("Saving labels of CORE-1"), and the busy control is not reached, so the name
      // is the one it has with no save in flight (`saving: false`).
      fields.push({
        label: PROPERTY_LABELS.labels,
        ...atControl(
          labelsControlName(details.key, {
            labels: [],
            saving: false,
            words: { ANSWER_LINES, CONTROL_LABELS },
          })
        ),
      });
    }
    if (details.route === null || details.route === "") {
      fields.push({
        label: PROPERTY_LABELS.route,
        open: () => openField("route"),
        reachable: () => true,
      });
    }
    if (details.due_date === null) {
      // Inside `NoTooltips` the row of an issue with no due date draws "None", whose press draws
      // the date box with the focus in it. Outside it, and inside it while the box is open or
      // holds a draft or a write that is out, the row draws the box itself. "None" is tried
      // first, so the entry presses it rather than finding no box.
      fields.push({
        label: PROPERTY_LABELS.due_date,
        ...atControl(
          dueDateTextControlName(details.key, { dueDate: null, words: { CONTROL_LABELS } }),
          dueDateControlName(details.key)
        ),
      });
    }
    if ((details.blocked_by ?? []).length === 0) {
      fields.push({
        label: PROPERTY_LABELS.blocked_by,
        ...atControl(blockedByControlName(details.key, 0)),
      });
    }
    if (details.repo === null) {
      // Inside `NoTooltips` the row of an issue with no repository of its own draws text, whose
      // press draws the repository's box with the focus in it: "None" while the issue resolves to
      // no repository, else the repository it inherits. Outside it, and inside it while the box
      // is open or holds a draft or a write that is out, the row draws the box itself. The text
      // is tried first, so the entry presses it rather than finding no box.
      fields.push({
        label: PROPERTY_LABELS.repository,
        ...atControl(
          repoTextControlName(details.key, {
            resolvedRepo: details.resolved_repo,
            words: { CONTROL_LABELS },
          }),
          repoControlName(details.key)
        ),
      });
    }
    if ((details.components.ids ?? []).length === 0) {
      // Listed only while the issue names no component, so the picker's trigger is found by the
      // name it has then, from the attachment the components line draws: the words it draws
      // and the issue's key ("Set components of CORE-1" on an issue not attached, or attached
      // to none). A save in flight renames it, and the busy trigger is not reached, so the name
      // is the one it has with no save in flight (`saving: false`).
      fields.push({
        label: PROPERTY_LABELS.components,
        ...atControl(
          componentsControlName(details.key, {
            components: details.components,
            saving: false,
            words: { ANSWER_LINES, CONTROL_LABELS },
          })
        ),
      });
    }
    if ((details.advances ?? []).length === 0) {
      // The picker's trigger beside Add, by the name it has with no save in flight: a save in
      // flight renames it ("Saving priorities of CORE-1", `savingPriorityTriggerName`), and the
      // busy trigger is not reached, as the components' is not.
      fields.push({
        label: PROPERTY_LABELS.advances,
        ...atControl(addPriorityControlName(details.key)),
      });
    }
    return fields;
  }
}

/** One property with no value: what it is called, whether its control takes a press, and how
 *  to open it. */
interface AddableField {
  readonly label: string;
  readonly open: () => void;
  readonly reachable: () => boolean;
}

/** The issue page's header, which draws the assignee's control. */
const ISSUE_HEADER = "[data-issue-header]";

/** What Details draws under every control an entry reaches, none of them inside it: its history
 *  (`IssueHistory.tsx`) and the Legion block above it (`LegionBlock.tsx`). */
const UNDER_THE_ROWS = '[data-testid="issue-history"], [data-testid="legion-block"]';

/** Whether `record` changed only what Details draws under its rows: anything inside one of
 *  `under`, direct children of one of `under` (`childList` on the element itself), or such an
 *  element drawn or taken away whole. Attribute changes on `under` itself are still read. */
function changesUnderTheRows(record: MutationRecord, under: readonly Element[]): boolean {
  if (
    under.some(
      (part) =>
        (part !== record.target || record.type === "childList") && part.contains(record.target)
    )
  ) {
    return true;
  }
  const nodes = [...record.addedNodes, ...record.removedNodes];
  return (
    record.type === "childList" &&
    nodes.length > 0 &&
    nodes.every((node) => node instanceof Element && node.matches(UNDER_THE_ROWS))
  );
}

/** The attributes a control's name is found in: `aria-label`, or, on a single pick's trigger,
 *  which `MultiSelect` names through `aria-labelledby`, the same words in
 *  `CONTROL_NAME_ATTRIBUTE` (the header's assignee picker is one). Both the lookup
 *  (`controlNamed`) and the watch (`WATCHED`) read this one list, so a way of naming added here
 *  is found and watched at once, as `USABLE_CONTROL_ATTRIBUTES` is for `usableControl`. */
const NAMING_ATTRIBUTES = ["aria-label", CONTROL_NAME_ATTRIBUTE] as const;

/** What Add watches under Details and the header: each element drawn or removed, and each
 *  attribute that names a control (`NAMING_ATTRIBUTES`) or that `usableControl` reads. */
const WATCHED: MutationObserverInit = {
  attributeFilter: [...NAMING_ATTRIBUTES, ...USABLE_CONTROL_ATTRIBUTES],
  attributes: true,
  childList: true,
  subtree: true,
};

/** The control named `name` in any of `NAMING_ATTRIBUTES`, anywhere on the page, while it takes
 *  a press (`usableControl`), else `null`: the one lookup both an entry's listing and its press
 *  read, so Add lists an entry exactly while a press on it opens its control. A control in the
 *  closed drawer still takes a press, and the press opens Details first. The fields the panel
 *  draws are edited by their own controls; this is how the add menu reaches one instead of
 *  drawing it twice. */
function controlNamed(name: string): HTMLElement | null {
  const named = CSS.escape(name);
  const control = document.querySelector<HTMLElement>(
    NAMING_ATTRIBUTES.map((attribute) => `[${attribute}="${named}"]`).join(", ")
  );
  return usableControl(control) ? control : null;
}
