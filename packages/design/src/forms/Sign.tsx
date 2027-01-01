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

export function Sign({ sign, name, ...props }: SignProps) {
  return (
    <svg
      {...props}
      aria-hidden={name === undefined ? true : undefined}
      aria-label={name}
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
