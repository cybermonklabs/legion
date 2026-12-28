import { Button, Collapsible } from "@legion/design/ui/compact";
import { type ReactNode, type RefObject, useRef, useState } from "react";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { useUserPreference } from "../shell/userPreference";

const folded = (stored: string | null) => stored === "true";

export function NavSection({
  children,
  name,
  label,
  controls,
  pending,
  failed,
  retry,
  empty,
  region,
  next,
}: {
  children: ReactNode;
  name: "agents" | "projects" | "pinned";
  label: string;
  controls: string;
  pending: boolean;
  failed: boolean;
  retry: () => Promise<unknown>;
  empty?: boolean;
  region?: RefObject<HTMLElement | null>;
  next?: RefObject<HTMLElement | null>;
}) {
  const [closed, setClosed] = useUserPreference(`sidebar.fold.${name}`, folded, String);
  const local = useRef<HTMLElement>(null);
  const section = region ?? local;
  const [retrying, setRetrying] = useState(false);
  const handOn = useFocusHandOff(() =>
    (section.current ?? next?.current)?.querySelector<HTMLButtonElement>("button[aria-expanded]")
  );
  if (empty && !retrying) return null;

  async function retryRead() {
    setRetrying(true);
    try {
      await retry();
    } finally {
      setRetrying(false);
    }
  }

  return (
    <section aria-label={label} ref={section}>
      <h2 className="sr-only">{label}</h2>
      <Collapsible
        controls={controls}
        label={label}
        onOpenChange={(next) => setClosed(!next)}
        open={!closed}
        variant="navigation"
        triggerLabel={`${closed ? "Show" : "Hide"} ${label.toLowerCase()}`}
      >
        {failed || retrying ? (
          <div id={controls}>
            {retrying ? (
              <p className="text-sm text-text-muted" role="status">
                Loading {label.toLowerCase()}…
              </p>
            ) : (
              <p className="text-sm text-danger" role="alert">
                Could not load {label.toLowerCase()}.
              </p>
            )}
            <Button
              aria-label={`Retry ${name}`}
              onClick={retryRead}
              pending={retrying}
              ref={handOn}
              variant="ghost"
            >
              Retry
            </Button>
          </div>
        ) : pending ? (
          <p className="text-sm text-text-muted" id={controls}>
            Loading {label.toLowerCase()}…
          </p>
        ) : (
          children
        )}
      </Collapsible>
    </section>
  );
}
