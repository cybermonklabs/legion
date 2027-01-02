import { type ReactNode, useState } from "react";

export function StillWhile({
  children,
  held,
}: {
  readonly children: ReactNode;
  readonly held: boolean;
}): ReactNode {
  const [drawn, setDrawn] = useState(children);
  if (!held && drawn !== children) setDrawn(children);
  return held ? drawn : children;
}
