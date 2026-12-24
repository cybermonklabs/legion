import type { ReactNode } from "react";

interface HeaderProps {
  attribution: ReactNode;
}

export function UnchangedHeader({ attribution }: HeaderProps) {
  return (
    // design-allow handHeader: no reviewed design (plan E5)
    <header>
      <h2>Existing header</h2>
      {attribution}
    </header>
  );
}
