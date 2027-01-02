import { lazy, type ReactNode, Suspense } from "react";

import { LoadingLine } from "../../components/LoadingLine";
import { ActivityOpenPage } from "../activity-open/ActivityOpenPage";
import { useActivityScope } from "./activity-address";

const ActivityExperimentPage = lazy(() =>
  import("../activity-experiment/ExperimentPage").then((module) => ({
    default: module.ActivityExperimentPage,
  }))
);

export function ActivityPage(): ReactNode {
  const [scope] = useActivityScope();
  if (scope.experiment.id === "") return <ActivityOpenPage />;
  return (
    <Suspense fallback={<LoadingLine>Opening the experiment page…</LoadingLine>}>
      <ActivityExperimentPage />
    </Suspense>
  );
}
