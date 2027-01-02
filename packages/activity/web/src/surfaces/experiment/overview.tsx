import type { SurfaceProps } from "../../surface";
import { ExperimentPanels } from "./panels";
import { ExperimentProofFacts } from "./proof-facts";

export function ExperimentOverview(props: SurfaceProps) {
  return (
    <div className="grid min-w-0 gap-4">
      <ExperimentProofFacts selection={props.selection} />
      <ExperimentPanels {...props} />
    </div>
  );
}
