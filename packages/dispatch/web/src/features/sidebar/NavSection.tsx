import { Button, CONTROL_GAP, Collapsible } from "@legion/design/ui";
import { type ReactNode, type RefObject, useRef, useState } from "react";
import type { PageRead } from "../../api/page-error";
import { RETRYING } from "../../components/QueryError";
import { useReadButton } from "../../components/read-button";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { useUserPreference } from "../shell/userPreference";

const asStored = (text: string | null) => text;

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
  read: PageRead;
  empty?: boolean;
  region?: RefObject<HTMLElement | null>;
  next?: RefObject<HTMLElement | null>;
}) {
  const [stored, store] = useUserPreference(`sidebar.fold.${name}`, asStored, String);
  const [unstored, setUnstored] = useState<{ closed: boolean; over: string | null }>();
  if (unstored !== undefined && (empty || unstored.over !== stored)) setUnstored(undefined);
  const closed = unstored?.closed ?? stored === "true";
  const local = useRef<HTMLElement>(null);
  const section = region ?? local;
  const foldButton = () =>
    (section.current ?? next?.current)?.querySelector<HTMLButtonElement>("button[aria-expanded]");
  const handOn = useFocusHandOff(foldButton);
  const retry = useReadButton({
    landing: foldButton,
    reads: [read],
    ref: handOn,
    start: () => void read.refetch(),
    words: { busy: RETRYING, idle: "Retry" },
  });
  if (empty) return null;

  function fold(next: boolean) {
    try {
      store(String(next));
      setUnstored(undefined);
    } catch {
      setUnstored({ closed: next, over: stored });
    }
  }

  const words = label.toLowerCase();
  const notice =
    read.error === undefined ? null : (
      <div id={read.replaced ? controls : undefined}>
        <p className="text-sm text-danger" role="alert">
          {read.replaced ? "Could not load" : "Could not refresh"} {words}.
        </p>
        <Button
          {...retry.props}
          aria-label={`${retry.label} ${name}`}
          pending={retry.out}
          variant="plain"
        >
          {retry.label}
        </Button>
      </div>
    );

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
        <div className={`flex min-w-0 flex-col ${CONTROL_GAP}`}>
          {notice}
          {read.replaced ? null : read.kind === "loading" ? (
            <p className="text-sm text-text-muted" id={controls}>
              Loading {words}…
            </p>
          ) : (
            <div ref={handOn}>{children}</div>
          )}
        </div>
      </Collapsible>
    </section>
  );
}
