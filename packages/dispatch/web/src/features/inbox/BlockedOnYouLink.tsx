import { ChipLink } from "@legion/design/ui";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

export function BlockedOnYou({ count }: { count: number | undefined }): ReactNode {
  if (count === undefined || count === 0) return null;
  return (
    <span className="inline-flex shrink-0 max-md:-order-1">
      <ChipLink label={`Blocked on you · ${count}`} render={<Link to="/" />} room="box" />
    </span>
  );
}
