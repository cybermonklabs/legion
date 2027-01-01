import { Collapsible } from "@legion/design/ui";
import { type ReactNode, type RefObject, useRef, useState } from "react";

import { QueryError } from "../../components/QueryError";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { useUserPreference } from "../../hooks/userPreference";
import { NAV_ROWS } from "./nav-look";

const asStored = (text: string | null) => text ?? "";
const toStore = (text: string) => text;

export interface SectionRead {
  error: unknown;
  isPending: boolean;
  isLoadingError: boolean;
  isRefetchError: boolean;
  refetch: () => Promise<unknown>;
}

export function NavSection({
  children,
  name,
  label,
  controls,
  read,
  empty,
  region,
  next,
}: {
  children: ReactNode;
  name: "agents" | "projects" | "pinned";
  label: string;
  controls: string;
  read: SectionRead;
  empty?: boolean;
  region?: RefObject<HTMLElement | null>;
  next?: RefObject<HTMLElement | null>;
}) {
  const [stored, store] = useUserPreference(`sidebar.fold.${name}`, asStored, toStore);
  const [unstored, setUnstored] = useState<{ closed: boolean; over: string }>();
  if (unstored !== undefined && (empty || unstored.over !== stored)) setUnstored(undefined);
  const closed = unstored?.closed ?? stored === "true";
  const local = useRef<HTMLElement>(null);
  const section = region ?? local;
  const [retrying, setRetrying] = useState(false);
  const handOn = useFocusHandOff(() =>
    (section.current ?? next?.current)?.querySelector<HTMLButtonElement>("button[aria-expanded]")
  );
  if (empty && !retrying) return null;

  function fold(next: boolean) {
    try {
      store(String(next));
      setUnstored(undefined);
    } catch {
      setUnstored({ closed: next, over: stored });
    }
  }

  async function retryRead() {
    setRetrying(true);
    try {
      await read.refetch();
    } finally {
      setRetrying(false);
    }
  }

  const words = label.toLowerCase();
  const replaces = read.isLoadingError || (retrying && read.isPending);
  const notice =
    retrying || read.isLoadingError || read.isRefetchError ? (
      <div className="px-2" id={replaces ? controls : undefined}>
        <QueryError
          alert={!retrying}
          error={read.error}
          message={
            retrying
              ? `Loading ${words}…`
              : `${read.isLoadingError ? "Could not load" : "Could not refresh"} ${words}.`
          }
          onRetry={retryRead}
          retryName={`Retry ${name}`}
          retryRef={handOn}
          retrying={retrying}
          tone={retrying ? "text-text-muted" : undefined}
        />
      </div>
    ) : null;

  return (
    <section aria-label={label} ref={section}>
      <h2 className="sr-only">{label}</h2>
      <Collapsible
        controls={controls}
        label={label}
        onOpenChange={(open) => fold(!open)}
        open={!closed}
        ref={handOn}
        variant="navigation"
        triggerLabel={`${closed ? "Show" : "Hide"} ${label.toLowerCase()}`}
      >
        <div className={NAV_ROWS} ref={handOn}>
          {notice}
          {replaces ? null : read.isPending ? (
            <p className="px-2 text-sm text-text-muted" id={controls}>
              Loading {words}…
            </p>
          ) : (
            children
          )}
        </div>
      </Collapsible>
    </section>
  );
}
