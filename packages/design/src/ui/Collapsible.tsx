import { Collapsible as BaseCollapsible } from "@base-ui/react/collapsible";
import type { ReactNode } from "react";
import { buttonLook } from "./Button";
import { Icon } from "./Icon";

export type CollapsibleProps = Omit<
  BaseCollapsible.Root.Props,
  "children" | "className" | "render" | "style"
> & {
  /** The words of the button that opens and closes the panel. */
  readonly label: string;
  /** Align the panel with the section's leading edge in an aligned list. */
  readonly layout?: "aligned" | "indented";
  readonly children: ReactNode;
};

/** A button and the panel it opens and closes; the chevron points down while the panel is open. */
export function Collapsible({ label, children, layout = "indented", ...props }: CollapsibleProps) {
  return (
    <BaseCollapsible.Root {...props} className={layout === "aligned" ? "flex flex-col gap-2 md:any-pointer-coarse:gap-4" : "flex flex-col gap-2"}>
      <BaseCollapsible.Trigger
        className={`group self-start ${buttonLook("ghost", false)}`}
        data-design-focus=""
      >
        <span className="inline-flex -rotate-90 group-data-[panel-open]:rotate-0">
          <Icon name="chevron-down" />
        </span>
        {label}
      </BaseCollapsible.Trigger>
      <BaseCollapsible.Panel className={layout === "indented" ? "pl-indent" : undefined}>{children}</BaseCollapsible.Panel>
    </BaseCollapsible.Root>
  );
}
