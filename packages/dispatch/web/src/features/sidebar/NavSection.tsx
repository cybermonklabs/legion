import { Button, Collapsible } from "@legion/design/ui";
import type { ReactNode } from "react";

import { useUserPreference } from "../shell/userPreference";

type NavSectionId = "agents" | "pinned" | "projects";

export function NavSection({ children, section, label, loading, failure, login, retry }: {
  readonly children: ReactNode;
  readonly section: NavSectionId;
  readonly label: string;
  readonly login: string;
  readonly loading: boolean;
  readonly failure: boolean;
  readonly retry: () => void;
}) {
  const [open, setOpen] = useUserPreference(
    `sidebar.fold.${section}`, (stored) => stored !== "closed", (next) => next ? "open" : "closed", { login }
  );
  return (
    <section aria-label={label}>
      <h2 className="sr-only">{label}</h2>
      <Collapsible label={label} layout="aligned" open={open} onOpenChange={setOpen}>
        {loading ? (
          <p role="status" className="text-sm text-text-muted">Loading {label.toLowerCase()}…</p>
        ) : failure ? (
          <div className="flex flex-wrap items-center gap-2">
            <p role="alert" className="text-sm text-danger">Could not load {label.toLowerCase()}.</p>
            <Button onClick={retry} variant="ghost">Retry</Button>
          </div>
        ) : children}
      </Collapsible>
    </section>
  );
}
