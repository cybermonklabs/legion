import { Collapsible as BaseCollapsible } from "@base-ui/react/collapsible";
import type { ReactNode } from "react";
import { buttonLook } from "./Button";
import { Icon } from "./Icon";

export type CollapsibleProps = Omit<
  BaseCollapsible.Root.Props,
  "children" | "className" | "render" | "style"
> & {
  readonly label: string;
  readonly variant?: "default" | "navigation";
  readonly triggerLabel?: string;
  readonly controls?: string;
  readonly children: ReactNode;
};

export function Collapsible({
  label,
  triggerLabel,
  variant = "default",
  controls,
  children,
  ...props
}: CollapsibleProps) {
  const navigation = variant === "navigation";
  const spacing = navigation ? " md:any-pointer-coarse:gap-4" : "";
  const heading = navigation ? " border-0! px-2! text-xs! text-text-muted!" : "";
  const triggerControls =
    controls === undefined || props.open === false ? {} : { "aria-controls": controls };
  return (
    <BaseCollapsible.Root {...props} className={`flex flex-col gap-2${spacing}`}>
      <BaseCollapsible.Trigger
        aria-label={triggerLabel}
        {...triggerControls}
        className={`group self-start ${buttonLook("ghost", false)}${heading}`}
        data-design-focus=""
      >
        <span className="inline-flex -rotate-90 group-data-[panel-open]:rotate-0">
          <Icon name="chevron-down" />
        </span>
        {label}
      </BaseCollapsible.Trigger>
      <BaseCollapsible.Panel className={navigation ? "pl-3" : "pl-indent"}>
        {children}
      </BaseCollapsible.Panel>
    </BaseCollapsible.Root>
  );
}
