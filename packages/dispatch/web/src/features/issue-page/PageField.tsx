import { Field, Input, type InputProps, PaletteScope } from "@legion/design/ui";
import type { ReactNode } from "react";

export function PageField({
  describedBy,
  invalid,
  label,
  ...input
}: InputProps & {
  readonly describedBy: string;
  readonly invalid?: boolean;
  readonly label: string;
}): ReactNode {
  return (
    <div className="w-full min-w-0">
      <PaletteScope name="page">
        <Field describedBy={describedBy} invalid={invalid} label={label} labelHidden>
          <Input {...input} />
        </Field>
      </PaletteScope>
    </div>
  );
}
