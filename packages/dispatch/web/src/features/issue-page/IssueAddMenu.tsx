import { Button, Menu, MenuItem, MenuPopup, MenuTrigger } from "@legion/design";
import { CONTROL_NAME_ATTRIBUTE } from "@legion/design/components/MultiSelect";
import { placeInView } from "@legion/design/shell/readers-place";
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
import { assigneeControlName } from "../issue/AssigneeControl";
import { dueDateControlName, dueDateTextControlName } from "../issue/DueDateControl";
import { componentsControlName } from "../issue/IssueComponentsLine";
import { labelsControlName } from "../issue/IssueLabels";
import { repoControlName, repoTextControlName } from "../issue/RepoControl";
import { addPriorityControlName } from "../priorities/IssuePriorityLine";
import { blockedByControlName } from "./details-names";
import type { IssueField } from "./IssueFieldForms";
import { useMarginDrawer } from "./margin-slot";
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
  const drawer = useMarginDrawer();
  const handingOff = useRef(false);

  const fields = emptyFields(issue);
  // The fields of the latest commit, which `read` reads: which entries the issue lists and the
  // names their controls have both follow the issue, and the observer that calls `read` is not
  // set up again on each render, so `read` takes them from here rather than from the render it
  // was made in.
  const committed = useRef(fields);
  const read = useCallback(() => {
    const found = committed.current
      .filter((field) => field.reachable())
      .map((field) => field.label);
    setReachable((held) =>
      held.length === found.length && held.every((label, index) => label === found[index])
        ? held
        : found
    );
  }, []);
  // A render reads the previous commit, so the page is read once a commit is on it: after every
  // commit of the menu, since the issue's value and a control's name can change in the same one,
  // and on each change the observer reports, since a control drawn, renamed, removed, disabled or
  // hidden by another component's own commit draws the menu no further time: a refused save of
  // the priorities gives their control back in a commit of `IssuePriorityLine` alone. Every
  // control an entry reaches is under the panel or the header (the assignee's), so those two are
  // watched, for each attribute `usableControl` reads. `usableControl` reads `hidden` and `inert`
  // on every element around a control (`canHoldFocus`), and `aria-hidden` from a control of
  // Details up to Details' own `aside`, and the `aside` itself, which is hidden while Details is
  // closed; an element between them can be hidden too, as the phone's sheet hides the box that
  // holds the panel while a margin thread is open (`features/margin/MarginSheet.tsx`). So where an
  // `aside` holds the panel (`drawerBox`), the whole `aside` is watched in the panel's place. An
  // element above the watched box is not watched: a hide or an inert set there is read at Add's
  // next commit. Nothing above Details' `aside` sets either today: in the shell (`app.tsx`,
  // `features/shell`) and the margin (`features/margin`), `hidden` is set on that `aside`, on
  // elements inside it and on the margin's column, which is drawn only where Details is not, and
  // `inert` on nothing.
  useLayoutEffect(() => {
    committed.current = fields;
    read();
  });
  useEffect(() => {
    // Details' history holds no control an entry reaches: it is drawn after every row of Details
    // (`IssueMarginPanel`), and a long one keeps drawing into its entries while its reads answer,
    // a reference's name or an agent's name at a time. A read asks of a control whether it is
    // drawn (`checkVisibility()`), which lays the page out, so a batch of changes made inside the
    // history alone reads nothing. A change of the history's own element, or of anything outside
    // it, is read as before.
    const watching = new MutationObserver((records) => {
      const history = (drawerBox ?? panel.current)?.querySelector(HISTORY_SECTION);
      if (
        history != null &&
        records.length > 0 &&
        records.every((record) => history.contains(record.target) && record.target !== history)
      ) {
        return;
      }
      read();
    });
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
      watching.disconnect();
      arriving.disconnect();
    };
  }, [drawerBox, panel, read]);
  const entries = fields.filter((field) => reachable.includes(field.label));
  const drawn = !isClosed && entries.length > 0;
  if (!drawn) {
    if (open) setOpen(false);
    return null;
  }
  return (
    <Menu
      onOpenChange={(next) => {
        if (next) handingOff.current = false;
        setOpen(next);
      }}
      open={open}
      restoreFocusTo={() => (handingOff.current ? false : undefined)}
    >
      <MenuTrigger
        aria-expanded={open}
        aria-label={CONTROL_LABELS.add}
        render={<Button variant="ghost" {...pageChrome} />}
      >
        {CONTROL_LABELS.add}
      </MenuTrigger>
      <MenuPopup align="start" aria-label={CONTROL_LABELS.add} className="min-w-64">
        {entries.map((field) => (
          <MenuItem
            key={field.label}
            onClick={() => {
              handingOff.current = true;
              setOpen(false);
              field.open();
            }}
            {...pageChrome}
          >
            {field.label}
          </MenuItem>
        ))}
      </MenuPopup>
    </Menu>
  );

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
          // The reader's own press opens or closes Details here, so an opening of the page's own
          // after it reverses no close of theirs (`useMarginDrawerState`).
          if (drawer !== undefined && (inHeader ? drawer.open : shut && !drawer.open)) {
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
        open: () => onOpenField("parent"),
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
        open: () => onOpenField("route"),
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

/** Details' history (`IssueHistory.tsx`), drawn under the panel after every control an entry
 *  reaches, and none of them inside it. */
const HISTORY_SECTION = '[data-testid="issue-history"]';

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
