import { Tooltip } from "@legion/design/ui";
import type { ComponentProps } from "react";
import { Link } from "react-router-dom";

import { WorkspaceLink } from "../refs/WorkspaceLink";

export const NAV_FOCUS = "focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-focus";
export const NAV_TARGET = "relative any-pointer-coarse:before:absolute any-pointer-coarse:before:top-1/2 any-pointer-coarse:before:left-1/2 any-pointer-coarse:before:size-full any-pointer-coarse:before:min-h-11 any-pointer-coarse:before:min-w-11 any-pointer-coarse:before:-translate-1/2";
export const NAV_COLUMNS = "flex items-center gap-2 md:any-pointer-coarse:gap-4";
export const NAV_STACK = "flex flex-col gap-2 md:any-pointer-coarse:gap-4";
export function NavSurface(props: ComponentProps<"nav">) {
  // The older shell enlarges every narrow coarse-pointer control's layout box. These rows
  // keep the shared face height and use their expanded hit targets instead.
  return <nav {...props} className={`${NAV_STACK} mt-4 rounded-lg bg-surface p-2 text-text [&_a]:min-h-9! [&_button]:min-h-9! md:[&_a]:min-h-7! md:[&_button]:min-h-7!`} />;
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
        className={`${NAV_TARGET} ${NAV_FOCUS} flex w-full min-w-0 flex-1 items-center gap-2 rounded-md px-2 text-sm text-text hover:bg-surface-hover aria-[current=page]:bg-surface-muted-strong`}
        data-nav-row=""
      />
    </Tooltip>
  );
}
