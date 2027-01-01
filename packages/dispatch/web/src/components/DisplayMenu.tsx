import type { ReactNode } from "react";

import type { CountSignalLine } from "./CountSignal";
import { CONTROL, type ControlSize } from "./control-names";
import type { DisplayChoicesProps } from "./DisplayChoices";
import type { FieldGroup } from "./field-menu";
import { PanelTrigger, type PanelTriggerAppearance } from "./PanelTrigger";
import { usePanelParts } from "./panel-parts-store";

export interface DisplayMenuOption {
  readonly detail?: CountSignalLine;
  readonly label: string;
  readonly value: string;
}

export interface DisplayMenuSection {
  readonly group?: string;
  readonly id: string;
  readonly label?: string;
  readonly onChange: (value: string) => void;
  readonly onChosenPress?: (value: string) => void;
  readonly options: readonly DisplayMenuOption[];
  readonly short?: string;
  readonly value: string;
}

export interface DisplayMenuProps {
  readonly appearance?: PanelTriggerAppearance;
  readonly children?: ReactNode;
  readonly closeOnChoice?: boolean;
  readonly label: string;
  readonly layout?: "fields" | "list";
  readonly onOpenChange: (open: boolean) => void;
  readonly open: boolean;
  readonly openOnArrow?: boolean;
  readonly sections: readonly DisplayMenuSection[];
  readonly size?: ControlSize;
  readonly triggerClassName?: string;
}

export function displayFieldGroups({ label, sections }: DisplayMenuProps): FieldGroup[] {
  const groups: FieldGroup[] = [];
  for (const section of sections) {
    const field = {
      id: section.id,
      kind: "one",
      label: section.short ?? section.label ?? label,
      name: section.label ?? label,
      onChange: section.onChange,
      onChosenPress: section.onChosenPress,
      options: section.options,
      value: section.value,
    } as const;
    const last = groups[groups.length - 1];
    if (last !== undefined && last.heading === section.group) {
      groups[groups.length - 1] = { ...last, fields: [...last.fields, field] };
    } else {
      groups.push({ fields: [field], heading: section.group, id: section.group ?? section.id });
    }
  }
  return groups;
}

function LoadedChoices(props: DisplayChoicesProps): ReactNode {
  const parts = usePanelParts();
  return parts === undefined ? null : <parts.DisplayChoices {...props} />;
}

export function LoadedFieldMenu({
  children,
  groups,
}: {
  readonly children?: ReactNode;
  readonly groups: readonly FieldGroup[];
}): ReactNode {
  const parts = usePanelParts();
  return parts === undefined ? null : <parts.FieldMenu groups={groups}>{children}</parts.FieldMenu>;
}

export function DisplayMenu(props: DisplayMenuProps): ReactNode {
  const {
    appearance,
    children,
    closeOnChoice = false,
    label,
    layout = "list",
    onOpenChange,
    open,
    openOnArrow,
    sections,
    size,
    triggerClassName,
  } = props;
  const fields = layout === "fields";
  const face =
    appearance?.kind === "bar"
      ? {
          appearance: fields
            ? { ...appearance, look: { ...appearance.look, trailing: "chevron-down" as const } }
            : appearance,
          label,
        }
      : {
          appearance:
            appearance ??
            (triggerClassName === undefined
              ? undefined
              : ({ className: triggerClassName, kind: "class" } as const)),
          label: children ?? label,
        };
  return (
    <PanelTrigger
      align={fields || appearance?.kind === "item" ? "right" : "left"}
      {...face}
      control={CONTROL.displayMenu}
      fields={fields}
      handOffOnPress={!closeOnChoice && !fields}
      onOpenChange={onOpenChange}
      open={open}
      openOnArrow={openOnArrow ?? fields}
      panelLabel={label}
      size={size}
    >
      {(close) =>
        fields ? (
          <LoadedFieldMenu groups={displayFieldGroups(props)} />
        ) : (
          <LoadedChoices
            close={closeOnChoice ? close : undefined}
            label={label}
            sections={sections}
          />
        )
      }
    </PanelTrigger>
  );
}
