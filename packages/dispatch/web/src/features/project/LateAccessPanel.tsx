import type { ComponentProps, ReactNode } from "react";

import { useLateLoad } from "../../components/late-parts";
import { QueryError } from "../../components/QueryError";
import { loadAccessPanel, useAccessPanel } from "./access-panel-store";
import type { ProjectAccessPanel } from "./ProjectAccessPanel";

export function LateAccessPanel(props: ComponentProps<typeof ProjectAccessPanel>): ReactNode {
  const parts = useAccessPanel();
  const failure = useLateLoad(parts !== undefined, loadAccessPanel);
  if (parts !== undefined) {
    const { ProjectAccessPanel } = parts;
    return <ProjectAccessPanel {...props} />;
  }
  if (failure === null) return <p role="status">Loading project access…</p>;
  return <QueryError message="Could not load project access." {...failure} />;
}
