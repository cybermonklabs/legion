import { Collapsible as BaseCollapsible } from "@base-ui/react/collapsible";
import type { ReactNode } from "react";
import { buttonLook } from "./Button";
import { Icon } from "./Icon";

export type CollapsibleProps = Omit<
  BaseCollapsible.Root.Props,
  "children" | "className" | "render" | "style"
> & {
  readonly label: string;
  readonly children: ReactNode;
};

export function Collapsible({ label, children, ...props }: CollapsibleProps) {
  return (
    <BaseCollapsible.Root {...props} className="flex flex-col gap-2">
      <BaseCollapsible.Trigger
        className={`group self-start ${buttonLook("ghost", false)}`}
        data-design-focus=""
      >
        <span className="inline-flex -rotate-90 group-data-[panel-open]:rotate-0">
          <Icon name="chevron-down" />
        </span>
        {label}
      </BaseCollapsible.Trigger>
      <BaseCollapsible.Panel className="pl-indent">{children}</BaseCollapsible.Panel>
    </BaseCollapsible.Root>
  );
}
