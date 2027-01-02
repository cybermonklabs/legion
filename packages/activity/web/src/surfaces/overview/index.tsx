import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
import { OverviewCounts } from "./facts";
import { StuckWork } from "./stuck";
import "./overview.css";

/**
 * An issue, project or all-projects scope shows one row of counts above the stuck list. Issue
 * and pull records do not establish which work belongs to an experiment, so an experiments
 * selection goes to the Experiment page, which shows its session count, host records and data
 * age.
 */
function Overview(props: SurfaceProps) {
  const observedAt = props.queryParameters.get("observedAt");
  return (
    <StuckWork
      selection={props.selection}
      observedAt={observedAt}
      onWindowRead={props.onWindowRead}
      counts={
        props.selection.scope.kind === "experiments" ? undefined : (
          <OverviewCounts selection={props.selection} observedAt={observedAt} />
        )
      }
    />
  );
}

const surface: SurfaceDescriptor = {
  path: "/",
  label: "Overview",
  order: 0,
  Component: Overview,
  queryParameters: [{ name: "observedAt", resetOnScopeChange: true }],
  redirect: (selection) => (selection.scope.kind === "experiments" ? "/experiment" : undefined),
};
export default surface;
