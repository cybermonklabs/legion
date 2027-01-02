import { EmptyState } from "@legion/design/compositions";
import { Button } from "@legion/design/ui";
import { useEffect, useMemo, useRef } from "react";
import type { Selection } from "../../../shared/contract";
import { isStaleGeneration } from "../api";
import { LoadError } from "../receipt";
import type { SurfaceProps } from "../surface";
import { Inspector } from "../surfaces/timeline/inspector";
import { stamp, words } from "../surfaces/timeline/present";
import { type DetailTarget, detailTarget } from "./address";
import { type DetailRead, detailPageBound, useDetail } from "./load";
import type { DetailOpening } from "./open";
import "./detail.css";

const unreadable: DetailTarget = { kind: "group", group: { kind: "issue", key: "UNREADABLE-1" } };

function missingWords(read: Extract<DetailRead, { state: "missing" }>, ref: DetailTarget) {
  const name = ref.group.kind === "issue" ? ref.group.key : ref.group.id;
  const stopped = read.bounded
    ? ` Activity read ${detailPageBound} pages of rows and stopped there.`
    : "";
  if (read.missing === "group") return `${name} is not in this window.${stopped}`;
  if (read.missing === "role")
    return `No ${ref.kind === "group" ? "role" : words(ref.role)} work on ${name} is in this window.${stopped}`;
  return `This session of ${name} is not in this window.${stopped}`;
}

export function DetailView({
  value,
  selection,
  backLabel,
  back,
  opening,
  ask,
}: {
  value: string;
  selection: Selection;
  backLabel: string;
  back: () => void;
  opening?: DetailOpening;
  ask: SurfaceProps["ask"];
}) {
  const ref = useMemo(() => detailTarget(value), [value]);
  const heading = useRef<HTMLHeadingElement>(null);
  const read = useDetail(ref ?? unreadable, selection.window);
  const state = ref === null ? "unreadable" : read.state;
  useEffect(() => {
    heading.current?.focus({ preventScroll: true });
  }, [state]);
  if (ref === null || read.state !== "ready") {
    const name = ref === null ? value : ref.group.kind === "issue" ? ref.group.key : ref.group.id;
    const window = read.state === "missing" ? read.window : null;
    return (
      <section className="detail-page" aria-labelledby="detail-title" data-testid="activity-detail">
        <div className="detail-bar">
          <Button variant="secondary-compact" onClick={back}>
            {backLabel}
          </Button>
        </div>
        <h2 className="detail-title" id="detail-title" ref={heading} tabIndex={-1}>
          {name}
        </h2>
        {ref === null && (
          <EmptyState
            label="Link not understood"
            message="This address does not name an issue, a role or a session."
          />
        )}
        {read.state === "loading" && ref !== null && (
          <p className="detail-note" role="status">
            Loading this detail…
          </p>
        )}
        {read.state === "error" && (
          <LoadError
            error={read.error}
            action={isStaleGeneration(read.error) ? "Read again" : "Retry"}
            reload={read.retry}
          />
        )}
        {read.state === "missing" && ref !== null && (
          <>
            <EmptyState label="Not in this window" message={missingWords(read, ref)} />
            {window && (
              <p className="detail-note">
                {stamp(window.from)} – {stamp(window.to)} UTC
              </p>
            )}
          </>
        )}
      </section>
    );
  }
  return (
    <div className="detail-page" data-testid="activity-detail">
      <Inspector
        target={read.target}
        selection={read.selection}
        receipt={read.receipt}
        initialTab={opening?.tab ?? "summary"}
        markerWindow={opening?.markerWindow}
        backLabel={backLabel}
        close={back}
        headingRef={heading}
        reload={read.reload}
        ask={ask}
      />
    </div>
  );
}
