import type { ComponentProps, ReactNode } from "react";

/**
 * The list a text field opens for a pick, drawn as an ARIA grid. The focus stays in the field:
 * the field names the grid in `aria-controls`, and the highlighted row in
 * `aria-activedescendant`.
 *
 * It is a grid and not a listbox because a row can carry a control of its own, such as the
 * reference picker's Documents or Blocks. The children of an option are presentational, so a
 * button inside an option is no button to assistive technology. A gridcell can hold a button.
 *
 * The grid holds only rows: a choice (`PickerGridRow`), a line that offers no choice
 * (`PickerGridNote`), and a group of choices (`PickerGridRows`). The roles are set after the
 * caller's props, so a host that draws the grid through another component's element, such as
 * assistant-ui's trigger popover (`asChild`), keeps that element's id and ARIA but not its role.
 */
export function PickerGrid(props: ComponentProps<"div">): ReactNode {
  // biome-ignore lint/a11y/useSemanticElements: This interactive picker grid keeps focus in its text field and offers independent row actions. A native table does not implement this composite widget.
  return <div {...props} role="grid" />;
}

/** The selector of an open `PickerGrid`, for a host that asks whether its field's picker is open
 *  without drawing a grid of its own. */
export const PICKER_GRID_SELECTOR = '[role="grid"]';

/**
 * A group of the grid's choices, for a host whose choices come inside an element of their own,
 * such as assistant-ui's trigger popover items (`asChild`).
 */
export function PickerGridRows({ className = "", ...props }: ComponentProps<"div">): ReactNode {
  // biome-ignore lint/a11y/useSemanticElements: This group belongs to the div-based picker grid. A native tbody cannot own these composite rows outside a table.
  return <div {...props} className={`contents ${className}`} role="rowgroup" />;
}

/**
 * One choice of the grid. It has two groups, in this order: the choice itself (`children`), and
 * the control the choice carries (`action`). Each group is a gridcell. A choice with no `action`
 * has the first cell only.
 *
 * The row carries what the host gives it: the id the field's `aria-activedescendant` names,
 * `aria-selected`, and the handlers that take the choice. `aria-selected` is required: it is what
 * makes the row a choice, and a line with no `aria-selected` (`PickerGridNote`) offers none.
 */
export function PickerGridRow({
  action,
  children,
  ...row
}: Omit<ComponentProps<"div">, "aria-selected"> & {
  /** Whether the row is the highlighted one, which the field's Enter takes. */
  "aria-selected": boolean;
  /** The control in the row's second cell. A press on it does not take the row. */
  action?: ReactNode;
  children: ReactNode;
}): ReactNode {
  return (
    // biome-ignore lint/a11y/useSemanticElements: This selectable composite row belongs to the picker grid, not a native table. Its cells separate the choice from its independent action.
    <div tabIndex={-1} {...row} role="row">
      {/* biome-ignore lint/a11y/useSemanticElements: This choice cell belongs to a div-based grid row. A native td is invalid outside a tr. */}
      <div className="flex min-w-0 flex-1 items-center gap-2" role="gridcell" tabIndex={-1}>
        {children}
      </div>
      {action === undefined ? null : (
        // biome-ignore lint/a11y/useSemanticElements: This action cell keeps the Documents or Blocks button separate from the choice. Its composite row is not a native tr, so td cannot be used here.
        <div className="flex shrink-0 items-center" role="gridcell" tabIndex={-1}>
          {action}
        </div>
      )}
    </div>
  );
}

/**
 * A line of the grid that offers no choice: a notice, an instruction, or the words of a list
 * that is loading, empty or unreachable, drawn as one paragraph in its `tone`. It is a row of one
 * gridcell with no `aria-selected`, so it is not selectable. The paragraph carries `role`, such as
 * `status` for a live notice.
 */
export function PickerGridNote({
  children,
  role,
  small = false,
  testId,
  tone,
}: {
  children: ReactNode;
  /** The paragraph's role: `status` for a notice read out as it arrives. */
  role?: "status";
  /** An instruction's smaller type (`text-xs`) rather than a notice's (`text-sm`). */
  small?: boolean;
  testId?: string;
  /** The paragraph's text colour class. */
  tone: string;
}): ReactNode {
  return (
    // biome-ignore lint/a11y/useSemanticElements: This nonselectable message is a row of the div-based picker grid, not a row of a native table.
    <div role="row" tabIndex={-1}>
      {/* biome-ignore lint/a11y/useSemanticElements: The notice keeps its live status and content inside this composite row. A native td cannot be used outside a tr. */}
      <div role="gridcell" tabIndex={-1}>
        <p
          className={`px-3 py-2 ${small ? "text-xs" : "text-sm"} ${tone}`}
          data-testid={testId}
          role={role}
        >
          {children}
        </p>
      </div>
    </div>
  );
}
