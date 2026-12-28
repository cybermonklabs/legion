import { Collapsible as BaseCollapsible } from "@base-ui/react/collapsible";
import type { ReactNode } from "react";
import { buttonLook } from "./Button";
import { Icon } from "./Icon";

export type CollapsibleProps = Omit<
  BaseCollapsible.Root.Props,
  "children" | "className" | "render" | "style"
> & {
  readonly label: string;
  readonly triggerLabel?: string;
  readonly controls?: string;
  readonly children: ReactNode;
};

export function Collapsible({
  label,
  triggerLabel,
  controls,
  children,
  ...props
}: CollapsibleProps) {
  return (
    <BaseCollapsible.Root {...props} className="flex flex-col gap-2 md:any-pointer-coarse:gap-4">
      <BaseCollapsible.Trigger
        aria-label={triggerLabel}
        aria-controls={controls}
        className={`group self-start border-0! ${buttonLook("ghost", false)}`}
        data-design-focus=""
      >
        <span className="inline-flex -rotate-90 group-data-[panel-open]:rotate-0">
          <Icon name="chevron-down" />
        </span>
        {label}
      </BaseCollapsible.Trigger>
      <BaseCollapsible.Panel className="pl-6">{children}</BaseCollapsible.Panel>
    </BaseCollapsible.Root>
  );
}
