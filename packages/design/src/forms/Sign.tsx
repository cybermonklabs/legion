import type { ComponentPropsWithRef } from "react";

export interface SignProps extends Omit<ComponentPropsWithRef<"svg">, "children" | "path"> {
  readonly path: string;
  readonly name?: string;
}

export function Sign({ path, name, ...props }: SignProps) {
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
      <path d={path} />
    </svg>
  );
}
