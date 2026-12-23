import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";

import { projectDeliveryQuery } from "../../api/queries";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { QueryError } from "../../components/QueryError";
import { textMutedOnCanvas } from "../../theme/classes";
import { liveWindow, type WindowChoice } from "../delivery/lib/window";
import { WindowControl } from "../delivery/WindowControl";
import {
  CIRunsTable,
  FlowSection,
  instantText,
  LeadTimesTable,
  TelemetryUnread,
} from "./project-flow";

/** The window the tab opens on: the last 7 days, Dispatch's own default. */
const OPENING_WINDOW: WindowChoice = { kind: "preset", preset: "7d" };

/**
 * The project page's Delivery tab: the project's lead times and CI runs over a window the reader
 * picks, each number as Dispatch's telemetry views served it. Its header's groups, in this order:
 * Window (the Window list, and the custom range's fields while it is picked) and Read (the window
 * Dispatch read and when it computed the answer). A header too narrow for both moves Read to the
 * next line whole. A read that fails after one answered keeps that answer under the failure.
 */
export function ProjectDeliveryTab({ project }: { project: string }): ReactNode {
  const [chosen, setChosen] = useState<WindowChoice>(OPENING_WINDOW);
  const query = useQuery(projectDeliveryQuery(project, liveWindow(chosen)));
  const delivery = query.data;
  return (
    <section aria-label="Project delivery" className="flex flex-col gap-3">
      <header className="flex flex-wrap items-center gap-x-4 gap-y-1">
        <WindowControl onChange={setChosen} size="compact" value={chosen} />
        {delivery === undefined ? null : (
          <p className={`text-xs ${textMutedOnCanvas}`}>
            {instantText(delivery.window.from)} to {instantText(delivery.window.to)} · computed{" "}
            {instantText(delivery.computed_at)}
          </p>
        )}
      </header>
      {query.isError ? (
        <QueryError
          message="Could not load this project's delivery numbers."
          onRetry={() => void query.refetch()}
          retrying={query.isFetching}
        />
      ) : null}
      {delivery === undefined ? (
        query.isError ? null : (
          <LoadingSkeleton label="Loading project delivery" />
        )
      ) : delivery.telemetry.state !== "configured" ? (
        <TelemetryUnread telemetry={delivery.telemetry} />
      ) : (
        <>
          <FlowSection title="Lead times">
            <LeadTimesTable rows={delivery.lead_times} windowLabel="Window" />
          </FlowSection>
          <FlowSection title="CI runs">
            <CIRunsTable runs={delivery.ci_runs} />
          </FlowSection>
        </>
      )}
    </section>
  );
}
