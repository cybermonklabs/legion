import type { IssueDetails } from "@legion/contracts";
import { Menu, MenuItem, MenuPopup, MenuTrigger, PaletteScope } from "@legion/design/ui";
import {
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { CONTROL_NAME_ATTRIBUTE } from "../../components/MultiSelect";
import { usePanelNesting } from "../../components/panel-nesting";
import { abortOnReaderAct, claimUnacted } from "../../components/reader-acts";
import { placeInView } from "../../lib/readers-place";
import { pageMenu, pageMenuItem } from "../../theme/classes";
import { assigneeControlName } from "../issue/AssigneeControl";
import { dueDateControlName, dueDateTextControlName } from "../issue/DueDateControl";
import { componentsControlName } from "../issue/IssueComponentsLine";
import { labelsControlName } from "../issue/IssueLabels";
import { repoControlName, repoTextControlName } from "../issue/RepoControl";
import { addPriorityControlName } from "../priorities/IssuePriorityLine";
import { blockedByControlName } from "./details-names";
import type { IssueField } from "./IssueFieldForms";
import { useMarginDrawer } from "./margin-slot";
import { neededIssues } from "./needed-issues";
import { PageButton } from "./PageButton";
import { pageChrome } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";
import { USABLE_CONTROL_ATTRIBUTES, usableControl } from "./usable-control";

export function IssueAddMenu({
  drawerBox,
  isClosed,
  issue,
  onOpenField,
  panel,
}: {
  drawerBox: HTMLElement | null;
  isClosed: boolean;
  issue: IssueDetails;
  onOpenField: (field: IssueField) => void;
  panel: RefObject<HTMLElement | null>;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const [reachable, setReachable] = useState<readonly string[]>([]);
  const drawer = useMarginDrawer();
  const [popup, setPopup] = useState<HTMLDivElement | null>(null);
  const wrapper = useRef<HTMLDivElement>(null);
  const control = useRef<HTMLButtonElement>(null);
  const chosen = useRef<AddableField | null>(null);
  usePanelNesting(popup, control, () => setOpen(false));
  const fields = emptyFields(issue);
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
  useLayoutEffect(() => {
    committed.current = fields;
    read();
  });
  useEffect(() => {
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
    watch();
    read();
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
    <div className="relative flex shrink-0" ref={wrapper}>
      <PaletteScope name="page">
        <Menu
          onOpenChange={(next) => {
            if (next) chosen.current = null;
            setOpen(next);
          }}
          onOpenChangeComplete={(next) => {
            if (!next) chosen.current?.open();
          }}
          open={open}
          restoreFocusTo={() => (chosen.current === null ? undefined : false)}
        >
          <MenuTrigger
            ref={control}
            render={<PageButton aria-label={CONTROL_LABELS.add}>{CONTROL_LABELS.add}</PageButton>}
          />
          <MenuPopup
            align="start"
            aria-label={CONTROL_LABELS.add}
            className={pageMenu}
            container={wrapper}
            ref={setPopup}
          >
            {entries.map((field) => (
              <MenuItem
                className={pageMenuItem}
                key={field.label}
                onClick={() => {
                  chosen.current = field;
                }}
                {...pageChrome}
              >
                {field.label}
              </MenuItem>
            ))}
          </MenuPopup>
        </Menu>
      </PaletteScope>
    </div>
  );

  function emptyFields(details: IssueDetails): readonly AddableField[] {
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
          if (drawer !== undefined && (inHeader ? drawer.open : shut && !drawer.open)) {
            drawer.setOpen(!inHeader, "reader");
            const acted = abortOnReaderAct();
            requestAnimationFrame(() =>
              requestAnimationFrame(() => {
                if (!claimUnacted(acted)) return;
                reach();
              })
            );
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
      fields.push({
        label: PROPERTY_LABELS.due_date,
        ...atControl(
          dueDateTextControlName(details.key, { dueDate: null, words: { CONTROL_LABELS } }),
          dueDateControlName(details.key)
        ),
      });
    }
    if (neededIssues(details).length === 0) {
      fields.push({
        label: PROPERTY_LABELS.blocked_by,
        ...atControl(blockedByControlName(details.key, 0)),
      });
    }
    if (details.repo === null) {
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
      fields.push({
        label: PROPERTY_LABELS.advances,
        ...atControl(addPriorityControlName(details.key)),
      });
    }
    return fields;
  }
}

interface AddableField {
  readonly label: string;
  readonly open: () => void;
  readonly reachable: () => boolean;
}

const ISSUE_HEADER = "[data-issue-header]";

const HISTORY_SECTION = '[data-testid="issue-history"]';

const NAMING_ATTRIBUTES = ["aria-label", CONTROL_NAME_ATTRIBUTE] as const;

const WATCHED: MutationObserverInit = {
  attributeFilter: [...NAMING_ATTRIBUTES, ...USABLE_CONTROL_ATTRIBUTES],
  attributes: true,
  childList: true,
  subtree: true,
};

function controlNamed(name: string): HTMLElement | null {
  const named = CSS.escape(name);
  const control = document.querySelector<HTMLElement>(
    NAMING_ATTRIBUTES.map((attribute) => `[${attribute}="${named}"]`).join(", ")
  );
  return usableControl(control) ? control : null;
}
