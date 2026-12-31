import type { SurfaceDescriptor, SurfaceProps } from "../../surface";
import { StuckWork } from "./stuck";
import "./overview.css";

/**
 * Every scope shows the stuck list. For an experiment the server lists nothing and says why:
 * issue and pull records do not establish which work belongs to an experiment.
 */
function Overview(props: SurfaceProps) {
  return (
    <StuckWork
      selection={props.selection}
      observedAt={props.queryParameters.get("observedAt")}
      onWindowRead={props.onWindowRead}
    />
  );
}

const surface: SurfaceDescriptor = {
  path: "/",
  label: "Overview",
  order: 0,
  Component: Overview,
  queryParameters: [{ name: "observedAt", resetOnScopeChange: true }],
};
export default surface;
