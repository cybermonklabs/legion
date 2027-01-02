import { Collapsible, HEADING_LINK_LOOK } from "@legion/design/ui";
import { type ReactNode, type RefObject, useRef, useState } from "react";
import { Link } from "react-router-dom";

import { QueryError } from "../../components/QueryError";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { useRetriedRead } from "../../hooks/useRetriedRead";
import { useUserPreference } from "../../hooks/userPreference";
import { NAV_ROWS } from "./nav-look";

const asStored = (text: string | null) => text ?? "";
const toStore = (text: string) => text;

export interface SectionRead {
  error: unknown;
  errorUpdateCount: number;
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
  page,
}: {
  children: ReactNode;
  name: "agents" | "projects" | "pinned";
  label: string;
  controls: string;
  read: SectionRead;
  empty?: boolean;
  region?: RefObject<HTMLElement | null>;
  next?: RefObject<HTMLElement | null>;
  page?: {
    readonly current: boolean;
    readonly onNavigate: (() => void) | undefined;
    readonly to: string;
  };
}) {
  const [stored, store] = useUserPreference(`sidebar.fold.${name}`, asStored, toStore);
  const [unstored, setUnstored] = useState<{ closed: boolean; over: string }>();
  if (unstored !== undefined && (empty || unstored.over !== stored)) setUnstored(undefined);
  const closed = unstored?.closed ?? stored === "true";
  const local = useRef<HTMLElement>(null);
  const section = region ?? local;
  const { retry, retrying } = useRetriedRead(read);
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

  const words = label.toLowerCase();
  const replaces = read.isLoadingError || (retrying && read.isPending);
  const notice =
    retrying || read.isLoadingError || read.isRefetchError ? (
      <div className="px-2" id={replaces ? controls : undefined}>
        <QueryError
          error={read.error}
          failure={read.errorUpdateCount}
          message={`${replaces ? "Could not load" : "Could not refresh"} ${words}.`}
          onRetry={retry}
          retryName={`Retry ${name}`}
          retryRef={handOn}
          retrying={retrying}
        />
      </div>
    ) : null;

  return (
    <section aria-label={label} ref={section}>
      {page === undefined ? <h2 className="sr-only">{label}</h2> : null}
      <Collapsible
        controls={controls}
        heading={
          page === undefined ? undefined : (
            <h2 className="flex min-w-0">
              <Link
                aria-current={page.current ? "page" : undefined}
                className={HEADING_LINK_LOOK}
                data-design-focus=""
                onClick={page.onNavigate}
                to={page.to}
              >
                {label}
              </Link>
            </h2>
          )
        }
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
