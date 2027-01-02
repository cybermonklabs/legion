import type { ComponentPropsWithRef } from "react";
import { SIGNS, type SignName } from "./kind-signs";

export interface SignProps
  extends Omit<
    ComponentPropsWithRef<"svg">,
    "aria-hidden" | "aria-label" | "children" | "name" | "role"
  > {
  readonly sign: SignName | { readonly path: string };
  readonly name?: string | undefined;
}

export function Sign({
  sign,
  name,
  className = "inline-block size-[1em] shrink-0 align-[-0.125em]",
  ...props
}: SignProps) {
  return (
    <svg
      {...props}
      aria-hidden={name === undefined ? true : undefined}
      aria-label={name}
      className={className}
      data-sign={typeof sign === "string" ? sign : undefined}
      fill="none"
      role={name === undefined ? undefined : "img"}
      stroke="currentColor"
      strokeWidth="1.5"
      viewBox="0 0 16 16"
    >
      <path d={typeof sign === "string" ? SIGNS[sign] : sign.path} />
    </svg>
  );
}
