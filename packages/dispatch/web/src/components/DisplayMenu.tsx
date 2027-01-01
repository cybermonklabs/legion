import type { ReactNode } from "react";

import type { CountSignalLine } from "./CountSignal";
import { CONTROL, type ControlSize } from "./control-names";
import type { DisplayChoicesProps } from "./DisplayChoices";
import type { FieldGroup } from "./field-menu";
import { type BarAppearance, type ItemAppearance, PanelTrigger } from "./PanelTrigger";
import { usePanelParts } from "./panel-parts-store";

export interface DisplayMenuOption {
  readonly detail?: CountSignalLine | string;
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
  readonly closeOnChoice?: boolean;
  readonly footer?: ReactNode;
  readonly label: string;
  readonly layout?: "fields" | "list";
  readonly onOpenChange: (open: boolean) => void;
  readonly open: boolean;
  readonly openOnArrow?: boolean;
  readonly sections: readonly DisplayMenuSection[];
  readonly size?: ControlSize;
}

export type DisplayMenuLook =
  | {
      readonly appearance?: BarAppearance | ItemAppearance;
      readonly children?: undefined;
      readonly triggerClassName?: undefined;
    }
  | {
      readonly appearance?: undefined;
      readonly children?: ReactNode;
      readonly triggerClassName: string;
    };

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

export function DisplayMenu(props: DisplayMenuProps & DisplayMenuLook): ReactNode {
  const {
    appearance,
    children,
    closeOnChoice = false,
    footer,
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
  const look =
    triggerClassName === undefined
      ? appearance
      : ({ className: triggerClassName, kind: "class" } as const);
  const face =
    look === undefined || look.kind === "bar"
      ? {
          appearance:
            fields && look?.kind === "bar"
              ? { ...look, look: { ...look.look, trailing: "chevron-down" as const } }
              : look,
          label,
        }
      : { appearance: look, label: children ?? label };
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
      {(close) => (
        <>
          {fields ? (
            <LoadedFieldMenu groups={displayFieldGroups(props)} />
          ) : (
            <LoadedChoices
              close={closeOnChoice ? close : undefined}
              label={label}
              sections={sections}
            />
          )}
          {footer}
        </>
      )}
    </PanelTrigger>
  );
}
