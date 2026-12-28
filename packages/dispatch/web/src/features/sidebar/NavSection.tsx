import { Button, Collapsible, LoadingText } from "@legion/design/ui/compact";
import type { ReactNode } from "react";
import { useUserPreference } from "../shell/userPreference";

const folded = (stored: string | null) => stored === "true";

export function NavSection({
  children, name, label, controls, pending, failed, retry,
}: {
  children: ReactNode;
  name: "agents" | "projects" | "pinned";
  label: string;
  controls: string;
  pending: boolean;
  failed: boolean;
  retry: () => void;
}) {
  const [closed, setClosed] = useUserPreference(`sidebar.fold.${name}`, folded, String);
  return (
    <section aria-label={label}>
      <h2 className="sr-only">{label}</h2>
      <Collapsible
        controls={controls}
        label={label}
        onOpenChange={(next) => setClosed(!next)}
        open={!closed}
        triggerLabel={`${closed ? "Show" : "Hide"} ${label.toLowerCase()}`}
      >
        {pending ? (
          <LoadingText className="text-sm text-text-muted" id={controls} tone="inherit">
            {`Loading ${label.toLowerCase()}…`}
          </LoadingText>
        ) : failed ? (
          <div id={controls}>
            <p className="text-sm text-danger" role="alert">Could not load {label.toLowerCase()}.</p>
            <Button aria-label={`Retry ${name}`} onClick={retry} variant="ghost">Retry</Button>
          </div>
        ) : children}
      </Collapsible>
    </section>
  );
}
