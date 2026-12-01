import { type ReactNode, useMemo, useState } from "react";

import type { ArchitectureTreeComponent } from "../../api/types";
import { MultiSelect } from "../../components/MultiSelect";
import { usePageWords } from "../../components/tooltips";
import { pagePaperBg } from "../../theme/classes";
import { pageLineBorder, pageMutedText, secondaryButtonCompact } from "../../theme/shell-classes";

/** The trigger inside `NoTooltips`: `secondaryButtonCompact`'s shape in the new issue page's
 *  colours, as its other compact secondary controls draw it: the header control's rule and
 *  muted words on the paper, quiet words while busy. */
const PAGE_TRIGGER = `min-h-11 shrink-0 rounded-lg border px-3 py-1 text-xs font-medium whitespace-nowrap sm:min-h-7 sm:px-2 ${pageLineBorder} ${pagePaperBg} ${pageMutedText} refused:text-page-quiet`;

export interface ComponentPickerProps {
  /** The trigger's text; defaults to `Components`. */
  readonly children?: ReactNode;
  /** The project's components; external ones are left out here, since the server refuses them. */
  readonly components: readonly ArchitectureTreeComponent[];
  readonly disabled?: boolean;
  /** Shown under the list; a host's failure to load `components`. */
  readonly error?: string | null;
  /** `components` is still on its way: the empty list says so instead of `No components`. */
  readonly loading?: boolean;
  /** The popover opened or closed; a host that fetches `components` only on demand gates on it. */
  readonly onOpenChange?: (open: boolean) => void;
  /** Called once, when the popover closes with a set that differs from `selected`. */
  readonly onSave: (ids: string[]) => void;
  readonly saving: boolean;
  readonly selected: readonly string[];
  readonly triggerAriaLabel: string;
}

/**
 * The one component picker: the shared `MultiSelect` over a project's attachable components,
 * on the Architecture pane's Unassigned rows and on the issue header's `Components:` line. Like
 * the labels editor it stages a draft while open and saves the final draft once, on close.
 */
export function ComponentPicker({
  children,
  components,
  disabled = false,
  error = null,
  loading = false,
  onOpenChange,
  onSave,
  saving,
  selected,
  triggerAriaLabel,
}: ComponentPickerProps): ReactNode {
  const page = usePageWords();
  const [open, setOpen] = useState(false);
  const [draft, setDraft] = useState<string[]>([]);
  const attachable = useMemo(
    () => components.filter((component) => !component.external),
    [components]
  );
  const titles = useMemo(
    () => Object.fromEntries(attachable.map((component) => [component.id, component.title])),
    [attachable]
  );
  const options = useMemo(
    () =>
      attachable
        .map((component) => component.id)
        .sort((left, right) => {
          const selectedOrder = Number(draft.includes(right)) - Number(draft.includes(left));
          return selectedOrder === 0 ? left.localeCompare(right) : selectedOrder;
        }),
    [attachable, draft]
  );
  const setOpenState = (next: boolean) => {
    if (next) {
      if (disabled || saving) return;
      setDraft([...selected]);
      setOpen(true);
      onOpenChange?.(true);
      return;
    }
    if (!open) return;
    setOpen(false);
    onOpenChange?.(false);
    const sortedDraft = [...draft].sort();
    const sortedSelected = [...selected].sort();
    if (
      sortedDraft.length !== sortedSelected.length ||
      sortedDraft.some((id, index) => id !== sortedSelected[index])
    ) {
      onSave(draft);
    }
  };
  return (
    <MultiSelect
      // Not disabled while it saves what the close committed: a disabled button cannot hold
      // focus, so Escape's return to the trigger would be undone by the save's own render.
      // `setOpenState` is what refuses to reopen until the save has landed, and `aria-disabled`
      // is how the reader is told it is busy without focus being taken away.
      ariaDisabled={saving}
      // Main's look, which draws no chevron, until a piece of INFRA-3135 converts this page.
      chevron={false}
      // Main's keys on the trigger, until a piece of INFRA-3135 converts this page.
      triggerKeys="page"
      disabled={disabled}
      emptyMessage={loading ? "Loading components…" : "No components to attach to."}
      error={error}
      label="Components"
      onChange={setDraft}
      onOpenChange={setOpenState}
      open={open}
      optionLabel={(id) => `${id} · ${titles[id] ?? id}`}
      options={options}
      searchLabel="Search components"
      selected={draft}
      triggerAriaLabel={triggerAriaLabel}
      triggerClassName={page === null ? secondaryButtonCompact : PAGE_TRIGGER}
    >
      {/* While it saves, inside `NoTooltips` the trigger says the page's words with their mark,
          which the components line's name begins with (`componentsControlName`); outside it
          says `main`'s "Saving…". */}
      {saving ? (
        page === null ? (
          "Saving…"
        ) : (
          <span {...page.pageChrome}>{page.ANSWER_LINES.saving_components}</span>
        )
      ) : (
        (children ?? "Components")
      )}
    </MultiSelect>
  );
}
