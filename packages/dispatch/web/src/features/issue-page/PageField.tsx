import { Field, Input, type InputProps } from "@legion/design/ui";
import type { ReactNode } from "react";

export function PageField({
  describedBy,
  label,
  ...input
}: InputProps & { readonly describedBy: string; readonly label: string }): ReactNode {
  return (
    <div className="w-full min-w-0">
      <>
        <Field describedBy={describedBy} label={label} labelHidden>
          <Input {...input} />
        </Field>
      </>
    </div>
  );
}
