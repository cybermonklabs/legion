import { Tooltip } from "@legion/design/ui";
import type { ComponentProps } from "react";
import { Link } from "react-router-dom";

import { WorkspaceLink } from "../refs/WorkspaceLink";

export const NAV_FOCUS = "focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus";
export const NAV_TARGET = "relative any-pointer-coarse:before:absolute any-pointer-coarse:before:top-1/2 any-pointer-coarse:before:left-1/2 any-pointer-coarse:before:size-full any-pointer-coarse:before:min-h-11 any-pointer-coarse:before:min-w-11 any-pointer-coarse:before:-translate-1/2";
export const NAV_COLUMNS = "flex items-center gap-2 md:any-pointer-coarse:gap-4";
export const NAV_STACK = "flex flex-col gap-2 md:any-pointer-coarse:gap-4";

export function NavSurface(props: ComponentProps<"nav">) {
  return <nav {...props} className={`${NAV_STACK} mt-4 rounded-lg bg-surface p-2 text-text`} />;
}

type NavRowProps = Omit<ComponentProps<typeof Link>, "className"> & {
  readonly label: string;
  readonly shortcut?: string;
  readonly workspace?: boolean;
};

export function NavRow({ label, shortcut, workspace = false, ...props }: NavRowProps) {
  const RowLink = workspace ? WorkspaceLink : Link;
  return (
    <Tooltip label={label} shortcut={shortcut}>
      <RowLink
        {...props}
        className={`${NAV_TARGET} ${NAV_FOCUS} flex min-h-9 min-w-0 flex-1 items-center gap-2 rounded-md px-2 text-sm text-text hover:bg-surface-hover aria-[current=page]:bg-surface-muted-strong md:min-h-7`}
        data-nav-row=""
      />
    </Tooltip>
  );
}
