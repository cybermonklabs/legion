import { COMPACT_SECONDARY } from "@legion/design/ui";
import { type ReactNode, useMemo, useState } from "react";

import type { ArchitectureTreeComponent } from "../../api/types";
import { MultiSelect } from "../../components/MultiSelect";
import { usePageWords } from "../../components/tooltips";
import { pagePaperBg } from "../../theme/classes";
import { pageLineBorder, pageMutedText } from "../../theme/shell-classes";

const PAGE_TRIGGER = `min-h-11 shrink-0 rounded-lg border px-3 py-1 text-xs font-medium whitespace-nowrap sm:min-h-7 sm:px-2 ${pageLineBorder} ${pagePaperBg} ${pageMutedText} refused:text-page-quiet`;

export interface ComponentPickerProps {
  readonly children?: ReactNode;
  readonly components: readonly ArchitectureTreeComponent[];
  readonly disabled?: boolean;
  readonly error?: string | null;
  readonly loading?: boolean;
  readonly onOpenChange?: (open: boolean) => void;
  readonly onSave: (ids: string[]) => void;
  readonly saving: boolean;
  readonly selected: readonly string[];
  readonly triggerAriaLabel: string;
}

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
      ariaDisabled={saving}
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
      triggerClassName={page === null ? COMPACT_SECONDARY : PAGE_TRIGGER}
    >
      {}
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
